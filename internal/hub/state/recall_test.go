package state

import (
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

// What is recalled reaches an agent whether it is listed before or after, and
// never replaces what the hub has seen itself.
func TestRecalled(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := New(db)
	r.Box(hub.Box{Box: "b", Phase: "running"})
	agent := func(term, run, status string, since int64) hub.Agent {
		return hub.Agent{M: "box:b", Term: term, Status: status, Since: since, AsOf: since, Driver: &hub.Driver{Run: run, State: "live"}}
	}
	list := []hub.Agent{agent("early", "r", "idle", 0), agent("late", "r", "working", 0), agent("seen", "r", "idle", 7), agent("moved", "r2", "idle", 0)}
	r.Recalled("b", "early", "r", "Edit a", "All done.", 100)
	r.BoxAgents("b", list)
	for _, term := range []string{"late", "seen", "moved"} {
		if term == "seen" {
			r.Doing("b", term, "r", "", "Newer.", true)
		}
		r.Recalled("b", term, "r", "Edit a", "All done.", 100)
	}
	// A step the hub saw keeps the reply from the file, and a turn it saw begin
	// gets no step of the one before.
	r.BoxAgents("b", append(list, agent("stepped", "r", "working", 0), agent("new", "r", "working", 7)))
	r.Doing("b", "stepped", "r", "Edit now", "", false)
	r.Recalled("b", "stepped", "r", "Edit a", "All done.", 100)
	r.Recalled("b", "new", "r", "Edit a", "All done.", 100)
	// The turn it saw begin has said nothing: the file's reply is of before.
	for term, want := range map[string]string{"stepped": `{"src":"step","text":"Edit now"}`, "new": ""} {
		if a, _, _ := r.Get("box:b", term); string(a.Line2) != want {
			t.Error(term, string(a.Line2))
		}
	}
	r.Doing("b", "stepped", "r", "", "", true)
	if said := r.lines.line(key("box:b", "stepped"), "idle"); string(said) != `{"src":"reply","text":"All done."}` {
		t.Error("after the turn:", string(said))
	}
	for term, want := range map[string]struct {
		since int64
		line  string
	}{
		"early": {100, `{"src":"reply","text":"All done."}`},
		"late":  {0, `{"src":"step","text":"Edit a"}`}, // at work: since when isn't known
		"seen":  {7, `{"src":"reply","text":"Newer."}`},
		"moved": {0, `{"src":"reply","text":"All done."}`},
	} {
		a, _, _ := r.Get("box:b", term)
		if a.Since != want.since || a.AsOf != want.since {
			t.Error(term, a.Since, a.AsOf)
		}
		if term != "seen" && string(a.Line2) != want.line {
			t.Error(term, string(a.Line2))
		}
	}
}
