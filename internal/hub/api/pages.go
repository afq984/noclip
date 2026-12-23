package api

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
)

// pageBytes is the most one snapshot or page carries, half of what closes the
// socket (api.md §2.9). pagesQueued is how much may wait to be written before the
// next page is held back, and how much one turn of the publisher queues, so that
// the connection hears a resume while a long list goes out.
const pageBytes, pagesQueued = 64 << 10, 1 << 20

// pages cuts a snapshot into messages of at most pageBytes, all at its epoch and
// v. They take whole records: machines and boxes first, then agents whose run
// hasn't ended or whose turn is unknown, then ended ones. A record too big for a
// page is alone on one.
func pages(s state.Snapshot) []state.Snapshot {
	over := func(a hub.Agent) int {
		if a.Driver.Ended() && a.Outcome == "" {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(s.Agents, func(a, b hub.Agent) int { return cmp.Compare(over(a), over(b)) })
	size := func(v any) int { b, _ := json.Marshal(v); return len(b) + 1 } // with its comma
	const keys = 32                                                        // room for `"boxes":[]` and `"more":true`

	next := state.Snapshot{T: "agents.page", Epoch: s.Epoch, V: s.V, Machines: []hub.Machine{}, Agents: []hub.Agent{}}
	first := next
	first.T, first.ApprovalDefaults = s.T, s.ApprovalDefaults
	out, room, empty := []state.Snapshot{first}, pageBytes-size(first)-keys, true
	add := func(record any, put func(*state.Snapshot)) {
		n := size(record)
		if n > room && !empty {
			out[len(out)-1].More = true
			out, room = append(out, next), pageBytes-size(next)-keys
		}
		put(&out[len(out)-1])
		room, empty = room-n, false
	}
	for _, m := range s.Machines {
		add(m, func(p *state.Snapshot) { p.Machines = append(p.Machines, m) })
	}
	for _, b := range s.Boxes {
		add(b, func(p *state.Snapshot) { p.Boxes = append(p.Boxes, b) })
	}
	for _, a := range s.Agents {
		add(a, func(p *state.Snapshot) { p.Agents = append(p.Agents, a) })
	}
	return out
}

// sendPages queues what is left of a list as the socket drains, so that a long
// one doesn't overfill the outbound queue (api.md §2.1).
func (x *connection) sendPages() {
	for n := 0; n < pagesQueued/pageBytes && len(x.unsent) > 0 && x.out.queued() < pagesQueued; n++ {
		x.out.push(x.unsent[0], 1)
		x.unsent = x.unsent[1:]
	}
}
