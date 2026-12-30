// Package state owns the in-memory registry and process-scoped agents journal.
package state

import (
	"cmp"
	"encoding/json"
	"github.com/afq984/noclip/internal/hub"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxDelta is the most bytes of one agents.delta, half of what closes the socket,
// and maxOwed of the deltas queued at once (api.md §2.9).
const maxDelta, maxOwed = 64 << 10, 1 << 20

type Delta struct {
	T         string      `json:"t"`
	Epoch     string      `json:"epoch"`
	V         int64       `json:"v"`
	Upsert    []hub.Agent `json:"upsert"`
	Remove    []Removed   `json:"remove"`
	BoxRemove []string    `json:"boxRemove,omitempty"`
	BoxUpsert []hub.Box   `json:"boxUpsert,omitempty"` // published alone
	Lines     []Line      `json:"lines,omitempty"`     // published alone
	size      int         // encoded
}

func (d Delta) MarshalJSON() ([]byte, error) {
	type wireDelta Delta
	if d.Upsert == nil {
		d.Upsert = []hub.Agent{}
	}
	if d.Remove == nil {
		d.Remove = []Removed{}
	}
	return json.Marshal(wireDelta(d))
}

type Removed struct {
	M    string `json:"m"`
	Term string `json:"term"`
	At   int64  `json:"at"`
}
type Snapshot struct {
	T      string      `json:"t"`
	Epoch  string      `json:"epoch"`
	V      int64       `json:"v"`
	Agents []hub.Agent `json:"agents"`
	Boxes  []hub.Box   `json:"boxes,omitempty"`
	More   bool        `json:"more,omitempty"` // further pages follow
}
type Registry struct {
	mu       sync.Mutex
	Epoch    string
	v        int64
	agents   map[string]hub.Agent
	boxes    []hub.Box // in ID order
	journal  []Delta
	subs     map[chan struct{}]bool
	lines    lines // what box agents are doing
	others   others
	left     map[string]*hub.LeftRunning // by agent; under mu
	recalled map[string]recalled
}

func New() *Registry {
	return &Registry{Epoch: hub.ID("e_", 16), agents: map[string]hub.Agent{}, subs: map[chan struct{}]bool{}, recalled: map[string]recalled{}, lines: lines{every: lineEvery, of: map[string]activity{}, fresh: map[string]bool{}}}
}
func key(m, t string) string { return m + "\x00" + t }
func (r *Registry) publish(d Delta) {
	r.v++
	d.T = "agents.delta"
	d.Epoch = r.Epoch
	d.V = r.v
	d.size = encodedSize(d)
	r.journal = append(r.journal, d)
	if len(r.journal) > 1024 {
		r.journal = r.journal[1:]
	}
	for c := range r.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}
func (r *Registry) Subscribe() (chan struct{}, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := make(chan struct{}, 1)
	r.subs[c] = true
	return c, func() { r.mu.Lock(); delete(r.subs, c); r.mu.Unlock() }
}
func (r *Registry) Get(m, t string) (hub.Agent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[key(m, t)]
	return a, ok
}
func (r *Registry) All() []hub.Agent { r.mu.Lock(); defer r.mu.Unlock(); return r.all() }
func (r *Registry) all() []hub.Agent {
	out := make([]hub.Agent, 0, len(r.agents))
	for _, a := range r.agents {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return key(out[i].M, out[i].Term) < key(out[j].M, out[j].Term) })
	return out
}

// Catchup is what an app at (epoch, v) lacks: the deltas since, or the list,
// which goes in pages, where the journal doesn't reach back that far, a delta is
// too big to send or they are too much to queue at once.
func (r *Registry) Catchup(epoch string, v int64) []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.catchup(epoch, v)
}

// Resume is Catchup for an app that comes back and says where it got to: it gets
// the list, too, where that is smaller than the deltas it is owed.
func (r *Registry) Resume(epoch string, v int64) []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out, owed := r.catchup(epoch, v), 0
	for _, m := range out {
		if d, ok := m.(Delta); ok {
			owed += d.size
		}
	}
	if owed > maxDelta { // below that the list isn't worth measuring
		if s := r.snapshot(); owed > encodedSize(s) {
			return []any{s}
		}
	}
	return out
}
func (r *Registry) catchup(epoch string, v int64) []any {
	out := []any{}
	if epoch == r.Epoch && v >= 0 && v <= r.v && (v == r.v || (len(r.journal) > 0 && v >= r.journal[0].V-1)) {
		owed, fits := 0, true
		for _, d := range r.journal {
			if d.V > v {
				out = append(out, d)
				owed, fits = owed+d.size, fits && d.size <= maxDelta
			}
		}
		if fits && owed <= maxOwed {
			return out
		}
	}
	return []any{r.snapshot()}
}
func encodedSize(v any) int { b, _ := json.Marshal(v); return len(b) }
func (r *Registry) snapshot() Snapshot {
	return Snapshot{
		T: "agents.snapshot", Epoch: r.Epoch, V: r.v, Agents: r.all(),
		Boxes: slices.Clone(r.boxes),
	}
}

// ListedBox is a box as the app was last told of it.
func (r *Registry) ListedBox(id string) (hub.Box, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.boxAt(id)
	if i < 0 {
		return hub.Box{}, false
	}
	return r.boxes[i], true
}

func (r *Registry) boxAt(id string) int {
	return slices.IndexFunc(r.boxes, func(b hub.Box) bool { return b.Box == id })
}

// Box records a box as the app should now see it, and publishes a change. Boxes
// are listed oldest first, and by ID where two are as old (api.md §2.9).
func (r *Registry) Box(b hub.Box) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.boxAt(b.Box)
	if b.Phase == "removed" {
		if i >= 0 {
			r.boxes = slices.Delete(r.boxes, i, i+1)
			r.publish(Delta{BoxRemove: []string{b.Box}})
		}
		return
	}
	if i < 0 {
		i, _ = slices.BinarySearchFunc(r.boxes, b, func(x, y hub.Box) int {
			return cmp.Or(cmp.Compare(x.Created, y.Created), strings.Compare(x.Box, y.Box))
		})
		r.boxes = slices.Insert(r.boxes, i, b)
	} else if reflect.DeepEqual(r.boxes[i], b) {
		return
	}
	r.boxes[i] = b
	d := Delta{BoxUpsert: []hub.Box{b}}
	if b.Phase == "deleting" {
		r.boxAgents(b.Box, nil, d)
		return
	}
	for k, a := range r.agents {
		// Only a reading of the agents themselves shows that one is watched again.
		if a.M != "box:"+b.Box || !unseen(a, b) {
			continue
		}
		r.lines.stop(k) // what it does from here on isn't read
		if !a.Stale {
			a.Stale, a.AsOf = true, time.Now().UnixMilli() // the last contact
			a.Line2 = r.lines.line(k, a.Status)
			r.agents[k] = a
			d.Upsert = append(d.Upsert, a)
		}
	}
	r.publish(d)
}

// unseen reports whether the agent may be doing what the hub can't see, as one
// can in a box that isn't running and open. An ended one never is, so it isn't
// sent again each time its box is lost or found.
func unseen(a hub.Agent, b hub.Box) bool {
	return !a.Driver.Ended() && (b.Router != "" || b.Phase != "running" || b.Reason == "closed")
}

// BoxAgents records box's agents, all of them, as the app should now see them,
// and publishes what changed. The box has to be told first.
func (r *Registry) BoxAgents(box string, agents []hub.Agent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.boxAt(box)
	if i < 0 || r.boxes[i].Phase == "deleting" {
		return
	}
	r.boxAgents(box, agents, Delta{})
}

func (r *Registry) boxAgents(box string, agents []hub.Agent, d Delta) {
	i := r.boxAt(box)
	m, listed := "box:"+box, map[string]bool{}
	for _, a := range agents {
		a.Stale = a.Stale || unseen(a, r.boxes[i]) // a.Stale: its records couldn't be read
		listed[a.Term] = true
		k := key(m, a.Term)
		r.lines.settle(k, a)
		a.Elsewhere = r.others.of(k, a)
		a.Left = r.left[k]
		r.date(k, &a)
		// A new line alone doesn't send the agent: it goes with the others'.
		old, ok := r.agents[k]
		if ok && old.Conv != nil && a.Conv != nil && old.Conv.Key != a.Conv.Key {
			r.lines.forget(k) // it's of the conversation before
		}
		if a.Line2 = old.Line2; !ok || !reflect.DeepEqual(old, a) {
			a.Line2 = r.lines.line(k, a.Status)
			r.agents[key(m, a.Term)] = a
			d.Upsert = append(d.Upsert, a)
		}
	}
	for k, a := range r.agents {
		if a.M == m && !listed[a.Term] {
			delete(r.agents, k)
			r.lines.forget(k)
			r.others.set(k, "", nil)
			delete(r.recalled, k)
			d.Remove = append(d.Remove, Removed{M: m, Term: a.Term})
		}
	}
	if len(d.Upsert)+len(d.Remove)+len(d.BoxUpsert) > 0 {
		r.publish(d)
	}
}
