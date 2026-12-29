package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

func TestBindMountList(t *testing.T) {
	u := testUnit(t)
	ctx, s := t.Context(), u.s
	s.Home = t.TempDir() // testUnit's is the runtime folder, which nothing may hold
	picker := NewFolderBrowser(u.db, s.Home, s.DataHome, s.ConfigHome, u.dir)
	work, other := t.TempDir(), t.TempDir()
	var told []hub.BindMount
	u.m.OnChange(func(b hub.Box) { told = b.BindMounts })
	rows := func(want ...hub.BindMount) {
		t.Helper()
		for i := range want {
			want[i].At = "/host" + want[i].Path
		}
		b, err := u.load(ctx, u.id)
		check(t, err)
		if got := bindRows(b, ""); len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
	add := func(folder string, write bool) {
		t.Helper()
		_, err := u.m.AddBindMount(ctx, s, picker, u.id, folder, write)
		check(t, err)
	}

	add(work, false)
	add(other, false)
	add(work, true) // the same folder again changes what may be done there
	rows(hub.BindMount{Path: work, Write: true}, hub.BindMount{Path: other})
	if len(told) != 2 {
		t.Error("told", told)
	}
	// What no box may have is refused, and not listed.
	_, err := u.m.AddBindMount(ctx, s, picker, u.id, s.ConfigHome, false)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) {
		t.Error("the hub's own folders:", err)
	}

	// One folder in another is refused, whichever comes first.
	nested := func(folder string) {
		t.Helper()
		_, err := u.m.AddBindMount(ctx, s, picker, u.id, folder, false)
		if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "nested" {
			t.Errorf("%s: %v", folder, err)
		}
	}
	check(t, os.Mkdir(work+"/in", 0700))
	nested(work + "/in")
	outer := t.TempDir()
	check(t, os.Mkdir(outer+"/child", 0700))
	add(outer+"/child", false)
	nested(outer)
	check(t, u.m.RemoveBindMount(ctx, s, u.id, outer+"/child"))

	// Under the home, the list says ~, and Remove takes that too.
	check(t, os.MkdirAll(s.Home+"/code", 0700))
	add("~/code", false)
	b, err := u.load(ctx, u.id)
	check(t, err)
	b.Home = s.Home
	if got := bindRows(b, ""); len(got) != 3 || got[2].Path != "~/code" || got[2].At != "/host"+s.Home+"/code" {
		t.Errorf("under the home: %+v", got)
	}
	check(t, u.m.RemoveBindMount(ctx, s, u.id, "~/code"))

	// A running box has what the report of its start says.
	u.up(t, "one", 1)
	rows(hub.BindMount{Path: work, Write: true, State: "next"}, hub.BindMount{Path: other, State: "next"})
	report := func(mounts ...launch.BindMount) {
		t.Helper()
		path := launch.BindReportPath(s.RuntimeDir, u.id)
		check(t, os.MkdirAll(path[:len(path)-len(u.id+".json")], 0700))
		data, err := json.Marshal(launch.BindReport{Mounts: mounts})
		check(t, err)
		check(t, os.WriteFile(path, data, 0600))
	}
	given := func(path string, write bool) launch.BindMount {
		return launch.BindMount{Bind: launch.Bind{Path: path, Write: write}, Given: true}
	}
	report(given(work, true), launch.BindMount{Bind: launch.Bind{Path: other}, Why: launch.FolderMissing})
	rows(hub.BindMount{Path: work, Write: true}, hub.BindMount{Path: other, State: "out", Why: "gone"})
	report(given(work, false), given(other, false))
	rows(hub.BindMount{Path: work, Write: true, State: "next"}, hub.BindMount{Path: other})
	check(t, u.m.RemoveBindMount(ctx, s, u.id, other))
	check(t, u.m.RemoveBindMount(ctx, s, u.id, other))
	rows(hub.BindMount{Path: work, Write: true, State: "next"}, hub.BindMount{Path: other, State: "removed"})
	check(t, os.WriteFile(launch.BindReportPath(s.RuntimeDir, u.id), []byte("{"), 0600))
	rows(hub.BindMount{Path: work, Write: true, State: "unknown"})

	// A full list takes no more.
	var full []launch.Bind
	for i := range launch.MaxBinds {
		full = append(full, launch.Bind{Path: "/full/" + string(rune('A'+i))})
	}
	check(t, launch.WriteBindMounts(s.ConfigHome, u.id, full))
	_, err = u.m.AddBindMount(ctx, s, picker, u.id, work, false)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "too_many" {
		t.Error("a full list:", err)
	}

}

// A deleted box leaves no list behind.
func TestBindMountsDeleted(t *testing.T) {
	f, b, _ := deletionFixture(t)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	check(t, launch.WriteBindMounts(b.ConfigHome, b.ID, []launch.Bind{{Path: "/work"}}))
	check(t, m.Delete(b.ID, deletionSetup(b), false))
	waitDeleted(t, f, b.ID)
	if list, err := launch.ReadBindMounts(b.ConfigHome, b.ID); err != nil || len(list) != 0 {
		t.Error("the list is left:", list, err)
	}
}

// A new box has its folders from its first start, or isn't made.
func TestBindMountsOfNewBox(t *testing.T) {
	u := testUnit(t)
	s := u.s
	s.Home = t.TempDir()
	s.Prepare = func(context.Context, string, []string, SaveFolder) ([]string, error) { return nil, nil }
	s.Publish = func(id string, _ launch.Settings, _ bool) error {
		if list, err := launch.ReadBindMounts(s.ConfigHome, id); err != nil || len(list) != 1 || !list[0].Write {
			t.Error("at publication:", list, err)
		}
		return nil
	}
	check(t, os.MkdirAll(s.Home+"/code/in", 0700))
	q := creation()
	q.Key, q.Folders = "with-folders", NewFolderBrowser(u.db, s.Home, s.DataHome, s.ConfigHome, u.dir)
	count := func() (n int) {
		check(t, u.db.DB.QueryRow("SELECT count(*) FROM boxes").Scan(&n))
		return n
	}
	before := count()
	q.BindMounts = []launch.Bind{{Path: "~/code"}, {Path: "~/code/in"}}
	_, err := u.m.Create(t.Context(), q, s)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "nested" || refused.Folder != "~/code/in" || refused.What != "~/code" {
		t.Error("nested:", err)
	}
	q.BindMounts = []launch.Bind{{Path: "~/code"}, {Path: s.ConfigHome}}
	_, err = u.m.Create(t.Context(), q, s)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "noclip_home" && refused.Why != "holds" || refused.Folder != s.ConfigHome {
		t.Error("noclip's own:", err)
	}
	if count() != before {
		t.Fatal("a refused folder left a box")
	}
	q.BindMounts = []launch.Bind{{Path: "~/code", Write: true}}
	made, err := u.m.Create(t.Context(), q, s)
	check(t, err)

	// The key is for that request: the same one finds the box, whatever was
	// edited since, and any other mounts are another request.
	check(t, u.m.RemoveBindMount(t.Context(), s, made.ID, "~/code"))
	s.Publish = func(string, launch.Settings, bool) error { return nil }
	again, err := u.m.Create(t.Context(), q, s)
	if check(t, err); again.ID != made.ID {
		t.Error("a retry made another box", again.ID)
	}
	// One folder twice would have its access settled by the order.
	twice := q
	twice.Key, twice.BindMounts = "twice", []launch.Bind{{Path: "~/code", Write: true}, {Path: s.Home + "/code"}}
	_, err = u.m.Create(t.Context(), twice, s)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "twice" || refused.Folder != s.Home+"/code" {
		t.Error("twice:", err)
	}
	for _, other := range [][]launch.Bind{nil, {{Path: "~/code"}}, {{Path: "~/code", Write: true}, {Path: "~/code/in"}}} {
		q.BindMounts = other
		if _, err := u.m.Create(t.Context(), q, s); !errors.Is(err, ErrKeyReused) {
			t.Errorf("%+v under the same key: %v", other, err)
		}
	}
}

// An agent is told its box's mounts at its start, and a box whose mounts the
// hub has come to protect is said to be so.
func TestBindMountsOfRunningBox(t *testing.T) {
	runtime, home := t.TempDir(), t.TempDir()
	const id = "b-one"
	if line := bindLine(runtime, id, ""); line != "" {
		t.Error("no mounts:", line)
	}
	report := launch.BindReport{Invocation: "this", Mounts: []launch.BindMount{
		{Bind: launch.Bind{Path: "/home/me/a"}, Given: true},
		{Bind: launch.Bind{Path: "/home/me/b", Write: true}, Given: true},
		{Bind: launch.Bind{Path: "/home/me/c"}, Why: launch.FolderMissing},
	}}
	data, err := json.Marshal(report)
	check(t, err)
	path := launch.BindReportPath(runtime, id)
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	check(t, os.WriteFile(path, data, 0600))
	want := " Bind mounts of the user's folders: /host/home/me/a (read-only), /host/home/me/b (read-write)." +
		" Not mounted this time: /home/me/c (it isn't there)."
	if line := bindLine(runtime, id, "this"); line != want {
		t.Errorf("%q, want %q", line, want)
	}
	// A report that another run of the unit left says nothing of this one.
	if line := bindLine(runtime, id, "next"); line != "" {
		t.Errorf("another run's report: %q", line)
	}
	s := Setup{RuntimeDir: runtime, ConfigHome: home + "/config", DataHome: home + "/data",
		Settings: launch.Settings{State: home + "/state"}}
	for protected, reached := range map[string]bool{
		"/home/me/a/sock": true, "/home/me": true, "/home/me/c/sock": false, "/home/me/ab": false,
		home + "/config/systemd": false,
	} {
		s.Settings.Protect = []string{protected}
		if reason, err := bindsReach(s, id, "this"); (err != nil) != reached || reached && reason != "settings_changed" {
			t.Errorf("%s: %q, %v", protected, reason, err)
		}
		if reason, err := bindsReach(s, id, "next"); err != nil || reason != "" {
			t.Errorf("%s, another run: %q, %v", protected, reason, err)
		}
	}
	// A report that can't be read is no passed check.
	check(t, os.WriteFile(path, []byte("{"), 0600))
	if reason, err := bindsReach(s, id, "this"); err == nil || reason != "check_failed" {
		t.Errorf("a broken report: %q, %v", reason, err)
	}
}

// Editing a box's bind mounts waits for a start and doesn't cancel it.
func TestBindMountsDuringStart(t *testing.T) {
	u := testUnit(t)
	l, c, start := u.handshake(t, "one")
	edit := attempt(func() error { return u.m.RemoveBindMount(t.Context(), u.s, u.id, "/work") })
	until(t, "the edit waits", func() bool {
		u.m.mu.Lock()
		defer u.m.mu.Unlock()
		return len(u.m.requests[u.id]) == 2
	})
	check(t, wire.Write(c, wire.Reply{Counter: 1}))
	check(t, receive(t, start))
	check(t, receive(t, edit))
	u.want(t, u.id, "running", 1, 1, testInstance("one"))
	check(t, l.Close())
}

// A hub that starts beside a running box never says it can't tell what the box
// has: the app would ask for a restart.
func TestBindMountsAfterRestart(t *testing.T) {
	u := testUnit(t)
	u.up(t, "one", 1)
	check(t, launch.WriteBindMounts(u.s.ConfigHome, u.id, []launch.Bind{{Path: "/work"}}))
	path := launch.BindReportPath(u.s.RuntimeDir, u.id)
	// testUnit keeps the list and the report in one folder; their names differ.
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	data, err := json.Marshal(launch.BindReport{Invocation: u.active,
		Mounts: []launch.BindMount{{Bind: launch.Bind{Path: "/work"}, Given: true}}})
	check(t, err)
	check(t, os.WriteFile(path, data, 0600))
	want := []hub.BindMount{{Path: "/work", At: "/host/work"}}
	u.restart(t)
	listed, err := Listed(t.Context(), u.db)
	check(t, err)
	if len(listed) != 1 || !reflect.DeepEqual(listed[0].BindMounts, want) {
		t.Fatalf("at the hub's start: %+v", listed)
	}
	var mu sync.Mutex
	var told [][]hub.BindMount
	u.m.OnChange(func(b hub.Box) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, b.BindMounts)
	})
	u.up(t, "one", 1)
	u.m.changed(u.id, nil)
	mu.Lock()
	defer mu.Unlock()
	for _, rows := range told {
		if !reflect.DeepEqual(rows, want) {
			t.Errorf("told while it opened: %+v", told)
		}
	}
	if len(told) == 0 {
		t.Error("never told")
	}
}

// ownBindDir gives a test a folder of its own for /host. It is called before the
// fleet is made, so that it's put back when nothing of the fleet runs that may
// read it.
func ownBindDir(t *testing.T) {
	t.Helper()
	was := bindDir
	bindDir = filepath.Join(t.TempDir(), "host")
	t.Cleanup(func() { bindDir = was })
}

// reportBinds is the launcher's report of what a run has bind-mounted.
func (f *fleet) reportBinds(t *testing.T, id, invocation string, mounts ...launch.BindMount) {
	t.Helper()
	data, err := json.Marshal(launch.BindReport{Invocation: invocation, Mounts: mounts})
	check(t, err)
	path := launch.BindReportPath(f.s.RuntimeDir, id)
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	check(t, os.WriteFile(path, data, 0600))
}

func givenBind(folder string) launch.BindMount {
	return launch.BindMount{Bind: launch.Bind{Path: folder}, Given: true}
}

// An agent can start in a bind mount that the box has now and in a folder of
// one, and in nothing else under /host.
func TestStartInBindMount(t *testing.T) {
	ownBindDir(t)
	f := newFleet(t, 1)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\npwd >where\nexec /bin/cat >/dev/null\n"), 0700))
	q := creation()
	q.Key, q.Harnesses = "mounts", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	id := made.ID
	f.ids = append(f.ids, id)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.opened(t, id)
	at := func(folder string) string { return bindDir + folder }
	for _, folder := range []string{"/w/code/sub/deep", "/w/two", "/w/codebase", "/w/listed", "/w/out"} {
		check(t, os.MkdirAll(at(folder), 0700))
	}
	check(t, os.WriteFile(at("/w/code/file"), nil, 0600))
	for name, to := range map[string]string{"inside": "sub/deep", "across": "../two", "up": "..", "beside": "../codebase",
		"away": f.s.Home, "nowhere": "gone"} {
		check(t, os.Symlink(to, at("/w/code/"+name)))
	}
	out := launch.BindMount{Bind: launch.Bind{Path: "/w/out"}, Why: launch.FolderDenied}
	f.reportBinds(t, id, f.m.invocation(id), givenBind("/w/code"), givenBind("/w/two"), out)
	n := 0
	start := func(folder string) (StartedAgent, error) {
		n++
		return f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: fmt.Sprint(n), Box: id, Harness: "claude", Folder: folder})
	}
	for _, folder := range []string{"/w/code", "/w/code/sub", "/w/two", "/w/code/inside", "/w/code/across"} {
		if _, err := start(at(folder)); err != nil {
			t.Errorf("%s: %v", folder, err)
			continue
		}
		until(t, "an agent in "+folder, func() bool { _, err := os.Stat(at(folder) + "/where"); return err == nil })
	}
	refused := func(folder, why string) {
		t.Helper()
		before := count(t, f.db, "box_drivers")
		got, err := start(folder)
		e, _ := errors.AsType[*FolderError](err)
		if !errors.Is(err, ErrFolder) || (e != nil) != (why != "") || e != nil && (e.Why != why || e.Folder != folder) ||
			got != (StartedAgent{}) || count(t, f.db, "box_drivers") != before {
			t.Errorf("%s: %v, %v", folder, got, err)
		}
	}
	for _, folder := range []string{"", "/", "/w", "/w/codebase", "/w/listed", "/w/out", "/w/code/../listed", "/w/code/../../..", "/w/code/sub/..", "/w/code/",
		"/w/code/up", "/w/code/beside", "/w/code/away"} {
		refused(at(folder), "")
	}
	refused(at("/w/code/gone"), "missing")
	refused(at("/w/code/nowhere"), "missing")
	refused(at("/w/code/file"), "not_folder")
	check(t, os.Mkdir(at("/w/code/shut"), 0))
	refused(at("/w/code/shut"), "no_access")

	// What another start of the box was given says nothing of this one.
	f.reportBinds(t, id, "another", givenBind("/w/code"))
	refused(at("/w/code"), "")
}
