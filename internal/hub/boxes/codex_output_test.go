package boxes

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

const (
	thread1 = "10000000-0000-4000-8000-000000000001"
	thread2 = "10000000-0000-4000-8000-000000000002"
)

// threadReply is Codex's answer to a request that nobody made, naming a thread.
func threadReply(id string) string {
	return `{"id":"thread/start:` + firstLine + `","result":{"thread":{"id":"` + id + `"}}}` + "\n"
}

func codexTurn(thread, turn, status string) string {
	method := "completed"
	if status == "inProgress" {
		method = "started"
	}
	return `{"method":"turn/` + method + `","params":{"threadId":"` + thread + `","turn":{"id":"` + turn + `","status":"` + status + `"}}}` + "\n"
}

type codexPeer struct {
	*fixture
	l localRecords
	b box
	k child
}

func newCodexPeer(t *testing.T, operation, thread string) *codexPeer {
	t.Helper()
	f := newFixture(t)
	p := &codexPeer{fixture: f, b: f.live(t, "i")}
	p.l = localRecords{db: f.db, id: p.b.ID, runtime: paths.RuntimeDir}
	p.k = p.child(t, operation, thread, 1)
	return p
}

func (p *codexPeer) child(t *testing.T, operation, thread string, id uint64) child {
	t.Helper()
	s := p.codexStart(t, p.b, operation, thread, id)
	check(t, p.settleStart(t.Context(), s.startKey, "started", int(id)))
	return child{s.startKey, int(id)}
}

// writes saves what the process of k writes, as the reader does, and then once more,
// as after a save that may not have been made.
func (p *codexPeer) writes(t *testing.T, k child, lines ...string) {
	t.Helper()
	for _, line := range lines {
		in, err := p.l.outputStart(t.Context(), k)
		check(t, err)
		in.Stdout = []byte(line)
		d, err := codecs[in.Harness].decode(in)
		check(t, err)
		for range 2 {
			check(t, p.l.commitOutput(t.Context(), k, in, d))
		}
	}
}

func (p *codexPeer) reads(t *testing.T, k child, thread, turn, fault string) {
	t.Helper()
	var saved, was string
	check(t, p.db.DB.QueryRow("SELECT coalesce(session,'') FROM box_starts WHERE box=? AND job=?", k.Box, k.Job).Scan(&saved))
	check(t, p.db.DB.QueryRow(`SELECT coalesce(max(code),'') FROM box_stream_ranges WHERE process=? AND kind='fault'`, k.Process).Scan(&was))
	var agent string
	check(t, p.db.DB.QueryRow("SELECT agent FROM box_starts WHERE box=? AND job=?", k.Box, k.Job).Scan(&agent))
	d, err := p.loadDriver(t.Context(), k.Box, agent)
	check(t, err)
	if saved != thread || d.Session != thread || d.Turn != turn || was != fault {
		t.Errorf("thread %q, driver %+v, fault %q; want %q, %q, %q", saved, d, was, thread, turn, fault)
	}
}

// What a Codex agent writes is read as Codex's: its thread is saved once it is
// named, and its turns come and go.
func TestCodexOutput(t *testing.T) {
	p := newCodexPeer(t, "create", "")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	shows := func(status string, done int64) {
		t.Helper()
		a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
		check(t, err)
		if a.Status != status || a.CompletionSeq != done || a.Driver.State != "live" || a.Driver.Reason != "" {
			t.Errorf("reads %s after %d turns, driver %+v", a.Status, a.CompletionSeq, a.Driver)
		}
	}
	p.reads(t, p.k, "", "", "")
	p.writes(t, p.k, threadReply(thread1)+codexTurn(thread1, "one", "inProgress"))
	p.reads(t, p.k, thread1, "one", "")
	shows("working", 0)
	p.reopen(t)
	p.l.db = p.db
	// A request can be a subagent's, and is settled when it is: after the turn too.
	p.writes(t, p.k, `{"id":0,"method":"item/fileChange/requestApproval","params":{"threadId":"`+thread2+`","turnId":"other"}}`+"\n",
		`{"method":"serverRequest/resolved","params":{"requestId":0,"threadId":"`+thread2+`","turnId":"other"}}`+"\n",
		threadReply(thread1), codexTurn(thread1, "one", "completed"))
	p.reads(t, p.k, thread1, "", "")
	shows("idle", 1)
	turns := func(want Turns) {
		t.Helper()
		got, err := ReadTurns(t.Context(), p.db, p.b.ID, p.k.Job, 1)
		check(t, err)
		if got != want {
			t.Errorf("its turns: %+v, want %+v", got, want)
		}
	}
	turns(Turns{Succeeded: true, Last: "done"})
	p.writes(t, p.k, codexTurn(thread1, "two", "inProgress")+codexTurn(thread1, "two", "failed"))
	turns(Turns{Last: "failed"})
	p.reads(t, p.k, thread1, "", "")

	// Nor does it go on in another thread.
	p.writes(t, p.k, threadReply(thread2))
	p.reads(t, p.k, thread1, "", "session_change")
}

// A new agent never gets the thread of another one, and what it then does counts
// for neither.
func TestCodexThreadTaken(t *testing.T) {
	p := newCodexPeer(t, "attach", thread1)
	k := p.child(t, "create", "", 2)
	p.writes(t, k, threadReply(thread1)+codexTurn(thread1, "one", "inProgress"))
	p.reads(t, k, "", "", "session_change")
	p.reads(t, p.k, thread1, "", "")

	p = newCodexPeer(t, "attach", thread2)
	p.writes(t, p.k, threadReply(thread1))
	p.reads(t, p.k, thread2, "", "session_change")
}

// A faulted Codex agent holds up no Claude Code agent, whose sessions it can't have.
func TestCodexFaultBlocksNoClaude(t *testing.T) {
	p := newCodexPeer(t, "attach", thread1)
	target := p.original(t, p.b, "a", "create", 2, 7)
	p.exit(t, target, 7)
	p.exec(t, "UPDATE box_drivers SET resume_job=job WHERE agent='a'")
	p.writes(t, p.k, threadReply(thread2))
	p.reads(t, p.k, thread1, "", "session_change")
	resumed := p.save(t, p.b, resumeIntent(target, "resume", ""), 3)
	check(t, p.settleStart(t.Context(), resumed.startKey, "started", 3))

	other := startIntent{Source: "device", Key: "other", Kind: "agent", Agent: "y", Harness: "codex", Operation: "attach", RequestedSession: thread2}
	s := p.plan(t, p.b, other, 4)
	s.Starter, s.StockVersion, s.Resolved = "owner", 1, startChoices{Folder: "/work", Mode: "default", Model: "default"}
	if err := p.saveStart(t.Context(), s, s.Pending); !errors.Is(err, errSessionMove) {
		t.Error("another Codex agent takes a thread that the faulted one may have:", err)
	}
}

// The agent that started a Codex agent hears how each turn ended, and what it
// printed if it didn't start.
func TestCodexNotices(t *testing.T) {
	noneLost(t)
	p := newCodexPeer(t, "create", "")
	p.claude(t, p.b, "a", 2)
	heard := func(want string) {
		t.Helper()
		var body []byte
		check(t, p.db.DB.QueryRow("SELECT body FROM box_requests WHERE kind='message' ORDER BY hub_id DESC LIMIT 1").Scan(&body))
		if got := claude.LineText(body); !strings.Contains(got, want) {
			t.Errorf("the starter hears %q, want %q", got, want)
		}
	}
	p.writes(t, p.k, threadReply(thread1), codexTurn(thread1, "one", "inProgress")+codexTurn(thread1, "one", "completed"))
	heard("ended its turn: x, named \"helper\".")
	p.writes(t, p.k, codexTurn(thread1, "two", "inProgress")+codexTurn(thread1, "two", "interrupted"))
	heard("was interrupted: x, named \"helper\".")
	failed := strings.Replace(codexTurn(thread1, "three", "failed"), `"status"`, `"error":{"message":"no credit"},"status"`, 1)
	p.writes(t, p.k, codexTurn(thread1, "three", "inProgress")+failed)
	heard("ended its turn with an error: x, named \"helper\". The error is every line that starts with >:\n\n> no credit")

	in, err := p.l.outputStart(t.Context(), p.k)
	check(t, err)
	in.Stderr = []byte("not logged in\n")
	d, err := codecs[in.Harness].decode(in)
	check(t, err)
	check(t, p.l.commitOutput(t.Context(), p.k, in, d))
	p.exec(t, "UPDATE box_processes SET startup='failed' WHERE process=1")
	p.exit(t, start{startKey: p.k.startKey}, 1)
	heard("didn't start: x, named \"helper\". What it printed is every line that starts with >:\n\n> not logged in")
	a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
	check(t, err)
	if a.Driver.State != "failed" || a.Driver.Error != "not logged in" {
		t.Errorf("reads %+v", a.Driver)
	}
}

// codexAgent starts an agent that writes lines, and then ends its turn with its
// input. It keeps what it was sent in the file in.
func (f *fleet) codexAgent(t *testing.T, id, name string, lines ...string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	check(t, os.WriteFile(dir+"/says", []byte(strings.Join(lines, "")), 0600))
	check(t, os.WriteFile(dir+"/ends", []byte(codexTurn(thread1, "one", "interrupted")), 0600))
	const script = `cat "$1/says"; while read -r line; do echo "$line" >>"$1/in"; done; cat "$1/ends"; echo bye >&2; exit 0`
	i := startIntent{Source: "device", Key: name, Kind: "agent", Agent: name, Harness: "codex", Operation: "create"}
	_, err := f.opened(t, id).issueStart(t.Context(), i, func(s *start) (client.Command, error) {
		s.Starter, s.StockVersion, s.Resolved = "owner", 1, startChoices{Folder: "/work", Mode: "default", Model: "default"}
		return client.Command{Args: []string{"/bin/sh", "-c", script, "agent", dir}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: "/"}, nil
	})
	check(t, err)
	return dir
}

func (f *fleet) madeReady(t *testing.T, name string) {
	t.Helper()
	f.exec(t, "UPDATE box_processes SET startup='ready' WHERE process=(SELECT process FROM box_starts WHERE agent=?)", name)
}

// A hub that finds Codex agents beside a Claude Code agent reads them all, however
// much they write, sends Codex nothing, and ends it when the user stops it.
func TestLiveCodex(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.agent(t, id, "a", `wait one; say 1; wait two; say 2; wait quit`)
	working := func() bool {
		a, err := readAgent(t.Context(), f.db, id, "x")
		check(t, err)
		return a.Status == "working"
	}
	r := f.opened(t, id)
	long := `{"method":"item/completed","params":{"threadId":"` + thread1 + `","item":"` + strings.Repeat("x", 100<<10) + `"}}` + "\n"
	ask := `{"id":0,"method":"item/fileChange/requestApproval","params":{"threadId":"` + thread1 + `","turnId":"one"}}` + "\n"
	in := f.codexAgent(t, id, "x", threadReply(thread1), long, long, codexTurn(thread1, "one", "inProgress"), ask)
	silent := f.codexAgent(t, id, "y")
	f.madeReady(t, "x")
	until(t, "a turn", working)
	f.ready(t, id, "a")
	f.quiet(id, "y")
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
	if all := f.told(id, "x"); slices.ContainsFunc(all, func(what string) bool { return what != "changed" }) {
		t.Errorf("told %q", all)
	}

	f.hub(t)
	f.hear()
	r = f.opened(t, id)
	says := func(file, n string) {
		t.Helper()
		check(t, os.WriteFile(filepath.Join(dir, file), nil, 0600))
		until(t, "the other agent", func() bool {
			return slices.Contains(f.told(id, "a"), fmt.Sprintf(`{"type":"assistant","n":"%s"}`+"\n", n))
		})
	}
	says("one", "1")
	if !working() {
		t.Error("a restart of the hub ended its turn")
	}
	f.stopAgent(t, id, "x")
	if d := f.ended(t, id, "x"); !d.UserStopped || !d.Resume || d.State != "stopped" || f.run(t, id, "x") != "ready closed 0 forgotten ended" {
		t.Errorf("reads %+v, %s", d, f.run(t, id, "x"))
	}
	f.stopAgent(t, id, "y")
	f.ended(t, id, "y")
	for _, dir := range []string{in, silent} {
		if sent, err := os.ReadFile(dir + "/in"); !os.IsNotExist(err) {
			t.Errorf("was sent %q (%v)", sent, err)
		}
	}
	says("two", "2")
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// A box that stops ends its Codex agents too, and keeps the turn that was cut off.
func TestCodexBoxStops(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.codexAgent(t, id, "x", threadReply(thread1), codexTurn(thread1, "one", "inProgress"))
	f.madeReady(t, "x")
	d := driver{}
	until(t, "a turn", func() (on bool) {
		var err error
		d, err = f.loadDriver(t.Context(), id, "x")
		check(t, err)
		return d.Turn == "one"
	})
	check(t, f.m.SetRunning(t.Context(), id, f.s, false))
	got, err := f.loadDriver(t.Context(), id, "x")
	check(t, err)
	if d.Disposition, d.ResumeJob, d.ResumeTurn = "ended", d.Job, "one"; got != d || d.Session != thread1 {
		t.Errorf("reads %+v, want %+v", got, d)
	}
}
