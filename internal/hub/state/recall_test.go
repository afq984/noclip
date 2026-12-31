package state

import (
	"testing"

	"github.com/afq984/noclip/internal/hub"
)

// What is recalled reaches an agent whether it is listed before or after, and
// never replaces what the hub has seen itself.
func TestRecalled(t *testing.T) {
	r := New()
	r.Box(hub.Box{Box: "b", Phase: "running"})
	agent := func(term, run, status string, since int64) hub.Agent {
		return hub.Agent{M: "box:b", Term: term, Status: status, Since: since, AsOf: since, Driver: &hub.Driver{Run: run, State: "live"}}
	}
	list := []hub.Agent{agent("early", "r", "idle", 0), agent("late", "r", "working", 0), agent("seen", "r", "idle", 7), agent("moved", "r2", "idle", 0)}
	r.Recalled("b", "early", "r", "Edit a", "All done.", 100, nil)
	r.BoxAgents("b", list)
	for _, term := range []string{"late", "seen", "moved"} {
		if term == "seen" {
			r.Doing("b", term, "r", "", "Newer.", true)
		}
		r.Recalled("b", term, "r", "Edit a", "All done.", 100, nil)
	}
	// A step the hub saw keeps the reply from the file, and a turn it saw begin
	// gets no step of the one before.
	r.BoxAgents("b", append(list, agent("stepped", "r", "working", 0), agent("new", "r", "working", 7)))
	r.Doing("b", "stepped", "r", "Edit now", "", false)
	r.Recalled("b", "stepped", "r", "Edit a", "All done.", 100, nil)
	r.Recalled("b", "new", "r", "Edit a", "All done.", 100, nil)
	// The turn it saw begin has said nothing: the file's reply is of before.
	for term, want := range map[string]string{"stepped": `{"src":"step","text":"Edit now"}`, "new": ""} {
		if a, _ := r.Get("box:b", term); string(a.Line2) != want {
			t.Error(term, string(a.Line2))
		}
	}
	r.Doing("b", "stepped", "r", "", "", true)
	if said := r.lines.line(key("box:b", "stepped"), hub.Agent{Status: "idle"}); string(said) != `{"src":"reply","text":"All done."}` {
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
		a, _ := r.Get("box:b", term)
		if a.Since != want.since || a.AsOf != want.since {
			t.Error(term, a.Since, a.AsOf)
		}
		if term != "seen" && string(a.Line2) != want.line {
			t.Error(term, string(a.Line2))
		}
	}
}

// The line of an agent whose turn ended with a question is that question, also from a hub before.
func TestLineOfAQuestion(t *testing.T) {
	r := New()
	r.Box(hub.Box{Box: "b", Phase: "running"})
	asks := func(term string) hub.Agent {
		return hub.Agent{M: "box:b", Term: term, Status: "blocked", Driver: &hub.Driver{Run: "r", State: "live"}}
	}
	r.Doing("b", "seen", "r", "ask_question Which color?", "Which color?", false)
	r.Doing("b", "seen", "r", "", "", true)
	r.BoxAgents("b", []hub.Agent{asks("seen"), asks("late")})
	r.Recalled("b", "late", "r", "ask_question Which color?", "Which color?", 100, nil)
	for _, term := range []string{"seen", "late"} {
		if a, _ := r.Get("box:b", term); string(a.Line2) != `{"src":"reply","text":"Which color?"}` {
			t.Error(term, string(a.Line2))
		}
	}
	if a, _ := r.Get("box:b", "late"); a.Since != 100 {
		t.Error("it has waited since", a.Since)
	}
}

// One that asked before this hub has waited since then, as far as the file
// says when.
func TestRecalledQuestions(t *testing.T) {
	r := New()
	r.Box(hub.Box{Box: "b", Phase: "running"})
	waits := func(term string) hub.Agent {
		return hub.Agent{M: "box:b", Term: term, Status: "blocked", Driver: &hub.Driver{Run: "r", State: "live"},
			Questions: []hub.BoxQuestion{{ID: term + "1"}, {ID: term + "2"}}}
	}
	list := []hub.Agent{waits("early"), waits("late"), waits("unknown")}
	asked := func(term string) map[string]int64 { return map[string]int64{term + "1": 100, term + "2": 200} }
	r.Recalled("b", "early", "r", "", "", 900, asked("early"))
	r.BoxAgents("b", list)
	r.Recalled("b", "late", "r", "", "", 900, asked("late"))
	r.Recalled("b", "unknown", "r", "", "", 900, nil)
	for term, want := range map[string][3]int64{"early": {100, 100, 200}, "late": {100, 100, 200}, "unknown": {}} {
		a, _ := r.Get("box:b", term)
		if got := [3]int64{a.Since, a.Questions[0].Since, a.Questions[1].Since}; got != want || a.AsOf != want[0] {
			t.Error(term, got, a.AsOf)
		}
	}
	if list[1].Questions[0].Since != 0 {
		t.Error("the listed questions were changed in place")
	}
}
