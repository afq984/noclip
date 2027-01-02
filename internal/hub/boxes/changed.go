package boxes

// How this package tells the hub that a box changed.

import (
	"database/sql"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// found is what the last attempt on a box found. The record doesn't hold it.
type found struct {
	Deletion *hub.Deletion
	Reason   string
	Agent    string // whom stalled and recovery_failed are about
	Why      string // the launcher's error, of start_failed
}

// boxStartFailed is what a start finds that box b's launcher or box process ended.
func boxStartFailed(b box) *found {
	home := regexp.MustCompile(`(^|[\s"])` + regexp.QuoteMeta(b.Home+"/")) // and not /mnt/home/me/
	return &found{Reason: "start_failed", Why: home.ReplaceAllString(launch.WhyFailed(b.RuntimeDir, b.ID), "${1}~/")}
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
	if err == sql.ErrNoRows {
		delete(m.found, id)
		m.tell(hub.Box{Box: id, Phase: "removed"})
		return
	}
	if err != nil {
		if m.ctx.Err() == nil {
			log.Printf("box %s changed, but its record can't be read: %v", id, err)
		}
		return
	}
	if b.Phase == "running" && b.BindMounts != nil {
		if rec, err := (records{m.store}).load(m.ctx, id); err == nil {
			b.BindMounts = bindRows(rec, m.invocation(id))
		}
	}
	if b.Phase == "running" {
		if b.Reason == "incompatible" {
			b.Router = "restart"
		} else if r := m.opened(id); r != nil {
			b.FilesIn = b.Kind != "host" && r.client.CanAttach()
			b.Router = ""
			r.mu.Lock()
			b.NoLogin = maps.Clone(r.noLogin)
			r.mu.Unlock()
		}
	}
	fitBoxModels(&b)
	m.tell(b)
}

// modelsChanged tells the hub of every box, if a harness offers other models than when this last
// looked. Call it once a list may have been saved.
func (m *Manager) modelsChanged() {
	var lists, all string
	err := m.store.DB.QueryRowContext(m.ctx, `SELECT coalesce((SELECT json_group_array(harness||list) FROM harness_lists),''),
		coalesce((SELECT group_concat(id,' ') FROM boxes),'')`).Scan(&lists, &all)
	if err != nil {
		if m.ctx.Err() == nil {
			log.Printf("the boxes may not be told of the models that harnesses list: %v", err)
		}
		return
	}
	if m.newest(lists) {
		for id := range strings.FieldsSeq(all) {
			m.changed(id, nil)
		}
	}
}

// newest keeps the lists of models, and says whether they're others.
func (m *Manager) newest(lists string) bool {
	m.telling.Lock()
	defer m.telling.Unlock()
	was := m.latest
	m.latest = lists
	return was != lists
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
