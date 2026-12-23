package boxes

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func interruptLine(k child, q request, cancel bool) (inputLine, error) {
	l, err := claudeLine(claude.InterruptLine(claude.LineID(k.Box, q.Source, q.Key), cancel))
	l.CancelQueued = cancel
	return l, err
}

// Recheck the intended turn at allocation. The CLI may have reached
// another turn by the time the line arrives.
func (r *router) interrupt(ctx context.Context, k child, q request) (input, error) {
	if q.Kind != "interrupt" || q.Turn == "" {
		return input{}, errStale
	}
	return r.issueInput(ctx, input{child: k, request: q}, nil, func(ctx context.Context, db records) (input, bool, error) {
		return db.saveLine(ctx, k, q, nil, func() (inputLine, error) { return interruptLine(k, q, false) })
	})
}

type stopPlan struct {
	runtime      string
	final, fresh bool
}

const agentInput = ` FROM box_processes p JOIN box_starts s USING(box,instance,process)
	JOIN box_drivers d USING(box,job,agent,harness) JOIN box_instances i USING(box,instance)
	JOIN boxes b ON b.id=s.box
	WHERE s.box=?1 AND s.instance=?2 AND s.process=?3 AND s.job=?4 AND s.start_id=?5
	AND b.runtime_dir=?6 AND i.retired_at IS NULL AND s.harness='claude' AND s.kind='agent'
	AND d.disposition='live' AND d.session=s.session AND p.forget_state='kept'`

// Choose inside the reservation transaction, after checking the key.
// A free slot alone doesn't rule out a pending input left by a crash.
func (s *stopPlan) choose(ctx context.Context, c *sql.Conn, w *input) error {
	var ready bool
	var p claude.Checkpoint
	var session, turn string
	err := c.QueryRowContext(ctx, `SELECT p.input_state='open' AND p.startup='ready' AND p.last_input_id<?7 AND `+noFault+`
		AND NOT EXISTS (SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=?3 AND outcome='pending'),
		p.stdout_consumed,p.stderr_consumed,coalesce(p.adapter_version,0),p.adapter_state,s.session,coalesce(d.turn,'')`+
		agentInput, w.Box, w.Instance, w.Process, w.Job, w.ID, s.runtime, math.MaxInt64).
		Scan(&ready, &p.Stdout, &p.Stderr, &p.Version, &p.State, &session, &turn)
	if err != nil {
		return err
	}
	if s.final && ready {
		if cancel, ok := claude.StopFlags(p, session, turn); ok {
			w.inputLine, err = interruptLine(w.child, w.request, cancel)
			w.LineBytes = len(w.Body)
			return err
		}
	}
	w.State = "local"
	return nil
}

// Drain and Stop never queue behind a write. Only the caller that
// committed the new request attempts the final line and initiates close.
func (r *router) stopInput(ctx context.Context, k child, q request) (input, error) {
	if q.Kind != "stop" && q.Kind != "drain" ||
		q.Source == "" || q.Source == "hub" || q.Key == "" || q.Question != "" || q.Turn != "" {
		return input{}, errStale
	}
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return input{}, err
	}
	defer done()
	if k.Box != r.local.id || k.Instance != r.client.Instance() {
		return input{}, errStale
	}
	w := input{child: k, request: q}
	plan := stopPlan{runtime: r.local.runtime}
	if q.Kind == "stop" {
		slot, release := r.inputSlot(r.writers, &w)
		defer release()
		select {
		case slot.turn <- struct{}{}:
			defer func() { <-slot.turn }()
			r.mu.Lock()
			plan.final = r.recovering == nil
			r.mu.Unlock()
		default:
		}
	}
	s, send, err := (records{r.local.db}).allocateInput(ctx, w, false, nil, &plan)
	if errors.Is(err, errInputCommit) {
		r.pause()
	}
	if err != nil || !send && !plan.fresh {
		return s, err
	}
	if send {
		call, cancel := context.WithTimeout(ctx, time.Second)
		s, err = r.writeSaved(call, w, s, nil)
		cancel()
	}
	// A timed-out interrupt or disconnected caller still owes the close.
	return s, errors.Join(err, r.recoverClose(context.WithoutCancel(ctx), k))
}

// Recovery runs this independently of Query for any pending input.
// Both calls may be needed even after the child exits.
func (r *router) recoverClose(ctx context.Context, k child) error {
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return err
	}
	defer done()
	if k.Box != r.local.id || k.Instance != r.client.Instance() {
		return errStale
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	db := r.local.db.DB
	args := []any{k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime}
	var state string
	if err := db.QueryRowContext(ctx, `SELECT p.input_state`+agentInput, args...).Scan(&state); err != nil {
		return err
	}
	if state == "closed" {
		return nil
	}
	if state != "closing" {
		return errStale
	}
	// An agent released meanwhile is gone, which is what the close was for.
	if err := r.client.CloseInput(ctx, k.Process); err != nil {
		if reply, ok := errors.AsType[*client.ReplyError](err); ok && reply.Message == "unknown process" && r.releasing(ctx, k) {
			return nil
		}
		r.pause()
		return errors.New("box input close incomplete")
	}
	err = db.QueryRowContext(ctx, `UPDATE box_processes SET input_state='closed'
		WHERE box=?1 AND instance=?2 AND process=?3 AND input_state IN ('closing','closed')
		AND EXISTS (SELECT 1`+agentInput+`) RETURNING input_state`, args...).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) && r.releasing(ctx, k) {
		return nil
	}
	if err != nil {
		r.pause()
	}
	return err
}

// releasing is whether the process's release has begun. The box may forget it
// from then on.
func (r *router) releasing(ctx context.Context, k child) bool {
	var begun bool
	err := r.local.db.DB.QueryRowContext(ctx, `SELECT forget_state<>'kept' FROM box_processes
		WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process).Scan(&begun)
	return err == nil && begun
}
