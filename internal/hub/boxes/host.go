package boxes

// The host: agents on the host, outside every box. It is one more record, under
// the ID host, with a setup of its own that copies nothing into the home,
// creates nothing there and checks no mounts.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"reflect"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// hostDevice is the creator in the host's record. No paired device has this
// name, as theirs begin with "dev_", so no box.create can find the record.
const hostDevice = "host"

// For is the setup for box id, and the one place that chooses it: the host's own
// for the host, and for a box never that one. It refuses what is turned off.
// A setup chosen once can be asked again.
func (s Setup) For(id string) (Setup, bool) {
	if id == launch.HostID {
		if s.Unboxed {
			return s, true
		}
		if s.Host == nil {
			return Setup{}, false
		}
		return *s.Host, true
	}
	return s, !s.NoBoxes && !s.Unboxed
}

// RecordHost makes the host's record, stopped, unless there is one. The record
// is never made by Create, which fills the home of the box it has just
// inserted: for the host that is the user's real home. s is the host's setup.
func (m *Manager) RecordHost(ctx context.Context, s Setup) error {
	if !s.Unboxed {
		return errStale
	}
	const label, harnesses = "Host", `["claude"]`
	err := m.store.Tx(ctx, func(c *sql.Conn) error {
		var found int
		if err := c.QueryRowContext(ctx, "SELECT count(*) FROM boxes WHERE id=?", launch.HostID).Scan(&found); err != nil || found > 0 {
			return err
		}
		// The schema has a new box as creating until its first settings are
		// there. No one sees it so: this is one transaction.
		b := box{ID: launch.HostID, Label: label, CreatedAt: time.Now().UnixMilli(), Phase: "creating", initialHarnesses: harnesses,
			roots: roots{s.Home, s.ConfigHome, s.DataHome, s.RuntimeDir, s.Settings.State}}
		if err := insertBox(ctx, c, b, CreateRequest{Device: hostDevice, Key: launch.HostID, Label: label}); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect)
			VALUES(?,1,?,?,'[]',?,'[]')`, b.ID, s.Settings.Program, harnesses, s.Settings.State); err != nil {
			return err
		}
		return changeOne(ctx, c, "UPDATE boxes SET phase='stopped',desired_revision=1 WHERE id=?", b.ID)
	})
	if err == nil {
		m.changed(launch.HostID, nil)
	}
	return err
}

// moveHost gives the host's record, stopped, the folders the hub has now, with
// settings that name its state folder.
func (r records) moveHost(ctx context.Context, b box, now roots, program string) error {
	if b.ID != launch.HostID {
		return errStale
	}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		if _, err := c.ExecContext(ctx, `INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect)
			SELECT box,revision+1,?,harnesses,picks,?,protect FROM box_settings WHERE box=? AND revision=?`,
			program, now.StateDir, b.ID, b.Desired); err != nil {
			return err
		}
		return changeOne(ctx, c, `UPDATE boxes SET home=?,config_home=?,data_home=?,runtime_dir=?,state_dir=?,desired_revision=?
			WHERE id=? AND phase='stopped' AND desired_revision=?`,
			now.Home, now.ConfigHome, now.DataHome, now.RuntimeDir, now.StateDir, b.Desired+1, b.ID, b.Desired)
	})
}

var errUnitRuns = errors.New("its unit is running")

// hostGone returns nil once the host of a record, whose folders the hub no
// longer has, is proven not to run: the service manager has its unit ended, and
// nothing listens where it did, as a host under another service manager would.
// Any doubt counts as running, and is what it returns.
func hostGone(ctx context.Context, s Setup, b box) error {
	switch unit, err := s.Unit(ctx, b.ID, "show"); {
	case err != nil:
		return fmt.Errorf("its unit can't be asked about: %w", err)
	case unit != "":
		return errUnitRuns
	}
	var d net.Dialer
	path := launch.SocketPath(b.RuntimeDir, b.ID)
	c, err := d.DialContext(ctx, "unix", path)
	if err == nil {
		c.Close()
		return fmt.Errorf("something still listens at %s", path)
	}
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.ENOTDIR) {
		return nil
	}
	return fmt.Errorf("whether anything listens can't be told: %w", err)
}

// HostMayRun reports whether the records leave the host's unit running.
func HostMayRun(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (may bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT count(*)>0 FROM boxes WHERE id=? AND phase IN ('starting','running','stopping')`,
		launch.HostID).Scan(&may)
	return may, err
}

// published reads what the unit of box id reads below configHome, and reports
// whether that is want.
func published(configHome, id string, want launch.Settings) (same bool, err error) {
	if id == launch.HostID {
		got, err := launch.ReadHostSettings(configHome)
		return got == launch.HostSettings{Program: want.Program, State: want.State}, err
	}
	got, err := launch.ReadSettings(configHome, id)
	return reflect.DeepEqual(want, got), err
}

// check is reaches for a box. The host has no mounts to reach anything by.
func (s Setup) check(id, invocation string) (reason string, err error) {
	if s.Unboxed {
		return "", nil
	}
	if reason, err = reaches(s); err != nil {
		return reason, err
	}
	return bindsReach(s, id, invocation)
}

// startHost starts the host for an agent.start, as the app has no Start for it,
// and waits until it takes work or ctx ends. all is the setup that holds it.
// Its error says why the host was refused.
func (m *Manager) startHost(ctx context.Context, all Setup) error {
	if err := m.SetRunning(ctx, launch.HostID, all, true); err != nil {
		log.Printf("the host didn't start: %v", err)
		return err
	}
	for !m.open(launch.HostID) {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil
}
