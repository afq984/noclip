package state

import (
	"sync"

	"github.com/afq984/noclip/internal/hub"
)

// others are the other programs in host agents' sessions, by agent. The hub sees
// them by looking. What the records have is in the agent already (state "both"),
// and stays behind these. It has its own lock, as lines has.
type others struct {
	mu sync.Mutex
	at map[string]othersRun
}

type othersRun struct {
	run string
	now *hub.BoxElsewhere
}

// Left takes what ended runs of a host's agent left running, nil for none. The
// next BoxAgents tells the apps.
func (r *Registry) Left(box, agent string, now *hub.LeftRunning) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if k := key("box:"+box, agent); now == nil {
		delete(r.left, k)
	} else {
		if r.left == nil {
			r.left = make(map[string]*hub.LeftRunning)
		}
		r.left[k] = now
	}
}

// Elsewhere takes what is so of another program in the session of a run of a
// host's agent, nil for none. The next BoxAgents tells the apps.
func (r *Registry) Elsewhere(box, agent, run string, now *hub.BoxElsewhere) {
	r.others.set(key("box:"+box, agent), run, now)
}

func (o *others) set(k, run string, now *hub.BoxElsewhere) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if now == nil {
		delete(o.at, k)
		return
	}
	if o.at == nil {
		o.at = make(map[string]othersRun)
	}
	o.at[k] = othersRun{run, now}
}

// of is what the app is told of the agent at k: only of the run that was looked
// at, and while it's live. Else what the records say of it.
func (o *others) of(k string, a hub.Agent) *hub.BoxElsewhere {
	o.mu.Lock()
	defer o.mu.Unlock()
	if at := o.at[k]; a.Driver != nil && a.Driver.State == "live" && a.Driver.Run == at.run && at.now != nil {
		return at.now
	}
	return a.Elsewhere
}
