package state

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
)

func approvalDefaults(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]hub.ApprovalDefault, error) {
	rows, err := db.QueryContext(ctx, "SELECT harness, hold FROM approval_defaults")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	choices := map[string]bool{}
	for rows.Next() {
		var kind string
		var hold bool
		if err := rows.Scan(&kind, &hold); err != nil {
			return nil, err
		}
		choices[kind] = hold
	}
	return hub.ApprovalDefaults(choices), rows.Err()
}

var ErrApprovalProcessUnavailable = errors.New("approval_process_unavailable")

type approvalQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// A conversation observed on the foreground process can identify that process
// before the first hook binds it. Without a conversation, accept a saved
// session only if its boot, PID and start time match the verified foreground.
func resolveApprovalProcess(ctx context.Context, db approvalQuery, a hub.Agent, expected *coordapi.AgentProcess) (coordapi.AgentProcess, error) {
	p := a.Process
	if !p.Valid() || a.CodexMode == "daemon" || expected != nil && p != *expected {
		return coordapi.AgentProcess{}, nil
	}
	if a.Conv != nil {
		session, matched := strings.CutPrefix(a.Conv.Key, a.Kind+"/")
		if matched && session != "" && len(session) <= 256 {
			return p, nil
		}
	}
	var bound bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_sessions
		WHERE principal=? AND boot_id=? AND pid=? AND start=? AND session<>'')`,
		"agent:"+a.M+"/"+a.Term, p.Boot, p.PID, p.Start).Scan(&bound)
	if err != nil || !bound {
		return coordapi.AgentProcess{}, err
	}
	return p, nil
}

func approvalSettings(ctx context.Context, db approvalQuery, a hub.Agent, p coordapi.AgentProcess) (hub.ApprovalSettings, error) {
	verified := p.Valid()
	var defaultHold bool
	var override sql.NullBool
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT hold FROM approval_defaults WHERE harness=?), ?), (
		SELECT hold FROM approval_holds WHERE ? AND machine=? AND terminal=? AND boot_id=? AND agent_pid=? AND agent_start=?
	)`, a.Kind, hub.HarnessFor(a.Kind).Caps.HoldShowsDialog, verified, a.M, a.Term, p.Boot, p.PID, p.Start).Scan(&defaultHold, &override)
	settings := hub.ApprovalSettings{Hold: override.Bool, Overridden: override.Valid, ProcessUnavailable: !verified}
	return settings.WithDefault(defaultHold), err
}

func (r *Registry) observeApprovalSettings(ctx context.Context, a hub.Agent) (hub.ApprovalSettings, error) {
	if r.IgnoreApprovalSettings || !hub.HarnessFor(a.Kind).Caps.Hold {
		return hub.ApprovalSettings{}, nil
	}
	process, err := resolveApprovalProcess(ctx, r.Store.DB, a, nil)
	if err != nil {
		return hub.ApprovalSettings{}, err
	}
	return approvalSettings(ctx, r.Store.DB, a, process)
}

func (r *Registry) ApprovalSettingsFor(ctx context.Context, ref hub.AgentRef, kind string, process coordapi.AgentProcess) (hub.ApprovalSettings, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[key(ref.M, ref.Term)]
	if !ok || a.Stale || !r.ready[ref.M] || a.Kind != kind || !hub.HarnessFor(kind).Caps.Hold || r.IgnoreApprovalSettings {
		return hub.ApprovalSettings{}, nil
	}
	verified, err := resolveApprovalProcess(ctx, r.Store.DB, a, &process)
	if err != nil || !verified.Valid() {
		return hub.ApprovalSettings{}, err
	}
	settings, err := approvalSettings(ctx, r.Store.DB, a, verified)
	if err == nil {
		r.setApprovalSettings(a, settings)
	}
	return settings, err
}

func (r *Registry) setApprovalSettings(a hub.Agent, settings hub.ApprovalSettings) {
	if a.Approvals != settings {
		a.Approvals = settings
		r.agents[key(a.M, a.Term)] = a
		r.publish(Delta{Upsert: []hub.Agent{a}})
	}
}

func (r *Registry) SetApprovalOverride(ctx context.Context, ref hub.AgentRef, device string, hold *bool, expected *coordapi.AgentProcess) (hub.ApprovalSettings, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[key(ref.M, ref.Term)]
	if !ok || a.Stale || !r.ready[ref.M] {
		return hub.ApprovalSettings{}, errors.New("not_found")
	}
	if !hub.HarnessFor(a.Kind).Caps.Hold || r.IgnoreApprovalSettings {
		return hub.ApprovalSettings{}, errors.New("approvals_unavailable")
	}
	var settings hub.ApprovalSettings
	err := r.Store.Tx(ctx, func(c *sql.Conn) error {
		process, err := resolveApprovalProcess(ctx, c, a, expected)
		if err != nil {
			return err
		}
		if !process.Valid() {
			return ErrApprovalProcessUnavailable
		}
		if hold == nil {
			_, err = c.ExecContext(ctx, "DELETE FROM approval_holds WHERE machine=? AND terminal=?", ref.M, ref.Term)
		} else {
			_, err = c.ExecContext(ctx, `INSERT INTO approval_holds(machine,terminal,boot_id,agent_pid,agent_start,device_id,since,hold)
				VALUES(?,?,?,?,?,?,?,?)
				ON CONFLICT(machine,terminal) DO UPDATE SET boot_id=excluded.boot_id,agent_pid=excluded.agent_pid,
				agent_start=excluded.agent_start,device_id=excluded.device_id,since=excluded.since,hold=excluded.hold`,
				ref.M, ref.Term, process.Boot, process.PID, process.Start, device, time.Now().UnixMilli(), *hold)
		}
		if err != nil {
			return err
		}
		settings, err = approvalSettings(ctx, c, a, process)
		return err
	})
	if err != nil {
		return hub.ApprovalSettings{}, err
	}
	r.setApprovalSettings(a, settings)
	return settings, nil
}

func (r *Registry) SetApprovalDefault(ctx context.Context, kind string, hold bool) error {
	if !hub.HarnessFor(kind).Caps.Hold || r.IgnoreApprovalSettings {
		return errors.New("approvals_unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var defaults []hub.ApprovalDefault
	if err := r.Store.Tx(ctx, func(c *sql.Conn) error {
		if _, err := c.ExecContext(ctx, `INSERT INTO approval_defaults(harness, hold) VALUES(?,?)
			ON CONFLICT(harness) DO UPDATE SET hold=excluded.hold`, kind, hold); err != nil {
			return err
		}
		var err error
		defaults, err = approvalDefaults(ctx, c)
		return err
	}); err != nil {
		return err
	}
	delta := Delta{ApprovalDefaults: defaults}
	for k, a := range r.agents {
		if settings := a.Approvals.WithDefault(hold); a.Kind == kind && settings != a.Approvals {
			a.Approvals = settings
			r.agents[k] = a
			delta.Upsert = append(delta.Upsert, a)
		}
	}
	r.publish(delta)
	return nil
}
