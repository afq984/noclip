package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/api"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/store"
)

// hostFiles is every file below root's home and settings, with its mode.
func hostFiles(t *testing.T, root string, under ...string) []string {
	t.Helper()
	var all []string
	for _, dir := range under {
		createCheck(t, filepath.WalkDir(root+dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err == nil {
				all = append(all, strings.TrimPrefix(path, root)+" "+info.Mode().String())
			}
			return err
		}))
	}
	return all
}

// unitCalls is what was asked of the host's unit.
type unitCalls struct {
	mu  sync.Mutex
	ops []string
}

func (u *unitCalls) add(op string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.ops = append(u.ops, op)
}

func (u *unitCalls) all() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.ops)
}

// hostSetups is what a serving hub with the host on passes to the manager.
func (e *creationEnv) hostSetups(t *testing.T, units *unitCalls) boxes.Setup {
	t.Helper()
	h := &hubBoxes{db: e.db, hostAgents: true}
	s, err := h.setups(e.h)
	createCheck(t, err)
	if s.Host == nil {
		t.Fatal("no host")
	}
	s.Host.Unit = func(_ context.Context, id, op string) (string, error) {
		if id != launch.HostID {
			t.Fatal("the host's setup on box ", id)
		}
		units.add(op)
		if op == "start" {
			return "", errors.New("no units in a test")
		}
		return "", nil
	}
	return s
}

// The host's record is made without Create, so nothing is ever copied into the
// home it names, which is the user's own.
func TestHostRecordLeavesTheHomeAlone(t *testing.T) {
	e := createEnv(t)
	before := hostFiles(t, e.root, "/home")
	var units unitCalls
	s := e.hostSetups(t, &units)
	host := *s.Host
	if host.Ready != nil || host.Prepare != nil || host.Publish != nil || host.Home != e.root+"/home" {
		t.Fatalf("the host's setup can fill a home: %+v", host)
	}
	for range 2 {
		createCheck(t, e.m.RecordHost(t.Context(), host))
	}
	e.row(t, launch.HostID, "stopped", 1)
	var device, key string
	createCheck(t, e.db.DB.QueryRow("SELECT create_device,create_key FROM boxes WHERE id='host'").Scan(&device, &key))
	if device != "host" || strings.HasPrefix(device, "dev_") {
		t.Fatal(device)
	}

	// No creation reaches the record, whatever it asks, and the host's setup
	// creates nothing.
	for _, q := range []boxes.CreateRequest{{Device: device, Key: key, Label: "Host", Harnesses: []string{"claude"}}, e.q} {
		if q.Device == "host" {
			if b, err := e.m.Create(t.Context(), q, e.setup(t)); err == nil || b.ID != "" {
				t.Fatal("a creation as the host: ", b, err)
			}
			continue
		}
		if b, err := e.m.Create(t.Context(), q, host); err == nil || b.ID != "" {
			t.Fatal("a box created with the host's setup: ", b, err)
		}
	}
	// A record still creating is not finished from outside Create either.
	createCheck(t, e.m.Supervise(t.Context(), s))

	// The start writes the host's settings, and nothing in the home.
	if err := e.m.SetRunning(t.Context(), launch.HostID, s, true); err == nil {
		t.Fatal("started without a unit")
	}
	if !slices.Contains(units.all(), "start") {
		t.Fatal(units.all())
	}
	got, err := launch.ReadHostSettings(e.root + "/cfg")
	createCheck(t, err)
	if got != (launch.HostSettings{Program: boxName(embeddedBox), State: e.root + "/state"}) {
		t.Fatal(got)
	}
	if after := hostFiles(t, e.root, "/home"); !slices.Equal(before, after) {
		t.Fatalf("the home changed: %q", after)
	}
	for name, want := range map[string][]byte{"noclip-msg": embeddedMsg, "noclip-ops": embeddedOps} {
		if got, err := os.ReadFile(e.root + "/data/noclip/box-programs/" + name); err != nil || !bytes.Equal(got, want) {
			t.Fatal(name, err)
		}
	}
	made := strings.Join(hostFiles(t, e.root, "/data"), "\n")
	if !strings.Contains(made, "/data/noclip/box-programs/"+boxName(embeddedBox)) || strings.Contains(made, "/data/noclip/boxes") {
		t.Fatalf("data: %q", made)
	}
	// Off, or with a setup that isn't the host's, nothing is done with it.
	asked := len(units.all())
	s.Host = nil
	if e.m.SetRunning(t.Context(), launch.HostID, s, true) == nil || e.m.RecordHost(t.Context(), s) == nil || len(units.all()) != asked {
		t.Fatal("the host ran with a box's setup: ", units.all())
	}
}

// With boxes off the host is still there, and no box can be reached through it.
func TestHostWithoutBoxes(t *testing.T) {
	e := createEnv(t)
	h := &hubBoxes{db: e.db, hostAgents: true, off: errors.New("boxes are off")}
	s, err := h.setups(e.h)
	if err == nil || s.Host == nil || !s.NoBoxes || s.Prepare != nil {
		t.Fatal(s, err)
	}
	if _, ok := s.For("b-one"); ok {
		t.Fatal("a box, with boxes off")
	}
	if own, ok := s.For(launch.HostID); !ok || !own.Unboxed {
		t.Fatal(own, ok)
	}
	h.hostAgents = false
	if s, err := h.setups(e.h); err == nil || s.Host != nil {
		t.Fatal("host without the opt-in: ", s, err)
	}
}

// Turned off, a host recorded earlier stays out of the app's list, whatever is told
// of the boxes.
func TestHostChanges(t *testing.T) {
	e := createEnv(t)
	host := *e.hostSetups(t, new(unitCalls)).Host
	e.m.Close()
	for _, on := range []bool{true, false} {
		var told []string
		h := &hubBoxes{db: e.db, hostAgents: on, tell: func(b hub.Box) { told = append(told, b.Box) }, read: func(string) {}}
		m, err := h.on()
		createCheck(t, err)
		createCheck(t, m.RecordHost(t.Context(), host)) // tells of it, also when it's there
		m.Close()
		if (len(told) == 1) != on {
			t.Errorf("on: %v, told of %q", on, told)
		}
	}
}

// A host agent gets these of the hub's variables and no others, so herdr's
// hooks can't take it for the agent of the pane the hub was started in.
func TestHostEnvironment(t *testing.T) {
	e := createEnv(t)
	for name, v := range map[string]string{"SSH_AUTH_SOCK": "/run/agent", "DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/bus",
		"USER": "me", "SHELL": "/bin/sh", "HERDR_PANE_ID": "7", "HERDR_SOCKET_PATH": "/run/herdr", "ANTHROPIC_API_KEY": "key", "LD_PRELOAD": "x"} {
		t.Setenv(name, v)
	}
	s, err := e.h.hostSetup()
	createCheck(t, err)
	want := []string{"XDG_RUNTIME_DIR=" + e.root + "/run", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/bus", "SSH_AUTH_SOCK=/run/agent", "USER=me", "SHELL=/bin/sh"}
	if !slices.Equal(s.Env, want) {
		t.Fatalf("%q", s.Env)
	}
}

// Off, the app isn't told of a host recorded earlier, and a unit that may still
// run is named in the log. On, the host is in the list, and the boxes being off
// doesn't take the list away.
func TestServeHost(t *testing.T) {
	s := newServe(t)
	putTestFile(t, s.root+"/cfg/systemd/user/noclip-host.service", "")
	putTestFile(t, s.root+"/home/units/noclip-host.service", "dead\n")
	s.config("unix:" + s.root + "/web.sock")
	configured, err := os.ReadFile(s.root + "/cfg/noclip/noclip.toml")
	createCheck(t, err)
	off, folders, browse, binds := false, false, false, false // what the app was last offered
	list := func() []hub.Box {
		welcome, snapshot := s.app(t)
		off = strings.Contains(string(welcome["boxes"]), `"off"`)
		folders = strings.Contains(string(welcome["boxes"]), `"folders":true`)
		binds = strings.Contains(string(welcome["boxes"]), `"bindMounts":true`)
		browse = strings.Contains(string(welcome["boxes"]), `"browse":true`)
		var all []hub.Box
		if raw := snapshot["boxes"]; raw != nil {
			createCheck(t, json.Unmarshal(raw, &all))
		}
		return all
	}
	s.up()
	if got := list(); len(got) != 0 || folders || browse {
		t.Fatal(got)
	}
	s.stop()
	if s.boxTables() || s.calls() != "" {
		t.Fatal("host work without the opt-in")
	}

	// The hub starts the unit while it already serves, so a stop can come first.
	starts := func() int { return strings.Count(s.calls(), "start noclip-host.service") }
	started := func(before int, what string) {
		t.Helper()
		for until := time.Now().Add(20 * time.Second); starts() == before; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(until) {
				t.Fatalf("%s isn't started: %s", what, s.calls())
			}
		}
	}
	for _, listen := range []string{"unix:" + s.root + "/web.sock", "127.0.0.1:0"} {
		putTestFile(t, s.root+"/cfg/noclip/noclip.toml", strings.Replace(string(configured), "unix:"+s.root+"/web.sock", listen, 1)+"host_agents = true\n")
		before := starts()
		s.up()
		got := list()
		if off {
			t.Fatal(listen, ": the app would hide the host")
		}
		if len(got) != 1 || got[0].Box != "host" || got[0].Kind != "host" || got[0].Label != "Host" || !slices.Equal(got[0].Harnesses, []string{"claude", "codex", "agy"}) {
			t.Fatalf("%s: %+v", listen, got)
		}
		if !folders || !browse {
			t.Fatal("Host lacks the folder picker or file browser")
		}
		if binds != strings.HasPrefix(listen, "unix:") { // on TCP, container boxes are off
			t.Fatal(listen, ": bind mounts offered:", binds)
		}
		if strings.HasPrefix(listen, "unix:") {
			p := s.phone(t)
			p.send(t, map[string]any{"t": "folder.list", "box": "host", "folder": ""})
			p.until(t, func() bool { return p.last["folder.listed"] != nil || p.last["err"] != nil })
			p.c.CloseNow()
			if value[string](p.last["folder.listed"], "folder") != "~" {
				t.Fatal(p.last["err"])
			}
		}
		started(before, listen+": the host")
		out := s.stop()
		if strings.Contains(out, "boxes are off") {
			t.Fatalf("a hub that only has the host: %s", out)
		}
	}
	if strings.Contains(s.calls(), "noclip-box@") {
		t.Fatal(s.calls())
	}

	// A stop that needed SIGKILL, or a crash, leaves the unit failed with
	// nothing in it: the next hub starts it all the same, with no reset.
	putTestFile(t, s.root+"/home/units/noclip-host.service", "failed\n")
	before := starts()
	s.up()
	started(before, "a failed unit")
	s.stop()
	if strings.Contains(s.calls(), "reset-failed") {
		t.Fatal(s.calls())
	}

	// The fake user manager refused the start. A hub killed while starting, or
	// one that started it, leaves a unit that may run.
	db, err := store.OpenWithBoxes(s.root + "/state")
	createCheck(t, err)
	_, err = db.DB.Exec("UPDATE boxes SET phase='running',launch_revision=1 WHERE id='host'")
	createCheck(t, err)
	createCheck(t, db.Close())
	putTestFile(t, s.root+"/cfg/noclip/noclip.toml", string(configured))
	s.up()
	if got := list(); len(got) != 0 {
		t.Fatalf("off, but listed: %+v", got)
	}
	if out := s.stop(); !strings.Contains(out, "systemctl --user stop noclip-host.service") {
		t.Fatalf("the log doesn't name the unit: %q", out)
	}
}

// With the host on and boxes off, a box's agent.start saves nothing and says so.
func TestHostStartAgentWithBoxesOff(t *testing.T) {
	e := createEnv(t)
	h := &hubBoxes{db: e.db, hostAgents: true, off: errors.New("the hub listens on TCP")}
	e.close()
	db, err := store.OpenWithBoxes(e.h.State)
	createCheck(t, err)
	defer db.Close()
	h.db = db
	defer h.close()
	_, err = h.start(e.h)(t.Context(), boxes.AgentStart{Box: "b-one", Device: "dev_phone", Key: "k", Harness: "claude"})
	if why, ok := errors.AsType[api.BoxesOff](err); !ok || why != "the hub listens on TCP" || errors.Is(err, boxes.ErrUnknown) {
		t.Fatal(err)
	}
	// Nor does a stop look anything up.
	err = h.stop(e.h)(t.Context(), boxes.AgentStop{Box: "b-one", Agent: "a-1", Run: "j-1", Device: "dev_phone", Key: "k"})
	if _, ok := errors.AsType[api.BoxesOff](err); !ok {
		t.Fatal(err)
	}
	_, err = h.resume(e.h)(t.Context(), boxes.AgentResume{Box: "b-one", Agent: "a-1", Run: "j-1", Device: "dev_phone", Key: "k"})
	if _, ok := errors.AsType[api.BoxesOff](err); !ok {
		t.Fatal(err)
	}
}

// The host's folders follow the hub's, so it starts after they moved.
func TestHostFollowsItsFolders(t *testing.T) {
	e := createEnv(t)
	var units unitCalls
	s := e.hostSetups(t, &units)
	createCheck(t, e.m.RecordHost(t.Context(), *s.Host))
	for _, name := range []string{"home2", "cfg2", "data2"} {
		createCheck(t, os.Mkdir(e.root+"/"+name, 0700))
	}
	s.Host.Home, s.Host.ConfigHome, s.Host.DataHome = e.root+"/home2", e.root+"/cfg2", e.root+"/data2"
	s.Host.Settings.State = e.root + "/state2"
	t.Setenv("HOME", e.root+"/home2")
	t.Setenv("XDG_CONFIG_HOME", e.root+"/cfg2")
	t.Setenv("XDG_DATA_HOME", e.root+"/data2")
	moved := e.h
	moved.State = e.root + "/state2"
	host, err := moved.hostSetup()
	createCheck(t, err)
	host.Unit = s.Host.Unit
	s.Host = &host
	// The start fails in this stand-in, but not for the folders: a stopped host takes them.
	err = e.m.SetRunning(t.Context(), launch.HostID, s, true)
	if _, refused := errors.AsType[boxes.Moved](err); err == nil || refused {
		t.Fatal(err, units.all())
	}
	if !slices.Contains(units.all(), "start") {
		t.Fatal("never asked to start: ", units.all())
	}
	got, err := launch.ReadHostSettings(e.root + "/cfg2")
	createCheck(t, err)
	if got.State != e.root+"/state2" {
		t.Fatal(got)
	}
	var home, state string
	createCheck(t, e.db.DB.QueryRow("SELECT home,state_dir FROM boxes WHERE id='host'").Scan(&home, &state))
	if home != e.root+"/home2" || state != e.root+"/state2" {
		t.Fatal(home, state)
	}
}

// A host that can't be recorded leaves the boxes open.
func TestServeHostFaultLeavesBoxes(t *testing.T) {
	e := createEnv(t)
	gone := e.starting(t, "gone")
	// Another record has what the host's would: it can't be saved.
	_, err := e.db.DB.Exec("UPDATE boxes SET create_device='host',create_key='host' WHERE id=?", gone)
	createCheck(t, err)
	e.close()
	s := serveAt(t, e.root)
	configured, err := os.ReadFile(e.root + "/cfg/noclip/noclip.toml")
	createCheck(t, err)
	putTestFile(t, e.root+"/cfg/noclip/noclip.toml", string(configured)+"host_agents = true\n")
	s.unit(gone, "dead")
	s.up()
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, snapshot := s.app(t)
		var listed []hub.Box
		createCheck(t, json.Unmarshal(snapshot["boxes"], &listed))
		if len(listed) == 1 && listed[0].Box == gone && listed[0].Phase == "stopped" {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("the box was left: %+v", listed)
		}
	}
	if out := s.stop(); !strings.Contains(out, "the host can't be recorded") {
		t.Fatalf("%q", out)
	}
}

// The app shows why the host can't be started beside an agent's folder, so it
// says which of its own it is.
func TestHostInstallFailureSaysWhere(t *testing.T) {
	e := createEnv(t)
	for _, c := range []struct{ variable, dir, want string }{
		{"XDG_DATA_HOME", "/no-data", "the host's program can't be installed in ~/no-data/noclip: no such file or directory"},
		{"XDG_CONFIG_HOME", "/no-config", "the host's settings can't be written in ~/no-config/noclip/host: no such file or directory"},
	} {
		t.Run(c.variable, func(t *testing.T) {
			t.Setenv(c.variable, e.root+"/home"+c.dir)
			host, err := e.h.hostSetup()
			createCheck(t, err)
			err = host.Republish(launch.HostID, host.Settings, nil)
			if why, ok := errors.AsType[api.NotSetUp](err); !ok || why.Error() != c.want {
				t.Fatal(err)
			}
		})
	}
}
