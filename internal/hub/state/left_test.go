package state_test

import (
	"reflect"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
)

// What ended runs left is on the agent whatever its run is now, until taken back.
func TestLeft(t *testing.T) {
	r := state.New(hubtest.Store(t))
	a := lineAgent(1, "idle")
	p := newPhone(t, r, a)
	left := &hub.LeftRunning{Commands: []hub.LeftCommand{{Run: "j", PID: 7, Start: 9, Command: "npm run dev"}}}
	for _, step := range []struct {
		when string
		now  *hub.LeftRunning
		sent int
	}{{"left", left, 1}, {"nothing new", left, 0}, {"gone", nil, 1}} {
		r.Left(lineBox, a.Term, step.now)
		r.BoxAgents(lineBox, []hub.Agent{a})
		got, _, _ := r.Get(a.M, a.Term)
		if news, _ := p.news(t); len(news) != step.sent || !reflect.DeepEqual(got.Left, step.now) {
			t.Errorf("%s: sent %q, reads %+v", step.when, news, got.Left)
		}
	}
}
