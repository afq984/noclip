package state_test

import (
	"reflect"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
)

// Another program in an agent's session is told of the run it was seen for, and
// only while that is live.
func TestElsewhere(t *testing.T) {
	r := state.New(hubtest.Store(t))
	a := lineAgent(1, "idle")
	p := newPhone(t, r, a)
	want := func(when string, sent int, want *hub.BoxElsewhere) {
		t.Helper()
		got, _, _ := r.Get(a.M, a.Term)
		if news, _ := p.news(t); len(news) != sent || !reflect.DeepEqual(got.Elsewhere, want) {
			t.Errorf("%s: sent %q, reads %+v", when, news, got.Elsewhere)
		}
	}
	open := &hub.BoxElsewhere{State: "open", Terminal: true, Since: 5, PID: 7}
	r.Elsewhere(lineBox, a.Term, "j", open)
	want("before the records are read again", 0, nil)
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("a terminal came", 1, open)
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("nothing new", 0, open)
	r.Elsewhere(lineBox, a.Term, "j", nil)
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("it went", 1, nil)

	r.Elsewhere(lineBox, a.Term, "j", open)
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("it is back", 1, open)
	a.Driver = &hub.Driver{State: "stopping", Run: "j"}
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("the agent is being stopped", 1, nil)
	a.Driver = &hub.Driver{State: "live", Run: "k"}
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("the next run", 1, nil)

	// What the records say of it stays, but behind a program that is there now.
	both := &hub.BoxElsewhere{State: "both", Said: "s", Since: 6}
	a.Elsewhere = both
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("the agent doesn't know what was said", 1, both)
	r.Elsewhere(lineBox, a.Term, "k", open)
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("a terminal came again", 1, open)
	a.Driver = &hub.Driver{State: "ended", Run: "k"}
	r.BoxAgents(lineBox, []hub.Agent{a})
	want("the agent ended", 1, both)
}
