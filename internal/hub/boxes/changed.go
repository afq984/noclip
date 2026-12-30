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
	m.tell(b)
}

// modelsChanged tells the hub what box id offers, once its agents may have listed
// other models. A box without a list of its own offers the latest of all, so if that
// is another one than when this last looked, those boxes are told of too.
func (m *Manager) modelsChanged(id string) {
	m.changed(id, nil)
	latest, err := records{m.store}.latestModels(m.ctx, "")
	if err == nil && m.newest(latest) {
		var others string
		err = m.store.DB.QueryRowContext(m.ctx, `SELECT coalesce(group_concat(id,' '),'') FROM boxes
			WHERE id<>? AND id NOT IN (SELECT box FROM agent_models WHERE list<>'[]')`, id).Scan(&others)
		for _, other := range strings.Fields(others) {
			m.changed(other, nil)
		}
	}
	if err != nil && m.ctx.Err() == nil {
		log.Printf("other boxes may not be told of the models that box %s lists: %v", id, err)
	}
}

// newest keeps the latest list of models, and says whether it's another one.
func (m *Manager) newest(list string) bool {
	m.telling.Lock()
	defer m.telling.Unlock()
	was := m.latest
	m.latest = list
	return was != list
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
