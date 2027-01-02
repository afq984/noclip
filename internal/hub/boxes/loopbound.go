package boxes

import (
	"maps"
	"slices"
	"sync"
	"time"
)

// hourly is how many messages two agents may send each other in an hour, how many
// starts one agent of the user's may set off, and of how many turns that nobody
// asked for an agent's starter hears. The number is a first guess. Tests change it.
var hourly = 30

// loopBound stops agents that keep each other busy without the user
// (docs/decisions.md, Messages). It is kept in memory: a new hub counts anew.
type loopBound struct {
	mu    sync.Mutex
	asked map[string]*asks     // by what is counted
	wrote map[string]time.Time // by agent, the user's last message
}

type asks struct {
	keys []string
	at   []time.Time // one for each key, the oldest first
	full bool        // refused since the last one that was counted
}

// take counts key under what, unless the bound is reached. It counts a key once,
// and what came before the user last wrote to one of the agents not at all.
// first is whether this is the first refusal in a row.
func (b *loopBound) take(what, key string, agents ...string) (ok, first bool, retryAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	since := time.Now().Add(-time.Hour)
	maps.DeleteFunc(b.asked, func(_ string, a *asks) bool { return len(a.at) == 0 || !a.at[len(a.at)-1].After(since) })
	a := b.asked[what]
	if a == nil {
		a = new(asks)
	}
	if slices.Contains(a.keys, key) {
		return true, false, time.Time{}
	}
	for _, agent := range agents {
		if t := b.wrote[agent]; t.After(since) {
			since = t
		}
	}
	for len(a.at) > 0 && !a.at[0].After(since) {
		a.keys, a.at = a.keys[1:], a.at[1:]
	}
	if len(a.keys) >= hourly {
		first, a.full = !a.full, true
		return false, first, a.at[0].Add(time.Hour)
	}
	a.keys, a.at, a.full = append(a.keys, key), append(a.at, time.Now()), false
	if b.asked == nil {
		b.asked = map[string]*asks{}
	}
	b.asked[what] = a
	return true, false, time.Time{}
}

// giveBack uncounts a key under which nothing was saved.
func (b *loopBound) giveBack(what, key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.asked[what]; a != nil {
		if i := slices.Index(a.keys, key); i >= 0 {
			a.keys, a.at = slices.Delete(a.keys, i, i+1), slices.Delete(a.at, i, i+1)
		}
	}
}

// userWrote makes the counts of an agent start anew.
func (b *loopBound) userWrote(agent string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.wrote, func(_ string, t time.Time) bool { return time.Since(t) >= time.Hour })
	if b.wrote == nil {
		b.wrote = map[string]time.Time{}
	}
	b.wrote[agent] = time.Now()
}
