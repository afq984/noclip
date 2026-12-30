package boxes

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/afq984/noclip/internal/box/client"
)

// errNotUp says that a box isn't running, so there is nothing to open.
var errNotUp = errors.New("box isn't running")

// openBox makes one whole attempt at box id: it finds out whether the box still
// runs, settles what was under way, catches up and lets work in. It holds the
// box's lock and queues as a start does, so a Stop cancels it. After an error
// other than errNotUp the caller may try again. A pass with More has output
// waiting to be read.
func (m *Manager) openBox(ctx context.Context, id string, s Setup) (outputPass, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.ctx, cancel)()
	r, done, err := m.acquire(ctx, s, CreateRequest{}, id, func(error) { cancel() })
	if err != nil {
		return outputPass{}, err
	}
	defer done()
	p, now, err := m.attempt(ctx, r, id, s)
	if cut := ctx.Err(); cut != nil && err != nil {
		now, err = nil, errors.Join(cut, err) // whoever cancelled it has the next word
	}
	if now != nil || err == nil { // else there is nothing new to tell
		m.changed(id, now)
	}
	return p, err
}

// foundEnded is what the app is told of box b, whose process has gone, by the
// phase it was in.
func foundEnded(b box) *found {
	switch b.Phase {
	case "starting":
		return boxStartFailed(b)
	case "running":
		return &found{Reason: "exited"}
	}
	return &found{}
}

// openLimit is how long each step of opening or reconnecting a box has.
const openLimit = 30 * time.Second

// openContext limits one step of opening or reconnecting box id. The log says
// when the limit ends it, and only once where one step is within another.
func (m *Manager) openContext(parent context.Context, id string) (context.Context, context.CancelFunc) {
	limit := cmp.Or(m.openLimit, openLimit)
	ctx, cancel := context.WithTimeout(parent, limit)
	return ctx, func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
			log.Printf("box %s: opening or reconnecting it ran into the %v limit and was given up", id, limit)
		}
		cancel()
	}
}

// attempt also returns what the app is told. It never starts or stops a unit.
func (m *Manager) attempt(ctx context.Context, r records, id string, s Setup) (p outputPass, now *found, err error) {
	contact, stop := m.openContext(ctx, id)
	defer stop()
	b, err := r.load(contact, id)
	if err != nil {
		return p, nil, err
	}
	now = &found{Reason: "check_failed"}
	switch b.Phase {
	case "starting", "running":
	case "stopping":
		now.Reason = "stop_unconfirmed"
	case "stopped":
		// systemd can take a start just after a Stop.
		unit, err := s.Unit(contact, id, "show")
		if unit != "" {
			return p, &found{Reason: "unit_active"}, errNotStopped
		}
		if now = nil; err == nil && m.last(id, "unit_active") {
			now = &found{}
		}
		return p, now, cmp.Or(err, errNotUp)
	default:
		return p, nil, errNotUp
	}
	// Its socket isn't one that this hub can reach. A box's unit isn't one it can
	// ask for either. The host's is: proven gone, the host is ended as after any
	// reboot, so that its agents can be resumed.
	if b.RuntimeDir != m.runtime {
		if !s.Unboxed {
			return p, now, errStale
		}
		if err := hostGone(contact, s, b); err != nil {
			return p, now, fmt.Errorf("its folders changed: %w", err)
		}
		if err := m.finishUnit(contact, r, b, s, false); err != nil {
			return p, now, err
		}
		return p, foundEnded(b), errNotUp
	}
	// A box whose settings can't be read is left alone: it may still run.
	if _, err = r.settings(contact, id, b.Desired); err != nil {
		return p, nil, err // it already reads closed
	}
	want, err := r.settings(contact, id, b.Launch)
	if err != nil {
		return p, now, err
	}
	unit, err := s.Unit(contact, id, "show")
	if err == nil && unit != "" && b.Phase == "stopping" {
		err = errNotStopped
	}
	if err != nil {
		return p, now, err
	}
	if unit != "" { // before the list is told of the box again
		m.invocations.Store(id, unit)
	}
	// A call still under way on the old router could wait for this attempt.
	m.drop(id)
	m.changed(id, nil) // it takes no work until it opens again
	exited := unit == ""
	for !exited {
		if exited, err = m.handshake(contact, r, b, s, want, unit); exited || err == nil {
			break
		}
		if _, other := errors.AsType[*client.InstanceError](err); other {
			// The box was replaced within its unit. Take the new one if it's empty.
			err = cmp.Or(r.retire(contact, m, b, "replacement", true), errStale)
		}
		if _, old := errors.AsType[*client.VersionError](err); old {
			now.Reason = "incompatible"
		}
		if err == errStale {
			b, err = r.load(contact, id)
		}
		if err != nil {
			return p, now, err
		}
	}
	if exited {
		if err := m.finishUnit(contact, r, b, s, false); err != nil {
			return p, now, err
		}
		return p, foundEnded(b), errNotUp
	}
	// An agent that ended during the last look only needs another one.
	for again := true; ; again = false {
		if b, err = r.load(ctx, id); err == nil {
			b, p, err = r.reconnect(ctx, m, b)
		}
		if err == nil {
			b, p, err = r.reopen(ctx, m, b, p)
		}
		if err == nil {
			// The box's mounts stay, but what they mustn't reach may not.
			if reason, unsafe := s.check(id, unit); unsafe != nil {
				log.Printf("box %s: %v", id, unsafe)
				return p, &found{Reason: reason}, nil
			}
			return p, &found{}, nil
		}
		if !again || !errors.Is(err, errStale) || ctx.Err() != nil {
			return p, r.finding(ctx, p, err), err
		}
	}
}

// finding is the app's reason for a box that answered but stayed closed. An agent
// is named if its records don't agree, or a call or its output is stuck. Any
// other fault is the box's or the database's.
func (r records) finding(ctx context.Context, p outputPass, err error) *found {
	e, refused := errors.AsType[*notOpen](err)
	late := errors.Is(err, context.DeadlineExceeded)
	if !refused && late {
		return &found{} // still catching up, and what it read is saved
	} else if !refused {
		return &found{Reason: "check_failed"}
	}
	r.db.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT agent FROM box_starts WHERE box=? AND job=?`, e.Box, e.Job).Scan(&e.Agent)
	if p.blocked {
		return &found{Reason: "stalled", Agent: e.Agent}
	} else if late || errors.Is(err, errStale) || errors.Is(err, sql.ErrNoRows) {
		return &found{Reason: "recovery_failed", Agent: e.Agent}
	}
	return &found{Reason: "check_failed"} // e still names the agent in the log
}
