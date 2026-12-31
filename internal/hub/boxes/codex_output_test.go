package boxes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub"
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

	// A prompt's answer names its turn too, before it begins, while it runs or after its end.
	accepts := func(turn string) string {
		return `{"id":"turn/start:` + firstLine + `","result":{"turn":{"id":"` + turn + `"}}}` + "\n"
	}
	p.writes(t, p.k, accepts("three"))
	p.reads(t, p.k, thread1, "three", "")
	shows("working", 2)
	p.writes(t, p.k, codexTurn(thread1, "three", "inProgress")+accepts("three"), accepts("other"))
	p.reads(t, p.k, thread1, "three", "")
	p.writes(t, p.k, codexTurn(thread1, "three", "completed")+accepts("three"), accepts("three"))
	p.reads(t, p.k, thread1, "", "")
	shows("idle", 3)

	// Nor does it go on in another thread.
	p.writes(t, p.k, threadReply(thread2))
	p.reads(t, p.k, thread1, "", "session_change")
}

// A Codex agent's rejected login is said until a turn of it is done, whatever other end the turns
// between have.
func TestCodexLoginRejected(t *testing.T) {
	p := newCodexPeer(t, "create", "")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	rejected := func(turn string) int64 {
		t.Helper()
		a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
		check(t, err)
		if a.Status != "idle" {
			t.Errorf("reads %s after turn %s", a.Status, turn)
		}
		return a.LoginRejectedAt
	}
	fails := func(turn, info string) string {
		return strings.Replace(codexTurn(thread1, turn, "failed"), `"failed"`, `"failed","error":{"message":"m","codexErrorInfo":`+info+`}`, 1)
	}
	p.writes(t, p.k, threadReply(thread1)+codexTurn(thread1, "one", "inProgress"), fails("one", `"unauthorized"`))
	at := rejected("one")
	if at == 0 {
		t.Fatal("a rejected login isn't said")
	}
	for turn, end := range map[string]string{"two": fails("two", `"serverOverloaded"`), "three": codexTurn(thread1, "three", "interrupted")} {
		p.writes(t, p.k, codexTurn(thread1, turn, "inProgress"), end)
		if rejected(turn) != at {
			t.Errorf("turn %s changed it", turn)
		}
	}
	p.writes(t, p.k, codexTurn(thread1, "four", "inProgress"), codexTurn(thread1, "four", "completed"))
	if rejected("four") != 0 {
		t.Error("a turn that is done leaves it")
	}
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

// codexSays is a message that Codex has finished.
func codexSays(thread, turn, text string) string {
	b, _ := json.Marshal(text)
	return `{"method":"item/completed","params":{"threadId":"` + thread + `","turnId":"` + turn + `","item":{"type":"agentMessage","id":"m","text":` + string(b) + `}}}` + "\n"
}

// The agent that started a Codex agent hears how each turn ended, with its last
// message, and what it printed if it didn't start.
func TestCodexNotices(t *testing.T) {
	noneLost(t)
	p := newCodexPeer(t, "create", "")
	p.claude(t, p.b, "a", 2)
	heard := func(want string) {
		t.Helper()
		var body []byte
		check(t, p.db.DB.QueryRow("SELECT body FROM box_requests WHERE kind='message' ORDER BY hub_id DESC LIMIT 1").Scan(&body))
		if got := claude.LineText(body); !strings.HasSuffix(got, " An agent you started "+want) {
			t.Errorf("the starter hears %q, want %q", got, want)
		}
	}
	const last = " is every line that starts with >:\n\n> "
	p.writes(t, p.k, threadReply(thread1), codexTurn(thread1, "one", "inProgress")+codexTurn(thread1, "one", "completed"))
	heard("ended its turn: x, named \"helper\".")
	p.writes(t, p.k, codexTurn(thread1, "said", "inProgress"), codexSays(thread1, "said", "I'll look.")+codexSays(thread1, "said", "Two\nfaults."),
		codexTurn(thread1, "said", "completed"))
	heard("ended its turn: x, named \"helper\". Its last message" + last + "Two\n> faults.")
	p.writes(t, p.k, codexTurn(thread1, "long", "inProgress")+codexSays(thread1, "long", strings.Repeat("é", 20000))+codexTurn(thread1, "long", "completed"))
	heard("ended its turn: x, named \"helper\". Its last message, the first 16384 of its 40000 bytes," + last + strings.Repeat("é", 8192))
	p.writes(t, p.k, codexTurn(thread1, "two", "inProgress")+codexSays(thread1, "two", "I'll look.")+codexTurn(thread1, "two", "interrupted"))
	heard("was interrupted: x, named \"helper\".")
	p.writes(t, p.k, codexTurn(thread1, "cut", "inProgress")+codexItem("started", "cut", `{"type":"commandExecution","id":"c"}`)+codexTurn(thread1, "cut", "interrupted"))
	heard("was interrupted, with 1 command still running: x, named \"helper\".")
	p.writes(t, p.k, codexItem("completed", "cut", `{"type":"commandExecution","id":"c"}`))
	failed := strings.Replace(codexTurn(thread1, "three", "failed"), `"status"`, `"error":{"message":"no credit"},"status"`, 1)
	p.writes(t, p.k, codexTurn(thread1, "three", "inProgress")+codexSays(thread1, "three", "I'll look.")+failed)
	heard("ended its turn with an error: x, named \"helper\". The error" + last + "no credit")

	in, err := p.l.outputStart(t.Context(), p.k)
	check(t, err)
	in.Stderr = []byte("not logged in\n")
	d, err := codecs[in.Harness].decode(in)
	check(t, err)
	check(t, p.l.commitOutput(t.Context(), p.k, in, d))
	p.exec(t, "UPDATE box_processes SET startup='failed' WHERE process=1")
	p.exit(t, start{startKey: p.k.startKey}, 1)
	heard("didn't start: x, named \"helper\". What it printed" + last + "not logged in")
	a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
	check(t, err)
	if a.Driver.State != "failed" || a.Driver.Error != "not logged in" {
		t.Errorf("reads %+v", a.Driver)
	}
}

// A Codex agent hears of the agents that it started too. That is held for it as text, as
// every message for it is.
func TestCodexStarterHears(t *testing.T) {
	noneLost(t)
	p := newCodexPeer(t, "attach", thread1)
	k := p.claude(t, p.b, "a", 2)
	p.exec(t, "UPDATE box_starts SET starter='x"+thread1+"',session='"+thread2+"' WHERE agent='a'")
	p.exec(t, "UPDATE box_drivers SET session='"+thread2+"' WHERE agent='a'")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	turn := strings.NewReplacer("SID", thread2)
	p.writes(t, k, turn.Replace(goesOn+"\n"+says("Two <faults>.")+"\n"))
	held, err := p.inputs(t.Context(), " WHERE r.box=? AND r.job=? AND r.kind='message'", p.b.ID, p.k.Job)
	check(t, err)
	const want = "[noclip] Not from the user. An agent you started ended its turn: a. Its last message is every line that starts with >:\n\n> Two <faults>."
	if len(held) != 1 || held[0].State != "held" || held[0].LineVersion != textVersion || held[0].heldText() != want {
		t.Fatalf("holds %+v, want %q", held, want)
	}
	if text := p.reserves(t, p.k).heldText(); text != want {
		t.Errorf("Codex is sent %q", text)
	}
}

// A hub that finds Codex agents beside a Claude Code agent reads them all, however
// much they write, refuses once what one asks, and ends each when the user stops it: the
// one in a turn after an Interrupt.
func TestLiveCodex(t *testing.T) {
	withCodex(t)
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
	x := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": long + long + codexTurn(thread1, "one", "inProgress") + ask,
		"says-interrupt": codexTurn(thread1, "one", "interrupted")})
	y := f.codexAgent(t, id, "y", map[string]string{"thread": thread2})
	until(t, "a turn", working)
	f.ready(t, id, "y")
	f.ready(t, id, "a")
	f.quiet(id, "y")
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
	if !slices.Contains(f.told(id, "x"), codexTurn(thread1, "one", "inProgress")) {
		t.Error("its page isn't told what it does")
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
	if d := f.ended(t, id, "x"); !d.UserStopped || !d.Resume || d.State != "stopped" {
		t.Errorf("reads %+v", d)
	}
	until(t, "its release", func() bool { return f.run(t, id, "x") == "ready closed 0 forgotten ended" })
	f.stopAgent(t, id, "y")
	f.ended(t, id, "y")
	for dir, more := range map[string]string{x: " refuses:0 turn/interrupt", y: ""} {
		if sent := codexSent(t, dir); sent != upTo["thread"]+more {
			t.Error("was sent", sent)
		}
	}
	says("two", "2")
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// A command that outlasts its turn is in the agent's record until it ends, also under the next
// hub and if it ends under none, or until the process does.
func TestCodexBackground(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	const command = `{"type":"commandExecution","id":"c","command":"/bin/bash -lc 'npm start'"}`
	outlasts := codexTurn(thread1, "one", "inProgress") + codexItem("started", "one", command) + codexTurn(thread1, "one", "interrupted")
	x := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": outlasts, "until-thread": "", "ends-thread": codexItem("completed", "one", command)})
	y := f.codexAgent(t, id, "y", map[string]string{"thread": thread2, "says-thread": strings.ReplaceAll(outlasts, thread1, thread2)})
	runs := func(agent string, want *hub.BoxBackground) func() bool {
		return func() bool {
			a, err := readAgent(t.Context(), f.db, id, agent)
			check(t, err)
			return a.Status == "idle" && reflect.DeepEqual(a.Background, want)
		}
	}
	server := &hub.BoxBackground{Commands: 1, Tasks: []hub.BoxTask{{ID: "c", Kind: "command", Description: "npm start"}}}
	until(t, "the command of x", runs("x", server))
	until(t, "the command of y", runs("y", server))
	f.hub(t)
	f.opened(t, id)
	f.quiet(id, "x")
	if !runs("x", server)() {
		t.Error("a restart of the hub lost it")
	}

	if !f.m.Close() {
		t.Fatal("the hub doesn't end")
	}
	f.m = nil
	check(t, os.WriteFile(x+"/go-thread", nil, 0600))
	f.hub(t)
	r := f.opened(t, id)
	until(t, "the end of the command", runs("x", nil))

	first := f.childOf(t, id, "y").Job
	f.stopAgent(t, id, "y")
	f.ended(t, id, "y")
	if a, err := readAgent(t.Context(), f.db, id, "y"); err != nil || a.Background != nil {
		t.Errorf("a stopped agent has %+v (%v)", a.Background, err)
	}
	check(t, os.Remove(y+"/says-thread"))
	_, err := r.startCodex(t.Context(), startIntent{Source: "device", Key: "again", Kind: "agent", Agent: "y", Harness: "codex", Operation: "resume",
		RequestedSession: thread2, ExpectedJob: first, OriginJob: first}, messaging{}, startIn{})
	check(t, err)
	f.m.Wake(id)
	until(t, "it to go on without", runs("y", nil))
}

// A box that stops ends its Codex agents too, and keeps the turn that was cut off.
func TestCodexBoxStops(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress")})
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

// What a Codex agent writes after an unfamiliar turn outcome fills the journal that it shares with a
// Claude Code agent, and holds that one up under neither hub.
func TestCodexFillsJournal(t *testing.T) {
	withCodex(t)
	f := newFleet(t, 1)
	f.flags = []string{"--journal-bytes", "1048576"}
	f.hear()
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	dir := f.agent(t, id, "a", `wait one; say 1; wait two; say 2; wait quit`)
	f.ready(t, id, "a")
	says := func(file, n string) {
		t.Helper()
		check(t, os.WriteFile(filepath.Join(dir, file), nil, 0600))
		until(t, "the other agent", func() bool {
			return slices.Contains(f.told(id, "a"), fmt.Sprintf(`{"type":"assistant","n":"%s"}`+"\n", n))
		})
	}
	f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress") +
		codexTurn(thread1, "one", "future") + strings.Repeat(`{"notice":"`+strings.Repeat("x", 1000)+`"}`+"\n", 4000), "ends": "{}\n"})
	until(t, "the suspension", func() bool { return f.driverOf(t, id, "x").Reason != "" })
	says("one", "1")
	f.hub(t)
	f.hear()
	f.opened(t, id)
	says("two", "2")
	if d := f.driverOf(t, id, "x"); d.State != "live" || d.Reason != "output_unusable" {
		t.Errorf("reads %+v", d)
	}
	f.stopAgent(t, id, "x")
	if d := f.ended(t, id, "x"); d.Reason != "output_lost" {
		t.Errorf("once stopped it reads %+v", d)
	}
	if d, err := f.loadDriver(t.Context(), id, "x"); err != nil || d.ResumeJob != d.Job {
		t.Errorf("left %+v (%v)", d, err)
	}
}
