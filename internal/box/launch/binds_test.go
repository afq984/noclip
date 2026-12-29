package launch

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// What a box can make in its own home hides nothing that was found, and the
// search goes on past it.
func TestInBoxesUnread(t *testing.T) {
	root := t.TempDir()
	c := Config{ID: "new", Data: root + "/data"}
	shut, long := root+"/data/boxes/a/shut", root+"/data/boxes/a/long"
	for _, p := range []string{shut, long, root + "/data/boxes/b"} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(root+"/data/boxes/b/file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Stat(root+"/data/boxes/b/file", &st); err != nil {
		t.Fatal(err)
	}
	wanted := map[inode]bool{{uint64(st.Dev), st.Ino}: true}
	search := func() (int, error) {
		found, unread := inBoxes(c, root+"/state", wanted, time.Now().Add(time.Minute))
		return len(found), unread
	}
	if n, err := search(); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(shut, 0700)
	if n, err := search(); n != 1 || err == nil {
		t.Errorf("a folder of mode 0: %d found, %v", n, err)
	}
	if err := os.Chmod(shut, 0700); err != nil {
		t.Fatal(err)
	}
	// Folders whose whole path is longer than a path may be.
	fd, err := unix.Open(long, unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("n", 250)
	for range 20 {
		if err := unix.Mkdirat(fd, name, 0700); err != nil {
			t.Fatal(err)
		}
		next, err := unix.Openat(fd, name, unix.O_PATH|unix.O_DIRECTORY, 0)
		if err != nil {
			t.Fatal(err)
		}
		unix.Close(fd)
		fd = next
	}
	unix.Close(fd)
	if n, err := search(); n != 1 || err == nil {
		t.Errorf("too long a path: %d found, %v", n, err)
	}
	if _, unread := inBoxes(c, root+"/state", wanted, time.Now()); unread == nil {
		t.Error("a search out of time reports nothing")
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
