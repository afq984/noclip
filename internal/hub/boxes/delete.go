package boxes

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// Delete takes the same turn as Stop. The worker owns it until cleanup or
// failure, even after the requesting device disconnects.
func (m *Manager) Delete(id string, s Setup, leave bool) error {
	if !disposable.MatchString(id) || s.Unboxed || s.NoBoxes {
		return errStale
	}
	r, done, err := m.acquire(m.ctx, s, CreateRequest{}, id, nil)
	if errors.Is(err, sql.ErrNoRows) {
		// A previous Delete finished while this request waited its turn.
		return nil
	}
	if err != nil {
		return err
	}
	b, err := r.load(m.ctx, id)
	if err == nil && leave && (b.Phase != "deleting" || !m.last(id, "delete_files")) {
		err = errStale
	}
	if err == nil && b.Phase != "deleting" {
		err = r.deleting(m.ctx, b)
		b.Phase = "deleting"
	}
	if err != nil {
		done()
		return err
	}
	m.changed(id, &found{})
	go func() {
		defer done()
		if failure := m.clean(r, b, s, leave); failure != nil {
			m.changed(id, failure)
		} else {
			m.modelsChanged(id)
		}
	}()
	return nil
}

func (m *Manager) clean(r records, b box, s Setup, leave bool) *found {
	id, ctx := b.ID, m.ctx
	left := b.targets()
	fail := func(stage string, err error) *found {
		log.Printf("deleting %s: %v", id, err)
		why := err.Error()
		// openat2 rejects a mounted directory with EXDEV. Unlinking
		// a mounted file fails with EBUSY instead.
		if errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EBUSY) {
			why = "A mount blocks deletion. Unmount it and try again."
		}
		if stage == "delete_records" {
			why = "The hub couldn't update its records. Its log says why."
			if leave {
				stage = "delete_files"
			}
		}
		return &found{Reason: stage, Deletion: &hub.Deletion{Why: why, Left: left}}
	}
	m.drop(id)
	if err := moved(b.roots, roots{s.Home, s.ConfigHome, s.DataHome, s.RuntimeDir, s.Settings.State}, true); err != nil {
		return fail("delete_stop", err)
	}
	if err := r.erase(ctx, b, settingsFile); err != nil {
		return fail("delete_stop", err)
	}
	left = left[1:]
	if err := launch.WriteBindMounts(b.ConfigHome, id, nil); err != nil {
		return fail("delete_stop", err)
	}
	os.Remove(launch.BindReportPath(b.RuntimeDir, id))
	launch.ForgetStart(b.RuntimeDir, id)
	stop, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := m.stopUnit(stop, s, id); err != nil {
		return fail("delete_stop", err)
	}
	s.Unit(stop, id, "reset-failed")
	if !leave {
		for step := savedOutput; step <= dataDir; step++ {
			if err := r.erase(ctx, b, step); err != nil {
				return fail("delete_files", err)
			}
			left = left[1:]
		}
	}
	if s.Drain != nil {
		s.Drain()
	}
	// Two boxes deleted together can share the last two references to an
	// upload. Finish removing one before checking what the other owns.
	m.pruning.Lock()
	defer m.pruning.Unlock()
	if err := r.pruneUploads(ctx, id); err != nil {
		return fail("delete_records", err)
	}
	if err := r.remove(ctx, b, true); err != nil {
		return fail("delete_records", err)
	}
	return nil
}
