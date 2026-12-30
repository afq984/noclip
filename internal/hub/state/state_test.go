package state_test

import (
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
	"slices"
	"strings"
	"testing"
)

func TestDeltaJSONAlwaysIncludesChangeArrays(t *testing.T) {
	for name, tc := range map[string]struct {
		delta             state.Delta
		upserts, removals int
	}{
		"upsert only": {delta: state.Delta{Upsert: []hub.Agent{{Term: "t"}}}, upserts: 1},
		"remove only": {delta: state.Delta{Remove: []state.Removed{{Term: "t"}}}, removals: 1},
		"boxes only":  {delta: state.Delta{BoxRemove: []string{"b"}}},
	} {
		t.Run(name, func(t *testing.T) {
			wire, err := json.Marshal(tc.delta)
			if err != nil {
				t.Fatal(err)
			}
			var got state.Delta
			if err := json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			if got.Upsert == nil || len(got.Upsert) != tc.upserts || got.Remove == nil || len(got.Remove) != tc.removals {
				t.Fatalf("incorrect delta arrays: %s", wire)
			}
		})
	}
}

// A box's agents follow the box: told after it, stale while it can't be watched,
// and removed with their records.
func TestBoxAgents(t *testing.T) {
	r := state.New()
	agent := func(term, driver string) hub.Agent {
		return hub.Agent{M: "box:b-1", Term: term, Box: &hub.BoxRef{Box: "b-1", Agent: term}, Driver: &hub.Driver{State: driver, Run: "j"}}
	}
	box := func(router, reason string) hub.Box {
		return hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running", Router: router, Reason: reason}
	}
	r.BoxAgents("b-1", []hub.Agent{agent("a-1", "live")})
	if all := r.All(); len(all) != 0 {
		t.Fatal("an agent without a box", all)
	}
	at := r.Catchup("", 0)[0].(state.Snapshot)
	epoch, v := at.Epoch, at.V
	next := func(want ...string) {
		t.Helper()
		var got []string
		for _, m := range r.Catchup(epoch, v) {
			d := m.(state.Delta)
			v = d.V
			told := ""
			slices.SortFunc(d.Upsert, func(a, b hub.Agent) int { return strings.Compare(a.Term, b.Term) })
			for _, b := range d.BoxUpsert {
				told += "box " + b.Router + "; "
			}
			for _, a := range d.Upsert {
				told += fmt.Sprintf("%s %s %v; ", a.Term, a.Driver.State, a.Stale)
			}
			for _, a := range d.Remove {
				told += "-" + a.Term + "; "
			}
			got = append(got, strings.TrimSuffix(told, "; "))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("told %q, want %q", got, want)
		}
	}
	two := []hub.Agent{agent("a-1", "live"), agent("a-2", "stopped")}
	r.Box(box("recovering", ""))
	r.BoxAgents("b-1", two)
	next("box recovering", "a-1 live true; a-2 stopped false")
	r.Box(box("recovering", ""))
	r.BoxAgents("b-1", two)
	next()
	r.Box(box("", ""))
	next("box ") // the box alone doesn't show that its agents are watched again
	r.BoxAgents("b-1", two)
	next("a-1 live false") // an ended agent isn't sent again
	r.BoxAgents("b-1", []hub.Agent{agent("a-2", "live")})
	next("a-2 live false; -a-1")
	stopping := box("", "")
	stopping.Phase = "stopping"
	r.Box(stopping)
	next("box ; a-2 live true")
	if a, _ := r.Get("box:b-1", "a-2"); a.AsOf == 0 {
		t.Fatal("a lost agent isn't dated")
	}
	r.Box(box("", "closed"))
	next("box ")
	// One that ends while its box is out of sight is no longer stale.
	r.BoxAgents("b-1", []hub.Agent{agent("a-2", "stopped")})
	next("a-2 stopped false")
	r.BoxAgents("b-1", nil)
	next("-a-2")
	// A box that isn't running is out of sight, and an agent whose records
	// couldn't be read stays stale in a running one.
	stopped := box("", "")
	stopped.Phase = "stopped"
	r.Box(stopped)
	r.BoxAgents("b-1", []hub.Agent{agent("a-3", "live")})
	next("box ", "a-3 live true")
	r.Box(box("", ""))
	unread := agent("a-3", "live")
	unread.Stale = true
	r.BoxAgents("b-1", []hub.Agent{unread})
	next("box ")
}

// Boxes keep their places: the oldest first, by ID where two are as old, however
// they were told of. The app adds a new one at the end.
func TestBoxesAreListedOldestFirst(t *testing.T) {
	r := state.New()
	box := func(id string, created int64, label string) hub.Box {
		return hub.Box{Box: id, Label: label, Harnesses: []string{}, Phase: "running", Created: created}
	}
	for _, b := range []hub.Box{box("b-m", 20, "m"), box("b-z", 10, "z"), box("b-a", 30, "a"), box("b-k", 20, "k")} {
		r.Box(b)
	}
	r.Box(box("b-z", 10, "renamed"))
	got := []string{}
	for _, b := range r.Catchup("", 0)[0].(state.Snapshot).Boxes {
		got = append(got, b.Box+" "+b.Label)
	}
	if want := []string{"b-z renamed", "b-k k", "b-m m", "b-a a"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
	for _, id := range []string{"b-z", "b-k", "b-m", "b-a"} {
		if b, ok := r.ListedBox(id); !ok || b.Box != id {
			t.Fatal("not found:", id, b)
		}
		r.BoxAgents(id, []hub.Agent{{M: "box:" + id, Term: "a-" + id}})
	}
	if _, ok := r.ListedBox("b-none"); ok || len(r.All()) != 4 {
		t.Fatal(ok, r.All())
	}
}
