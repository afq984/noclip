package boxes

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// powerFailed checks what a Start or Stop that isn't ok says.
func powerFailed(t *testing.T, err error, code, reason string) {
	t.Helper()
	f, ok := errors.AsType[*Failure](err)
	if !ok || f.Code != code || f.Reason != reason {
		t.Fatalf("got %v, want %s %s", err, code, reason)
	}
}

func powerUnit(t *testing.T) (*unitTest, *told) {
	t.Helper()
	u := testUnit(t)
	log := &told{}
	u.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	return u, log
}

// A look that fails, or a unit that shouldn't be there, is the box's reason
// until a Stop finds nothing wrong.
func TestPowerChecks(t *testing.T) {
	for _, on := range []bool{true, false} {
		u, log := powerUnit(t)
		u.unsaved = true // a stopped box's Stop saves nothing
		u.state("", errors.New("no user manager"))
		powerFailed(t, u.set(t.Context(), on), "box_failed", "check_failed")
		wantTold(t, log, "stopped  check_failed")
		u.state("", nil)
		check(t, u.set(t.Context(), false))
		wantTold(t, log, "stopped  ")

	}
}

// A unit under a stopped box isn't one the hub knows of: a Start leaves it
// alone, and a Stop stops it.
func TestPowerStopUnitActive(t *testing.T) {
	u, log := powerUnit(t)
	u.unsaved = true // nothing to save: the box is stopped already
	u.state("another", nil)
	powerFailed(t, u.set(t.Context(), true), "box_failed", "unit_active")
	wantTold(t, log, "stopped  unit_active")
	unit := u.s.Unit
	u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op == "stop" {
			return "", errors.New("Job timed out")
		}
		return unit(ctx, id, op)
	}
	powerFailed(t, u.set(t.Context(), false), "box_failed", "unit_active")
	wantTold(t, log, "stopped  unit_active")
	u.state("another", errors.New("no user manager"))
	powerFailed(t, u.set(t.Context(), false), "box_failed", "check_failed")
	wantTold(t, log, "stopped  check_failed")
	u.s.Unit = unit
	u.state("another", nil)
	check(t, u.set(t.Context(), false))
	wantTold(t, log, "stopped  ")
	if u.stops != 1 || u.active != "" || u.starts != 0 {
		t.Fatal(u.stops, u.active, u.starts)
	}
}

// A Stop of a stopped box whose first look fails stops the unit all the same. It
// says ok only once that unit is seen gone, and else the check failed.
func TestPowerStopUnseen(t *testing.T) {
	for name, c := range map[string]struct {
		looks int // how many looks fail
		stuck bool
		want  string // the box's reason
	}{
		"gone":             {looks: 1},
		"can't look again": {looks: 2, want: "check_failed"},
		"the unit stays":   {looks: 1, stuck: true, want: "check_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			u, log := powerUnit(t)
			u.unsaved = true
			u.state("another", nil)
			unit := u.s.Unit
			u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
				if op == "show" && c.looks > 0 {
					c.looks--
					return "", errors.New("no user manager")
				}
				if op == "stop" && c.stuck {
					return "", errors.New("Job timed out")
				}
				return unit(ctx, id, op)
			}
			err := u.set(t.Context(), false)
			if c.want == "" {
				check(t, err)
				wantTold(t, log, "stopped  ")
			} else {
				powerFailed(t, err, "box_failed", c.want)
				wantTold(t, log, "stopped  "+c.want)
			}
			if (u.active != "") != c.stuck {
				t.Fatal("unit", u.active)
			}
		})
	}
}

// A closed box's Stop says ok only once its unit is gone. It changes no record,
// so the box stays closed and is never retired.
func TestPowerStopClosed(t *testing.T) {
	for name, damage := range map[string]string{
		"unreadable settings": "UPDATE box_settings SET harnesses='[1]'",
		"unreadable record":   "UPDATE boxes SET phase='stopped'", // with an instance still running
	} {
		t.Run(name, func(t *testing.T) {
			u, log := powerUnit(t)
			u.up(t, "one", 1)
			u.unsaved = true // no Stop of a closed box saves anything
			u.exec(t, damage)
			u.m.changed(u.id, nil)
			log.take()
			saved := func() (s string) {
				check(t, u.db.DB.QueryRow(`SELECT phase || coalesce(launch_revision,0) || (SELECT count(*) FROM box_instances
					WHERE retired_at IS NULL) FROM boxes`).Scan(&s))
				return s
			}
			before, unit := saved(), u.s.Unit
			u.state("up", errors.New("no user manager"))
			powerFailed(t, u.set(t.Context(), false), "outcome_unknown", "stop_unconfirmed")
			u.state("up", nil)
			u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
				if op == "stop" {
					return "", errors.New("Job timed out")
				}
				return unit(ctx, id, op)
			}
			powerFailed(t, u.set(t.Context(), false), "outcome_unknown", "stop_unconfirmed")
			u.s.Unit = unit
			for range 2 {
				check(t, u.set(t.Context(), false))
				if u.active != "" {
					t.Fatal("ok with the unit still there")
				}
			}
			for _, told := range log.take() {
				if !strings.HasSuffix(told, " closed") {
					t.Error("told", told)
				}
			}
			if after := saved(); after != before {
				t.Fatal("records changed:", before, after)
			}
		})
	}
}

// A box whose settings were never installed says so, whatever else fails.
func TestPowerNotInstalled(t *testing.T) {
	u, log := powerUnit(t)
	check(t, os.Remove(filepath.Join(u.s.ConfigHome, "noclip/boxes", u.id+".json")))
	u.s.Republish = func(string, launch.Settings, SaveFolder) error { return errors.New("full disk") }
	powerFailed(t, u.set(t.Context(), true), "box_failed", "pending_install")
	wantTold(t, log, "stopped  pending_install")
	u.state("", errors.New("no user manager"))
	powerFailed(t, u.set(t.Context(), true), "box_failed", "check_failed")
	wantTold(t, log, "stopped  pending_install")
}

// Publishing that fails for an installed box is the host's fault.
func TestPowerPublishFails(t *testing.T) {
	u, log := powerUnit(t)
	broken := errors.New("full disk")
	u.s.Republish = func(string, launch.Settings, SaveFolder) error { return broken }
	err := u.set(t.Context(), true)
	if _, ok := errors.AsType[*Failure](err); ok || !errors.Is(err, broken) {
		t.Fatal(err)
	}
	wantTold(t, log, "stopped  ")
}

func TestPowerStartFailed(t *testing.T) {
	u, log := testUnit(t), &told{}
	u.m.OnChange(func(b hub.Box) {
		log.boxes = append(log.boxes, b)
		// A hub that ended now would come back to this start, not to an earlier one's reason.
		if why := launch.WhyFailed(u.s.RuntimeDir, u.id); b.Phase == "starting" && why != "" {
			t.Errorf("starting with %q", why)
		}
	})
	unit := u.s.Unit
	u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		out, err := unit(ctx, id, op)
		if op == "start" {
			u.state("", nil) // it exits at once
		}
		return out, err
	}
	powerFailed(t, u.set(t.Context(), true), "box_failed", "start_failed")
	wantTold(t, log, "starting  ", "stopped  start_failed")

	// The launcher's words are the app's until the next start.
	says := errors.New("the box's home " + u.s.Home + "/boxes/x:\nnot a directory, nor \"" + u.s.Home + "/y\" or /mnt" + u.s.Home + "/z")
	why := func() string {
		t.Helper()
		b, err := u.view(t.Context(), u.id, u.m.found[u.id])
		check(t, err)
		return b.Why
	}
	if got := why(); got != "" {
		t.Fatal(got)
	}
	failing := u.s.Unit
	u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op == "start" && says != nil {
			launch.StartFailed(u.s.RuntimeDir, id, says)
		}
		return failing(ctx, id, op)
	}
	powerFailed(t, u.set(t.Context(), true), "box_failed", "start_failed")
	if got := why(); got != "the box's home ~/boxes/x: not a directory, nor \"~/y\" or /mnt"+u.s.Home+"/z" {
		t.Fatal(got)
	}
	says = nil
	powerFailed(t, u.set(t.Context(), true), "box_failed", "start_failed")
	if got := why(); got != "" {
		t.Fatal(got)
	}
	log.take()
}

// A stop that can't be confirmed is unknown, and no start happens past it.
func TestPowerStopUnconfirmed(t *testing.T) {
	u, log := powerUnit(t)
	u.up(t, "one", 1)
	log.take()
	u.state("up", errors.New("no user manager"))
	powerFailed(t, u.set(t.Context(), false), "outcome_unknown", "stop_unconfirmed")
	wantTold(t, log, "stopping  ", "stopping  stop_unconfirmed")
	powerFailed(t, u.set(t.Context(), true), "box_failed", "stop_unconfirmed")
	wantTold(t, log, "stopping  stop_unconfirmed")
	u.state("up", nil)
	powerFailed(t, u.set(t.Context(), true), "box_failed", "stop_unconfirmed")
	if u.starts != 1 {
		t.Fatal(u.starts)
	}
}

// An unconfirmed start shows as starting again while it's asked again.
func TestPowerStartUnconfirmedAgain(t *testing.T) {
	u, log := powerUnit(t)
	for range 2 {
		short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		powerFailed(t, u.set(short, true), "outcome_unknown", "start_unconfirmed")
		cancel()
		wantTold(t, log, "starting  ", "starting  start_unconfirmed")
	}
}

// A running box that reaches a protected path as they are now is refused and
// keeps running.
func TestPowerSettingsChanged(t *testing.T) {
	u, log := powerUnit(t)
	l, c, done := u.handshake(t, "one")
	check(t, wire.Write(c, wire.Reply{Counter: 1}))
	check(t, receive(t, done))
	check(t, l.Close())
	log.take()
	start := func() error {
		done := attempt(func() error { return u.set(t.Context(), true) })
		wantList(t, c)
		check(t, wire.Write(c, wire.Reply{Counter: 1}))
		return receive(t, done)
	}
	protect := u.s.Settings.Protect
	u.s.Settings.Protect = []string{"/usr/share"}
	powerFailed(t, start(), "box_failed", "settings_changed")
	wantTold(t, log, "running recovering settings_changed")
	u.s.Settings.Protect = protect
	check(t, start())
	wantTold(t, log, "running recovering ")
	if u.stops != 0 {
		t.Fatal(u.stops)
	}
}

func TestPowerIncompatible(t *testing.T) {
	u, log := powerUnit(t)
	l := listen(t, u.s.RuntimeDir, u.id)
	done := attempt(func() error { return u.set(t.Context(), true) })
	check(t, l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := l.Accept()
	check(t, err)
	defer c.Close()
	check(t, wire.Write(c, wire.Hello{Version: wire.Version + 1, Instance: "new"}))
	powerFailed(t, receive(t, done), "box_failed", "incompatible")
	wantTold(t, log, "starting  ", "starting  incompatible")
}

// The Stop has the last word over the start it cuts off.
func TestPowerCancelled(t *testing.T) {
	u, log := powerUnit(t)
	l, _, first := u.handshake(t, "same")
	defer l.Close()
	check(t, u.set(t.Context(), false))
	powerFailed(t, receive(t, first), "box_failed", "cancelled")
	// The cut-off start tells the box as it left it.
	wantTold(t, log, "starting  ", "starting  ", "stopping  ", "stopped  ")
}

const powerCut = "NOCLIP_POWER_CUT"

// A hub killed after `stopping` is saved: the next one shows it, starts nothing
// while the unit is up, and finishes the stop.
func TestPowerKilledStopping(t *testing.T) {
	if os.Getenv(powerCut) != "" {
		u := testUnit(t)
		u.up(t, "one", 1)
		unit := u.s.Unit
		u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
			if op == "stop" { // saved, and the hub dies before the unit stops
				fmt.Printf("%s\n%s\n%s\n", u.dir, u.s.RuntimeDir, id)
				time.Sleep(time.Minute)
			}
			return unit(ctx, id, op)
		}
		u.set(t.Context(), false)
		t.Fatal("not killed")
	}
	self, err := os.Executable()
	check(t, err)
	cmd := exec.Command(self, "-test.run=^TestPowerKilledStopping$")
	cmd.Env = append(os.Environ(), powerCut+"=1", "TMPDIR="+t.TempDir())
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	check(t, err)
	check(t, cmd.Start())
	defer cmd.Wait()
	defer cmd.Process.Kill()
	lines := bufio.NewScanner(out)
	var said []string
	for len(said) < 3 && lines.Scan() {
		said = append(said, lines.Text())
	}
	if len(said) != 3 {
		t.Fatal(said)
	}
	check(t, cmd.Process.Kill())
	cmd.Wait()

	f := &fixture{dir: said[0]}
	f.reopen(t)
	defer f.db.Close()
	root, id := said[1], said[2]
	m := lockRoot(t, root)
	check(t, m.Attach(f.db))
	log := &told{}
	m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	f.want(t, id, "stopping", 1, 1, testInstance("one"))
	active := "up"
	s := Setup{Home: root, RuntimeDir: root, ConfigHome: root, DataHome: root,
		Settings: launch.Settings{Program: "v1", State: f.dir, Protect: []string{root + "/admin"}, Picks: []string{}}}
	s.Unit = func(_ context.Context, _, op string) (string, error) {
		switch op {
		case "start":
			t.Error("started past the stop")
		case "stop":
			active = ""
		}
		return active, nil
	}
	powerFailed(t, m.SetRunning(t.Context(), id, s, true), "box_failed", "stop_unconfirmed")
	wantTold(t, log, "stopping  stop_unconfirmed")
	check(t, m.SetRunning(t.Context(), id, s, false))
	wantTold(t, log, "stopping  ", "stopped  ")
	f.want(t, id, "stopped", 1, 0, "")
}

// A Stop needs only the runtime folder, so a folder that has moved since the box
// was made doesn't keep it running. A Start is still refused.
func TestPowerStopMoved(t *testing.T) {
	for name, move := range map[string]func(*Setup){
		"home":   func(s *Setup) { s.Home += "/x" },
		"config": func(s *Setup) { s.ConfigHome += "/x" },
		"data":   func(s *Setup) { s.DataHome += "/x" },
		"state":  func(s *Setup) { s.Settings.State += "/x" },
	} {
		t.Run(name, func(t *testing.T) {
			u, _ := powerUnit(t)
			u.up(t, "one", 1)
			move(&u.s)
			refused(t, "a start with another "+name, u.set(t.Context(), true))
			if u.stops != 0 {
				t.Fatal("stops", u.stops)
			}
			check(t, u.set(t.Context(), false))
			u.want(t, u.id, "stopped", 1, 0, "")
			if u.stops != 1 {
				t.Fatal("stops", u.stops)
			}
		})
	}
}

// unreadableMounts makes what a box in home would mount impossible to name: a
// program whose real path is longer than the kernel can tell back.
func unreadableMounts(t *testing.T, home string) {
	t.Helper()
	name := strings.Repeat("d", 200)
	deep := func(parent string, levels int) string {
		for range levels {
			parent += "/" + name
			check(t, os.Mkdir(parent, 0700))
		}
		return parent
	}
	// No call takes so long a path: the tail is made apart and renamed into
	// place, and reached through a second link.
	tail := t.TempDir()
	deep(tail, 10)
	middle := deep(home, 15)
	check(t, os.Rename(tail+"/"+name, middle+"/e"))
	check(t, os.Symlink("e"+strings.Repeat("/"+name, 9), middle+"/f"))
	check(t, os.MkdirAll(home+"/.local/bin", 0700))
	check(t, os.Symlink(middle+"/f", home+"/.local/bin/claude"))
}

// Mounts that can't be read are a check that failed, not a protected path that
// was reached.
func TestPowerMountsUnreadable(t *testing.T) {
	u, log := powerUnit(t)
	l, c, done := u.handshake(t, "one")
	check(t, wire.Write(c, wire.Reply{Counter: 1}))
	check(t, receive(t, done))
	check(t, l.Close())
	log.take()
	unreadableMounts(t, u.s.Home)
	done = attempt(func() error { return u.set(t.Context(), true) })
	wantList(t, c)
	check(t, wire.Write(c, wire.Reply{Counter: 1}))
	powerFailed(t, receive(t, done), "box_failed", "check_failed")
	wantTold(t, log, "running recovering check_failed")
}

// A time limit that runs out while a start already given is checked leaves it
// unknown, not a fault of the host.
func TestPowerTimeLimitAfterStart(t *testing.T) {
	u, log := powerUnit(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	unit := u.s.Unit
	u.s.Unit = func(c context.Context, id, op string) (string, error) {
		out, err := unit(c, id, op)
		if op == "show" && u.starts > 0 {
			<-c.Done() // the time runs out before the box's settings are read
		}
		return out, err
	}
	powerFailed(t, u.set(ctx, true), "outcome_unknown", "start_unconfirmed")
	wantTold(t, log, "starting  ", "starting  start_unconfirmed")
}
