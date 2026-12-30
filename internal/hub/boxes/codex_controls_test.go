package boxes

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func codexAsks(id, thread, turn string) string {
	return `{"id":` + id + `,"method":"item/tool/requestUserInput","params":{"threadId":"` + thread + `","turnId":"` + turn + `"}}` + "\n"
}

func codexSettles(id string) string {
	return `{"method":"serverRequest/resolved","params":{"threadId":"` + thread1 + `","requestId":` + id + `}}` + "\n"
}

// Whatever Codex asks is refused, once: in a turn or in none, for a subagent, and before
// it answers the last step of its start. What it has settled itself isn't. A hub that
// finds a request refuses it too, and none of it is a question to the user.
func TestCodexRefused(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	x := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress") +
		codexAsks("0", thread1, "one") + codexAsks(`"0"`, thread1, "") + codexAsks("1", thread1, "one") + codexSettles("1") +
		codexAsks(`"\"é\\"`, thread2, "of a subagent") + codexAsks("2", thread1, "one")})
	const all = ` refuses:0 refuses:"0" refuses:"\"é\\" refuses:2`
	until(t, "the refusals", func() bool { return codexSent(t, x) == upTo["thread"]+all })
	// One that asks between the steps gets the second first.
	w := f.codexAgent(t, id, "w", map[string]string{"thread": thread1[:len(thread1)-1] + "4", "says-handshake": codexAsks("0", "", "")})
	until(t, "the step and the refusal", func() bool { return codexSent(t, w) == upTo["thread"]+" refuses:0" })

	// The hub ends before it saves the refusal of y's request, and before it writes v's.
	// z asks while it starts.
	f.exec(t, "CREATE TEMP TRIGGER cut BEFORE INSERT ON box_requests WHEN new.kind='refuse' BEGIN SELECT RAISE(ABORT,'cut'); END")
	y := f.codexAgent(t, id, "y", map[string]string{"thread": thread2, "says-thread": codexAsks("0", thread2, "")})
	z := f.codexAgent(t, id, "z", map[string]string{"thread": thread1[:len(thread1)-1] + "3", "says-handshake": codexAsks("7", thread2, ""), "later-thread": ""})
	v := f.codexAgent(t, id, "v", map[string]string{"thread": thread1[:len(thread1)-1] + "5", "says-thread": codexAsks("0", thread2, "")})
	until(t, "the requests", func() (seen bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*)=9 FROM box_events WHERE kind='permission'").Scan(&seen))
		return seen
	})
	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("shutdown left a box call behind")
	}
	f.m = nil
	f.exec(t, "DROP TRIGGER IF EXISTS cut") // which is gone with its connection, if the shutdown replaced that
	saved, err := refusal(f.childOf(t, id, "v"), permission{harness: "codex", request: "0", method: "any"})
	check(t, err)
	if _, send, err := f.recordInput(t.Context(), saved, false); err != nil || !send {
		t.Fatal(send, err)
	}
	f.hub(t)
	r := f.opened(t, id)
	for _, dir := range []string{y, v} {
		until(t, "the refusal", func() bool { return codexSent(t, dir) == upTo["thread"]+" refuses:0" })
	}
	until(t, "z's refusal", func() (written bool) {
		check(t, f.db.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM box_requests JOIN box_inputs USING(box,source,request_key)
			WHERE kind='refuse' AND job=? AND outcome='written')`, f.childOf(t, id, "z").Job).Scan(&written))
		return written
	})
	if d := f.driverOf(t, id, "z"); d.State != "initializing" {
		t.Errorf("z reads %+v", d)
	}
	check(t, os.WriteFile(z+"/go-thread", nil, 0600))
	f.ready(t, id, "z")
	until(t, "z to read it", func() bool { return codexSent(t, z) == upTo["thread"]+" refuses:7" })
	f.quiet(id, "x")
	if got := codexSent(t, x); got != upTo["thread"]+all {
		t.Error("x was sent", got)
	}
	if a, err := readAgent(t.Context(), f.db, id, "x"); err != nil || a.Status != "working" {
		t.Errorf("x reads %+v (%v)", a, err)
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// Stop interrupts the turn that a Codex agent has open and closes its input. A turn that
// ended just before, or an Interrupt that is never answered, holds up no Stop.
func TestCodexStopped(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	threads, begins := 0, codexTurn(thread1, "one", "inProgress")
	for name, a := range map[string]struct {
		files map[string]string
		sent  string
		want  Turns
		turn  string // which has no result
		cut   string // who cut it off
	}{
		"working": {map[string]string{"says-thread": begins, "says-interrupt": codexTurn(thread1, "one", "interrupted")}, " turn/interrupt",
			Turns{Stopped: true, Last: "interrupted"}, "", "user"},
		"late": {map[string]string{"says-thread": begins, "fails-interrupt": "", "says-interrupt": codexTurn(thread1, "one", "completed")}, " turn/interrupt",
			Turns{Stopped: true, Succeeded: true, Last: "done"}, "", ""},
		"silent": {map[string]string{"says-thread": begins, "exits-interrupt": ""}, " turn/interrupt", Turns{Stopped: true, Last: "done"}, "one", "user"},
		"idle":   {nil, "", Turns{Stopped: true, Last: "done"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			threads++
			files := map[string]string{"thread": thread1[:len(thread1)-2] + fmt.Sprintf("%02d", threads)}
			for file, says := range a.files { // about its own thread
				files[file] = strings.ReplaceAll(says, thread1, files["thread"])
			}
			dir := f.codexAgent(t, id, name, files)
			f.ready(t, id, name)
			until(t, "its turn", func() bool {
				d, err := f.loadDriver(t.Context(), id, name)
				return err == nil && (d.Turn != "") == (a.sent != "")
			})
			f.stopAgent(t, id, name)
			if d := f.ended(t, id, name); !d.UserStopped || d.Resume != (a.sent != "") || d.State != "stopped" || d.Reason != "" {
				t.Errorf("reads %+v", d)
			}
			if got := codexSent(t, dir); got != upTo["thread"]+a.sent {
				t.Error("was sent", got)
			}
			if d, err := f.loadDriver(t.Context(), id, name); err != nil || d.ResumeJob != d.Job || d.ResumeTurn != a.turn {
				t.Errorf("left %+v (%v), want its turn %q", d, err, a.turn)
			}
			if got, err := ReadTurns(t.Context(), f.db, id, f.childOf(t, id, name).Job, 1); err != nil || got != a.want {
				t.Errorf("its turns %+v (%v), want %+v", got, err, a.want)
			}
			if got, err := readAgent(t.Context(), f.db, id, name); err != nil || got.Interrupted != a.cut {
				t.Errorf("interrupted %q (%v), want %q", got.Interrupted, err, a.cut)
			}
		})
	}
}

// An Interrupt ends the turn that it names, and the message that waited for its end goes
// out. One for another turn is refused.
func TestCodexInterrupted(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-prompt": codexTurn(thread1, "one", "inProgress"),
		"says-interrupt": codexTurn(thread1, "one", "interrupted"),
		"says-prompt2":   codexTurn(thread1, "two", "inProgress"), "until-prompt2": "", "ends-prompt2": codexTurn(thread1, "two", "completed")})
	f.ready(t, id, "x")
	k := f.childOf(t, id, "x")
	sends := func(s Send) SendState {
		t.Helper()
		s.Device, s.RID, s.Box, s.Agent, s.Run = "device", randomRID(), id, "x", k.Job
		got, err := f.m.Send(t.Context(), s, 1000, 10)
		check(t, err)
		return got
	}
	inTurn := func(last string) string {
		t.Helper()
		until(t, "a turn", func() bool { return codexSent(t, dir) == upTo["thread"]+last && f.turnOf(t, id, "x") != "" })
		return f.turnOf(t, id, "x")
	}
	sends(Send{Kind: "text", Text: "First."})
	one := inTurn(" turn/start")
	sends(Send{Kind: "text", Text: "Next."})
	if got := sends(Send{Kind: "interrupt", Turn: one + "0"}); got.Outcome != "refused" || got.Reason != "turn_changed" {
		t.Errorf("another turn's: %+v", got)
	}
	pressed := sends(Send{Kind: "interrupt", Turn: one})
	two := inTurn(" turn/start turn/interrupt turn/start")
	if got := f.appSays(t, "device")[pressed.RID]; got.Outcome != "delivered" {
		t.Errorf("reads %+v", got)
	}
	if got, err := ReadTurns(t.Context(), f.db, id, k.Job, 1); err != nil || got != (Turns{User: true, OpenUser: true, Last: "interrupted"}) {
		t.Errorf("its turns %+v (%v)", got, err)
	}

	r := f.opened(t, id)
	read, err := r.readTurn(t.Context(), k.Process)
	check(t, err)
	check(t, os.WriteFile(dir+"/go-prompt2", nil, 0600))
	until(t, "the end of the turn to be seen before it is read", func() bool {
		ended, _, err := r.unread(t.Context(), k, time.Now().Add(time.Minute))
		check(t, err)
		return ended
	})
	read()
	if got := sends(Send{Kind: "interrupt", Turn: two}); got.Outcome != "refused" || got.Reason != "turn_changed" {
		t.Errorf("after the turn: %+v", got)
	}
}

// To an agent of a harness that only a later hub offers this one sends nothing and
// offers nothing: a message, an Interrupt and a Resume are refused, from the app and from
// other agents. A message on hold can be taken back.
func TestCodexNotOffered(t *testing.T) {
	leavesCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress")})
	f.agent(t, id, "a", idles)
	f.ready(t, id, "a")
	f.ready(t, id, "x")
	k := f.childOf(t, id, "x")
	rid := f.holdFor(t, k, "x", "Hi.")
	a, err := readAgent(t.Context(), f.db, id, "x")
	check(t, err)
	if a.Transcript || a.Status != "working" || a.HarnessName != "Codex" || a.Driver.Resume {
		t.Errorf("reads %+v, %+v", a, a.Driver)
	}
	for _, s := range []Send{{Text: "Hello."}, {Kind: "interrupt", Turn: a.Turn}} {
		s.Device, s.RID, s.Box, s.Agent, s.Run = "device", randomRID(), id, "x", k.Job
		s.Kind = cmp.Or(s.Kind, "text")
		if got, err := f.m.Send(t.Context(), s, 1000, 10); err != nil || got.State != "done" || got.Outcome != "refused" || got.Reason != "not_supported" {
			t.Errorf("%s: %+v (%v)", s.Kind, got, err)
		}
	}
	if _, err := f.m.SaveAgentRequest(t.Context(), f.s, AgentRequest{Box: id, Agent: "a", Run: f.childOf(t, id, "a").Job, Key: "one", To: "x", Text: "Hello."}, func() error { return nil }); !errors.Is(err, ErrNotRunning) {
		t.Error("another agent's message:", err)
	}
	if got := f.appSays(t, "device")[rid]; got.State != "queued" {
		t.Errorf("the held message reads %+v", got)
	}
	if got, err := f.m.Cancel(t.Context(), "device", rid); err != nil || got.Outcome != "cancelled" {
		t.Errorf("taken back it reads %+v (%v)", got, err)
	}
	f.stopAgent(t, id, "x")
	f.ended(t, id, "x")
	q := AgentResume{Device: "device", Key: "one", Box: id, Agent: "x", Run: k.Job}
	if _, err := f.m.ResumeAgent(t.Context(), f.s, q); !errors.Is(err, ErrNotOffered) {
		t.Error("a Resume:", err)
	}
	if got := codexSent(t, dir); got != upTo["thread"]+" turn/interrupt" { // the Stop's
		t.Error("was sent", got)
	}
}
