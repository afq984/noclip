package boxes

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

// This hub holds the messages for a Codex agent. A later one sends them, and this one has
// to go on from wherever that stopped.

// holdFor saves a message for an agent, as a later hub does, and returns its rid.
func (f *fixture) holdFor(t *testing.T, k child, agent, text string) (rid string) {
	t.Helper()
	s := boxSend{Device: "device", RID: randomRID(), Box: k.Box, Agent: agent, Kind: "text", Run: k.Job, Text: text}
	line, err := s.lineFor("codex")
	check(t, err)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		_, err := saveSend(t.Context(), c, s, k, "", line)
		return err
	}))
	return s.RID
}

// encodes makes the message that an agent has on hold the line that Codex is sent, and
// reserves makes that its next write.
func (f *fixture) encodes(t *testing.T, k child) input {
	t.Helper()
	held := func() input {
		t.Helper()
		all, err := f.inputs(t.Context(), " WHERE r.box=? AND r.job=? AND r.state='held'", k.Box, k.Job)
		check(t, err)
		if len(all) != 1 {
			t.Fatalf("holds %+v", all)
		}
		return all[0]
	}
	w := held()
	var thread string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_starts WHERE job=?", k.Job).Scan(&thread))
	line, err := codex.PromptLine(w.LineID, thread, heldText(w.Body))
	check(t, err)
	f.exec(t, "UPDATE box_requests SET body=?,line_version=?,line_bytes=? WHERE hub_id=? AND box=?", line.Bytes, codex.LineVersion, len(line.Bytes), w.HubID, w.Box)
	return held()
}

func reserves(ctx context.Context, db records, w input) (input, bool, error) {
	return db.promote(ctx, w, &gate{eligible: func(claude.Queue) (bool, error) { return true, nil }})
}

func (f *fleet) sendsHeld(t *testing.T, r *router, k child) {
	t.Helper()
	w := f.encodes(t, k)
	w, err := r.issueInput(t.Context(), w, nil, func(ctx context.Context, db records) (input, bool, error) { return reserves(ctx, db, w) })
	if err != nil || w.Outcome != "written" {
		t.Fatalf("%+v (%v)", w, err)
	}
}

// A later hub leaves Codex agents at every point of a turn. This one tells the user what
// became of each message, goes on with each turn and keeps what there is to resume, while
// a Claude Code agent in their box works.
func TestCodexTurnCut(t *testing.T) {
	noneLost(t)
	grace := stopGrace
	stopGrace = time.Second
	t.Cleanup(func() { stopGrace = grace })
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	other := f.agent(t, id, "a", `wait one; say 1; `+idles)
	f.ready(t, id, "a")
	begins := codexTurn(thread1, "one", "inProgress")
	ends := codexTurn(thread1, "one", "completed")
	const text = "Why is \"it\" <red>?"
	// What an agent has beside its thread, and how it and its message read then: under a
	// hub that ends, under the next one, and once the agent is stopped.
	agents := map[string]struct {
		files               map[string]string
		then, stopped, turn string
	}{
		"held":       {nil, "idle queued", "refused", ""},
		"unwritten":  {nil, "idle queued", "refused", ""},
		"unsettled":  {map[string]string{"says-prompt": begins}, "working delivered", "delivered", "one"},
		"unanswered": {map[string]string{"later-prompt": "", "says-prompt": begins}, "working delivered", "delivered", "one"},
		"accepted":   {map[string]string{"then-prompt": "", "says-prompt": begins}, "working delivered", "delivered", "one"},
		"beginning":  {map[string]string{"then-prompt": "", "says-prompt": begins}, "working delivered", "delivered", "one"},
		"working":    {map[string]string{"says-prompt": begins}, "working delivered", "delivered", "one"},
		"declined":   {map[string]string{"fails-prompt": ""}, "idle failed", "failed", ""},
		"done":       {map[string]string{"says-prompt": begins + ends}, "idle delivered", "delivered", ""},
		"unread":     {map[string]string{"later-prompt": "", "says-prompt": begins + ends}, "idle delivered", "delivered", ""},
	}
	r := f.opened(t, id)
	by := &asked{AgentRequest{Box: id, Agent: "a", Run: f.childOf(t, id, "a").Job}, "", ""}
	dirs, rids, kids := map[string]string{}, map[string]string{}, map[string]child{}
	for name, a := range agents {
		i := codexIntent(t, name, a.files)
		dirs[name] = i.Requested.Folder
		thread := thread1[:len(thread1)-2] + fmt.Sprintf("%02d", 10+len(dirs))
		for file, says := range a.files { // about its own thread
			check(t, os.WriteFile(dirs[name]+"/"+file, []byte(strings.ReplaceAll(says, thread1, thread)), 0600))
		}
		check(t, os.WriteFile(dirs[name]+"/thread", []byte(thread), 0600))
		_, err := r.startCodex(t.Context(), i, messaging{}, startIn{asked: by})
		check(t, err)
		f.m.Wake(id)
	}
	reads := func(name string) string {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, id, name)
		check(t, err)
		s := f.appSays(t, "device")[rids[name]]
		if s.State != "done" {
			return a.Status + " " + s.State
		}
		return a.Status + " " + s.Outcome
	}
	for name, a := range agents {
		f.ready(t, id, name)
		kids[name] = f.childOf(t, id, name)
		rids[name] = f.holdFor(t, kids[name], name, text)
		if name == "held" || name == "unwritten" {
			continue
		}
		f.sendsHeld(t, r, kids[name])
		if _, waits := a.files["later-prompt"]; !waits {
			until(t, name, func() bool { return reads(name) == a.then })
		}
	}

	turn := func() string {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, id, "beginning")
		check(t, err)
		return a.Turn
	}
	called := turn()

	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("shutdown left a box call behind")
	}
	f.m = nil
	if _, send, err := reserves(t.Context(), f.records, f.encodes(t, kids["unwritten"])); err != nil || !send {
		t.Fatal(send, err)
	}
	f.exec(t, "UPDATE box_inputs SET outcome='pending' WHERE request_key=?", "send/"+rids["unsettled"])
	f.exec(t, "UPDATE box_requests SET body=CAST(printf('%.*c',line_bytes-1,'x')||char(10) AS BLOB) WHERE request_key=?", "send/"+rids["unsettled"])
	check(t, os.WriteFile(dirs["unread"]+"/go-prompt", nil, 0600))

	f.hub(t)
	f.hear()
	r = f.opened(t, id)
	check(t, os.WriteFile(other+"/one", nil, 0600))
	until(t, "the other agent", func() bool { return slices.Contains(f.told(id, "a"), `{"type":"assistant","n":"1"}`+"\n") })
	check(t, os.WriteFile(dirs["unanswered"]+"/go-prompt", nil, 0600))
	check(t, os.WriteFile(dirs["beginning"]+"/go-prompt", nil, 0600))
	until(t, "the turn to begin", func() (begun bool) {
		check(t, f.db.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM box_events WHERE kind='turn' AND process=?)", kids["beginning"].Process).Scan(&begun))
		return begun
	})
	if now := turn(); now != called || strings.HasSuffix(now, "-0") { // the app has it for an Interrupt
		t.Errorf("the turn called %s is called %s once it begins", called, now)
	}
	for name, a := range agents {
		until(t, name+" to read "+a.then, func() bool { return reads(name) == a.then })
		sent := upTo["thread"] + " turn/start"
		if strings.HasSuffix(a.then, "queued") {
			sent = upTo["thread"]
		}
		if got := codexSent(t, dirs[name]); got != sent {
			t.Errorf("%s was sent %s", name, got)
		}
	}
	for name, want := range map[string]Turns{"done": {User: true, Succeeded: true, Last: "done"}, "working": {OpenUser: true, Last: "done"},
		"accepted": {OpenUser: true, Last: "done"}, "declined": {Last: "done"}} {
		if got, err := ReadTurns(t.Context(), f.db, id, kids[name].Job, 1); err != nil || got != want {
			t.Errorf("%s: its turns %+v (%v), want %+v", name, got, err, want)
		}
	}
	// The user's own turns are no news to the agent that started these.
	var told int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE request_key GLOB 'notice/*'").Scan(&told))
	if told != 0 {
		t.Error(told, "notices")
	}

	for name := range agents {
		f.stopAgent(t, id, name)
	}
	for name, a := range agents {
		f.ended(t, id, name)
		d, err := f.loadDriver(t.Context(), id, name)
		if err != nil || d.ResumeJob != kids[name].Job || d.ResumeTurn != a.turn {
			t.Errorf("%s: left %+v (%v), want its turn %q", name, d, err, a.turn)
		}
		if got := strings.TrimPrefix(reads(name), "unknown "); got != a.stopped {
			t.Errorf("%s: its message reads %s, want %s", name, got, a.stopped)
		}
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// A box isn't retired unless each run in it leaves what there is to resume.
func TestCodexRetired(t *testing.T) {
	p := newCodexPeer(t, "attach", thread1)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.writes(t, p.k, codexTurn(thread1, "one", "inProgress"))
	p.exec(t, "CREATE TRIGGER skip BEFORE UPDATE OF resume_job ON box_drivers BEGIN SELECT RAISE(IGNORE); END")
	refused(t, "a run that ends without it", p.ended(t.Context(), p.b, "stopped", false))
	p.reads(t, p.k, thread1, "one", "")
	p.exec(t, "DROP TRIGGER skip")
	check(t, p.ended(t.Context(), p.b, "stopped", false))
	d, err := p.loadDriver(t.Context(), p.b.ID, "x"+thread1)
	if err != nil || d.Disposition != "ended" || d.ResumeJob != p.k.Job || d.ResumeTurn != "one" {
		t.Errorf("leaves %+v (%v)", d, err)
	}
}

// What is on hold for a Codex agent is read as its text, also if it is the line that a
// box didn't take.
func TestHeldText(t *testing.T) {
	const text = "a \"b\" <c>\nd"
	s := boxSend{Device: "device", RID: testRID(1), Box: "b", Text: text}
	for _, harness := range []string{"claude", "codex"} {
		line, err := s.lineFor(harness)
		check(t, err)
		if got := heldText(line.Body); got != text {
			t.Errorf("%s: %q reads %q", harness, line.Body, got)
		}
	}
	line, err := codex.PromptLine(firstLine, thread1, text)
	check(t, err)
	if got := heldText(line.Bytes); got != text {
		t.Errorf("%q reads %q", line.Bytes, got)
	}
	if line, err = codex.InitializeLine(firstLine); err != nil || heldText(line.Bytes) != "" {
		t.Errorf("%q reads %q (%v)", line.Bytes, heldText(line.Bytes), err)
	}
}
