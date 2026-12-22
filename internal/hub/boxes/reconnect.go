package boxes

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Enumerate only keys here. The lifecycle owner gets each result as it
// arrives, including interrupted launches and damaged records. It owns
// the store through the last callback and serializes retries per box.
func (db records) recoverBoxes(ctx context.Context, m *Manager, report func(string, box, outputPass, error)) error {
	rows, err := db.db.DB.QueryContext(ctx, "SELECT id FROM boxes")
	if err != nil {
		return err
	}
	var group sync.WaitGroup
	defer group.Wait()
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		group.Go(func() {
			b, err := db.load(ctx, id)
			var pass outputPass
			if err == nil && b.Phase == "running" {
				b, pass, err = db.reconnect(ctx, m, b)
			}
			report(id, b, pass, err)
		})
	}
	return rows.Err()
}

// A label or desired settings change can race a confirmed observation.
// Retry it only against the very same launch, including its retirement count.
func (db records) refresh(ctx context.Context, old box) (box, error) {
	b, err := db.load(ctx, old.ID)
	if err == nil && (b.Phase != old.Phase || b.Launch != old.Launch || b.Instance != old.Instance ||
		b.retired != old.retired || b.RuntimeDir != old.RuntimeDir) {
		err = errStale
	}
	return b, err
}

// The caller holds a registration on r until both stats finish. Close
// cannot release either the socket pin or its trusted root in that time.
func (m *Manager) replaced(r *router) (bool, error) {
	fd, err := m.socket(r.local.id)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	var a, b unix.Stat_t
	if err := errors.Join(unix.Fstat(r.socket, &a), unix.Fstat(fd, &b)); err != nil {
		return false, err
	}
	return a.Dev != b.Dev || a.Ino != b.Ino, nil
}

// Start after detach of any serving router. Retry a broken connection
// or stale snapshot once here. Further attempts belong to the owner.
// A different socket proves nothing about the instance or its claims.
func (db records) reconnect(ctx context.Context, m *Manager, b box) (box, outputPass, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for attempt := 0; ; attempt++ {
		current, err := db.refresh(ctx, b)
		if err != nil || current.Phase != "running" || current.RuntimeDir != m.runtime {
			return current, outputPass{}, cmp.Or(err, errStale)
		}
		b = current
		r, err := m.router(ctx, b.ID)
		if err != nil || r.local.db != db.db {
			return b, outputPass{}, cmp.Or(err, errStale)
		}
		prior, epoch := r.pause()
		call, done, err := r.begin(ctx, false)
		if err != nil {
			return b, outputPass{}, err
		}
		for _, finished := range prior {
			select {
			case <-finished:
			case <-call.Done():
				done()
				return b, outputPass{}, call.Err()
			}
		}
		// A prior admission check may have found a moved but still
		// responsive socket. Never retry against the old listener.
		if changed, _ := m.replaced(r); changed {
			done()
			m.detach(r)
			if attempt != 0 {
				return b, outputPass{}, errStale
			}
			continue
		}
		pass, err := r.reconcile(call, b)
		if err == nil {
			current, err = db.refresh(call, b)
		}
		if err := errors.Join(call.Err(), r.ctx.Err()); err != nil {
			done()
			return b, outputPass{}, err
		}
		changed, walk := m.replaced(r)
		done()
		if walk != nil {
			return b, pass, errors.Join(err, walk)
		}
		if changed {
			m.detach(r)
			err = errStale
		} else if err == nil {
			pass.epoch = epoch
			return current, pass, nil
		}
		_, transport := errors.AsType[net.Error](err)
		if attempt != 0 || !changed && !transport && !errors.Is(err, io.EOF) && !errors.Is(err, errStale) {
			return b, pass, err
		}
	}
}
