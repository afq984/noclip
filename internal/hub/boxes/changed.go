package boxes

// How this package tells the hub that a box changed.

import (
	"log"
	"slices"

	"github.com/afq984/noclip/internal/hub"
)

// found is what the last attempt on a box found. The record doesn't hold it.
type found struct {
	Reason string
	Agent  string // whom stalled and recovery_failed are about
}

// OnChange sets who is told of a changed box. Set it once, before any box call.
// f gets one box at a time, newest last. It must not wait for a client or call
// the manager.
func (m *Manager) OnChange(f func(hub.Box)) { m.tell = f }

// changed tells the hub how box id is now. now replaces what the last attempt
// found, and only a caller holding the box's lock gives one; nil keeps it. Call
// it after the save, and outside any transaction: the hub's registry holds its
// lock while it waits for the database.
func (m *Manager) changed(id string, now *found) {
	m.telling.Lock()
	defer m.telling.Unlock()
	if now != nil {
		m.found[id] = now
	}
	if m.tell == nil || m.ctx.Err() != nil {
		return
	}
	// The record is read first: m.router reads the store while it holds m.mu.
	b, err := records{m.store}.view(m.ctx, id, m.found[id])
	if err != nil {
		if m.ctx.Err() == nil {
			log.Printf("box %s changed, but its record can't be read: %v", id, err)
		}
		return
	}
	if b.Phase == "running" {
		if b.Reason == "incompatible" {
			b.Router = "restart"
		} else if m.open(id) {
			b.Router = ""
		}
	}
	m.tell(b)
}

// last reports whether the last attempt on box id gave one of these reasons.
func (m *Manager) last(id string, reasons ...string) bool {
	m.telling.Lock()
	defer m.telling.Unlock()
	return m.found[id] != nil && slices.Contains(reasons, m.found[id].Reason)
}

// open reports whether the box's router takes work.
func (m *Manager) open(id string) bool {
	m.mu.Lock()
	r := m.routers[id]
	m.mu.Unlock()
	if r == nil || r.ctx.Err() != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recovering == nil
}
