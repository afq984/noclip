package boxes

// One supervisor for each box that may run. It opens the box, and opens it again
// after any trouble. None waits for another.

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strings"
	"time"
)

// Supervise starts with the boxes that may run. Call it once the app has been
// told of them. After that, each Start or Stop wakes its box's supervisor.
func (m *Manager) Supervise(ctx context.Context, s Setup) error {
	var ids string // read whole: supervisors need the store's one connection
	err := m.store.DB.QueryRowContext(ctx, `SELECT coalesce(group_concat(id,' '),'') FROM boxes
		WHERE phase IN ('starting','running','stopping')`).Scan(&ids)
	for _, id := range strings.Fields(ids) {
		m.supervise(id, s)
	}
	return err
}

// supervise makes box id's supervisor look at it now, and starts one if there is
// none. It doesn't disturb an open box.
func (m *Manager) supervise(id string, s Setup) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return
	}
	wake := m.wakes[id]
	if wake == nil {
		wake = make(chan struct{}, 1)
		m.wakes[id] = wake
		m.actions.Go(func() { m.keep(id, s, wake) })
		return
	}
	select {
	case wake <- struct{}{}:
	default: // one wake is enough
	}
}

// steady is how long a box has to stay open before its next trouble counts as new.
var steady = time.Minute

// socketFile is how a router dials. The number differs each time.
var socketFile = regexp.MustCompile(`/proc/self/fd/[0-9]+`)

// keep returns once the box doesn't run, or the hub ends. The first retry is
// immediate, and later ones wait longer, up to a minute.
func (m *Manager) keep(id string, s Setup, wake chan struct{}) {
	var delay time.Duration
	var said string
	for {
		p, err := m.openBox(m.ctx, id, s)
		if errors.Is(err, errNotUp) && m.leave(id, wake) {
			return
		}
		if err == nil {
			opened := time.Now()
			err = p.owner.follow(wake)
			m.changed(id, nil) // it's closed now
			if time.Since(opened) >= steady {
				delay, said = 0, ""
			}
		}
		if m.ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, errNotUp) && !errors.Is(err, context.Canceled) {
			why := err.Error()
			if e, ok := errors.AsType[*notOpen](err); ok {
				why += ": " + e.cause.Error()
			}
			why = socketFile.ReplaceAllString(why, "its socket")
			if why != said {
				log.Printf("box %s is closed for now: %.300q", id, why) // the box may have written some of it
			}
			said = why
		}
		select {
		case <-m.ctx.Done():
			return
		case <-wake:
			delay = 0
		case <-time.After(delay):
			delay = min(max(2*delay, time.Second), time.Minute)
		}
	}
}

// leave ends a supervisor, unless a wake came since it looked. Both hold the
// same mutex, so no Start is missed.
func (m *Manager) leave(id string, wake chan struct{}) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(wake) == 0 {
		delete(m.wakes, id)
	}
	return m.wakes[id] == nil
}

// follow returns when an open box has closed, with the reason if the box stopped
// answering. For now it only asks the box each second, and reads no agent.
func (r *router) follow(wake chan struct{}) error {
	for {
		select {
		case <-r.ctx.Done():
			return nil
		case <-wake:
		case <-time.After(time.Second):
		}
		r.mu.Lock()
		closed := r.recovering != nil
		r.mu.Unlock()
		if closed {
			return nil
		}
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		_, err := r.watch(ctx, 0, 0)
		cancel()
		if err != nil && r.ctx.Err() == nil {
			r.pause()
			return err
		}
	}
}
