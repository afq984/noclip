package boxes

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
)

// notOpen is why a box stays closed, in the hub's words. Log its cause.
type notOpen struct {
	child
	Agent, Check string
	cause        error
}

func (e *notOpen) Error() string { return cmp.Or(e.Agent, "box") + ": " + e.Check }
func (e *notOpen) Unwrap() error { return e.cause }

func refuse(k child, check string, err error) error {
	if err == nil {
		return nil
	}
	return &notOpen{child: k, Check: check, cause: err}
}

// Use the same handoff for a single retry after cleanup. Other lifecycle
// phases go back to the owner without opening a router.
func (db records) openBoxes(ctx context.Context, m *Manager, report func(string, box, outputPass, error)) error {
	return db.recoverBoxes(ctx, m, func(id string, b box, p outputPass, err error) {
		if b.Phase == "running" || b.Phase == "starting" {
			b, p, err = db.reopen(ctx, m, b, p, err)
		}
		report(id, b, p, err)
	})
}

// Only a confirmed unit exit or a verified replacement permits retirement.
// Join outside the manager lock, then exclude a new router through commit.
func (db records) retire(ctx context.Context, m *Manager, b box, reason string, replaced bool) error {
	current, err := db.refresh(ctx, b)
	if err != nil || current.RuntimeDir != m.runtime || reason == "" {
		return cmp.Or(err, errStale)
	}
	m.mu.Lock()
	r := m.routers[b.ID]
	m.mu.Unlock()
	if r != nil {
		m.detach(r)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil || m.store != db.db || m.routers[b.ID] != nil {
		return errStale
	}
	return db.ended(ctx, current, reason, replaced)
}

func (db records) bind(ctx context.Context, m *Manager, b box) (box, error) {
	r, err := m.router(ctx, b.ID)
	if err != nil || r.local.db != db.db || b.RuntimeDir != m.runtime {
		return b, cmp.Or(err, errStale)
	}
	call, done, err := r.begin(ctx, false)
	if err != nil {
		return b, err
	}
	list, err := r.watch(call, 0, 0)
	if err == nil {
		if changed, walk := m.replaced(r); changed || walk != nil || len(list.Processes) != 0 {
			err = cmp.Or(walk, errStale)
		} else {
			err = db.running(call, b, r.client.Instance(), wire.Version)
		}
	}
	done()
	if err != nil {
		m.detach(r)
		return b, err
	}
	return db.load(ctx, b.ID)
}

func (db records) reopen(ctx context.Context, m *Manager, b box, p outputPass, err error) (_ box, _ outputPass, failed error) {
	defer func() {
		if e, ok := errors.AsType[*notOpen](failed); ok {
			db.db.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT agent FROM box_starts WHERE box=? AND job=?`, e.Box, e.Job).Scan(&e.Agent)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if mismatch, ok := errors.AsType[*client.InstanceError](err); ok && mismatch.Want == b.Instance && b.Instance != "" && mismatch.Got != "" && mismatch.Got != b.Instance {
		if err = db.retire(ctx, m, b, "replacement", true); err != nil {
			return b, outputPass{}, err
		}
		b, err = db.load(ctx, b.ID)
	}
	if err == nil && b.Phase == "starting" {
		if b, err = db.bind(ctx, m, b); err == nil {
			b, p, err = db.reconnect(ctx, m, b)
		}
	}
	r := p.owner
	m.mu.Lock()
	owned := m.routers[b.ID] == r
	m.mu.Unlock()
	if err != nil || !owned || r == nil || r.local.db != db.db || b.ID != r.local.id || p.epoch == 0 {
		return b, p, cmp.Or(err, errStale)
	}
	call, done, err := r.begin(ctx, false)
	if err != nil {
		return b, p, err
	}
	defer done()
	epoch := p.epoch
	for {
		if b.Instance != r.client.Instance() || b.Phase != "running" || b.RuntimeDir != m.runtime || p.owner != r || p.blocked || p.More {
			return b, p, errStale
		}
		missing, err := r.admission(call, m, b, p, epoch)
		if err != nil || missing == nil {
			return b, p, err
		}
		for _, k := range missing {
			if err := refuse(k, "its Initialize isn't sent", r.firstInput(call, k, epoch)); err != nil {
				return b, p, err
			}
		}
		// The writes may have produced replies, close obligations or exits.
		p, err = r.reconcile(call, b)
		if err != nil {
			return b, p, err
		}
	}
}

// A second pause, even while already closed, supersedes the old recovery.
func (r *router) gate(ctx context.Context, epoch uint64, open bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := errors.Join(ctx.Err(), r.ctx.Err()); err != nil {
		return err
	}
	if r.epoch != epoch || r.recovering == nil {
		return errStale
	}
	if open {
		close(r.recovering)
		r.recovering, r.prior = nil, nil
	}
	return nil
}

// Recheck the watch against the durable prefixes. A partial line can end
// past the saved position. Keep the store's single connection through the
// gate change so no close, release or lifecycle write can slip between.
// Nil means open. Otherwise initialize these children and check again.
func (r *router) admission(ctx context.Context, m *Manager, b box, pass outputPass, epoch uint64) ([]child, error) {
	if err := r.gate(ctx, epoch, false); err != nil {
		return nil, err
	}
	w, err := r.watch(ctx, 0, 0)
	if err != nil || len(w.Processes) != len(pass.seen) {
		return nil, refuse(child{}, "its processes can't be matched to the saved ones", cmp.Or(err, errStale))
	}
	if changed, walk := m.replaced(r); changed || walk != nil {
		return nil, refuse(child{}, "its socket moved", cmp.Or(walk, errStale))
	}
	c, err := r.local.db.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var count int
	err = c.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM box_processes
		WHERE box=?1 AND instance=?2 AND forget_state<>'forgotten')
		FROM box_instances WHERE `+runningInstance+` AND revision=?3 AND protocol=?4
		AND EXISTS (SELECT 1 FROM boxes WHERE id=?1 AND runtime_dir=?5)
		AND NOT EXISTS (SELECT 1 FROM box_starts WHERE box=?1 AND instance=?2 AND outcome='pending')
		AND NOT EXISTS (SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND outcome='pending')`,
		b.ID, b.Instance, b.Launch, wire.Version, b.RuntimeDir).Scan(&count)
	if err != nil || count != len(pass.seen) {
		return nil, refuse(child{}, "its launch, starts and writes can't be confirmed", cmp.Or(err, errStale))
	}
	list := make(map[int]wire.Process, count)
	for _, proc := range w.Processes {
		list[proc.Number] = proc
	}
	var missing []child
	for k, got := range pass.seen {
		proc, ok := list[k.Process]
		if !ok || k.Box != b.ID || k.Instance != b.Instance || !got.Stdout.current(proc.Stdout) || !got.Stderr.current(proc.Stderr) ||
			!got.Capped && proc.Stdout.Full && (got.Partial || got.Stdout.Stalled || got.Stderr.Stalled) {
			return nil, refuse(k, "its process or output changed since the last read", errStale)
		}
		var check string
		var open, init bool
		err = c.QueryRowContext(ctx, `SELECT CASE WHEN p.input_state='closing' THEN 'its input isn''t closed'
			WHEN p.last_input_id<?7 THEN 'the box took a write that isn''t saved'
			WHEN p.stdout_consumed<>?8 OR p.stderr_consumed<>?9 OR p.exit_code IS NOT ?10 OR p.exit_unknown<>?11 THEN 'its saved output or exit changed'
			ELSE '' END, p.input_state='open', p.startup='waiting' AND p.last_input_id=0 AND p.input_state='open'
			AND p.exit_code IS NULL AND NOT p.exit_unknown AND `+noFault+agentInput+`
			AND s.revision=i.revision
			AND (p.startup<>'waiting' OR
				p.last_input_id=0 AND NOT EXISTS (SELECT 1 FROM box_requests WHERE box=?1 AND job=?4 AND kind='initialize') OR
				p.last_input_id=1 AND EXISTS (SELECT 1 FROM box_requests r JOIN box_inputs w USING(box,source,request_key)
					WHERE r.box=?1 AND r.job=?4 AND r.kind='initialize' AND r.source='hub' AND r.request_key='init:'||?4
					AND w.instance=?2 AND w.process=?3 AND w.input_id=1 AND w.outcome='written'))`,
			k.Box, k.Instance, k.Process, k.Job, k.ID, b.RuntimeDir, proc.LastID,
			got.savedOut, got.savedErr, proc.Exit, proc.ExitUnknown).Scan(&check, &open, &init)
		if err != nil || check != "" {
			return nil, refuse(k, cmp.Or(check, "its launch, session and Initialize can't be confirmed"), cmp.Or(err, errStale))
		}
		// Its input takes no more writes. Close it as after an unknown one.
		if open && proc.Stopped && proc.Exit == nil && !proc.ExitUnknown {
			return []child{}, markClosing(ctx, c, k)
		}
		if init {
			missing = append(missing, k)
		}
	}
	return missing, r.gate(ctx, epoch, missing == nil)
}
