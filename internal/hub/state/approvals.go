package state

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/afq984/noclip/internal/hub"
)

func approvalDefaults(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]hub.ApprovalDefault, error) {
	rows, err := db.QueryContext(ctx, "SELECT harness FROM approval_defaults")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	enabled := map[string]bool{}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			return nil, err
		}
		enabled[kind] = true
	}
	return hub.ApprovalDefaults(enabled), rows.Err()
}

func (r *Registry) observeApprovalSettings(ctx context.Context, a, old hub.Agent) (hub.ApprovalSettings, error) {
	if r.IgnoreApprovalSettings || !hub.HarnessFor(a.Kind).Caps.Hold {
		return hub.ApprovalSettings{}, nil
	}
	var session string
	if a.Conv != nil {
		session = a.Conv.Key
	}
	var defaultHold bool
	var override sql.NullBool
	err := r.Store.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_defaults WHERE harness=?), (
		SELECT h.hold FROM approval_holds h JOIN channel_sessions s
		ON s.principal=? AND s.boot_id=h.boot_id AND s.pid=h.agent_pid AND s.start=h.agent_start
		WHERE h.machine=? AND h.terminal=? AND
		(?= ?||'/'||s.session OR substr(?,1,length(?||'/'||s.session)+1)=?||'/'||s.session||'_')
	)`, a.Kind, "agent:"+a.M+"/"+a.Term, a.M, a.Term, session, a.Kind, session, a.Kind, a.Kind).Scan(&defaultHold, &override)
	settings := hub.ApprovalSettings{Hold: override.Bool, Overridden: override.Valid}
	if a.Conv == nil && old.Kind == a.Kind {
		settings = old.Approvals
	}
	return settings.WithDefault(defaultHold), err
}

func (r *Registry) setApprovalSettings(a hub.Agent, settings hub.ApprovalSettings) {
	if a.Approvals == settings {
		return
	}
	a.Approvals = settings
	r.agents[key(a.M, a.Term)] = a
	r.publish(Delta{Upsert: []hub.Agent{a}})
}

func (r *Registry) SetApprovalSettings(ref hub.AgentRef, kind string, settings hub.ApprovalSettings) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.agents[key(ref.M, ref.Term)]; ok && a.Kind == kind && !r.IgnoreApprovalSettings {
		r.setApprovalSettings(a, settings)
	}
}

func (r *Registry) SetApprovalOverride(ctx context.Context, ref hub.AgentRef, device string, hold *bool) (hub.ApprovalSettings, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[key(ref.M, ref.Term)]
	if !ok || a.Stale || !r.ready[ref.M] {
		return hub.ApprovalSettings{}, errors.New("not_found")
	}
	if !hub.HarnessFor(a.Kind).Caps.Hold || r.IgnoreApprovalSettings {
		return hub.ApprovalSettings{}, errors.New("approvals_unavailable")
	}
	var defaultHold bool
	err := r.Store.Tx(ctx, func(c *sql.Conn) error {
		if err := c.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM approval_defaults WHERE harness=?)", a.Kind).Scan(&defaultHold); err != nil {
			return err
		}
		if hold == nil {
			_, err := c.ExecContext(ctx, "DELETE FROM approval_holds WHERE machine=? AND terminal=?", ref.M, ref.Term)
			return err
		}
		result, err := c.ExecContext(ctx, `INSERT INTO approval_holds(machine,terminal,boot_id,agent_pid,agent_start,device_id,since,hold)
			SELECT ?,?,boot_id,pid,start,?,?,? FROM channel_sessions WHERE principal=? AND boot_id<>'' AND pid>0 AND start>0
			ON CONFLICT(machine,terminal) DO UPDATE SET boot_id=excluded.boot_id,agent_pid=excluded.agent_pid,
			agent_start=excluded.agent_start,device_id=excluded.device_id,since=excluded.since,hold=excluded.hold`,
			ref.M, ref.Term, device, time.Now().UnixMilli(), *hold, "agent:"+ref.M+"/"+ref.Term)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return errors.New("not_found")
		}
		return nil
	})
	if err != nil {
		return hub.ApprovalSettings{}, err
	}
	settings := hub.ApprovalSettings{Overridden: hold != nil}
	if hold != nil {
		settings.Hold = *hold
	}
	settings = settings.WithDefault(defaultHold)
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
		query := "DELETE FROM approval_defaults WHERE harness=?"
		if hold {
			query = "INSERT INTO approval_defaults(harness) VALUES(?) ON CONFLICT DO NOTHING"
		}
		if _, err := c.ExecContext(ctx, query, kind); err != nil {
			return err
		}
		var err error
		defaults, err = approvalDefaults(ctx, c)
		return err
	}); err != nil {
		return err
	}
	r.publish(Delta{ApprovalDefaults: defaults})
	for _, a := range r.agents {
		if a.Kind == kind {
			r.setApprovalSettings(a, a.Approvals.WithDefault(hold))
		}
	}
	return nil
}
