package boxes

// An Interrupt from the app ends the turn it names and leaves the agent running.
// Claude Code ends whatever turn is open when it reads the line, so the hub sends
// it only while the named turn is open in all that the agent has written by then.
// The turn can still end in the milliseconds that the line takes, and a prompt that
// waits in Claude Code start. Codex's line names the turn, and ends no other.
// Antigravity's names none and gets no answer: the turn's result says what became
// of it, and unless that is "cancelled", the agent gets no more prompts.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// interruptWait is how long an Interrupt waits for another write, and for the hub
// to read the end of a turn. An answer waits as long for another write, and so does
// a request about the models.
const interruptWait = 2 * time.Second

// interruptRead is how long it waits, of that, for the hub to read all but the end
// of a turn.
const interruptRead = 300 * time.Millisecond

// interruptNamed is how long it waits, of that, for the harness to name what the Interrupt has to.
const interruptNamed = time.Second

// interruptAgain is how long another Interrupt of the same turn is refused after
// one that Claude Code took. The turn is ending, so it could only end the next.
// Antigravity gets no second one for a turn, however long that goes on.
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
		answered := false
		_, err := r.issueAlone(input{child: w.child, request: w.request}, func(ctx context.Context, db records, begin func() error) (input, bool, error) {
			if a == nil { // an answer that comes after its turn's end does nothing
				done, err := r.readUp(ctx, w.child)
				if err != nil {
					return input{}, false, err
				}
				defer done()
			}
			if err := begin(); err != nil {
				return input{}, false, err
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
			_, out, err := db.admitAtOnce(r.ctx, s, a, true, false)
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
	began := time.Now()
	enough := began.Add(interruptRead)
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
		if !ended && time.Since(began) < interruptNamed {
			told, err := r.named(ctx, k)
			if err != nil {
				done()
				return nil, err
			}
			ended = !told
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

// named says whether the harness has said by which name its open turn can be interrupted.
func (r *router) named(ctx context.Context, k child) (told bool, err error) {
	var harness, turn string
	var state []byte
	err = r.local.db.DB.QueryRowContext(ctx, `SELECT s.harness,coalesce(d.turn,''),p.adapter_state FROM box_starts s
		JOIN box_drivers d USING(box,job) JOIN box_processes p USING(box,instance,process) WHERE s.box=? AND s.job=?`, k.Box, k.Job).Scan(&harness, &turn, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	told = true
	if inner := codecs[harness].inner; inner != nil {
		_, told = inner(state, turn)
	}
	return told, nil
}

// unread looks at what the agent has written and the hub hasn't read: whether a
// turn ended in it, and whether that is all of it, up to the end of a frame.
func (r *router) unread(ctx context.Context, k child, enough time.Time) (ended, whole bool, err error) {
	in, err := r.local.outputStart(ctx, k)
	if errors.Is(err, sql.ErrNoRows) {
		return false, true, nil // the agent is gone, which the records say
	}
	if err != nil {
		return false, false, err
	}
	turnEnd := []byte(codecs[in.Harness].turnEnd)
	for saved, at := in.Checkpoint.Stdout, in.Checkpoint.Stdout; ; {
		out, err := r.client.Read(ctx, k.Process, "stdout", at, saved)
		if err != nil {
			return false, false, err
		}
		in.Stdout = append(in.Stdout, out.Data...)
		at += int64(len(out.Data))
		var ended bool
		if len(turnEnd) == 0 {
			ended = r.endsTurn(ctx, k, &in)
		} else {
			ended = bytes.Contains(in.Stdout, turnEnd)
			in.Stdout = in.Stdout[max(0, len(in.Stdout)-len(turnEnd)):] // it may be cut in two
		}
		switch {
		case ended:
			return true, false, nil
		case len(out.Data) < 64<<10: // all there was
			return false, len(in.Stdout) == 0 || in.Stdout[len(in.Stdout)-1] == '\n', nil
		case time.Now().After(enough):
			return false, false, nil
		}
	}
}

// endsTurn decodes the whole frames of in, keeps what is left, and says whether one of them ended
// a turn. It says so in doubt too. The end of a turn is one frame, so the checkpoint can stay.
func (r *router) endsTurn(ctx context.Context, k child, in *adapter.Input) bool {
	d, err := codecs[in.Harness].decode(*in)
	if err != nil || len(d.Faults) > 0 {
		return true
	}
	in.Stdout = in.Stdout[d.Stdout:]
	return slices.ContainsFunc(d.Observations, func(o adapter.Observation) bool {
		if o.Kind != "result" {
			return o.Kind == "fault"
		}
		if earlier := codecs[in.Harness].superseded; earlier != nil {
			older, err := earlier(ctx, r.local.db.DB, k, o.Turn)
			return err != nil || !older
		}
		return true
	})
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

// cancels are the Interrupts answered by the result of a turn.
const cancels = `SELECT r.hub_id,r.request_key FROM box_requests r INDEXED BY box_request_job JOIN box_inputs i USING(box,source,request_key)
	WHERE r.box=?1 AND i.instance=?2 AND i.process=?3 AND r.job=?5 AND r.turn=?4 AND r.kind='interrupt'`

// lateCancelled is the fault of an agent that crossedCancel suspended. Its output is whole.
const lateCancelled = "late_cancel"

// crossedCancel suspends an agent if its turn ended by itself while an Interrupt of
// it was written. A cancel names no turn, so this one could still end a later one.
func crossedCancel(ctx context.Context, c *sql.Conn, k child, turn string) error {
	var at int64
	err := c.QueryRowContext(ctx, `SELECT t.end_offset FROM box_events t INDEXED BY box_event_turn
		WHERE t.box=?1 AND t.instance=?2 AND t.process=?3 AND t.turn=?4 AND t.kind='result' AND t.decision='applied'
		AND CAST(t.payload AS TEXT)->>'stopReason' IS NOT 'cancelled' AND EXISTS (`+cancels+` AND i.outcome='written')
		AND EXISTS (SELECT 1 FROM box_starts s WHERE s.box=?1 AND s.job=?5 AND s.harness `+inSingleCancel+`)`,
		k.Box, k.Instance, k.Process, turn, k.Job).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return saveRange(ctx, c, k, "fault", streamRange{Stream: "stdout", Start: at, End: &at, Code: lateCancelled})
}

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
			var harness, session string
			var state []byte
			now := time.Now() // what was saved later is from before the clock was set back
			if err := c.QueryRowContext(ctx, `SELECT coalesce(d.turn,''),p.startup='ready',s.harness,coalesce(s.session,''),p.adapter_state,`+turnOpened+`,
				EXISTS (SELECT 1 FROM box_requests r JOIN box_sends m USING(box,hub_id) JOIN box_inputs i USING(box,source,request_key)
					WHERE r.box=d.box AND r.job=d.job AND r.kind='interrupt' AND r.turn=d.turn AND i.outcome<>'notWritten'
					AND (m.at BETWEEN ?3 AND ?5 OR s.harness `+inSingleCancel+`) AND NOT `+sentReceipts+`&?4)
				FROM box_drivers d JOIN box_starts s USING(box,job) JOIN box_processes p USING(box,instance,process)
				WHERE d.box=?1 AND d.job=?2`, k.Box, k.Job, now.Add(-interruptAgain).UnixMilli(), saidRefused, now.UnixMilli()).
				Scan(&w.Turn, &ready, &harness, &session, &state, &opened, &ending); err != nil {
				return err
			}
			switch {
			case codecs[harness].interrupt == nil:
				reason = "not_supported"
			case !ready || ending || w.Turn == "" || s.Turn != turnHandle(k.Job, opened):
				reason = "turn_changed"
			case !slot:
				return nil
			default:
				names := w.Turn
				if inner := codecs[harness].inner; inner != nil {
					told := false
					if names, told = inner(state, names); !told {
						return sendError("busy")
					}
				}
				w.inputLine, err = codecs[harness].interrupt(w, session, names)
				if err != nil {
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
