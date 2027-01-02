package boxes

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
)

// agyInterruptPeer is an interruptPeer whose agent is Antigravity's, with a turn open and a message
// on hold for the next one.
type agyInterruptPeer struct {
	*interruptPeer
	c      *codexPeer
	prompt input
	turn   string
}

func newAgyInterruptPeer(t *testing.T) *agyInterruptPeer {
	t.Helper()
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	c := agyPeer(t, f, b)
	c.l = r.local
	p := &agyInterruptPeer{interruptPeer: &interruptPeer{fixture: f, m: m, b: b, k: c.k, agent: "x", r: r}, c: c}
	p.answers(t, l)
	check(t, c.claim(t, c.k.startKey, thread1))
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	f.holdFor(t, c.k, "x", "One.")
	p.prompt = f.reserves(t, c.k)
	check(t, f.settleInput(t.Context(), p.prompt, client.Written))
	f.holdFor(t, c.k, "x", "Two.")
	p.turn = f.turnOf(t, b.ID, "x")
	return p
}

func (p *agyInterruptPeer) result(reason string) string {
	return acpReply("session/prompt", p.prompt.LineID, `{"stopReason":"`+reason+`"}`)
}

// goesOn says whether the message on hold can begin a turn.
func (p *agyInterruptPeer) goesOn(t *testing.T, want bool, fault string) {
	t.Helper()
	p.c.reads(t, p.c.k, thread1, "", fault)
	held, err := p.inputs(t.Context(), " WHERE r.box=? AND r.job=? AND r.state='held'", p.prompt.Box, p.prompt.Job)
	check(t, err)
	if _, send, err := p.promote(t.Context(), held[0], &gate{}); (err != nil) != (fault != "") || send != want {
		t.Errorf("the next message goes: %v (%v)", send, err)
	}
}

// Antigravity says only with a turn's result what an Interrupt did. A turn gets one Interrupt, and
// the next turn begins if that one is used up.
func TestAgyInterrupt(t *testing.T) {
	p := newAgyInterruptPeer(t)
	// A request that has the prompt's ID isn't the answer to it.
	unread := `{"jsonrpc":"2.0","id":"session/prompt:` + p.prompt.LineID + `","method":"session/request_permission","params":{"text":"\"stopReason\":\"cancelled\""}}` + "\n"
	p.unread.Store(&unread)
	got := p.press(t, p.turn)
	q := <-p.writes
	line, err := agy.InterruptLine(adapter.LineID(p.prompt.Box, "device", "send/"+testRID(p.n)), thread1)
	check(t, err)
	if q.ID != p.prompt.InputID+1 || string(q.Data) != string(line.Bytes) {
		t.Fatalf("got %d: %s", q.ID, q.Data)
	}
	p.want(t, got, "sending")
	p.reply <- "written"
	p.later(t, "sending")
	p.exec(t, "UPDATE box_sends SET at=1")
	p.want(t, p.press(t, p.turn), "done refused turn_changed")
	p.n--
	before, _, err := ReadSend(t.Context(), p.db, "device", testRID(p.n))
	check(t, err)
	p.c.writes(t, p.c.k, p.result("cancelled"))
	p.later(t, "done delivered acknowledged")
	p.goesOn(t, true, "")
	if news, err := SendsSince(t.Context(), p.db, "device", before.Version, 9); err != nil || !slices.ContainsFunc(news, func(s SendState) bool { return s.RID == before.RID }) {
		t.Errorf("the app hears %+v (%v)", news, err)
	}
}

// If the turn ended by itself, whether that is read before the Interrupt's write is settled or
// after, nobody knows which turn it will end. So the agent gets no more, and the app says so.
func TestAgyInterruptLate(t *testing.T) {
	for _, reason := range []string{"end_turn", "refusal"} {
		for _, first := range []string{"write", "result"} {
			t.Run(reason+" "+first, func(t *testing.T) {
				p := newAgyInterruptPeer(t)
				got := p.press(t, p.turn)
				<-p.writes
				p.want(t, got, "sending")
				if first == "write" {
					p.reply <- "written"
					p.settled(t)
					p.c.writes(t, p.c.k, p.result(reason))
				} else {
					p.c.writes(t, p.c.k, p.result(reason))
					p.c.reads(t, p.c.k, thread1, "", "")
					p.reply <- "written"
					p.settled(t)
				}
				p.later(t, "done failed turn_changed")
				p.goesOn(t, false, "late_cancel")
				a, err := readAgent(t.Context(), p.db, p.prompt.Box, "x")
				check(t, err)
				if a.Driver.Reason != "output_unusable" || a.Outcome != "unknown" {
					t.Errorf("reads %+v, %s", a.Driver, a.Outcome)
				}
			})
		}
	}
	t.Run("not written", func(t *testing.T) {
		p := newAgyInterruptPeer(t)
		got := p.press(t, p.turn)
		<-p.writes
		p.want(t, got, "sending")
		p.c.writes(t, p.c.k, p.result("end_turn"))
		p.goesOn(t, false, "") // the Interrupt may still be written
		p.later(t, "sending")
		p.reply <- "notWritten"
		p.settled(t)
		p.later(t, "done refused not_written")
		p.goesOn(t, true, "")
	})
}

// The turn's end says nothing of an Interrupt that wasn't written.
func TestAgyInterruptAgain(t *testing.T) {
	p := newAgyInterruptPeer(t)
	var rids []string
	for _, end := range []string{"notWritten", "written"} {
		got := p.press(t, p.turn)
		<-p.writes
		p.want(t, got, "sending")
		p.reply <- end
		p.settled(t)
		rids = append(rids, testRID(p.n))
	}
	p.c.writes(t, p.c.k, p.result("cancelled"))
	p.later(t, "done delivered acknowledged")
	s, _, err := ReadSend(t.Context(), p.db, "device", rids[0])
	check(t, err)
	if s.Outcome != "refused" || s.Reason != "not_written" || len(s.Receipt) > 0 {
		t.Errorf("the one not written reads %+v", s)
	}
	p.goesOn(t, true, "")
}

func (p *agyInterruptPeer) settled(t *testing.T) {
	t.Helper()
	until(t, "the write", func() bool { return count(t, p.db, "box_inputs WHERE outcome='pending'") == 0 })
}

// An answer that the hub hasn't read ends the turn as well, also when it's cut in two or can't
// be read.
func TestAgyInterruptUnread(t *testing.T) {
	for name, unread := range map[string]func(string) string{
		"result": func(result string) string { return result },
		"cut in two": func(result string) string {
			return strings.Repeat(`{"jsonrpc":"2.0","method":"x"}`+"\n", 2114) + result
		},
		"damaged": func(string) string { return "{\n" },
	} {
		t.Run(name, func(t *testing.T) {
			p := newAgyInterruptPeer(t)
			all := unread(p.result("end_turn"))
			p.unread.Store(&all)
			got := p.press(t, p.turn)
			until(t, "a second look", func() bool { return p.reads.Load() > 4 })
			p.c.writes(t, p.c.k, p.result("end_turn"))
			p.unread.Store(new(string))
			p.want(t, got, "done refused turn_changed")
			p.goesOn(t, true, "")
		})
	}
	p := newAgyInterruptPeer(t)
	line := `{"jsonrpc":"2.0","method":"x"}` + "\n"
	p.unread.Store(&line)
	p.exec(t, "UPDATE box_processes SET adapter_version=1,adapter_state=CAST('{' AS BLOB)")
	if ended, _, err := p.r.unread(t.Context(), p.k, time.Now().Add(time.Minute)); !ended || err != nil {
		t.Errorf("a state that can't be read: ended %v (%v)", ended, err)
	}
}

// The agent goes on after an Interrupt, in the same process and with what waited.
func TestAgyInterruptLive(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "until-cancel")
	f.ready(t, id, a.Agent)
	f.sendsAgy(t, a, "One.")
	until(t, "a turn", func() bool { return len(agyHeard(t, dir)) == 1 })
	check(t, os.Remove(dir+"/until-cancel"))
	s, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: a.Agent, Kind: "interrupt", Run: a.Run, Turn: f.turnOf(t, id, a.Agent)}, 1<<10, 10)
	if err != nil || s.Reason != "" {
		t.Fatal(s, err)
	}
	second := f.sendsAgy(t, a, "Two.")
	until(t, "the next message", func() bool { return f.appSays(t, "device")[second].Outcome == "delivered" })
	if got := f.appSays(t, "device")[s.RID]; got.Outcome != "delivered" {
		t.Errorf("the Interrupt reads %+v", got)
	}
	turns, err := ReadTurns(t.Context(), f.db, id, a.Run, 2)
	check(t, err)
	if got := agyHeard(t, dir); !slices.Equal(got, []string{"One.", "Two."}) || turns.Last != "done" || !turns.Succeeded || !turns.User {
		t.Errorf("heard %q, turns %+v", got, turns)
	}
}

// Once stopped, an agent that got an Interrupt too late goes on like any other: nothing it said is lost.
func TestAgyInterruptLateLive(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "until-cancel", "fails-prompt", "wait-prompt")
	f.ready(t, id, a.Agent)
	f.sendsAgy(t, a, "One.")
	until(t, "a turn", func() bool { return len(agyHeard(t, dir)) == 1 })
	_, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: a.Agent, Kind: "interrupt", Run: a.Run, Turn: f.turnOf(t, id, a.Agent)}, 1<<10, 10)
	check(t, err)
	second := f.sendsAgy(t, a, "Two.")
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	until(t, "the message that waited to be given back", func() bool { return f.appSays(t, "device")[second].Outcome == "refused" })
	reads := func(state, reason string) {
		t.Helper()
		got, err := readAgent(t.Context(), f.db, id, a.Agent)
		check(t, err)
		if got.Driver.State != state || got.Driver.Reason != reason {
			t.Errorf("reads %+v, not %s %s", got.Driver, state, reason)
		}
	}
	reads("live", "output_unusable")
	check(t, errors.Join(os.Remove(dir+"/until-cancel"), os.Remove(dir+"/fails-prompt")))
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	reads("stopped", "")
	a.Run, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run})
	check(t, err)
	f.ready(t, id, a.Agent)
	third := f.sendsAgy(t, a, "Three.")
	until(t, "the next message", func() bool { return f.appSays(t, "device")[third].Outcome == "delivered" })
	if got := agyHeard(t, dir); !slices.Equal(got, []string{"One.", "Three."}) {
		t.Errorf("heard %q", got)
	}
}

// A result can arrive after the hub has changed its line encoder.
func TestAgyInterruptLateOldVersion(t *testing.T) {
	p := newAgyInterruptPeer(t)
	got := p.press(t, p.turn)
	<-p.writes
	p.want(t, got, "sending")
	p.reply <- "written"
	p.settled(t)
	p.exec(t, "UPDATE box_requests SET line_version='previous' WHERE kind='interrupt'")
	p.c.writes(t, p.c.k, p.result("end_turn"))
	p.goesOn(t, false, "late_cancel")
}

func TestAgyInterruptSteer(t *testing.T) {
	p := newAgyInterruptPeer(t)
	w := p.reserves(t, p.k)
	check(t, p.settleInput(t.Context(), w, client.Written))
	unread := p.result("end_turn")
	p.unread.Store(&unread)
	got := p.press(t, p.turnOf(t, p.b.ID, "x"))
	<-p.writes
	p.want(t, got, "sending")
	p.reply <- "written"
	p.settled(t)
	p.c.writes(t, p.k, p.result("end_turn"))
	p.c.reads(t, p.k, thread1, w.LineID, "")
	held := p.c.holdFrom(t, "device", "after cancel")
	if _, send, err := p.promote(t.Context(), held, &gate{}); err != nil || send {
		t.Fatalf("steered across a cancel: %v %v", send, err)
	}
	p.c.writes(t, p.k, acpReply("session/prompt", w.LineID, `{"stopReason":"cancelled"}`))
	p.later(t, "done delivered acknowledged")
	p.goesOn(t, true, "")
}

func TestAgyUnwrittenInterruptBeforeSteer(t *testing.T) {
	p := newAgyInterruptPeer(t)
	got := p.press(t, p.turn)
	<-p.writes
	p.want(t, got, "sending")
	p.reply <- "notWritten"
	p.settled(t)
	w := p.reserves(t, p.k)
	check(t, p.settleInput(t.Context(), w, client.Written))
	p.c.writes(t, p.k, p.result("end_turn"), acpReply("session/prompt", w.LineID, `{"stopReason":"refusal"}`))
	turns, err := ReadTurns(t.Context(), p.db, p.k.Box, p.k.Job, 1)
	check(t, err)
	if turns.Stopped || turns.Last != "failed" {
		t.Fatalf("unwritten interrupt masked failure: %+v", turns)
	}
}
