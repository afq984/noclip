package boxes

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/client"
)

// Bar new work before releasing an unsettled slot. Only full recovery
// can reopen admission, even if a later query settles this start.
func (r *router) pause() ([]chan struct{}, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	if r.recovering == nil {
		r.recovering = make(chan struct{})
		r.prior = slices.Collect(maps.Keys(r.active))
		if r.shut != nil {
			r.shut()
		}
	}
	return r.prior, r.epoch
}

// Agents, helpers and recovery share the slot through the outcome commit.
func (r *router) startTurn(ctx context.Context, recovery bool) (context.Context, func(), error) {
	return r.turn(ctx, r.startSlot, recovery)
}

func (r *router) turn(ctx context.Context, slot chan struct{}, recovery bool) (context.Context, func(), error) {
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-r.ctx.Done():
		return nil, nil, errStale
	}
	call, done, err := r.begin(ctx, !recovery)
	if err != nil {
		<-slot
		return nil, nil, err
	}
	return call, func() {
		<-slot
		done()
	}, nil
}

// A nil release means the lookup found a saved operation or failed.
// Only a fresh request takes the slot. Recheck it again at allocation.
func (r *router) admitTurn(ctx context.Context, slot *inputSlot, ticket *input, prior func(context.Context) error) (context.Context, func(), error) {
	for {
		// Snapshot admission before reading. If it closes during the
		// lookup or slot wait, begin sends us back to read the key again.
		r.mu.Lock()
		wait := r.recovering
		if ticket != nil && slot.tickets[0] != ticket {
			wait = slot.changed
		}
		r.mu.Unlock()
		call, done, err := r.begin(ctx, false)
		if err != nil {
			return nil, nil, err
		}
		err = prior(call)
		done()
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
		if wait != nil {
			// Leave the slot free for recovery. Recheck the key on wake.
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-r.ctx.Done():
				return nil, nil, errStale
			}
		}
		if slot == nil {
			// A holder scan may need the start slot itself.
			call, done, err = r.begin(ctx, true)
		} else {
			call, done, err = r.turn(ctx, slot.turn, false)
		}
		if err == errStale && r.ctx.Err() == nil {
			continue
		}
		// An Interrupt can pass a held prompt during its lookup.
		if err == nil && ticket != nil {
			r.mu.Lock()
			if slot.tickets[0] != ticket {
				r.mu.Unlock()
				done()
				continue
			}
			slot.active = ticket
			r.mu.Unlock()
		}
		return call, done, err
	}
}

// atStartSaved is where a test holds a start that is saved and not yet asked of the box.
var atStartSaved = func(startIntent) {}

// describe fills in what the start-up text says of the box, which isn't saved with a start.
func (r *router) describe(ctx context.Context, s *start) error {
	db := records{r.local.db}
	b, err := db.load(ctx, r.local.id)
	if err != nil {
		return err
	}
	settings, err := db.settings(ctx, b.ID, b.Launch)
	if err != nil {
		return err
	}
	s.has = strings.Join(settings.Harnesses, " ")
	if r.invocations != nil { // a test's router may have none
		invocation, _ := r.invocations.Load(b.ID)
		known, _ := invocation.(string)
		s.mounts = bindLine(r.local.runtime, b.ID, known)
	}
	return nil
}

// prepare resolves only a fresh proposal and builds its command. It must
// not issue a helper, which needs this same slot. A nil error returns a
// durable record. Its outcome, including pending on retry, describes the job.
func (r *router) issueStart(ctx context.Context, intent startIntent, prepare func(*start) (client.Command, error)) (start, error) {
	db := records{r.local.db}
	var saved start
	ctx, done, err := r.admitTurn(ctx, &inputSlot{turn: r.startSlot}, nil, func(call context.Context) error {
		var err error
		saved, err = db.savedStart(call, r.local.id, intent)
		return err
	})
	if done == nil {
		return saved, err
	}
	defer done()
	// Recovery may have barred admission while we held the slot.
	// Wake retries to find this job without admitting fresh work.
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.recovering != nil {
			close(r.recovering)
			r.recovering = make(chan struct{})
		}
	}()
	b := box{ID: r.local.id, Instance: r.client.Instance()}
	s, err := db.planStart(ctx, b, intent)
	if err != nil || s.Outcome != "" {
		return s, err
	}
	if err := r.describe(ctx, &s); err != nil {
		return start{}, err
	}
	key, revision := s.startKey, s.Revision
	cmd, err := prepare(&s)
	if err != nil {
		return start{}, err
	}
	s.mounts, s.has = "", ""
	if s.startKey != key || s.Revision != revision || s.startIntent != intent || s.Outcome != "" || s.Process != 0 {
		return start{}, errStale
	}
	if err := ctx.Err(); err != nil {
		return start{}, err
	}
	var saveErr error
	n, err := r.client.Start(ctx, s.ID, cmd, func(p client.Pending) error {
		saveErr = db.saveStart(ctx, s, p)
		if saveErr == nil {
			s.Outcome = "pending"
			atStartSaved(s.startIntent)
		}
		return saveErr
	})
	if saveErr != nil {
		if errors.Is(saveErr, errStartCommit) {
			r.pause()
		}
		return start{}, saveErr
	}
	if s.Outcome == "" {
		// No reservation to settle. Even a caller's deadline during
		// dial or handshake closes admission until recovery (9a/9b).
		r.pause()
		return start{}, err
	}
	return r.finishStart(ctx, s, n, err)
}

// Make one recovery attempt under the caller's deadline. A cancelled
// first QueryStart need not have installed a barrier in the client.
func (r *router) recoverStart(ctx context.Context) error {
	r.pause()
	return r.queryStart(ctx)
}

func (r *router) queryStart(ctx context.Context) error {
	ctx, done, err := r.startTurn(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	db := records{r.local.db}
	b, err := db.load(ctx, r.local.id)
	if err != nil {
		return err
	}
	if b.RuntimeDir != r.local.runtime || b.Instance == "" || b.Instance != r.client.Instance() {
		return errStale
	}
	s, err := db.pendingStart(ctx, b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	n, err := r.client.QueryStart(ctx, s.Pending)
	_, err = r.finishStart(ctx, s, n, err)
	return err
}

func (r *router) finishStart(ctx context.Context, s start, n int, err error) (start, error) {
	var outcome string
	var lost *client.LostStartError
	switch {
	case err == nil:
		outcome = "started"
	case errors.As(err, &lost):
		// The cause describes the failed query, never the start.
	case errors.Is(err, client.ErrStartUnknown):
		outcome = "unknown"
	case errors.Is(err, client.ErrNotStarted):
		outcome = "notStarted"
		// A failed first write can prove nothing left the client and
		// still require reconnecting before the next operation.
		if _, disconnected := errors.AsType[net.Error](err); disconnected {
			r.pause()
		}
	}
	if outcome == "" {
		r.pause()
		if _, ok := errors.AsType[*client.ReplyError](err); ok {
			err = errors.New("box refused start query")
			if lost != nil {
				err = &client.LostStartError{Pending: s.Pending, Err: err}
			}
		}
		return s, err
	}
	if err := (records{r.local.db}).settleStart(ctx, s.startKey, outcome, n); err != nil {
		r.pause()
		return s, err
	}
	s.Outcome, s.Process = outcome, n
	return s, nil
}
