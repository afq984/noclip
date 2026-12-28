package boxes

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
)

// agyHeard are the texts of the prompts that an agent was sent, in order.
func agyHeard(t *testing.T, dir string) (all []string) {
	t.Helper()
	data, err := os.ReadFile(dir + "/in")
	check(t, err)
	for line := range strings.Lines(string(data)) {
		if text := agy.PromptText([]byte(line)); text != "" {
			all = append(all, text)
		}
	}
	return all
}

func (f *fleet) sendsAgy(t *testing.T, a StartedAgent, text string) (rid string) {
	t.Helper()
	q := Send{Device: "device", RID: randomRID(), Box: launch.HostID, Agent: a.Agent, Run: a.Run, Kind: "text", Text: text}
	if got, err := f.m.Send(t.Context(), q, 1<<10, 10); err != nil || got.Reason != "" {
		t.Fatal(got, err)
	}
	return q.RID
}

// A message opens a turn as it's written, and the next one waits for the answer to it, also
// while the hub restarts. The app is told of both ends.
func TestAgyPrompts(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	f.hear()
	a, dir := f.agyAgent(t, "one", thread1, "wait-prompt")
	f.ready(t, id, a.Agent)
	reads := func(status string, turns int64) {
		t.Helper()
		got, err := readAgent(t.Context(), f.db, id, a.Agent)
		check(t, err)
		if got.Status != status || (got.Turn != "") != (status == "working") || int64(got.CompletionSeq) != turns {
			t.Errorf("reads %s with turn %q after %d turns, not %s after %d", got.Status, got.Turn, got.CompletionSeq, status, turns)
		}
	}
	before := f.quiet(id, a.Agent)
	first := f.sendsAgy(t, a, "/model <b>")
	until(t, "the first prompt", func() bool { return slices.Equal(agyHeard(t, dir), []string{"/model <b>"}) })
	until(t, "the app to hear of its turn", func() bool { return len(f.told(id, a.Agent)) > before })
	reads("working", 0)
	second := f.sendsAgy(t, a, "Two.")
	says := func(rid, state, outcome string) {
		t.Helper()
		until(t, state+" "+outcome, func() bool { s := f.appSays(t, "device")[rid]; return s.State == state && s.Outcome == outcome })
	}
	says(first, "sending", "")
	says(second, "queued", "")
	f.hub(t)
	f.opened(t, id)
	f.ready(t, id, a.Agent)
	reads("working", 0)
	says(second, "queued", "")
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	says(first, "done", "delivered")
	says(second, "done", "delivered")
	if got := agyHeard(t, dir); !slices.Equal(got, []string{"/model <b>", "Two."}) {
		t.Errorf("heard %q", got)
	}
	reads("idle", 2)
	if n := count(t, f.db, "agent_choices"); n != 0 { // what Claude Code makes of such a message
		t.Error(n, "models chosen")
	}

	// A Stop leaves nothing to wait for.
	check(t, os.Remove(dir+"/go-prompt"))
	third, fourth := f.sendsAgy(t, a, "Three."), f.sendsAgy(t, a, "Four.")
	until(t, "the third prompt", func() bool { return len(agyHeard(t, dir)) == 3 })
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	says(third, "done", "unconfirmed")
	says(fourth, "done", "refused")
	if n := len(agyHeard(t, dir)); n != 3 {
		t.Error("heard", n)
	}
}

// One write at a time, the oldest first, and none while a turn is open. What the box didn't
// write goes again, and opens its turn anew.
func TestAgyDispatch(t *testing.T) {
	p := newAgyPeer(t)
	offerAgy(true)
	t.Cleanup(func() { offerAgy(false) })
	p.paired(t, "device")
	check(t, p.claim(t, p.k.startKey, thread1))
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	ctx, k := t.Context(), p.k
	for _, text := range []string{"One.", "Two."} {
		p.holdFor(t, k, "x", text)
	}
	held, err := p.inputs(ctx, " WHERE r.box=? AND r.job=? AND r.state='held'", k.Box, k.Job)
	check(t, err)
	one, two := held[0], held[1]
	if one.HubID > two.HubID {
		one, two = two, one
	}
	stays := func(when string, w input) {
		t.Helper()
		if got, send, err := p.promote(ctx, w, &gate{}); err != nil || send || got.State != "held" || got.heldText() != w.heldText() {
			t.Fatal(when, got.State, send, err)
		}
	}
	goes := func(w input) input {
		t.Helper()
		got, send, err := p.promote(ctx, w, &gate{})
		if err != nil || !send || got.LineVersion != agy.LineVersion || agy.PromptText(got.Body) != w.heldText() || !strings.Contains(string(got.Body), thread1) {
			t.Fatal(got, send, err)
		}
		p.reads(t, k, thread1, w.LineID, "")
		return got
	}
	stays("before the oldest", two)
	one = goes(one)
	stays("beside a write", two)
	check(t, p.settleInput(ctx, one, client.Written))
	stays("within a turn", two)
	p.writes(t, k, acpReply("session/prompt", one.LineID, `{"stopReason":"end_turn"}`))
	two = goes(two)
	check(t, p.settleInput(ctx, two, client.NotWritten))
	p.reads(t, k, thread1, "", "")
	if n := count(t, p.db, "agy_prompts"); n != 1 {
		t.Error(n, "prompts are kept")
	}
	again, err := p.holdHeads(ctx, p.b)
	check(t, err)
	p.exec(t, "UPDATE devices SET revoked_at=1")
	stays("of a device that isn't paired any more", again[0])
	p.exec(t, "UPDATE devices SET revoked_at=NULL")
	goes(again[0])
}
