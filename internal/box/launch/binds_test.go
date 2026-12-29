package launch

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReadBindMounts(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "noclip", "box-bind-mounts", "b1.json")
	if got, err := ReadBindMounts(home, "b1"); got != nil || err != nil {
		t.Fatalf("no file: %v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		text string
		ok   bool
	}{
		{`{"mounts":[{"path":"/a"},{"path":"/b","write":true}]}`, true}, {`{"mounts":[]}`, true},
		{`{"mounts":[{"path":"a"}]}`, false}, {`{"mounts":[{"path":"/a/../b"}]}`, false},
		{`{"mounts":[{"path":"/a"},{"path":"/a","write":true}]}`, false}, {`{"mounts":["/a"]}`, false},
		{`{}`, false}, {`{"mounts":[],"more":1}`, false}, {`{"mounts":[{"path":"/a","more":1}]}`, false},
	} {
		if err := os.WriteFile(path, []byte(c.text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadBindMounts(home, "b1"); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.text, err)
		}
	}
}

// What is mounted inside a folder comes along, so a mount of something
// protected there leaves the folder out, and any other mount doesn't.
func TestCheckBindInside(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	table, err := mountTable()
	if err != nil {
		t.Fatal(err)
	}
	g := &guard{table: table}
	private := t.TempDir()
	if _, err := g.add(private); err != nil {
		t.Fatal(err)
	}
	held := g.paths[0].fs[0]
	for _, c := range []struct {
		inside mountPoint
		why    string
	}{
		{mountPoint{id: 1 << 60, dev: "0:1", root: "/", point: dir + "/disk"}, ""},
		{mountPoint{id: 1 << 60, dev: held.dev, root: held.path, point: dir + "/bound"}, FolderProtected},
	} {
		g.table = append(slices.Clone(table), c.inside)
		fd, got := checkBind(g, dir)
		if got.Why != c.why {
			t.Errorf("%+v: %+v", c.inside, got)
		}
		if got.Why == "" {
			unix.Close(fd)
		}
	}
}

// A stuck process and the ones below it go to a scope together. systemd is
// stood in for by a script that keeps what it was asked.
func TestMoveAway(t *testing.T) {
	dir := t.TempDir()
	defer func(p string) { busctl = p }(busctl)
	busctl = dir + "/busctl"
	if err := os.WriteFile(busctl, []byte("#!/usr/bin/bash\necho \"$@\" >"+dir+"/asked\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/usr/bin/bash", "-c", "sleep 60 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var tree []int
	for deadline := time.Now().Add(5 * time.Second); len(tree) < 2 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		tree = descendants(cmd.Process.Pid)
	}
	if len(tree) != 2 {
		t.Fatal("processes:", tree)
	}
	defer func() { unix.Kill(tree[1], unix.SIGKILL); cmd.Process.Kill(); cmd.Wait() }()
	if err := MoveAway(tree); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dir + "/asked")
	want := fmt.Sprintf("noclip-stuck-%d.scope fail 1 PIDs au 2 %d %d 0\n", tree[0], tree[0], tree[1])
	if err != nil || !strings.HasSuffix(string(b), want) {
		t.Fatalf("asked %q, want it to end %q: %v", b, want, err)
	}
}

// What can't be opened in a folder can't be told apart from /proc or a device.
func TestPseudoAtClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens anything")
	}
	dir := t.TempDir()
	shut := filepath.Join(dir, "shut")
	if err := os.MkdirAll(filepath.Join(shut, "in"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(shut, 0700)
	if err := pseudoAt(filepath.Join(shut, "in")); err == nil {
		t.Error("a mount point that can't be opened passed")
	}
	if err := pseudoAt(filepath.Join(dir, "none")); err != nil {
		t.Error("one that is gone:", err)
	}
}

// A folder that holds noclip's own files and boxes' is said to hold noclip's;
// one in a box's files, a box's.
func TestUnmountableWords(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Home: home, Runtime: t.TempDir(), Data: home + "/data/noclip", State: home + "/state/noclip"}
	for _, dir := range []string{c.Data + "/boxes/b-1/home/code", c.State + "/boxes", home + "/work"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		home: HoldsNoclip, home + "/data": HoldsNoclip, c.Data: HoldsNoclip, c.State: HoldsNoclip,
		c.Data + "/boxes": HoldsBox, c.Data + "/boxes/b-1/home/code": HoldsBox, home + "/work": "",
	} {
		if got, err := Unmountable(c, nil, path); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", path, got, err, want)
		}
	}
}

// A report that can't be removed would pass for this start's, so there is none.
func TestBindsOldReportStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	c := Config{ID: "b-one", Runtime: t.TempDir()}
	path := BindReportPath(c.Runtime, c.ID)
	if _, err := (&setup{}).binds(c); err != nil {
		t.Fatal("no report yet:", err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0700), os.WriteFile(path, []byte("{}"), 0600),
		os.Chmod(filepath.Dir(path), 0500)); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Dir(path), 0700)
	if _, err := (&setup{}).binds(c); err == nil || !strings.Contains(err.Error(), "can't be removed") {
		t.Error("started beside the old report:", err)
	}
}

// A write of the list that's reported as failed left it as it was, and one that
// replaced it is reported as done.
func TestWriteBindMountsOutcome(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "noclip", "box-bind-mounts")
	old, next := []Bind{{Path: "/a"}}, []Bind{{Path: "/a"}, {Path: "/b", Write: true}}
	holds := func(want []Bind) {
		t.Helper()
		if got, err := ReadBindMounts(config, "b1"); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("the list: %v, %v; want %v", got, err, want)
		}
	}
	write := func(list []Bind, fails bool) {
		t.Helper()
		if err := WriteBindMounts(config, "b1", list); (err != nil) != fails {
			t.Fatal(err)
		}
	}
	write(nil, false)
	write(old, false)

	// A folder that can't be opened, so can't be synced. Root opens anything.
	if os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0700) })
		write(next, true)
		write(nil, true)
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		holds(old)
	}

	sync := syncDir
	t.Cleanup(func() { syncDir = sync })
	synced := 0
	syncDir = func(*os.File) error { synced++; return errors.New("no") }
	write(next, false)
	holds(next)
	write(nil, false)
	holds(nil)
	if synced != 2 {
		t.Error("the folder was synced", synced, "times")
	}
}
