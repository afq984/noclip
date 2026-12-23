package boxes

import (
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// The adapter's judgement on the rows hub 7b reads: a real decoder's state
// and payloads, committed as observations, decide whether the head goes.
func TestEligibleRows(t *testing.T) {
	const sid = "61f04ebb-0000-4000-8000-000000000000"
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k, ctx := f.claude(t, b, sid, 1), t.Context()
	init := f.initialize(t, k)
	f.control(t, k, "control_ok", init.LineID)
	check(t, f.settleInput(ctx, init, client.Written))
	f.exec(t, "UPDATE box_processes SET startup='ready' WHERE process=1")
	feed := func(frames ...string) {
		t.Helper()
		p, out := f.point(t, k), []byte(strings.Join(frames, "\n")+"\n")
		o, err := claude.Decode(claude.Input{Checkpoint: claude.Checkpoint{Stdout: p.Stdout, Version: p.Version, State: p.State},
			Session: sid, Stdout: out})
		check(t, err)
		var events []event
		for _, x := range o.Observations {
			events = append(events, event{End: x.End, Kind: x.Kind, Turn: x.Turn, Question: x.Question, Correlation: x.Correlation,
				Version: claude.PayloadVersion, Payload: x.Payload})
		}
		check(t, f.observe(ctx, k, p, prefix{out, events}, prefix{}, decoder{o.Version, o.State}))
	}
	write := func(w input) input {
		t.Helper()
		w, send, err := f.dispatchHeld(ctx, w)
		check(t, err)
		if !send {
			t.Fatal("fixture didn't dispatch")
		}
		check(t, f.settleInput(ctx, w, client.Written))
		return w
	}
	var read int
	g := &gate{eligible: func(q claude.Queue) (bool, error) { read = len(q.Written); return claude.Eligible(q) }} // one for all, as a router has it
	goes := func(h input, want bool) input {
		t.Helper()
		got, send, err := f.promote(ctx, h, g)
		if err != nil || send != want || send && got.State != "dispatched" {
			t.Fatalf("head %s: %+v, %t %v, want %t", h.Key, got, send, err, want)
		}
		return got
	}
	initFrame := `{"type":"system","subtype":"init","session_id":"` + sid + `","capabilities":["msg_lifecycle_v1"]`
	result := `{"type":"result","subtype":"success","is_error":false}`
	feed(initFrame+"}", result)

	// The serial fallback: an init naming A, then its turn's result.
	a := write(f.hold(t, k, "a", claude.LineID(b.ID, "device", "a")))
	h := f.hold(t, k, "head", claude.LineID(b.ID, "device", "head"))
	goes(h, false) // A is outstanding, never acknowledged
	feed(initFrame + `,"user_message_uuids":["` + a.LineID + `"]}`)
	goes(h, false) // named, but its turn hasn't ended
	feed(result)
	h = goes(h, true)

	// Lifecycle: the head, now written, holds the next until it's queued.
	check(t, f.settleInput(ctx, h, client.Written))
	next := f.hold(t, k, "next", claude.LineID(b.ID, "device", "next"))
	goes(next, false)
	feed(`{"type":"command_lifecycle","command_uuid":"` + h.LineID + `","state":"queued","session_id":"` + sid + `"}`)
	next = goes(next, true)
	check(t, f.settleInput(ctx, next, client.Written))
	feed(`{"type":"command_lifecycle","command_uuid":"` + next.LineID + `","state":"queued","session_id":"` + sid + `"}`)

	// A receipt before settlement: matched while its line is pending, it bars
	// nothing by itself; the next head waits for the settlement, then goes,
	// with stdout where it was, across reopening the store.
	early, send, err := f.dispatchHeld(ctx, f.hold(t, k, "early", claude.LineID(b.ID, "device", "early")))
	if err != nil || !send {
		t.Fatalf("early: %v %t", err, send)
	}
	feed(`{"type":"command_lifecycle","command_uuid":"` + early.LineID + `","state":"queued","session_id":"` + sid + `"}`)
	f.reopen(t)
	after := f.hold(t, k, "after", claude.LineID(b.ID, "device", "after"))
	calls := 0
	got, send, err := f.promote(ctx, after, &gate{eligible: func(q claude.Queue) (bool, error) { calls++; return claude.Eligible(q) }})
	if send || calls != 0 || err == nil { // 7b bars the snapshot while an input is pending
		t.Fatalf("while pending: %+v %t %v, %d calls", got, send, err, calls)
	}
	at := f.point(t, k).Stdout
	check(t, f.settleInput(ctx, early, client.Written))
	f.reopen(t)
	if got := goes(after, true); f.point(t, k).Stdout != at {
		t.Fatalf("stdout moved: %+v", got)
	}
	if read != 3 { // a was released long ago
		t.Errorf("read %d written messages again, want 3", read)
	}
}
