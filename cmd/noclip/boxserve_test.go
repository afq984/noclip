package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/testherdr"
)

// The only user manager these tests reach. Each file in $HOME/units is a unit
// holding its state. It records every call.
const fakeUnits = `#!/bin/sh
echo "$*" >> "$HOME/calls"
if test -e "$HOME/nobus"; then echo 'Failed to connect to user scope bus' >&2; exit 1; fi
if test -e "$HOME/hang"; then exec /usr/bin/sleep 60; fi
case "$2" in
list-units)
  for f in "$HOME"/units/*; do
    test -e "$f" && echo "${f##*/} loaded active running noclip box"
  done
  exit 0 ;;
show)
  for unit; do :; done
  read -r state < "$HOME/units/$unit" || exit 1
  printf 'Id=%s\nLoadState=loaded\nControlGroup=\n' "$unit"
  case $state in
  running) printf 'ActiveState=active\nSubState=running\nJob=\nInvocationID=abc\n' ;;
  dead) printf 'ActiveState=inactive\nSubState=dead\nJob=\n' ;;
  failed) printf 'ActiveState=failed\nSubState=failed\nJob=\n' ;;
  *) printf 'ActiveState=activating\nSubState=start\nJob=7\n' ;;
  esac ;;
*) exit 2 ;;
esac
`

const testCoordinator = "/nonexistent-test-coordinator"

// serveEnv runs `noclip serve` as a subprocess on the temporary roots below
// root, which holds home, cfg, data, run and state.
type serveEnv struct {
	t    *testing.T
	root string
	bin  string
	env  map[string]string
	args []string
	cmd  *exec.Cmd
	out  *bytes.Buffer
	done chan error
}

func serveAt(t *testing.T, root string) *serveEnv {
	t.Helper()
	s := &serveEnv{t: t, root: root, bin: testherdr.RequireBinary(t, "NOCLIP_BIN"), env: map[string]string{
		"HOME": root + "/home", "XDG_CONFIG_HOME": root + "/cfg", "XDG_DATA_HOME": root + "/data",
		"XDG_STATE_HOME": root + "/state", "XDG_RUNTIME_DIR": root + "/run", "PATH": root + "/home/tools"}}
	putTestFile(t, root+"/home/tools/systemctl", fakeUnits)
	createCheck(t, os.Chmod(root+"/home/tools/systemctl", 0700))
	createCheck(t, os.MkdirAll(root+"/home/units", 0700))
	s.config("unix:" + root + "/web.sock")
	// What `noclip setup` leaves on every host.
	putTestFile(t, root+"/cfg/systemd/user/noclip-box@.service", launch.UnitTemplate)
	return s
}

func newServe(t *testing.T) *serveEnv {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "serve-")
	createCheck(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	for _, name := range []string{"home", "cfg", "data", "run", "state"} {
		createCheck(t, os.Mkdir(root+"/"+name, 0700))
	}
	return serveAt(t, root)
}

func (s *serveEnv) config(listen string) {
	putTestFile(s.t, s.root+"/cfg/noclip/noclip.toml", "coordinator = \""+testCoordinator+"\"\nlisten = \""+listen+"\"\n")
}

func (s *serveEnv) start() {
	s.t.Helper()
	cmd := exec.Command(s.bin, append([]string{"serve", "--state", s.root + "/state"}, s.args...)...)
	cmd.Dir = s.root
	for k, v := range s.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, done := &bytes.Buffer{}, make(chan error, 1)
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = out, out, time.Second
	createCheck(s.t, cmd.Start())
	go func() { done <- cmd.Wait() }()
	s.cmd, s.out, s.done = cmd, out, done
	s.t.Cleanup(func() { cmd.Process.Kill() })
}

func (s *serveEnv) wait() error {
	s.t.Helper()
	select {
	case err := <-s.done:
		return err
	case <-time.After(20 * time.Second):
		s.cmd.Process.Kill()
		<-s.done
		s.t.Fatalf("serve did not exit:\n%s", s.out)
		return nil
	}
}

// up starts the hub and waits for its admin socket, which opens after the store.
func (s *serveEnv) up() {
	s.t.Helper()
	s.start()
	socket := s.env["XDG_RUNTIME_DIR"]
	if socket == "" {
		socket = s.env["XDG_STATE_HOME"]
	}
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := admin.Call(s.t.Context(), socket+"/noclip/admin.sock", admin.Request{Method: "integrations.codex_modes"}); err == nil {
			return
		}
		select {
		case err := <-s.done:
			s.t.Fatalf("serve exited: %v\n%s", err, s.out)
		default:
		}
		if time.Now().After(until) {
			s.cmd.Process.Kill()
			<-s.done
			s.t.Fatalf("serve did not start:\n%s", s.out)
		}
	}
}

func (s *serveEnv) stop() string {
	s.t.Helper()
	createCheck(s.t, s.cmd.Process.Signal(syscall.SIGTERM))
	if err := s.wait(); err != nil {
		s.t.Fatalf("shutdown: %v\n%s", err, s.out)
	}
	return s.out.String()
}

// refused requires serve to exit with an error that names every want.
func (s *serveEnv) refused(want ...string) {
	s.t.Helper()
	s.start()
	err := s.wait()
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		s.t.Fatalf("served: %v\n%s", err, s.out)
	}
	for _, w := range want {
		if !strings.Contains(s.out.String(), w) {
			s.t.Fatalf("want %q in:\n%s", w, s.out)
		}
	}
}

func (s *serveEnv) calls() string {
	b, err := os.ReadFile(s.root + "/home/calls")
	if !errors.Is(err, os.ErrNotExist) {
		createCheck(s.t, err)
	}
	return string(b)
}

// boxTables opens the store as the last good hub would and looks for the marker.
func (s *serveEnv) boxTables() bool {
	s.t.Helper()
	db, err := store.Open(s.root + "/state")
	createCheck(s.t, err)
	defer db.Close()
	var n int
	createCheck(s.t, db.DB.QueryRow(`SELECT count(*) FROM meta WHERE k='box_schema'`).Scan(&n))
	return n != 0
}

func TestServeOrdinary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*serveEnv)
	}{
		{"web", func(*serveEnv) {}},
		{"tcp", func(s *serveEnv) { s.config("127.0.0.1:0") }},
		{"headless", func(s *serveEnv) { s.args = []string{"--headless"} }},
		{"no user manager", func(s *serveEnv) { putTestFile(t, s.root+"/home/nobus", "") }},
		{"no runtime folder", func(s *serveEnv) { delete(s.env, "XDG_RUNTIME_DIR") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServe(t)
			tc.change(s)
			s.up()
			out := s.stop()
			if strings.Contains(out, "box") || s.calls() != "" {
				t.Fatalf("box work on an ordinary hub:\n%s%s", s.calls(), out)
			}
			if _, err := os.Lstat(s.root + "/run/noclip/hub.lock"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("box lock taken", err)
			}
			if s.boxTables() {
				t.Fatal("box tables installed")
			}
		})
	}
}

// boxHost is a host where a box's settings were published, with a store that
// has no box tables yet.
func boxHost(t *testing.T) (*serveEnv, string) {
	t.Helper()
	s := newServe(t)
	s.publish("earlier", s.settings())
	return s, "earlier"
}

func (s *serveEnv) settings() launch.Settings {
	s.t.Helper()
	hubEnv(s.t, s.root+"/home", s.env)
	cfg := defaults()
	cfg.Listen, cfg.Coordinator = "unix:"+s.root+"/web.sock", testCoordinator
	exe, err := filepath.EvalSymlinks(s.bin)
	createCheck(s.t, err)
	state, protect, err := hubServing{State: s.root + "/state", Admin: s.env["XDG_RUNTIME_DIR"] + "/noclip/admin.sock",
		Config: s.root + "/cfg/noclip/noclip.toml", Exe: exe, Cwd: s.root, Cfg: cfg}.boxPaths()
	createCheck(s.t, err)
	return launch.Settings{Program: "noclip-box-test", Harnesses: []string{}, Picks: []string{}, State: state, Protect: protect}
}

func (s *serveEnv) publish(id string, want launch.Settings) {
	s.t.Helper()
	createCheck(s.t, publishBoxSettings(s.root+"/cfg", id, want))
}

func (s *serveEnv) unit(id, state string) {
	s.t.Helper()
	putTestFile(s.t, s.root+"/home/units/noclip-box@"+id+".service", state+"\n")
}

func (s *serveEnv) file(id string) string {
	s.t.Helper()
	b, err := os.ReadFile(s.root + "/cfg/noclip/boxes/" + id + ".json")
	createCheck(s.t, err)
	return string(b)
}

// noUnitChanges requires that the hub only asked about units.
func (s *serveEnv) noUnitChanges() {
	s.t.Helper()
	for call := range strings.Lines(s.calls()) {
		if f := strings.Fields(call); f[1] != "list-units" && f[1] != "show" {
			s.t.Fatal("the hub changed a unit: " + call)
		}
	}
}

// served requires a clean start and stop, and no change to any unit.
func (s *serveEnv) served() string {
	s.t.Helper()
	s.up()
	out := s.stop()
	s.noUnitChanges()
	return out
}

// The common case: the SSH agent's socket changes while a box runs, such as
// after a login, and the hub restarts. Both carry on. A socket in a folder the
// user can't read changes nothing.
func TestServeBoxAgentSocketChanges(t *testing.T) {
	s, id := boxHost(t)
	s.env["SSH_AUTH_SOCK"] = "/tmp/ssh-first/agent.1"
	s.publish(id, s.settings())
	s.unit(id, "running")
	before := s.file(id)
	locked := s.root + "/locked"
	createCheck(t, os.Mkdir(locked, 0))
	defer os.Chmod(locked, 0700)
	for _, socket := range []string{"/tmp/ssh-first/agent.1", "/tmp/ssh-second/agent.2", locked + "/agent"} {
		s.env["SSH_AUTH_SOCK"] = socket
		if out := s.served(); strings.Contains(out, "box") || s.file(id) != before {
			t.Fatal(socket, out)
		}
	}
}

// Whatever a saved list holds, a hub whose paths no box mounts serves as usual.
func TestServeBoxes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*serveEnv, string, launch.Settings)
	}{
		{"same", func(*serveEnv, string, launch.Settings) {}},
		{"protects nothing", func(s *serveEnv, id string, w launch.Settings) {
			w.Protect = []string{}
			s.publish(id, w)
		}},
		{"another state folder", func(s *serveEnv, id string, w launch.Settings) {
			w.State = s.root + "/elsewhere"
			s.publish(id, w)
		}},
		{"unreadable settings", func(s *serveEnv, id string, _ launch.Settings) {
			createCheck(t, os.Chmod(s.root+"/cfg/noclip/boxes/"+id+".json", 0))
		}},
		{"headless", func(s *serveEnv, _ string, _ launch.Settings) { s.args = []string{"--headless"} }},
		{"no user manager", func(s *serveEnv, _ string, _ launch.Settings) { putTestFile(t, s.root+"/home/nobus", "") }},
		{"hung user manager", func(s *serveEnv, _ string, _ launch.Settings) { putTestFile(t, s.root+"/home/hang", "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id := boxHost(t)
			tc.change(s, id, s.settings())
			s.unit(id, "running")
			s.up()
			s.locked(true)
			out := s.stop()
			s.locked(false)
			s.noUnitChanges()
			if strings.Contains(out, "noclip:") || !s.boxTables() {
				t.Fatal(out)
			}
			if s.calls() != "" {
				t.Fatal("asked systemd with no overlap:", s.calls())
			}
		})
	}
}

// assets serves the web from dir, which it makes.
func (s *serveEnv) assets(dir string) string {
	createCheck(s.t, os.MkdirAll(dir, 0700))
	s.args = []string{"--assets", dir}
	return dir
}

// linkedAssets serves the web from a link in box id's home that leads outside
// every box's mounts. The box chooses what that path names.
func (s *serveEnv) linkedAssets(id string) string {
	dist := s.root + "/data/noclip/boxes/" + id + "/home/dist"
	createCheck(s.t, os.MkdirAll(s.root+"/web/dist", 0700))
	createCheck(s.t, os.MkdirAll(filepath.Dir(dist), 0700))
	createCheck(s.t, os.Symlink(s.root+"/web/dist", dist))
	s.args = []string{"--assets", dist}
	return dist
}

// program has the hub run a coordinator that every box mounts.
func (s *serveEnv) program(string) string {
	s.args = []string{"--coord", "/usr/bin/true"}
	return "/usr/bin/true"
}

// A box may be running and can reach a hub path: the hub names the path, the
// unit and the command that stops it, and opens nothing.
func TestServeBoxRefused(t *testing.T) {
	for _, tc := range []struct {
		name, unit string
		change     func(*serveEnv, string) string // returns the reached path
	}{
		{"link in a box home", "running", (*serveEnv).linkedAssets},
		{"link into a box home", "running", func(s *serveEnv, id string) string {
			home := s.root + "/data/noclip/boxes/" + id + "/home"
			createCheck(t, os.MkdirAll(home, 0700))
			createCheck(t, os.Symlink(home, s.root+"/into"))
			return s.assets(s.root + "/into/web")
		}},
		{"two links through a box home", "running", func(s *serveEnv, id string) string {
			createCheck(t, os.Symlink(s.linkedAssets(id), s.root+"/site"))
			s.args = []string{"--assets", s.root + "/site"}
			return s.root + "/site"
		}},
		{"harness folder", "running", func(s *serveEnv, _ string) string {
			return s.assets(s.root + "/home/.local/share/claude/versions/web")
		}},
		{"program", "starting", (*serveEnv).program},
		{"TCP listener", "running", func(s *serveEnv, id string) string {
			s.config("127.0.0.1:0")
			return s.program(id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id := boxHost(t)
			path := tc.change(s, id)
			s.unit(id, tc.unit)
			s.refused("noclip will not serve: boxes can reach "+path+"\n",
				"systemctl --user stop noclip-box@"+id+".service\n",
				"Then start noclip again: systemctl --user reset-failed noclip; systemctl --user start noclip\n")
			s.noUnitChanges()
		})
	}
}

// A new store isn't created for a hub that refuses, and every unit is named.
// Without a list of units, any box may be running.
func TestServeBoxRefusedBeforeStore(t *testing.T) {
	for _, tc := range []struct{ name, fault, command string }{
		{"two boxes", "", "stop noclip-box@first.service noclip-box@second.service\n"},
		{"no user manager", "nobus", "stop 'noclip-box@*'\n"},
		{"hung user manager", "hang", "stop 'noclip-box@*'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServe(t)
			createCheck(t, os.Mkdir(s.root+"/state/boxes", 0700))
			s.unit("first", "running")
			s.unit("second", "running")
			if tc.fault != "" {
				putTestFile(t, s.root+"/home/"+tc.fault, "")
			}
			s.program("")
			s.refused("noclip will not serve: boxes can reach /usr/bin/true", tc.command)
			if _, err := os.Lstat(s.root + "/state/hub.db"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("store opened", err)
			}
		})
	}
}

// Where nothing that runs is exposed, the hub serves with boxes off.
func TestServeBoxesOff(t *testing.T) {
	for _, tc := range []struct {
		name, unit, want string
		change           func(*serveEnv, string)
	}{
		{"overlap, unit dead", "dead", "boxes can reach /usr/bin/true", func(s *serveEnv, id string) { s.program(id) }},
		{"overlap behind a link, no unit", "", "boxes can reach ", func(s *serveEnv, id string) { s.linkedAssets(id) }},
		{"TCP listener", "running", "unix: socket", func(s *serveEnv, _ string) { s.config("127.0.0.1:0") }},
		{"abstract socket", "running", "abstract socket", func(s *serveEnv, _ string) {
			s.env["SSH_AUTH_SOCK"] = "@agent"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id := boxHost(t)
			tc.change(s, id)
			if tc.unit != "" {
				s.unit(id, tc.unit)
			}
			s.up() // within 20 s
			s.locked(false)
			out := s.stop()
			s.noUnitChanges()
			if s.boxTables() {
				t.Fatal("box tables installed")
			}
			if !strings.Contains(out, "noclip: boxes are off: ") || !strings.Contains(out, tc.want) {
				t.Fatal(out)
			}
		})
	}
}

// locked checks whether another process holds the box runtime lock.
func (s *serveEnv) locked(want bool) {
	s.t.Helper()
	m, err := boxes.LockRuntime(s.root + "/run")
	if err == nil {
		m.Close()
	}
	if (err != nil) != want {
		s.t.Fatal("box lock held:", err != nil, err)
	}
}

// A host that used boxes but can't take the runtime lock serves as an ordinary
// hub, and gets no box tables.
func TestServeBoxesNoLock(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*serveEnv)
	}{
		{"no runtime folder", `XDG_RUNTIME_DIR ""`, func(s *serveEnv) { delete(s.env, "XDG_RUNTIME_DIR") }},
		{"linked runtime folder", "symbolic link", func(s *serveEnv) {
			createCheck(t, os.Symlink(s.root+"/run", s.root+"/linked"))
			s.env["XDG_RUNTIME_DIR"] = s.root + "/linked"
		}},
		{"another hub", "resource temporarily unavailable", func(s *serveEnv) {
			m, err := boxes.LockRuntime(s.root + "/run")
			createCheck(t, err)
			t.Cleanup(func() { m.Close() })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServe(t)
			s.publish("earlier", s.settings())
			tc.change(s)
			if out := s.served(); !strings.Contains(out, "noclip: boxes can't start:") || !strings.Contains(out, tc.want) {
				t.Fatal(out)
			}
			if s.boxTables() {
				t.Fatal("box tables installed")
			}
		})
	}
}

// The first box of an ordinary hub turns boxes on without a restart.
func TestHubBoxes(t *testing.T) {
	s := newServe(t)
	hubEnv(t, s.root+"/home", s.env)
	db, err := store.Open(s.root + "/state")
	createCheck(t, err)
	h := &hubBoxes{db: db}
	defer h.close()
	installed := func() (n int) {
		createCheck(t, db.DB.QueryRow(`SELECT count(*) FROM meta WHERE k='box_schema'`).Scan(&n))
		return n
	}
	failed := func(want string) {
		t.Helper()
		if m, err := h.on(); m != nil || err == nil || !strings.Contains(err.Error(), want) || installed() != 0 {
			t.Fatal(m, err)
		}
	}
	other, err := boxes.LockRuntime(s.root + "/run")
	createCheck(t, err)
	failed("serving one hub")
	other.Close()
	// Tables that can't be installed release the lock and leave the store in use.
	_, err = db.DB.Exec("CREATE TABLE box_stray(x)")
	createCheck(t, err)
	failed("box objects without a version")
	s.locked(false)
	_, err = db.DB.Exec("DROP TABLE box_stray")
	createCheck(t, err)

	var group sync.WaitGroup
	got := make([]*boxes.Manager, 4)
	for i := range got {
		group.Go(func() {
			m, err := h.on()
			if err != nil {
				t.Error(err)
			}
			got[i] = m
		})
	}
	group.Wait()
	if one := slices.Compact(got); len(one) != 1 || one[0] == nil || one[0] != h.manager || installed() != 1 {
		t.Fatal(one)
	}
	s.locked(true)
	if h.manager.Attach(db) == nil {
		t.Fatal("manager left without the store")
	}
	h.close()
	s.locked(false)
	if _, err := h.on(); err == nil {
		t.Fatal("turned on after shutdown")
	}
	// Startup's reason to keep boxes off holds later too.
	kept := errors.New("units unlisted")
	if m, err := (&hubBoxes{off: kept}).on(); m != nil || err != kept {
		t.Fatal(m, err)
	}
}

// Shutdown is bounded while a creation is stuck, and neither closes the store
// nor frees the lock under it.
func TestHubBoxesStuckCreation(t *testing.T) {
	e := createEnv(t)
	setup := e.setup(t)
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	setup.Prepare = func(context.Context, string, []string, boxes.SaveFolder) ([]string, error) {
		close(entered)
		<-release
		return nil, nil
	}
	h := &hubBoxes{db: e.db, manager: e.m}
	e.m = nil // closed here
	done := make(chan error, 1)
	go func() {
		_, err := h.manager.Create(context.Background(), e.q, setup)
		done <- err
	}()
	<-entered
	start := time.Now()
	h.close()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatal("shutdown waited", d)
	}
	if err := h.db.DB.Ping(); err != nil {
		t.Fatal("store closed under a box call:", err)
	}
	if _, err := boxes.LockRuntime(e.root + "/run"); err == nil {
		t.Fatal("lock freed under a box call")
	}
	free()
	if err := <-done; err == nil {
		t.Fatal("a creation finished after shutdown")
	}
	// The store stays open for the process to end with. The lock is freed.
	var m *boxes.Manager
	for until := time.Now().Add(5 * time.Second); m == nil; time.Sleep(10 * time.Millisecond) {
		var err error
		if m, err = boxes.LockRuntime(e.root + "/run"); err != nil && time.Now().After(until) {
			t.Fatal(err)
		}
	}
	m.Close()
}

// A listener that can't open ends startup with its cause, and a retry works.
func TestServeBoxesListenerFails(t *testing.T) {
	s, id := boxHost(t)
	s.unit(id, "running")
	l, err := net.Listen("unix", s.root+"/web.sock")
	createCheck(t, err)
	s.refused("another hub is running")
	s.locked(false)
	createCheck(t, l.Close())
	s.up()
	s.stop()
}

// Restart with no settings left to tell startup that a box was ever used.
// The user manager is the fixture's script. No real unit is consulted.
func TestDeleteServeRestart(t *testing.T) {
	for _, mode := range []string{"web", "headless"} {
		t.Run(mode, func(t *testing.T) {
			e := createEnv(t)
			id := e.done(t, "").ID
			wantTestFile(t, e.home(id)+loginB, marker+loginB)
			_, err := e.db.DB.Exec("UPDATE boxes SET phase='deleting' WHERE id=?", id)
			createCheck(t, err)
			createCheck(t, os.Remove(e.file(id)))
			e.close()
			// Neither directory may tip off startup. Only the deleting row
			// tells it to turn boxes on and finish removing the home.
			createCheck(t, os.Remove(filepath.Dir(e.file(id))))
			createCheck(t, os.Remove(e.root+"/state/boxes"))

			s := serveAt(t, e.root)
			s.unit(id, "dead")
			if mode == "headless" {
				s.args = []string{"--headless"}
			}
			s.up()
			db, err := sql.Open("sqlite", "file:"+e.root+"/state/hub.db?mode=ro&_pragma=busy_timeout(5000)")
			createCheck(t, err)
			defer db.Close()
			for until := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				var left int
				createCheck(t, db.QueryRow("SELECT count(*) FROM boxes WHERE id=?", id).Scan(&left))
				if left == 0 {
					break
				}
				if time.Now().After(until) {
					t.Fatalf("records left at restart: %s\n%s", s.calls(), s.stop())
				}
			}
			s.stop()
			if _, err := os.Stat(e.home(id)); !os.IsNotExist(err) {
				t.Fatal("home left at restart", err)
			}
			wantTestFile(t, e.root+"/home"+loginB, marker+loginB)
		})
	}
}
