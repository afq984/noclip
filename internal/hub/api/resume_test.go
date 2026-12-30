package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/coder/websocket"
)

const owedDeltas, owedRows = 200, 100

// owe leaves an app at v with deltas and box sends to catch up on.
func owe(t *testing.T, f *apiFixture) (v int) {
	t.Helper()

	f.s.Boxes = &Boxes{}
	m := newBoxMessages(t, f)
	for i := 1; i <= owedRows; i++ {
		m.written(i, int64(i), time.UnixMilli(1))
	}
	f.s.State.Box(hub.Box{Box: "host", Phase: "running", Kind: "host"})
	// A list bigger than the deltas that will be owed, or the hub sends it again instead.
	f.s.State.Box(hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running"})
	for n := range 10 { // each delta within what one carries
		agents := []hub.Agent{}
		for i := range 30 * (n + 1) {
			agents = append(agents, boxAgent("b-1", i, true))
		}
		f.s.State.BoxAgents("b-1", agents)
	}
	v = int(f.s.State.Catchup("", 0)[0].(state.Snapshot).V)
	for i := range owedDeltas {
		change(t, f, []string{"working", "idle"}[i%2])
	}
	return v
}

func change(t *testing.T, f *apiFixture, status string) {
	t.Helper()

	a := boxAgent("host", 5001, false)
	a.Status = status
	f.s.State.BoxAgents("host", []hub.Agent{a})
}

// catchingUp is what the web app holds as it catches up: its two cursors.
type catchingUp struct {
	v, sends int
	rows     map[string]int // how often each arrived
	resynced bool           // the user asked for the list afresh
}

func (a *catchingUp) resume(t *testing.T, f *apiFixture, c *websocket.Conn, id int) {
	t.Helper()
	send(t, c, map[string]any{"t": "resume", "id": fmt.Sprint("r", id), "agents": map[string]any{"epoch": f.s.State.Epoch, "v": a.v},
		"boxSends": map[string]any{"since": a.sends}})
}

func (a *catchingUp) read(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	m := read(t, c)
	typ := get[string](m, "t")
	switch typ {
	case "agents.delta":
		if got := get[int](m, "v"); got != a.v+1 {
			t.Fatalf("delta v went from %d to %d", a.v, got)
		}
		a.v++
	case "agents.snapshot":
		if !a.resynced || get[int](m, "v") < a.v {
			t.Fatal("a snapshot nobody asked for, or an old one", a.v, get[int](m, "v"))
		}
		a.v = get[int](m, "v")
	case "box.send.state":
		a.rows[get[string](m, "rid")]++
		a.sends = max(a.sends, get[int](m, "version"))
	}
	return typ
}

// A later resume overtakes what is already queued, with cursors from before it.
// The hub must not send any of it again or skip any of it, and a connection that
// drops part way gets the rest.
func TestCatchUpSendsEachOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		when func(typ string, got *catchingUp, from int) bool
		do   string
	}{
		{name: "one connection"},

		{"dropped among the sends", func(_ string, got *catchingUp, _ int) bool { return got.sends == owedRows/2 }, "drop"},
		{"dropped among the deltas", func(_ string, got *catchingUp, from int) bool { return got.v == from+owedDeltas/2 }, "drop"},
		{"Resync while it arrives", func(typ string, _ *catchingUp, _ int) bool { return typ == "box.send.state" }, "resync"},
		// The reply to a new message has a higher version than the sends still to
		// come, and the app's cursor takes it.
		{"a newer send in hand", func(typ string, _ *catchingUp, _ int) bool { return typ == "box.send.state" }, "newer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPI(t)
			from, id, done := owe(t, f), 0, false
			got := &catchingUp{v: from, rows: map[string]int{}}
			dial := func() *websocket.Conn {
				c := connect(t, f, websocket.CompressionDisabled)
				c.SetReadLimit(128 << 10) // a page of the list
				got.resume(t, f, c, id)
				return c
			}
			c := dial()
			for got.v < from+owedDeltas || len(got.rows) < owedRows {
				typ := got.read(t, c)
				if done || tc.when == nil || !tc.when(typ, got, from) {
					continue
				}
				done = true
				switch tc.do {
				case "drop":
					c.CloseNow()
					id++
					c = dial()
				case "resync":
					got.resynced = true
					send(t, c, map[string]any{"t": "resume", "id": "resync"})
				case "newer":
					got.sends = owedRows
					id++
					got.resume(t, f, c, id)
				}
			}
			// Nothing is left but what happens next.
			change(t, f, "working")
			for got.v < from+owedDeltas+1 {
				got.read(t, c)
			}

			rows := 0
			for _, n := range got.rows {
				rows += n
			}

			if rows != owedRows {
				t.Fatalf("%d sends arrived %d times", len(got.rows), rows)
			}
		})
	}
}

// Only an older cursor is ignored. An app that wants it all again leaves the
// cursor out, as Resync does, and another epoch is another sequence.
func TestLaterResumeStillAnswers(t *testing.T) {
	f := newAPI(t)

	f.s.State.Box(hub.Box{Box: "host", Phase: "running", Kind: "host"})
	c := connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "resume", "id": "1"})

	first := get[int](read(t, c), "v")
	change(t, f, "working")
	if got := get[int](read(t, c), "v"); got != first+1 {
		t.Fatal(got)
	}
	for id, agents := range map[string]any{
		"2": nil, // the app lost its cache, or wants the list afresh
		"3": map[string]any{"epoch": "e_before_a_restart", "v": 1},
	} {
		send(t, c, map[string]any{"t": "resume", "id": id, "agents": agents})
		if m := read(t, c); get[string](m, "t") != "agents.snapshot" || get[int](m, "v") != first+1 {
			t.Fatal(id, m)
		}
	}
	for i, v := range []int{first, 0, first + 1} {

		send(t, c, map[string]any{"t": "resume", "id": fmt.Sprint("back", i), "agents": map[string]any{"epoch": f.s.State.Epoch, "v": v}})
	}
	send(t, c, map[string]any{"t": "ping", "id": "ping"})
	if m := read(t, c); get[string](m, "t") != "pong" {
		t.Fatal(m)
	}
	change(t, f, "idle")
	if m := read(t, c); get[string](m, "t") != "agents.delta" || get[int](m, "v") != first+2 {
		t.Fatal(m)
	}
	// A new connection is sent everything after the cursor it names.
	c = connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": first}})
	for i := range 2 {
		m := read(t, c)
		if get[string](m, "t") != "agents.delta" || get[int](m, "v") != first+1+i {
			t.Fatal(first+1+i, m)
		}
	}
}
