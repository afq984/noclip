package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/journal"
	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func TestHostCgroup(t *testing.T) {
	mount := t.TempDir()
	for _, c := range []struct {
		name, path, procs string
		want              bool
	}{
		{"the host's unit, alone", "/user.slice/noclip-host.service", "7\n", true},
		{"a box started inside it", "/user.slice/noclip-host.service", "3\n7\n", false},
		{"below it", "/user.slice/noclip-host.service/run-1", "7\n", false},
		{"another unit", "/user.slice/noclip-box@a.service", "7\n", false},
	} {
		dir := filepath.Join(mount, c.path)
		os.MkdirAll(dir, 0700)
		if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(c.procs), 0600); err != nil {
			t.Fatal(err)
		}
		if got := hostCgroup(mount, "0::"+c.path+"\n", 7); (got == dir) != c.want || !c.want && got != "" {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

// A start into a cgroup that the kernel refuses, here a plain folder, goes on
// without one, with its output.
func TestStartWithoutCgroup(t *testing.T) {
	b := &box{instance: "A", budget: journal.New(t.TempDir(), 1<<20), children: map[int]*child{}, cgroups: t.TempDir()}
	p, cmd, err := b.spawn(wire.Request{ID: 1, Args: []string{"/bin/echo", "on"}})
	if err != nil || p.cgroup != "" {
		t.Fatal(p, err)
	}
	cmd.Wait()
	var out []byte
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		r := p.streams["stdout"].Read(int64(len(out)), 0)
		out = append(out, r.Data...)
		if r.EOF || time.Now().After(deadline) {
			break
		}
	}
	if string(out) != "on\n" {
		t.Fatalf("output %q", out)
	}
	if left, _ := os.ReadDir(b.cgroups); len(left) != 0 {
		t.Fatal("the folder stays:", left)
	}
}

// A row is a process whose parent isn't left too, and ending it takes all under
// it.
func TestLeftRows(t *testing.T) {
	all := []proc{{pid: 10, parent: 1}, {pid: 11, parent: 10}, {pid: 20, parent: 1}, {pid: 12, parent: 11}}
	pids := func(ps []proc) (s string) {
		for _, p := range ps {
			s += strconv.Itoa(p.pid) + " "
		}
		return s
	}
	if got := pids(roots(all)); got != "10 20 " {
		t.Error("rows:", got)
	}
	if got := pids(tree(all, 10)); got != "10 11 12 " {
		t.Error("under 10:", got)
	}
	me, ok := readProc(os.Getpid())
	if !ok || me.parent != os.Getppid() || me.start == 0 || !slices.Equal(argv(me.pid), os.Args) {
		t.Error("this process:", me, ok)
	}
}

// A process is the same one after its parent has ended, and another one once
// its PID is taken again.
func TestLeftSameProcess(t *testing.T) {
	now := []proc{{pid: 12, parent: 1, start: 5}}
	if !has(now, 12, 5) {
		t.Error("a child that passed on is skipped")
	}
	if has(now, 12, 4) || has(now, 11, 5) {
		t.Error("another process is taken for it")
	}
}

// EndLeft ends the row asked for and all under it, and nothing else. A plain
// folder stands for the cgroup of an ended run, holding processes of this test.
func TestEndLeft(t *testing.T) {
	defer func(d time.Duration) { endGrace = d }(endGrace)
	endGrace = time.Second
	dir, zero := t.TempDir(), 0
	b := &box{children: map[int]*child{1: {cgroup: dir, exit: &zero}, 2: {cgroup: dir}}}
	// until polls, as a process needs a moment to start and to end.
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("still not:", what)
			}
		}
	}
	started := func(pid int, name string) proc {
		t.Helper()
		until(name+" runs", func() bool { return argv(pid)[0] == name })
		p, ok := readProc(pid)
		if !ok {
			t.Fatal("gone:", name)
		}
		t.Cleanup(func() {
			if now, ok := readProc(p.pid); ok && now.start == p.start {
				unix.Kill(p.pid, unix.SIGKILL)
			}
		})
		return p
	}
	run := func(name, script string) proc {
		t.Helper()
		c := exec.Command("/bin/sh", "-c", script)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { c.Wait(); close(done) }()
		t.Cleanup(func() { c.Process.Kill(); <-done })
		return started(c.Process.Pid, name)
	}
	alive := func(p proc) bool {
		now, ok := readProc(p.pid)
		return ok && now.start == p.start
	}
	other := run("sleep", "exec sleep 301")
	stubborn := run("sleep", `trap '' TERM; exec sleep 302`)
	outside := run("sleep", "exec sleep 303")
	file := filepath.Join(t.TempDir(), "child")
	root := run("/bin/sh", "sleep 304 & echo $! >"+file+"; wait")
	var pid int
	until("its child is named", func() bool {
		s, _ := os.ReadFile(file)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(s)))
		return pid > 0
	})
	under := started(pid, "sleep")
	list := ""
	for _, p := range []proc{other, stubborn, root, under} {
		list += strconv.Itoa(p.pid) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(list), 0600); err != nil {
		t.Fatal(err)
	}
	end := func(number int, p proc, start uint64) string {
		return b.endLeft(wire.Request{Process: number, PID: p.pid, Start: start}).Outcome
	}
	for name, got := range map[string]string{
		"a run still going":  end(2, other, other.start),
		"an unknown run":     end(3, other, other.start),
		"another start time": end(1, other, other.start+1),
		"outside the cgroup": end(1, outside, outside.start),
	} {
		if got != "gone" {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := end(1, root, root.start); got != "signalled" {
		t.Fatal(got)
	}
	until("the row and all under it end", func() bool { return !alive(root) && !alive(under) })
	if !alive(other) || !alive(stubborn) || !alive(outside) {
		t.Fatal("more than the row ended")
	}
	at := time.Now()
	if got := end(1, stubborn, stubborn.start); got != "signalled" {
		t.Fatal(got)
	}
	until("one that ignores SIGTERM ends", func() bool { return !alive(stubborn) })
	if time.Since(at) < endGrace {
		t.Fatal("no time to end on SIGTERM")
	}
	if !alive(other) || !alive(outside) {
		t.Fatal("more than the row ended")
	}
}

func TestTakesCommand(t *testing.T) {
	for arg, want := range map[string]bool{"-c": true, "-lc": true, "-l": false, "--norc": false, "c": false} {
		if takesCommand(arg) != want {
			t.Error(arg)
		}
	}
}

// A shell's row names all that End on it ends.
func TestShellRow(t *testing.T) {
	for script, want := range map[string]string{
		"sleep 301; true":             "sleep 301",
		"sleep 301 & sleep 302; wait": "2 together: sleep 30",
	} {
		c := exec.Command("/bin/sh", "-c", script)
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Kill(-c.Process.Pid, unix.SIGKILL); c.Wait() })
		root, _ := readProc(c.Process.Pid)
		var got string
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
			all := []proc{root}
			entries, _ := os.ReadDir("/proc")
			for _, e := range entries {
				pid, _ := strconv.Atoi(e.Name())
				if p, ok := readProc(pid); ok && p.parent == root.pid && argv(pid)[0] == "sleep" {
					all = append(all, p)
				}
			}
			if got, _ = command(all, root); strings.HasPrefix(got, want) && (want == "sleep 301" || len(all) == 3) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %q", script, got)
			}
		}
		if want != "sleep 301" && (!strings.Contains(got, "sleep 301") || !strings.Contains(got, "sleep 302")) {
			t.Errorf("%s: %q", script, got)
		}
	}
}

// leftRow is the row of a shell that runs script in dir, once it says command
// under a fake cgroup of an ended run.
func leftRow(t *testing.T, dir, script, command string, arg ...string) wire.LeftRow {
	t.Helper()
	c := exec.Command("/bin/sh", append([]string{"-c", script, "sh"}, arg...)...)
	c.Dir = dir
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Kill(-c.Process.Pid, unix.SIGKILL); c.Wait() })
	cgroup, zero := t.TempDir(), 0
	b := &box{children: map[int]*child{1: {cgroup: cgroup, exit: &zero}}}
	if err := os.WriteFile(filepath.Join(cgroup, "cgroup.events"), []byte("populated 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		pids := []string{strconv.Itoa(c.Process.Pid)}
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			pid, _ := strconv.Atoi(e.Name())
			if p, ok := readProc(pid); ok && p.parent == c.Process.Pid {
				pids = append(pids, e.Name())
			}
		}
		if err := os.WriteFile(filepath.Join(cgroup, "cgroup.procs"), []byte(strings.Join(pids, "\n")), 0600); err != nil {
			t.Fatal(err)
		}
		reply := b.left(wire.Request{Op: "left"})
		if len(reply.Left) == 1 && len(reply.Left[0].Rows) == 1 && reply.Left[0].Rows[0].Command == command {
			return reply.Left[0].Rows[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %+v", script, reply)
		}
	}
}

// A row says the folder of the process whose command it shows, its end if that
// is long, and of several only one that they all share.
func TestLeftFolder(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	long := filepath.Join(top, strings.Repeat("é", 100), strings.Repeat("o", 100), "web")
	a, other := filepath.Join(top, "a"), filepath.Join(top, "b")
	for _, dir := range []string{long, a, other} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// The shell stays where it was, and its command runs elsewhere.
	got := leftRow(t, top, `(cd "$1" && exec sleep 303); true`, "sleep 303", long).Folder
	if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "o/web") || !strings.HasSuffix(long, strings.TrimPrefix(got, "…")) ||
		len(got) > maxLeftFolder || !utf8.ValidString(got) {
		t.Errorf("%d bytes: %q", len(got), got)
	}
	// Two commands at once: the shell's own folder is where neither runs.
	together := "2 together: sleep 304, sleep 304"
	for second, want := range map[string]string{a: a, other: ""} {
		script := `(cd "$1" && exec sleep 304) & (cd "$2" && exec sleep 304) & wait`
		if got := leftRow(t, top, script, together, a, second).Folder; got != want {
			t.Errorf("in %s and %s: %q", a, second, got)
		}
	}
	if got := folder([]int{os.Getpid()}); !filepath.IsAbs(got) && !strings.HasPrefix(got, "…") {
		t.Errorf("this process's: %q", got)
	}
}

// A full page of rows fits a frame, however JSON escapes what they hold.
func TestLeftReplyFits(t *testing.T) {
	worst := strings.Repeat("<", maxLeftCommand)
	row := wire.LeftRow{PID: 1 << 22, Start: 1 << 62, Since: 1 << 52, Command: worst, Folder: strings.Repeat("<", maxLeftFolder)}
	reply := wire.Reply{More: true}
	for i := range maxLeftRuns {
		run := wire.Left{Process: 1<<30 + i, More: 1 << 30}
		for range maxLeftRows {
			run.Rows = append(run.Rows, row)
		}
		reply.Left = append(reply.Left, run)
	}
	b, err := json.Marshal(reply)
	if err != nil || len(b) > wire.MaxFrame {
		t.Fatal(len(b), err)
	}
}
