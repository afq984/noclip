package boxes

// An Interrupt from the app ends the turn it names and leaves the agent running.
// Claude Code ends whatever turn is open when it reads the line, so the hub sends
// it only while the named turn is open in all that the agent has written by then.
// The turn can still end in the milliseconds that the line takes, and a prompt that
// waits in Claude Code start.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// interruptWait is how long an Interrupt waits for another write, and for the hub
// to read the end of a turn. An answer waits as long for another write.
const interruptWait = 2 * time.Second

// interruptRead is how long it waits, of that, for the hub to read all but the end
// of a turn.
const interruptRead = 300 * time.Millisecond

// interruptAgain is how long another Interrupt of the same turn is refused after
// one that Claude Code took. The turn is ending, so it could only end the next.
const interruptAgain = 10 * time.Second

// atOnce saves an Interrupt, or the answer a, together with its write, and returns
// once that is saved. The write then goes on by itself. Neither is ever held or
// written again: what stands in its way for too long refuses it. r is nil while the
// box takes no work.
func (r *router) atOnce(ctx context.Context, db records, s boxSend, a *reply) (sendRecord, error) {
	w, out, err := db.admitAtOnce(ctx, s, a, r != nil, false)
	if err != nil || out.Version != 0 {
		return out, err
	}
	type result struct {
		sendRecord
		error
	}
	results := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithCancel(r.ctx)
		defer cancel()
		late := time.AfterFunc(interruptWait, cancel)
		answered := false
		_, err := r.issueInput(ctx, input{child: w.child, request: w.request}, nil, func(ctx context.Context, db records) (input, bool, error) {
			if a == nil { // an answer that comes after its turn's end does nothing
				done, err := r.readUp(ctx, w.child)
				if err != nil {
					return input{}, false, err
				}
				defer done()
			}
			if !late.Stop() { // from here on nothing may cut it off
				return input{}, false, context.Canceled
			}
			w, out, err := db.admitAtOnce(ctx, s, a, true, true)
			results <- result{out, err}
			answered = true
			return w, w.InputID != 0, err
		})
		switch {
		case answered:
			return
		case err == nil: // another post of the same one got there first
			_, out, err := db.admitAtOnce(ctx, s, a, true, false)
			results <- result{out, err}
		case errors.Is(err, context.Canceled) && r.ctx.Err() == nil:
			results <- result{error: sendError("busy")}
		default:
			results <- result{error: sendError("box_unavailable")}
		}
	}()
	got := <-results
	return got.sendRecord, got.error
}

// readUp waits while the end of a turn is unread, and until then for the rest of
// a frame, though not for long, as an agent may never stop printing. Nothing more
// is read from the agent until the caller is done.
func (r *router) readUp(ctx context.Context, k child) (done func(), err error) {
	enough := time.Now().Add(interruptRead)
	for {
		done, err := r.readTurn(ctx, k.Process)
		if err != nil {
			return nil, err
		}
		ended, whole, err := r.unread(ctx, k, enough)
		if err != nil {
			done()
			return nil, err
		}
		if !ended && (whole || time.Now().After(enough)) {
			return done, nil
		}
		done() // for the live loop to read it
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// unread looks at what the agent has written and the hub hasn't read: whether a
// turn ended in it, and whether that is all of it, up to the end of a frame.
func (r *router) unread(ctx context.Context, k child, enough time.Time) (ended, whole bool, err error) {
	p, err := position(ctx, r.local.db.DB, k)
	if errors.Is(err, sql.ErrNoRows) {
		return false, true, nil // the agent is gone, which the records say
	}
	if err != nil {
		return false, false, err
	}
	var last []byte
	for at := p.Stdout; ; {
		out, err := r.client.Read(ctx, k.Process, "stdout", at, p.Stdout)
		if err != nil {
			return false, false, err
		}
		last = append(last[max(0, len(last)-len(turnEnd)):], out.Data...) // it may be cut in two
		at += int64(len(out.Data))
		switch {
		case bytes.Contains(last, turnEnd):
			return true, false, nil
		case len(out.Data) < 64<<10: // all there was
			return false, len(last) == 0 || last[len(last)-1] == '\n', nil
		case time.Now().After(enough):
			return false, false, nil
		}
	}
}

// turnOver looks once more, right before the write, whether the turn of a saved
// Interrupt has ended: the save waits for the disk. The unread output comes first,
// as the hub may read on meanwhile, and then the records say it. If it can't tell,
// the Interrupt goes.
func (r *router) turnOver(ctx context.Context, w input) bool {
	if ended, _, err := r.unread(ctx, w.child, time.Now()); err == nil && ended {
		return true
	}
	var open bool
	err := r.local.db.DB.QueryRowContext(ctx, "SELECT turn IS ? FROM box_drivers WHERE box=? AND job=?", w.Turn, w.Box, w.Job).Scan(&open)
	return err == nil && !open
}

// dropInterrupt settles an Interrupt of which nothing was sent, as its turn has
// ended. That leaves a gap in the input IDs.
func (r records) dropInterrupt(ctx context.Context, w input) error {
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		if err := changeOne(ctx, c, `UPDATE box_inputs SET outcome='notWritten' WHERE box=? AND instance=? AND process=? AND input_id=?
			AND outcome='pending'`, w.Box, w.Instance, w.Process, w.InputID); err != nil {
			return err
		}
		if err := changeOne(ctx, c, "UPDATE box_requests SET body=NULL WHERE box=? AND hub_id=? AND state='dispatched'", w.Box, w.HubID); err != nil {
			return err
		}
		return sendChanged(ctx, c, w, "turn_changed")
	})
}

// hitters are the Interrupts of a process that its agent took and that ended a
// turn they don't name.
const hitters = `SELECT r.hub_id,r.request_key FROM box_events c INDEXED BY box_event_turn
	CROSS JOIN box_requests r ON r.box=c.box AND r.hub_id=c.matched_hub_id
	WHERE c.box=?1 AND c.instance=?2 AND c.process=?3 AND c.kind='control_ok' AND c.decision='applied'
	AND r.job=?5 AND r.kind='interrupt' AND r.turn<>?4 AND ` + hitTurn + `=?4`

// unconfirmed are the answers in a turn of which the harness said nothing.
const unconfirmed = `SELECT r.hub_id,r.request_key FROM box_requests r INDEXED BY box_question_claim JOIN box_inputs i USING(box,source,request_key)
	WHERE r.box=?1 AND i.instance=?2 AND i.process=?3 AND r.job=?5 AND r.turn=?4 AND r.claimed=1
	AND NOT EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match WHERE e.box=r.box AND e.matched_hub_id=r.hub_id)`

// tellAll gives some messages a new version for what a turn's result says of them:
// the Interrupts that ended this turn in place of the one they name, as only its
// result says that it was interrupted, or the unconfirmed answers.
func tellAll(ctx context.Context, c *sql.Conn, k child, turn, which string) error {
	rows, err := c.QueryContext(ctx, which, k.Box, k.Instance, k.Process, turn, k.Job)
	if err != nil {
		return err
	}
	defer rows.Close()
	var all []input
	for rows.Next() {
		w := input{child: k}
		if err := rows.Scan(&w.HubID, &w.Key); err != nil {
			return err
		}
		all = append(all, w)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, w := range all {
		if err := sendChanged(ctx, c, w, ""); err != nil {
			return err
		}
	}
	return nil
}

// leavePlan adds to an Interrupt of an agent whose plan waits for approval that
// the mode goes back to the one the run was started in. Else the agent would stay
// in plan mode, where it can only plan again, as noclip can't approve a plan yet.
// noclip starts agents in the mode that asks least, so none is wider. In one write
// with the Interrupt no message comes between, and the plan is turned down by then:
// the mode alone would leave it waiting. Whether the harness took it shows in the
// agent's mode. The records keep the answer, which matches no request.
func (w *input) leavePlan(mode string) error {
	if mode == "" {
		return nil
	}
	line, err := claude.ModeLine(claude.LineID(w.Box, w.Source, w.Key+"/mode"), mode)
	w.Body = append(w.Body, line.Bytes...)
	return err
}

// turnEnd is in each frame that ends a turn. Text within a frame has its quotes
// escaped, so it's never taken for this.
var turnEnd = []byte(`"type":"result"`)

// admitAtOnce saves an Interrupt, or the answer a, as refused for good, or with its
// write if the caller holds the agent's write slot. Without the slot, a record
// without a version says that it may go, and nothing is saved.
func (r records) admitAtOnce(ctx context.Context, s boxSend, a *reply, open, slot bool) (w input, out sendRecord, err error) {
	if !s.valid() {
		return w, out, sendError("bad_request")
	}
	send := false
	err = r.db.Tx(ctx, func(c *sql.Conn) error {
		if err := paired(ctx, c, s.Device); err != nil {
			return err
		}
		var found bool
		var err error
		if out, found, err = savedSend(ctx, c, s); err != nil || found {
			out.Again = found
			return err
		}
		k, reason, err := target(ctx, c, s, open)
		if err != nil {
			return err
		}
		w.child, w.request = k, s.request()
		if s.HeldMS > sendMaxHeld {
			reason = "held_too_long"
		}
		if reason == "" && a != nil {
			w.Turn, w.Question, w.inputLine, w.LineBytes = a.turn, a.question, a.line, len(a.line.Body)
			if reason, err = a.check(ctx, c, k); err != nil || reason == "" && !slot {
				return err
			}
			if reason == "" {
				if err := allocate(ctx, c, &w, &send, false, nil, nil); err != nil {
					return err
				}
			}
		} else if reason == "" {
			var ready, ending bool
			var opened int64
			var saved []byte
			now := time.Now() // what was saved later is from before the clock was set back
			if err := c.QueryRowContext(ctx, `SELECT coalesce(d.turn,''),p.startup='ready',`+turnOpened+`,
				EXISTS (SELECT 1 FROM box_requests r JOIN box_sends m USING(box,hub_id) JOIN box_inputs i USING(box,source,request_key)
					WHERE r.box=d.box AND r.job=d.job AND r.kind='interrupt' AND r.turn=d.turn AND i.outcome<>'notWritten'
					AND m.at BETWEEN ?3 AND ?5 AND NOT `+sentReceipts+`&?4),p.adapter_state
				FROM box_drivers d JOIN box_starts s USING(box,job) JOIN box_processes p USING(box,instance,process)
				WHERE d.box=?1 AND d.job=?2`, k.Box, k.Job, now.Add(-interruptAgain).UnixMilli(), saidRefused, now.UnixMilli()).
				Scan(&w.Turn, &ready, &opened, &ending, &saved); err != nil {
				return err
			}
			switch {
			case !ready || ending || w.Turn == "" || s.Turn != turnHandle(k.Job, opened):
				reason = "turn_changed"
			case !slot:
				return nil
			default:
				if w.inputLine, err = interruptLine(k, w.request, false); err != nil {
					return err
				}
				if err := w.leavePlan(claude.LeftForPlan(saved)); err != nil {
					return err
				}
				w.LineBytes = len(w.Body)
				if err := allocate(ctx, c, &w, &send, false, nil, nil); err != nil {
					return err
				}
			}
		}
		out, err = recordSend(ctx, c, s, w.HubID, reason)
		return err
	})
	switch {
	case err == nil:
		return w, out, nil
	case send: // the commit may have gone through
		err = errors.Join(errInputCommit, err)
	}
	return input{}, sendRecord{}, err
}
