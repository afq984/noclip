package state_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
)

// boxed is n agents in box b-1, each with a folder that takes 1,536 bytes to
// encode.
func boxed(n int) (out []hub.Agent) {
	for i := range n {
		out = append(out, hub.Agent{M: "box:b-1", Term: fmt.Sprintf("a-%06d", i), Cwd: strings.Repeat("<", 256),
			Driver: &hub.Driver{State: "ready"}})
	}
	return out
}

// What an app lacks comes as deltas unless one is too big, or they are too much,
// and then as the list. An app that comes back gets the smaller of the two.
func TestCatchupSendsDeltasOrTheList(t *testing.T) {
	r := state.New(hubtest.Store(t))
	box := hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running"}
	r.Box(box)
	at := func() int64 { return r.Catchup("", 0)[0].(state.Snapshot).V }
	deltas := func(what string, got []any, n int) {
		t.Helper()
		if _, list := got[0].(state.Snapshot); list || len(got) != n {
			t.Fatal(what, "came as", len(got), "messages, the list:", list)
		}
	}
	list := func(what string, got []any, agents int) {
		t.Helper()
		s, ok := got[0].(state.Snapshot)
		if !ok || len(got) != 1 || len(s.Agents) != agents || s.V != at() {
			t.Fatal(what, "didn't come as the list:", len(got))
		}
	}
	v := at()
	r.BoxAgents("b-1", boxed(30))
	deltas("30 agents", r.Catchup(r.Epoch, v), 1)
	agents := boxed(100)
	v = at()
	r.BoxAgents("b-1", agents) // over 64 KiB
	list("70 more agents", r.Catchup(r.Epoch, v), 100)
	v = at()
	box.Phase = "stopped"
	r.Box(box) // every agent goes stale in the box's delta
	list("the box lost", r.Catchup(r.Epoch, v), 100)
	box.Phase = "running"
	r.Box(box)
	r.BoxAgents("b-1", agents)

	v = at()
	change := func(n int) {
		for range n {
			agents[0].Since++
			r.BoxAgents("b-1", agents)
		}
	}
	change(50) // about half the list's size
	deltas("50 changes", r.Resume(r.Epoch, v), 50)
	change(60)
	list("to an app that comes back, 110 changes", r.Resume(r.Epoch, v), 100)
	deltas("to one that stayed, 110 changes", r.Catchup(r.Epoch, v), 110)
	change(500) // over 1 MiB in all
	list("610 changes", r.Catchup(r.Epoch, v), 100)
	deltas("nothing", append(r.Resume(r.Epoch, at()), "none"), 1)
}
