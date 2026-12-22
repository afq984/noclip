package boxes

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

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

// Registered, so Close can release neither the socket pin nor its trusted
// root before both stats finish.
func (m *Manager) replaced(r *router) (bool, error) {
	_, done, err := r.begin(m.ctx, false)
	if err != nil {
		return false, err
	}
	defer done()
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
		transport = transport && !errors.Is(err, context.DeadlineExceeded)
		if attempt != 0 || !changed && !transport && !errors.Is(err, io.EOF) && !errors.Is(err, errStale) {
			return b, pass, err
		}
	}
}
