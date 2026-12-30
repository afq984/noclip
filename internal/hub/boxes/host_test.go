package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
)

// hostFleet is a fleet of one box with the host on, its record made. The host's
// unit is the fleet's too, with the real box program.
func hostFleet(t *testing.T) *fleet {
	t.Helper()
	f := newFleet(t, 1)
	host := f.s
	host.Unboxed, host.Ready, host.Prepare, host.Publish = true, nil, nil, nil
	host.Republish = func(_ string, want launch.Settings, _ SaveFolder) error {
		b, err := json.Marshal(launch.HostSettings{Program: want.Program, State: want.State})
		if err != nil {
			return err
		}
		dir := filepath.Join(host.ConfigHome, "noclip/host")
		return errors.Join(os.MkdirAll(dir, 0700), os.WriteFile(filepath.Join(dir, "settings.json"), b, 0600))
	}
	f.s.Host = &host
	f.ids = append(f.ids, launch.HostID)
	check(t, f.m.RecordHost(t.Context(), host))
	return f
}

// An agent on the host starts the host, runs in the folder its links lead to,
// and gets what the setup names beside a box's environment. The next hub opens
// the host again.
func TestStartAgentOnHost(t *testing.T) {
	f := hostFleet(t)
	f.s.Host.Env = []string{"SSH_AUTH_SOCK=/run/agent"}
	f.s.Host.RunKey = []byte("key")
	// The stand-in says where it runs and with what.
	said := filepath.Join(t.TempDir(), "said")
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\n{ pwd; /usr/bin/env; } > "+said+".tmp; /bin/mv "+said+".tmp "+said+
		"; exec /bin/cat >/dev/null\n"), 0700))
	// A folder no box has, reached by a link.
	outside := t.TempDir()
	real, err := filepath.EvalSymlinks(outside)
	check(t, err)
	link := filepath.Join(f.s.Home, "link")
	check(t, os.Symlink(outside, link))
	t.Setenv("TEST_PARENT_ID", "7")

	q := AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude", Folder: "link"}
	off := f.s
	off.Host = nil
	if got, err := f.m.StartAgent(t.Context(), off, q); !errors.Is(err, ErrNotOpen) {
		t.Fatal("the host ran while off: ", got, err)
	}
	first, err := f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	var out []byte
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if out, err = os.ReadFile(said); err == nil {
			break
		} else if time.Now().After(until) {
			t.Fatal("the CLI didn't run")
		}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if lines[0] != real {
		t.Fatalf("ran in %s, not %s", lines[0], real)
	}
	for _, want := range []string{"HOME=" + f.s.Home, "SSH_AUTH_SOCK=/run/agent", hostCommandLimit, "LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1",
		"NOCLIP_MSG_SOCKET=" + filepath.Join(f.s.Settings.State, "boxes/host/msg.sock")} {
		if !strings.Contains(string(out), "\n"+want+"\n") {
			t.Fatalf("no %s in:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "TEST_PARENT_") {
		t.Fatalf("inherited from parent:\n%s", out)
	}
	agents, bad, err := Agents(t.Context(), f.db, launch.HostID, untold)
	check(t, errors.Join(bad, err))
	if a := agents[0]; a.Cwd != real || a.Term != first.Agent {
		t.Fatal(a)
	}
	// The request is saved as typed, so a repeat is the same agent.
	if again, err := f.m.StartAgent(t.Context(), f.s, q); err != nil || again != first {
		t.Fatal(again, err)
	}

	// The supervisor has the host's own setup, and keeps it through a restart.
	f.opened(t, launch.HostID)
	f.hub(t)
	f.opened(t, launch.HostID)
}

// A refused folder saves no agent and starts no host.
func TestStartAgentOnHostRefused(t *testing.T) {
	f := hostFleet(t)
	journal := filepath.Join(f.s.Settings.State, "boxes", f.ids[0])
	check(t, os.MkdirAll(journal, 0700))
	_, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "no", Box: launch.HostID, Harness: "claude", Folder: journal})
	var saved int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_starts").Scan(&saved))
	if !errors.Is(err, ErrFolder) || f.units[launch.HostID] != nil || saved != 0 {
		t.Fatal(err, saved)
	}
}

// The setup is chosen by the box's ID: the host never gets a box's, a box never
// the host's, and what is off is refused.
func TestSetupFor(t *testing.T) {
	host := Setup{Unboxed: true, Home: "/host"}
	both := Setup{Home: "/box", Host: &host}
	for _, tc := range []struct {
		from  Setup
		id    string
		home  string
		taken bool
	}{
		{both, launch.HostID, "/host", true},
		{both, "b-one", "/box", true},
		{Setup{Home: "/box"}, launch.HostID, "", false},
		{Setup{NoBoxes: true, Host: &host}, "b-one", "", false},
		{Setup{NoBoxes: true, Host: &host}, launch.HostID, "/host", true},
		{host, launch.HostID, "/host", true},
		{host, "b-one", "", false},
	} {
		got, ok := tc.from.For(tc.id)
		if ok != tc.taken || ok && got.Home != tc.home {
			t.Fatalf("%+v for %s: %+v %v", tc.from, tc.id, got, ok)
		}
	}
	f := hostFleet(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// A hub supervises only what has a setup: with boxes off the host, and with
	// the host off the boxes.
	check(t, f.m.SetRunning(ctx, launch.HostID, f.s, true))
	check(t, f.m.SetRunning(ctx, f.ids[0], f.s, true))
	all := f.s
	for _, off := range []func(*Setup){func(s *Setup) { s.NoBoxes = true }, func(s *Setup) { s.Host = nil }} {
		f.s = all
		off(&f.s)
		f.hub(t)
		if n := f.m.supervised(); n != 1 {
			t.Fatal("supervised ", n)
		}
	}
	f.s = all
	f.hub(t)
	check(t, f.m.SetRunning(ctx, launch.HostID, f.s, false))
	// Without its own setup the host is left alone.
	off := f.s
	off.Host = nil
	if f.m.SetRunning(ctx, launch.HostID, off, true) == nil || f.units[launch.HostID] != nil {
		t.Fatal("the host ran with a box's setup")
	}
	if _, _, err := f.create(ctx, CreateRequest{Device: "host", Key: "new", Label: "x", Harnesses: []string{"claude"}}, paths); err == nil {
		t.Fatal("a box by the host's device")
	}
}

// A conversation noclip didn't start goes on as a host agent, in its folder,
// once: not while a program has it open, and never as two agents.
func TestStartAgentTakesOver(t *testing.T) {
	f := hostFleet(t)
	f.s.Host.RunKey = []byte("key")
	said := filepath.Join(t.TempDir(), "said")
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\n{ pwd; echo \"$*\"; } > "+said+".tmp; /bin/mv "+said+".tmp "+said+
		"; exec /bin/cat >/dev/null\n"), 0700))
	work, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	const session = "11111111-2222-4333-8444-555555555555"
	found := 0
	in := func(folder string) func() (string, string, bool) {
		return func() (string, string, bool) { found++; return folder, "Fix the heron", true }
	}
	q := AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude", Session: session, Conversation: in(work)}
	refused := func(what string, q AgentStart, want error) {
		t.Helper()
		_, err := f.m.StartAgent(t.Context(), f.s, q)
		var saved int // a look for who holds the session is a helper's start
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_drivers").Scan(&saved))
		if !errors.Is(err, want) || saved != 0 {
			t.Fatal(what, err, saved)
		}
	}
	gone := q
	gone.Conversation = func() (string, string, bool) { return "", "", false }
	refused("no conversation", gone, ErrNoConversation)
	link := filepath.Join(f.s.Home, "link")
	check(t, os.Symlink(work, link))
	moved := q
	moved.Conversation = in(link)
	refused("a link stands where it ran", moved, ErrFolder)

	// A terminal's Claude Code has it open.
	holder := exec.Command("/bin/sleep", "60")
	check(t, holder.Start())
	t.Cleanup(func() { holder.Process.Kill(); holder.Wait() })
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", holder.Process.Pid))
	check(t, err)
	_, after, _ := strings.Cut(string(stat), ") ")
	domain, err := os.Readlink("/proc/self/ns/pid")
	check(t, err)
	registry := filepath.Join(f.s.Home, ".claude/sessions", fmt.Sprintf("%d.json", holder.Process.Pid))
	machine, _ := os.ReadFile("/etc/machine-id") // none in a sandbox
	check(t, os.MkdirAll(filepath.Dir(registry), 0700))
	entry, err := json.Marshal(map[string]any{"pid": holder.Process.Pid, "sessionId": session,
		"procStart": strings.Fields(after)[19], "pidDomain": "linux:" + strings.TrimSpace(string(machine)) + ":" + domain})
	check(t, err)
	check(t, os.WriteFile(registry, entry, 0600))
	// The host runs by now, and may still be opening.
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err = f.m.StartAgent(t.Context(), f.s, q); !errors.Is(err, ErrNotOpen) || time.Now().After(until) {
			break
		}
	}
	refused("held", q, Refusal("session_held"))
	check(t, os.Remove(registry))

	q.AcceptIncompleteScan = true // the test's own user may run a real one
	// The first try fails before it is ready: it stays listed, without the
	// conversation, which the next one has.
	program, err := os.ReadFile(cli)
	check(t, err)
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0700))
	failed, err := f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	until(t, "the failed try", func() bool {
		a, err := readAgent(t.Context(), f.db, launch.HostID, failed.Agent)
		return err == nil && a.Driver.State == "failed"
	})
	if a, err := readAgent(t.Context(), f.db, launch.HostID, failed.Agent); err != nil || a.Conv != nil || a.Session != "" {
		t.Fatal(a.Conv, a.Session, err)
	}
	check(t, os.WriteFile(cli, program, 0700))
	q.Key = "again"
	first, err := f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	var out []byte
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if out, err = os.ReadFile(said); err == nil {
			break
		} else if time.Now().After(until) {
			t.Fatal("the CLI didn't run")
		}
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if lines[0] != work || !strings.Contains(lines[1], "--resume "+session+" --system-prompt-snapshot off") {
		t.Fatal(lines)
	}
	a, err := readAgent(t.Context(), f.db, launch.HostID, first.Agent)
	check(t, err)
	if a.Conv == nil || a.Session != session || a.Name != "Fix the heron" || a.Cwd != work {
		t.Fatal(a.Session, a.Name, a.Cwd)
	}
	asked := found
	if again, err := f.m.StartAgent(t.Context(), f.s, q); err != nil || again != first || found != asked {
		t.Fatal(again, err, found)
	}
	q.Key = "two"
	_, err = f.m.StartAgent(t.Context(), f.s, q)
	if taken, ok := errors.AsType[Taken](err); !ok || taken != (Taken{launch.HostID, first.Agent}) {
		t.Fatal("twice: ", err)
	}
}

// A host whose record says running is ended and moved to the hub's new runtime
// folder once it is proven gone, as after a reboot with another user ID; never
// while it may run.
func TestHostRuntimeFolderMoved(t *testing.T) {
	f := hostFleet(t)
	ctx := t.Context()
	check(t, f.m.SetRunning(ctx, launch.HostID, f.s, true))
	f.agent(t, launch.HostID, "one", "while needed; do sleep .02; done")
	until(t, "the agent", func() bool { return f.run(t, launch.HostID, "one") == "ready open - kept live" })
	old := f.s.RuntimeDir
	short, err := os.MkdirTemp("", "run")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(short) })
	// The next hub has another runtime folder.
	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("shutdown left a box call behind")
	}
	f.reopen(t)
	f.s.RuntimeDir, f.s.Host.RuntimeDir = short, short
	f.m = lockRoot(t, short)
	check(t, f.m.Attach(f.db))
	f.m.OnChange(f.tell)
	recorded := func() (got string) {
		t.Helper()
		b, err := f.load(t.Context(), launch.HostID)
		check(t, err)
		return b.Phase + " " + b.RuntimeDir
	}
	refused := func(what string, s Setup, says string) {
		t.Helper()
		starts := f.count
		if why, moved := errors.AsType[Moved](f.m.SetRunning(ctx, launch.HostID, s, true)); !moved || !strings.Contains(why.Error(), says) {
			t.Fatal(what, "was not refused as such:", why)
		}
		if recorded() != "running "+old || f.count != starts || f.run(t, launch.HostID, "one") != "ready open - kept live" {
			t.Fatal(what, "changed something:", recorded(), f.count, f.run(t, launch.HostID, "one"))
		}
	}
	refused("a running unit", f.s, "still runs")
	with := func(unit string, err error) Setup {
		s, host := f.s, *f.s.Host
		host.Unit = func(_ context.Context, _, op string) (string, error) {
			if op != "show" {
				t.Fatal("asked to", op)
			}
			return unit, err
		}
		s.Host = &host
		return s
	}
	refused("a unit that can't be asked about", with("", errors.New("no user manager")), "can't tell")
	// Another service manager has no such unit, but the box still listens.
	refused("a listening box", with("", nil), "can't tell")

	// A new agent is told why.
	check(t, os.Mkdir(filepath.Join(f.s.Home, "work"), 0700))
	_, err = f.m.StartAgent(ctx, f.s, AgentStart{Device: "dev_phone", Key: "two", Box: launch.HostID, Harness: "claude", Folder: "work"})
	if why, ok := errors.AsType[Moved](err); !ok || !why.Running || !errors.Is(err, ErrNotOpen) {
		t.Fatal("agent.start was refused with", err)
	}

	// Nor does a hub that nobody asks end it, however often it looks.
	var looks atomic.Int32
	unit := f.s.Host.Unit
	f.s.Host.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op == "show" {
			looks.Add(1)
		}
		return unit(ctx, id, op)
	}
	f.hub(t) // which only supervises
	until(t, "two looks", func() bool { return looks.Load() > 1 || !strings.HasPrefix(recorded(), "running") })
	if recorded() != "running "+old || f.run(t, launch.HostID, "one") != "ready open - kept live" {
		t.Fatal("supervision changed something:", recorded(), f.run(t, launch.HostID, "one"))
	}

	// The reboot: the box is gone, and its folder with it.
	_, err = f.unit(launch.HostID, "stop")
	check(t, err)
	check(t, os.RemoveAll(launch.SocketPath(old, launch.HostID)))
	// A Stop doesn't move it, and says that it has ended.
	if why, moved := errors.AsType[Moved](f.m.SetRunning(ctx, launch.HostID, f.s, false)); !moved ||
		!strings.Contains(why.Error(), "the host has ended") || strings.Contains(why.Error(), "can't tell") {
		t.Fatal("a Stop of an ended host was refused with", why)
	}
	check(t, f.m.SetRunning(ctx, launch.HostID, f.s, true))
	f.opened(t, launch.HostID)
	if got := recorded(); got != "running "+short {
		t.Fatal(got)
	}
	if got := f.run(t, launch.HostID, "one"); !strings.HasSuffix(got, " ended") {
		t.Fatal("the old agent reads", got)
	}
}

// The host dies with the hub down. The next hub ends it by itself, whether or
// not the runtime folder is the same, and Resume works.
func TestHostRebootResumes(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprint("moved ", moved), func(t *testing.T) {
			f := hostFleet(t)
			cli := filepath.Join(f.s.Home, ".local/bin/claude")
			check(t, os.MkdirAll(filepath.Dir(cli), 0700))
			check(t, os.WriteFile(cli, []byte("#!/bin/sh\nset -- "+t.TempDir()+"\nexport PATH=/usr/bin:/bin\n"+answers+"while read -r line; do :; done\n"), 0700))
			check(t, os.Mkdir(filepath.Join(f.s.Home, "work"), 0700))
			a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude", Folder: "work"})
			check(t, err)
			until(t, "the agent", func() bool { return strings.HasPrefix(f.run(t, launch.HostID, a.Agent), "ready open") })
			f.m.Bar()
			if !f.m.Close() {
				t.Fatal("shutdown left a box call behind")
			}
			_, err = f.unit(launch.HostID, "stop")
			check(t, err)
			if moved {
				check(t, os.RemoveAll(filepath.Join(f.s.RuntimeDir, "noclip/boxes", launch.HostID)))
				short, err := os.MkdirTemp("", "run")
				check(t, err)
				t.Cleanup(func() { os.RemoveAll(short) })
				f.s.RuntimeDir, f.s.Host.RuntimeDir = short, short
			}
			f.hub(t) // which only supervises
			until(t, "the agent to be ended", func() bool { return f.driverOf(t, launch.HostID, a.Agent).Resume })
			_, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "again", Box: launch.HostID, Agent: a.Agent, Run: a.Run})
			check(t, err)
		})
	}
}

// Every doubt about a host of another runtime folder counts as it running.
func TestHostGone(t *testing.T) {
	ctx := t.Context()
	at := func() box {
		dir, err := os.MkdirTemp("", "run")
		check(t, err)
		t.Cleanup(func() { os.RemoveAll(dir) })
		return box{ID: launch.HostID, roots: roots{RuntimeDir: dir}}
	}
	unit := func(invocation string, err error) Setup {
		return Setup{Unit: func(context.Context, string, string) (string, error) { return invocation, err }}
	}
	ended := unit("", nil)
	if err := hostGone(ctx, ended, at()); err != nil {
		t.Error("an ended one:", err)
	}
	// A socket file that nothing holds is left by a box that was killed.
	stale := at()
	path := launch.SocketPath(stale.RuntimeDir, launch.HostID)
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path})
	check(t, err)
	l.SetUnlinkOnClose(false)
	if hostGone(ctx, ended, stale) == nil {
		t.Error("a listening one passes")
	}
	check(t, l.Close())
	if err := hostGone(ctx, ended, stale); err != nil {
		t.Error("a killed one:", err)
	}
	// Nothing listens in these, so each rests on one proof.
	if hostGone(ctx, unit("run 1", nil), at()) == nil {
		t.Error("a running unit passes")
	}
	if hostGone(ctx, unit("", errors.New("no user manager")), at()) == nil {
		t.Error("an unasked unit passes")
	}
	shut := at()
	check(t, os.Chmod(shut.RuntimeDir, 0))
	defer os.Chmod(shut.RuntimeDir, 0700)
	if hostGone(ctx, ended, shut) == nil {
		t.Error("a folder that refuses access passes")
	}
}
