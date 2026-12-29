package boxes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// unitSays is a service manager that gives one answer. An opening never starts
// or stops a unit.
func unitSays(t *testing.T, m *Manager, unit string, err error) Setup {
	s := running(m)
	s.Unit = func(_ context.Context, _, op string) (string, error) {
		if op != "show" {
			t.Error("asked the service manager to", op)
		}
		return unit, err
	}
	return s
}

// What an attempt finds without reaching an agent, and what the app is told last.
func TestOpenReasons(t *testing.T) {
	gone := errors.New("no user manager")
	for _, c := range []struct {
		name, phase, unit string
		fault             error
		told, saved       string
		up                bool // the box still counts as running, so the caller tries again
	}{
		{"exited", "running", "", nil, "stopped  exited", "stopped", false},
		{"never started", "starting", "", nil, "stopped  start_failed", "stopped", false},
		{"stopped", "stopping", "", nil, "stopped  ", "stopped", false},
		{"still stopping", "stopping", "up", nil, "stopping  stop_unconfirmed", "stopping", true},
		{"no service manager", "running", "", gone, "running recovering check_failed", "running", true},
		{"stop unknown", "stopping", "", gone, "stopping  stop_unconfirmed", "stopping", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f := manager(t)
			var log told
			b := f.stopped(t)
			if c.phase == "starting" {
				f.install(t, m, b.ID)
				check(t, f.starting(t.Context(), f.want(t, b.ID, "stopped", 1, 0, "")))
				check(t, launch.ExpectStart(m.runtime, b.ID))
				launch.StartFailed(m.runtime, b.ID, errors.New("no program"))
			} else {
				b, _ = f.peer(t, m)
				if c.phase == "stopping" {
					check(t, f.stopping(t.Context(), b))
				}
			}
			m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second) // nothing here waits for a box: the hub gives one 30 s
			defer cancel()
			_, err := m.openBox(ctx, b.ID, unitSays(t, m, c.unit, c.fault))
			if err == nil || errors.Is(err, errNotUp) == c.up || ctx.Err() != nil {
				t.Fatalf("up %v, got %v", c.up, err)
			}
			states := log.take()
			if got := states[len(states)-1]; got != c.told {
				t.Fatalf("told %q, want %q", got, c.told)
			}
			got, err := f.load(t.Context(), b.ID)
			check(t, err)
			if got.Phase != c.saved {
				t.Fatalf("saved %s, want %s", got.Phase, c.saved)
			}
			if c.up {
				return
			}
			// There is nothing to open now, and the reason stays.
			_, err = m.openBox(t.Context(), b.ID, unitSays(t, m, "", nil))
			if !errors.Is(err, errNotUp) {
				t.Fatal(err)
			}
			wantTold(t, &log)
			m.changed(b.ID, nil)
			if last := log.boxes[len(log.boxes)-1]; (last.Why == "no program") != (last.Reason == "start_failed") {
				t.Fatalf("%+v", last)
			}
			wantTold(t, &log, c.told)
		})
	}
}

// A box that speaks another protocol is left for the user to restart.
func TestOpenIncompatible(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	var log told
	m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	done := attempt(func() error {
		_, err := m.openBox(t.Context(), b.ID, running(m))
		return err
	})
	check(t, l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := l.Accept()
	check(t, err)
	defer c.Close()
	check(t, wire.Write(c, wire.Hello{Version: wire.Version + 1, Instance: b.Instance}))
	refused(t, "another protocol", receive(t, done))
	wantTold(t, &log, "running recovering ", "running restart incompatible")
	f.want(t, b.ID, "running", 1, 1, b.Instance)
}

// A box whose settings can't be read may still run. Nothing asks for its unit,
// and its record stays.
func TestOpenClosed(t *testing.T) {
	// The app has been told of a closed box, and the log has a line for each time.
	for which, want := range map[string][]string{"desired": nil, "launched": {"running recovering check_failed"}} {
		t.Run(which, func(t *testing.T) {
			m, f := manager(t)
			b, _ := f.peer(t, m)
			check(t, f.configure(t.Context(), b, settings("edited")))
			f.exec(t, "UPDATE box_settings SET protect='[1]' WHERE box=? AND revision=?", b.ID, map[string]int{"launched": 1, "desired": 2}[which])
			var log told
			m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
			s := running(m)
			s.Unit = func(_ context.Context, _, op string) (string, error) {
				t.Error("asked the service manager to", op)
				return "", nil
			}
			_, err := m.openBox(t.Context(), b.ID, s)
			if err == nil || errors.Is(err, errNotUp) {
				t.Fatal(err)
			}
			wantTold(t, &log, want...)
			f.want(t, b.ID, "running", 2, 1, b.Instance)
		})
	}
}

// A box recorded under another runtime folder isn't this hub's to judge. Its
// unit isn't asked for, so nothing ends it.
func TestOpenElsewhere(t *testing.T) {
	for _, phase := range []string{"starting", "running", "stopping"} {
		t.Run(phase, func(t *testing.T) {
			m, f := manager(t)
			b := f.stopped(t)
			f.install(t, m, b.ID)
			check(t, f.starting(t.Context(), f.want(t, b.ID, "stopped", 1, 0, "")))
			instance := ""
			if phase != "starting" {
				instance = "same"
				check(t, f.running(t.Context(), f.want(t, b.ID, "starting", 1, 1, ""), instance, wire.Version))
			}
			if phase == "stopping" {
				check(t, f.stopping(t.Context(), f.want(t, b.ID, "running", 1, 1, instance)))
			}
			f.exec(t, "UPDATE boxes SET runtime_dir='/elsewhere'")
			s := running(m)
			s.Unit = func(_ context.Context, _, op string) (string, error) {
				t.Error("asked the service manager to", op)
				return "", nil
			}
			_, err := m.openBox(t.Context(), b.ID, s)
			if err == nil || errors.Is(err, errNotUp) {
				t.Fatal(err)
			}
			f.want(t, b.ID, phase, 1, 1, instance)
		})
	}
}

// The settings that the unit reads have to be the ones it was started with.
func TestOpenSettings(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	frames := recoveryFrames(t, l, b)
	check(t, os.WriteFile(filepath.Join(m.runtime, "noclip/boxes", b.ID+".json"), []byte("{}"), 0600))
	x := serveOpen(t, frames, openOne(t.Context(), m, f.records), idleBox(t))
	refused(t, "other settings", x.err)
	barred(t, getRouter(t, m, b))
	f.want(t, b.ID, "running", 1, 1, b.Instance)
}

// Opening a box clears every reason. Whether its mounts reach a protected path
// is looked at again, whatever replaced the earlier answer.
func TestOpenClears(t *testing.T) {
	for _, c := range []struct{ before, protect, want string }{
		{"recovery_failed", "/nothing", ""},
		{"check_failed", "/nothing", ""},
		{"settings_changed", "/nothing", ""},
		{"check_failed", "/usr/share", "settings_changed"},
		{"settings_changed", "unreadable", "check_failed"},
	} {
		p := readyPeer(t)
		var last hub.Box
		p.m.OnChange(func(b hub.Box) { last = b })
		p.m.changed(p.b.ID, &found{Reason: c.before})
		s := running(p.m)
		s.Home, s.DataHome, s.Settings.State, s.Settings.Protect = p.m.runtime, p.m.runtime, p.dir, []string{c.protect}
		if c.protect == "unreadable" {
			s.Settings.Protect = []string{"/nothing"}
			unreadableMounts(t, s.Home)
		}
		opened := make(chan recoveryResult, 1)
		frames := recoveryFrames(t, p.l, p.b)
		go func() {
			var x recoveryResult
			x.pass, x.err = p.m.openBox(t.Context(), p.b.ID, s)
			opened <- x
		}()
		check(t, serveOpen(t, frames, opened, idleBox(t, wire.Process{Number: 1})).err)
		if last.Reason != c.want || last.Router != "" {
			t.Errorf("%s with %s protected: told %+v", c.before, c.protect, last)
		}
	}
}

// What the app is told after an attempt that reached the box and failed.
func TestOpenFinding(t *testing.T) {
	p := newOutputPeer(t)
	lost := &net.OpError{Op: "dial", Err: errors.New("lost")}
	other := p.k
	other.Job = "another"
	for _, c := range []struct {
		err     error
		blocked bool
		want    found
	}{
		{fmt.Errorf("read: %w", context.DeadlineExceeded), false, found{}}, // still catching up
		{refuse(p.k, "stuck", context.DeadlineExceeded), false, found{Reason: "recovery_failed", Agent: firstLine}},
		{refuse(p.k, "wrong", errStale), false, found{Reason: "recovery_failed", Agent: firstLine}},
		{refuse(p.k, "full", errReleaseWaiting), true, found{Reason: "stalled", Agent: firstLine}},
		{refuse(child{}, "wrong", errStale), false, found{Reason: "recovery_failed"}},
		{refuse(other, "wrong", errStale), false, found{Reason: "recovery_failed"}},
		{refuse(p.k, "cut", lost), false, found{Reason: "check_failed"}},
		{refuse(p.k, "cut", io.ErrUnexpectedEOF), false, found{Reason: "check_failed"}},
		{refuse(p.k, "cut", io.EOF), false, found{Reason: "check_failed"}},
		{refuse(p.k, "gone", sql.ErrNoRows), false, found{Reason: "recovery_failed", Agent: firstLine}},
		{refuse(p.k, "unsaved", errors.New("disk full")), false, found{Reason: "check_failed"}},
		{errStale, false, found{Reason: "check_failed"}},
	} {
		if got := p.finding(t.Context(), outputPass{blocked: c.blocked}, c.err); *got != c.want {
			t.Errorf("%v: told %+v, want %+v", c.err, *got, c.want)
		}
	}
}

// A Stop doesn't wait for an opening that hangs, and has the last word. Nor
// does the end of the hub.
func TestOpenStopped(t *testing.T) {
	t.Run("hub ends", func(t *testing.T) {
		m, f := manager(t)
		b, _ := f.peer(t, m)
		s, asked := running(m), make(chan struct{})
		s.Unit = func(ctx context.Context, _, _ string) (string, error) {
			close(asked)
			<-ctx.Done()
			return "", ctx.Err()
		}
		opened := attempt(func() error {
			_, err := m.openBox(t.Context(), b.ID, s)
			return err
		})
		receive(t, asked)
		check(t, receive(t, attempt(func() error { m.Close(); return nil })))
		if err := receive(t, opened); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		f.want(t, b.ID, "running", 1, 1, b.Instance)
	})
	u := testUnit(t)
	u.up(t, "one", 1)
	u.restart(t)
	var log told
	u.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	l := listen(t, u.s.RuntimeDir, u.id)
	opened := attempt(func() error {
		_, err := u.m.openBox(t.Context(), u.id, u.s)
		return err
	})
	check(t, l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := l.Accept() // It never says hello.
	check(t, err)
	defer c.Close()
	check(t, receive(t, attempt(func() error { return u.set(t.Context(), false) })))
	if err := receive(t, opened); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	wantTold(t, &log, "running recovering ", "stopping  ", "stopped  ")
}
