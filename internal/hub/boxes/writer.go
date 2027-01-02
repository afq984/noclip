package boxes

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
)

var errInputCommit = errors.New("box input reservation commit failed")
var errHelperWaiting = errors.New("waiting for helper exit or output")

type inputSlot struct {
	turn, changed chan struct{}
	tickets       []*input
	active        *input
}

// Each call's private input is its ticket. Recovery takes the turn directly.
// Wake all waiters on a handoff so even a later retry sees a saved result.
func (r *router) inputSlot(slots map[int]*inputSlot, ticket *input) (*inputSlot, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := slots[ticket.Process]
	if s == nil {
		s = &inputSlot{turn: make(chan struct{}, 1), changed: make(chan struct{})}
		slots[ticket.Process] = s
	}
	at := len(s.tickets)
	if ticket.Kind == "interrupt" || ticket.Kind == "answer" {
		for i, w := range s.tickets {
			if w != s.active && w.State == "held" {
				at = i
				break
			}
		}
	}
	s.tickets = slices.Insert(s.tickets, at, ticket)
	return s, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		i := slices.Index(s.tickets, ticket)
		if s.active == ticket {
			s.active = nil
		}
		s.tickets = slices.Delete(s.tickets, i, i+1)
		if len(s.tickets) == 0 {
			delete(slots, ticket.Process)
		} else if i == 0 {
			close(s.changed)
			s.changed = make(chan struct{})
		}
	}
}

func (r *router) writeInput(ctx context.Context, k child, q request, data []byte) (input, error) {
	var login []byte
	if q.Kind == "login" {
		login, data = data, nil
	}
	w, err := rawInput(k, q, data, false)
	if err != nil {
		return input{}, err
	}
	return r.issueInput(ctx, w, login, func(ctx context.Context, db records) (input, bool, error) {
		return db.recordInput(ctx, w, false)
	})
}

func (r *router) inputTurn(ctx context.Context, slot *inputSlot, w *input) (context.Context, func(), input, error) {
	if w.Box != r.local.id {
		return nil, nil, input{}, errStale
	}
	var saved input
	ctx, done, err := r.admitTurn(ctx, slot, w, func(call context.Context) error {
		var err error
		saved, err = loadInput(call, r.local.db.DB, w.child, w.request)
		if err == nil && (!bytes.Equal(saved.digest, w.digest) ||
			w.HubID != 0 && (w.HubID != saved.HubID || w.LineID != saved.LineID)) {
			return errStale
		}
		if err == nil && w.HubID != 0 && saved.State == "held" {
			return sql.ErrNoRows
		}
		return err
	})
	if err != nil {
		return nil, nil, input{}, err
	}
	return ctx, done, saved, nil
}

// Only the allocator can authorize a write. It must recheck the request
// under the slot. A dispatcher names the hold it wants to promote.
func (r *router) issueInput(ctx context.Context, w input, login []byte, save func(context.Context, records) (input, bool, error)) (input, error) {
	slot, release := r.inputSlot(r.writers, &w)
	defer release()
	ctx, done, saved, err := r.inputTurn(ctx, slot, &w)
	if done == nil {
		return saved, err
	}
	defer done()
	if _, step := startSteps[w.Kind]; step {
		call, sent, err := r.whole(ctx)
		if err != nil {
			return input{}, err
		}
		defer sent()
		ctx = call
	}
	s, send, err := save(ctx, records{r.local.db})
	if errors.Is(err, errInputCommit) {
		r.pause()
	}
	if err != nil || !send {
		return s, err
	}
	return r.writeSaved(ctx, w, s, login, nil)
}

// issueAlone issues a write that goes on by itself: cut off once it's saved, it would
// close the box. What stands in its way for longer than interruptWait cancels it,
// until save calls begin.
func (r *router) issueAlone(w input, save func(ctx context.Context, db records, begin func() error) (input, bool, error)) (input, error) {
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	late := time.AfterFunc(interruptWait, cancel)
	return r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
		return save(ctx, db, func() error {
			if !late.Stop() {
				return context.Canceled
			}
			return nil
		})
	})
}

// box bounds the write alone, not the saving of what came of it.
func (r *router) writeSaved(ctx context.Context, w, s input, login []byte, box *boxTime) (input, error) {
	if s.child != w.child || s.request != w.request {
		r.pause()
		return input{}, errStale
	}
	data := s.Body
	if s.Kind == "login" {
		data = login
	}
	if s.Kind == "interrupt" && r.turnOver(ctx, s) {
		if err := (records{r.local.db}).dropInterrupt(ctx, s); err != nil {
			r.pause() // the box is asked about it, and never got it
			return s, err
		}
		s.Outcome, s.Body = client.NotWritten, nil
		return s, nil
	}
	call, done := box.call(ctx)
	out, err := r.client.Write(call, s.Process, s.InputID, data)
	done()
	return r.finishInput(ctx, s, out, err)
}

// Query one saved ID, including after cancellation before the first dial.
func (r *router) recoverInput(ctx context.Context, w input) error {
	return r.queryInput(ctx, w, r.client.Query)
}

func (r *router) queryInput(ctx context.Context, w input, query func(context.Context, int, uint64) (client.Outcome, error)) error {
	slot, release := r.inputSlot(r.writers, &w)
	defer release()
	ctx, done, err := r.turn(ctx, slot.turn, true)
	if err != nil {
		return err
	}
	defer done()
	if w.Box != r.local.id || w.Instance != r.client.Instance() || w.InputID == 0 {
		return errStale
	}
	s, err := scanInput(r.local.db.DB.QueryRowContext(ctx, selectInput+`
		JOIN box_instances b ON b.box=s.box AND b.instance=s.instance JOIN boxes ON boxes.id=s.box
		WHERE r.box=? AND r.hub_id=? AND i.input_id=? AND b.retired_at IS NULL AND boxes.runtime_dir=?`,
		w.Box, w.HubID, w.InputID, r.local.runtime))
	if err != nil {
		return err
	}
	if s.child != w.child || s.request != w.request {
		return errStale
	}
	if s.Outcome != "pending" {
		return nil
	}
	out, err := query(ctx, s.Process, s.InputID)
	if err == client.ErrPending {
		return nil
	}
	_, err = r.finishInput(ctx, s, out, err)
	return err
}

// A pipe outcome outranks a diagnostic. Only a refused write proves
// nothing was written. A refused query leaves the original ID open.
func (r *router) finishInput(ctx context.Context, w input, out client.Outcome, err error) (input, error) {
	reply, ok := errors.AsType[*client.ReplyError](err)
	missing := out == "" && ok && reply.Message == "unknown process"
	if out == "" && ok {
		if reply.Op == "write" {
			out = client.NotWritten
		} else if missing {
			out = client.Unknown
		}
	}
	if out == "" {
		r.pause()
		if ok || errors.Is(err, client.ErrProtocol) || w.Kind == "login" {
			err = errors.New("unresolved box input")
		}
		return w, err
	}
	if err := (records{r.local.db}).finishInput(ctx, w, out, missing, err != nil); err != nil {
		r.pause()
		return w, err
	}
	w.Outcome, w.Body = out, nil
	return w, nil
}

// cleanHelper takes one step for an abandoned or finished helper. The
// caller retries on progress or a watch change. Never log helper output.
func (r *router) cleanHelper(ctx context.Context, k child, box *boxTime) error {
	return r.finishHelper(ctx, k, false, box)
}

func (r *router) finishHelper(ctx context.Context, k child, recovery bool, box *boxTime) (err error) {
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return err
	}
	defer done()
	if k.Box != r.local.id || k.Instance != r.client.Instance() {
		return errStale
	}
	unlock, err := r.readTurn(ctx, k.Process)
	if err != nil {
		return err
	}
	defer unlock()
	var signalErr error
	defer func() {
		if err != nil && (err != errHelperWaiting || signalErr != nil) && !errors.Is(err, sql.ErrNoRows) {
			r.pause()
			err = errors.New("box helper cleanup incomplete")
		}
	}()
	db := r.local.db.DB
	const target = ` WHERE box=?1 AND instance=?2 AND process=?3`
	var state string
	var scanOrRead bool // "transcript" is an older hub's read of a session's file
	err = db.QueryRowContext(ctx, `UPDATE box_processes SET input_state=CASE WHEN input_state='open' THEN 'closing' ELSE input_state END`+target+`
		AND EXISTS (SELECT 1`+processBinding+` AND s.agent IS NULL AND s.kind<>'agent')
		RETURNING forget_state,(SELECT source='hub' AND harness='claude' AND kind IN ('registry','transcript')
		FROM box_starts`+target+`)`, k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime).Scan(&state, &scanOrRead)
	if err != nil || state == "forgotten" {
		return err
	}
	if state == "kept" {
		if recovery && scanOrRead {
			// The old runner and its timer are gone. The group may
			// already be gone too. Only EOF and exit permit Forget.
			call, done := box.call(ctx)
			signalErr = r.client.Signal(call, k.Process, syscall.SIGKILL, true)
			done()
		}
		// Close independently of the slot to interrupt a blocked writer.
		call, done := box.call(ctx)
		err := r.client.CloseInput(call, k.Process)
		done()
		if err != nil {
			return err
		}
		if err := db.QueryRowContext(ctx, `UPDATE box_processes SET input_state='closed'`+target+`
			AND forget_state='kept' RETURNING forget_state`, k.Box, k.Instance, k.Process).Scan(&state); err != nil {
			return err
		}
		w, err := scanInput(db.QueryRowContext(ctx, selectInput+` WHERE r.box=? AND r.job=? AND i.outcome='pending'`, k.Box, k.Job))
		if err == nil {
			query := func(ctx context.Context, process int, id uint64) (client.Outcome, error) {
				call, done := box.call(ctx)
				defer done()
				return r.client.Query(call, process, id)
			}
			if err := r.queryInput(ctx, w, query); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := r.drainHelper(ctx, k, box, nil); err != nil {
			return err
		}
		call, done = box.call(ctx)
		p, err := r.helperExit(call, k)
		done()
		if err != nil {
			return err
		}
		if err := r.local.saveExit(ctx, k, p, true); err != nil {
			return err
		}
	}
	call, done := box.call(ctx)
	err = r.forget(call, k)
	done()
	if err != nil {
		return err
	}
	return db.QueryRowContext(ctx, `UPDATE box_processes SET forget_state='forgotten'`+target+`
		AND forget_state='pending' RETURNING forget_state`, k.Box, k.Instance, k.Process).Scan(&state)
}

// helperExit reads a helper's exit without recording it. Only cleanHelper
// records one, through saveExit.
func (r *router) helperExit(ctx context.Context, k child) (wire.Process, error) {
	list, err := r.client.Watch(ctx, 0, 0)
	if err != nil {
		return wire.Process{}, err
	}
	i := slices.IndexFunc(list.Processes, func(p wire.Process) bool { return p.Number == k.Process && (p.Exit != nil || p.ExitUnknown) })
	if i < 0 {
		return wire.Process{}, errHelperWaiting
	}
	return list.Processes[i], nil
}

// drainHelper gives take each piece of stdout with its offset, then saves
// both positions. Only the next read lets the box drop those bytes.
func (r *router) drainHelper(ctx context.Context, k child, box *boxTime, take func(at int64, data []byte) error) error {
	db := records{r.local.db}
	for {
		p, err := position(ctx, db.db.DB, k)
		if err != nil {
			return err
		}
		call, done := box.call(ctx)
		out, err := r.client.Read(call, k.Process, "stdout", p.Stdout, p.Stdout)
		done()
		if err != nil {
			return err
		}
		call, done = box.call(ctx)
		stderr, err := r.client.Read(call, k.Process, "stderr", p.Stderr, p.Stderr)
		done()
		if err != nil {
			return err
		}
		if len(out.Data)+len(stderr.Data) == 0 {
			if out.EOF && stderr.EOF {
				return nil
			}
			return errHelperWaiting
		}
		if take != nil {
			if err := take(p.Stdout, out.Data); err != nil {
				return err
			}
		}
		if err := db.observe(ctx, k, p, prefix{Bytes: out.Data}, prefix{Bytes: stderr.Data}, decoder{}); err != nil {
			return err
		}
	}
}
