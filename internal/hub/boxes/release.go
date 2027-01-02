package boxes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// Pending forget can outlive the driver. Identify its process by the
// immutable start even after Resume has installed a different job.
const processBinding = ` FROM box_processes p JOIN box_starts s USING(box,instance,process)
	JOIN box_instances i USING(box,instance) JOIN boxes b ON b.id=s.box
	WHERE s.box=?1 AND s.instance=?2 AND s.process=?3 AND s.job=?4 AND s.start_id=?5
	AND b.runtime_dir=?6 AND b.phase='running' AND i.retired_at IS NULL
	AND i.revision=b.launch_revision AND s.revision=i.revision AND s.outcome='started'`

var agentBinding string

func agentBindingSQL() string {
	return processBinding + ` AND s.kind='agent' AND s.harness ` + inRuns
}

// Watch reports exit independently of the pipes. A failed wait can
// authorize cleanup but can never become proof of a known exit.
func (l localRecords) saveExit(ctx context.Context, k child, p wire.Process, helper bool) error {
	if k.Box != l.id || k.Process != p.Number || (p.Exit != nil) == p.ExitUnknown {
		return errStale
	}
	return l.db.Tx(ctx, func(c *sql.Conn) error {
		if err := changeOne(ctx, c, `UPDATE box_processes SET exit_code=?7,exit_unknown=?8
			WHERE box=?1 AND instance=?2 AND process=?3 AND forget_state='kept'
			AND ((exit_code IS NULL AND exit_unknown=0) OR (exit_code IS ?7 AND exit_unknown=?8))
			AND EXISTS (SELECT 1`+processBinding+` AND CASE WHEN ?9 THEN s.agent IS NULL AND s.kind<>'agent'
				ELSE s.kind='agent' AND s.harness `+inRuns+` END)`,
			k.Box, k.Instance, k.Process, k.Job, k.ID, l.runtime, p.Exit, p.ExitUnknown, helper); err != nil {
			return err
		}
		if helper {
			return changeOne(ctx, c, `UPDATE box_processes SET stdout_eof=1,stderr_eof=1,forget_state='pending'
				WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process)
		}
		return checkStartup(ctx, c, k)
	})
}

var errReleaseWaiting = errors.New("waiting for exit, input settlement or confirmed output")

// A fault can precede the last consumed byte. An open pipe can grow
// beyond every observed end, even after the child has exited.
func recordLoss(ctx context.Context, c *sql.Conn, k child, stream string, saved int64, got streamProgress, watch wire.Stream, discard, cut bool) (bool, error) {
	if got.End < saved || got.EOF && got.End != saved {
		return false, errStale
	}
	var start sql.NullInt64
	if err := c.QueryRowContext(ctx, `SELECT (SELECT start_offset FROM box_stream_ranges
		WHERE box=? AND instance=? AND process=? AND stream=? AND kind='fault')`,
		k.Box, k.Instance, k.Process, stream).Scan(&start); err != nil {
		return false, err
	}
	if got.EOF && !start.Valid {
		return false, nil
	}
	if !discard {
		return false, errReleaseWaiting
	}
	span := streamRange{Stream: stream, Code: "discard", Start: saved}
	if got.End > saved { // read and never used, as half a line
		span.Code = "unused"
	}
	if cut && !got.EOF { // whether more was coming isn't known
		span.Code = "cut"
	}
	if start.Valid {
		span.Start = min(saved, start.Int64)
	}
	if got.EOF {
		span.End = &saved
	} else if watch.EOF && !watch.Gap && watch.End >= saved {
		span.End = &watch.End
	}
	// The fault's own line was logged when it was found (observations.go).
	log.Printf("box %s: process %d: gave up %s from byte %d, %s", k.Box, k.Process, stream, span.Start, amount(span, watch))
	return true, saveRange(ctx, c, k, "loss", span)
}

// amount is how much of a stream a loss covers, as far as the box knows.
func amount(loss streamRange, watch wire.Stream) string {
	if loss.End != nil {
		return fmt.Sprintf("%d bytes", *loss.End-loss.Start)
	}
	return fmt.Sprintf("at least %d bytes", max(watch.End-loss.Start, 0))
}

// With complete output, end the driver in the same commit that records
// the two confirmations. Loss defers that step until Forget succeeds.
func (l localRecords) prepareRelease(ctx context.Context, c *sql.Conn, k child, args []any, pass outputPass, discard, known bool) error {
	got, ok := pass.seen[k]
	if !ok || pass.owner == nil {
		return errStale
	}
	var out, diag int64
	if err := c.QueryRowContext(ctx, `SELECT p.stdout_consumed,p.stderr_consumed`+agentInput+
		` AND p.stdout_gap=0 AND p.stderr_gap=0 AND NOT EXISTS
		(SELECT 1 FROM box_stream_ranges WHERE box=?1 AND instance=?2 AND process=?3 AND kind='loss')`, args...).Scan(&out, &diag); err != nil {
		return err
	}
	watch := pass.status[k]
	if got.Capped {
		// A stopped reader never does a final empty read. Watch may already
		// prove the committed position is the end.
		got.Stdout.EOF = watch.Stdout.EOF && !watch.Stdout.Gap && watch.Stdout.End == out
		got.Stderr.EOF = watch.Stderr.EOF && !watch.Stderr.Gap && watch.Stderr.End == diag
	}
	lostOut, err := recordLoss(ctx, c, k, "stdout", out, got.Stdout, watch.Stdout, discard, pass.cut)
	if err != nil {
		return err
	}
	lostErr, err := recordLoss(ctx, c, k, "stderr", diag, got.Stderr, watch.Stderr, discard, pass.cut)
	if err != nil {
		return err
	}
	if err := changeOne(ctx, c, `UPDATE box_processes SET stdout_eof=?,stderr_eof=?,stdout_gap=?,stderr_gap=?,forget_state='pending'
		WHERE box=? AND instance=? AND process=? AND forget_state='kept'`,
		got.Stdout.EOF, got.Stderr.EOF, lostOut, lostErr, k.Box, k.Instance, k.Process); err != nil {
		return err
	}
	if known && !lostOut && !lostErr {
		return endDriver(ctx, c, k.startKey)
	}
	return nil
}

// Pass an empty pass to recover a pending forget. Only an authorized
// discard may abandon a stream. Serialize through the last reply with
// readers and other approvals, including retries after a lost commit.
func (r *router) release(ctx context.Context, k child, pass outputPass, discard bool) (err error) {
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return err
	}
	defer done()
	if k.Box != r.local.id || k.Instance != r.client.Instance() || pass.owner != nil && pass.owner != r {
		return errStale
	}
	unlock, err := r.readTurn(ctx, k.Process)
	if err != nil {
		return err
	}
	defer unlock()
	var forgetting bool
	defer func() {
		if err != nil && (forgetting || err != errReleaseWaiting && err != errStale && !errors.Is(err, sql.ErrNoRows)) &&
			!r.again(ctx, k, "release", err) {
			r.pause()
		}
		if err == nil {
			r.failing.Delete(agentFailure{k, "release"})
		}
	}()
	args := []any{k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime}
	if err := (records{r.local.db}).finishMessages(ctx, k.Box, k.Instance, k.Job, r.runOps); err != nil {
		return err
	}
	var state string
	err = r.local.db.Tx(ctx, func(c *sql.Conn) error {
		var known, unknown, pending bool
		if err := c.QueryRowContext(ctx, `SELECT p.forget_state,p.exit_code IS NOT NULL,p.exit_unknown,
			EXISTS (SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=?3 AND outcome='pending')`+
			agentBinding, args...).Scan(&state, &known, &unknown, &pending); err != nil {
			return err
		}
		if pending || !known && !unknown {
			return errReleaseWaiting
		}
		if state == "kept" {
			return r.local.prepareRelease(ctx, c, k, args, pass, discard, known)
		}
		return nil
	})
	if err != nil || state == "forgotten" {
		return err
	}
	forgetting = true
	if err := r.forget(ctx, k); err != nil {
		return err
	}
	return r.local.db.Tx(ctx, func(c *sql.Conn) error {
		var release bool
		if err := c.QueryRowContext(ctx, `UPDATE box_processes SET forget_state='forgotten'
			WHERE box=?1 AND instance=?2 AND process=?3 AND forget_state='pending'
			AND EXISTS (SELECT 1`+agentBinding+`)
			RETURNING exit_code IS NOT NULL AND (stdout_gap OR stderr_gap)`, args...).Scan(&release); err != nil {
			return err
		}
		if release {
			return endDriver(ctx, c, k.startKey)
		}
		return nil
	})
}

// Only a durable pending forget makes absence a successful reply.
func (r *router) forget(ctx context.Context, k child) error {
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := r.client.Forget(call, k.Process); err != nil {
		if reply, ok := errors.AsType[*client.ReplyError](err); !ok || reply.Message != "unknown process" {
			return forgetFailed(call, err)
		}
	}
	return nil
}

// forgetFailed hides what a failed Forget said, which can hold box data, but
// not that the box was late: that isn't the agent's fault. The socket's time
// can be up before the context's, so the error tells it too.
func forgetFailed(call context.Context, err error) error {
	late := call.Err()
	if errors.Is(err, context.DeadlineExceeded) {
		late = context.DeadlineExceeded
	}
	if late != nil {
		return fmt.Errorf("box forget incomplete: %w", late)
	}
	return errors.New("box forget incomplete")
}

// finishMessages lets each codec settle its own outstanding messages before
// release. An empty job covers every process in the retired instance.
func (r records) finishMessages(ctx context.Context, box, instance, job string, ask ops.Runner) error {
	for _, h := range harnesses {
		if finish := codecs[h.Kind].onRelease; finish != nil {
			if err := finish(r, ctx, box, instance, job, ask); err != nil {
				return err
			}
		}
	}
	return nil
}
