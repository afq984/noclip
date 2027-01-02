package boxes

import (
	"database/sql"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

const agyAsking = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + thread1 + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"which","name":"ask_question","status":"pending"}}}` + "\n"

// holdFrom holds a message for an agent of Antigravity's. Its text is its key too.
func (p *codexPeer) holdFrom(t *testing.T, source, text string) (w input) {
	t.Helper()
	w = input{State: "held", child: p.k, request: request{Source: source, Key: text, Kind: "message"}, digest: promptDigest([]promptBlock{{Kind: "text", Data: []byte(text)}})}
	var err error
	w.inputLine, err = heldLine("agy", adapter.LineID(p.k.Box, source, text), text)
	check(t, err)
	w.LineBytes = len(w.Body)
	check(t, p.db.Tx(t.Context(), func(c *sql.Conn) error { return insertRequest(t.Context(), c, &w) }))
	return w
}

// The next prompt answers a question that a turn ended with. So it is what the user or the agent's
// starter wrote since, and all else waits, in its order, until a turn ends without one.
func TestAgyQuestion(t *testing.T) {
	p := newAgyPeer(t)
	p.paired(t, "device")
	check(t, p.claim(t, p.k.startKey, thread1))
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.exec(t, "UPDATE agent_starts SET starter='boss'")
	ctx := t.Context()
	hold := func(source, text string) {
		t.Helper()
		p.holdFrom(t, source, text)
	}
	next := func(want string) (w input) {
		t.Helper()
		heads, err := p.holdHeads(ctx, p.b)
		check(t, err)
		if len(heads) == 1 {
			w = heads[0]
		}
		if w.heldText() != want {
			t.Fatalf("next is %q, not %q", w.heldText(), want)
		}
		return w
	}
	turn := func(text string, frames ...string) input {
		t.Helper()
		w, send, err := p.promote(ctx, next(text), &gate{})
		if err != nil || !send {
			t.Fatal(send, err)
		}
		check(t, p.settleInput(ctx, w, client.Written))
		p.writes(t, p.k, append(frames, acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`))...)
		return w
	}
	reads := func(want string) {
		t.Helper()
		if a, err := readAgent(ctx, p.db, p.b.ID, "x"); err != nil || a.Status != want || len(a.Questions) != 0 {
			t.Errorf("reads %q (%v), not %q", a.Status, err, want)
		}
		last := map[string]string{"blocked": "asked", "idle": "done"}[want]
		if turns, err := ReadTurns(ctx, p.db, p.b.ID, p.k.Job, 1); err != nil || turns.Last != last {
			t.Errorf("its last turn reads %q (%v), not %q", turns.Last, err, last)
		}
	}
	answers := func(w input) (call string) {
		t.Helper()
		check(t, p.db.DB.QueryRow("SELECT coalesce(answer,'') FROM agy_prompts WHERE box=? AND hub_id=?", w.Box, w.HubID).Scan(&call))
		return call
	}

	hold("device", "first")
	hold("device", "early, from the user")
	hold("agent:boss", "early, from the starter")
	if w := turn("first", agyAsking); answers(w) != "" {
		t.Error("the first prompt answers something")
	}
	reads("blocked")
	hold("noclip:other", "a notice")
	hold("agent:other", "from another agent")
	next("")
	old, err := p.inputs(ctx, " WHERE r.box=? AND r.job=? AND r.state='held'", p.k.Box, p.k.Job)
	check(t, err)
	for _, w := range old {
		if got, send, err := p.promote(ctx, w, &gate{}); err != nil || send || got.State != "held" {
			t.Fatal(got.State, send, err)
		}
	}
	hold("agent:boss", "Blue")
	hold("device", "Green")
	// It is asked again, so what waited for the first answer isn't one.
	if w := turn("Blue", agyAsking); answers(w) != "which" {
		t.Error("the starter's isn't an answer")
	}
	reads("blocked")
	next("")
	hold("device", "Red")
	if w := turn("Red", `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+thread1+`","update":{"sessionUpdate":"tool_call_update","toolCallId":"which","status":"completed"}}}`+"\n"); answers(w) != "which" {
		t.Error("the user's isn't an answer")
	}
	reads("idle")
	for _, text := range []string{"early, from the user", "early, from the starter", "a notice", "from another agent", "Green"} {
		if w := turn(text); answers(w) != "" {
			t.Error(text, "is an answer")
		}
	}
	next("")
}

// Live, also over a restart of the hub: a full queue has room for an answer, which the app is told no
// place in the conversation for. A Resume knows of no question.
func TestAgyQuestionLive(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "question", "wait-prompt")
	f.ready(t, id, a.Agent)
	first := f.sendsAgy(t, a, "One.")
	until(t, "the prompt", func() bool { return len(agyHeard(t, dir)) == 1 })
	waitAgyQuestion(t, f)
	second := f.sendsAgy(t, a, "Two.")
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	status := func(want string) {
		t.Helper()
		until(t, want, func() bool {
			got, err := readAgent(t.Context(), f.db, id, a.Agent)
			check(t, err)
			return got.Status == want
		})
	}
	status("blocked")
	f.receiptState(t, id, first, "question")
	f.receiptState(t, id, second, "queued")
	f.hub(t)
	f.opened(t, id)
	f.ready(t, id, a.Agent)
	status("blocked")
	send := func(text string) (string, error) {
		q := Send{Device: "device", RID: randomRID(), Box: id, Agent: a.Agent, Run: a.Run, Kind: "text", Text: text}
		_, err := f.m.Send(t.Context(), q, 1<<10, 1)
		return q.RID, err
	}
	check(t, os.Remove(dir+"/go-prompt"))
	answer, err := send("Blue.")
	check(t, err)
	until(t, "the answer", func() bool { return len(agyHeard(t, dir)) == 2 })
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	until(t, "the message that waited", func() bool { return f.appSays(t, "device")[second].Outcome == "delivered" })
	if got := agyHeard(t, dir); !slices.Equal(got, []string{"One.", "Blue.", "Two."}) {
		t.Errorf("heard %q", got)
	}
	status("idle")
	f.receiptState(t, id, first, "question")
	f.receiptState(t, id, second, "completed")
	says := f.appSays(t, "device")
	if says[answer].PromptUID != "" || says[answer].Outcome != "delivered" || says[first].PromptUID == "" || says[second].PromptUID == "" {
		t.Errorf("the app hears %+v", says)
	}

	check(t, os.WriteFile(dir+"/question", nil, 0600))
	f.sendsAgy(t, a, "Three.")
	status("blocked")
	if _, err := send("Four."); err != nil {
		t.Error(err)
	}
	status("idle")
	check(t, os.WriteFile(dir+"/question", nil, 0600))
	f.sendsAgy(t, a, "Five.")
	status("blocked")
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	check(t, os.Remove(dir+"/open"))
	_, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run})
	check(t, err)
	f.ready(t, id, a.Agent)
	status("idle")
}

// What the user wrote before the app had the question isn't the answer, when it comes after the
// question too. It takes no place behind a full queue, and goes in once a turn ends without one.
func TestAgyQuestionUnseen(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "question", "wait-prompt")
	f.ready(t, id, a.Agent)
	f.sendsAgy(t, a, "One.")
	until(t, "the prompt", func() bool { return len(agyHeard(t, dir)) == 1 })
	before, err := readAgent(t.Context(), f.db, id, a.Agent)
	check(t, err)
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	var asked hub.Agent
	until(t, "the question", func() bool {
		asked, err = readAgent(t.Context(), f.db, id, a.Agent)
		check(t, err)
		return asked.Status == "blocked"
	})
	send := func(text string, seen int64, room int) error {
		_, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: a.Agent, Run: a.Run, Kind: "text", Text: text, Seen: &seen}, 1<<10, room)
		return err
	}
	check(t, send("Late.", before.CompletionSeq, 1))
	if err := send("Later.", before.CompletionSeq, 1); err != sendError("queue_full") {
		t.Error("a second that didn't see it:", err)
	}
	time.Sleep(time.Second) // long enough for the first to go, if it could
	check(t, send("Blue.", asked.CompletionSeq, 1))
	until(t, "the message that waited", func() bool { return len(agyHeard(t, dir)) == 3 })
	if got := agyHeard(t, dir); !slices.Equal(got, []string{"One.", "Blue.", "Late."}) {
		t.Errorf("heard %q", got)
	}
}

// A version that hides Antigravity can run in between, as after an update and a way back: it reads
// on and sends nothing, and the next one goes on where the first left off.
func TestAgyQuestionHiddenBetween(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "question", "wait-prompt")
	f.ready(t, id, a.Agent)
	first := f.sendsAgy(t, a, "One.")
	until(t, "the prompt", func() bool { return len(agyHeard(t, dir)) == 1 })
	waitAgyQuestion(t, f)
	second := f.sendsAgy(t, a, "Two.")
	updated := func(offered bool) {
		t.Helper()
		closeAgyHub(t, f)
		offerAgy(offered)
		f.hub(t)
		f.opened(t, id)
		f.ready(t, id, a.Agent)
	}
	send := func(text string) SendState {
		t.Helper()
		got, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: a.Agent, Run: a.Run, Kind: "text", Text: text}, 1<<10, 10)
		check(t, err)
		return got
	}
	blocked := func() bool {
		got, err := readAgent(t.Context(), f.db, id, a.Agent)
		check(t, err)
		return got.Status == "blocked"
	}
	says := func(rid, state string) {
		t.Helper()
		if got := f.appSays(t, "device")[rid]; got.State != state {
			t.Errorf("the app hears %+v, not %s", got, state)
		}
	}
	updated(false)
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	until(t, "the question", blocked)
	says(first, "done")
	says(second, "queued")
	if got := send("Red."); got.Reason != "not_supported" {
		t.Errorf("a hidden agent takes an answer: %+v", got)
	}
	updated(true)
	if !blocked() {
		t.Error("the question is gone")
	}
	says(second, "queued")
	answer := send("Blue.").RID
	until(t, "the message that waited", func() bool { return f.appSays(t, "device")[second].Outcome == "delivered" })
	says(answer, "done")
	if got := agyHeard(t, dir); !slices.Equal(got, []string{"One.", "Blue.", "Two."}) {
		t.Errorf("heard %q", got)
	}
}

// Room for an answer is for one, and only while the question waits.
func TestAgyQuestionRoom(t *testing.T) {
	p := newAgyPeer(t)
	p.exec(t, "UPDATE agent_starts SET starter='boss'")
	room := func(source string) (ok bool) {
		t.Helper()
		check(t, p.db.Tx(t.Context(), func(c *sql.Conn) (err error) {
			ok, err = awaits(t.Context(), c, p.k, source, nil)
			return err
		}))
		return ok
	}
	p.paired(t, "device")
	p.holdFor(t, p.k, "x", "Early.")
	if room("device") || room("agent:boss") {
		t.Error("room without a question")
	}
	check(t, p.db.Tx(t.Context(), func(c *sql.Conn) error { return agyAsked(t.Context(), c, p.k, []byte(`{"question":"which"}`)) }))
	if !room("device") || !room("agent:boss") || room("agent:other") || room("noclip:x") {
		t.Error("room for the wrong ones")
	}
	p.exec(t, "UPDATE box_drivers SET turn='t'")
	if room("device") {
		t.Error("room though the answer's turn is open")
	}
	p.exec(t, "UPDATE box_drivers SET turn=NULL")
	p.holdFor(t, p.k, "x", "Blue.")
	if room("device") || !room("agent:boss") {
		t.Error("room for a second answer")
	}
}

// Wait for the pending tool call, before the prompt result makes it answerable.
func waitAgyQuestion(t *testing.T, f *fleet) {
	t.Helper()
	until(t, "pending question", func() bool {
		return count(t, f.db, `box_processes WHERE json_array_length(CAST(adapter_state AS TEXT),'$.Questions')>0`) > 0
	})
}
