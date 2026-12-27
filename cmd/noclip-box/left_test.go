package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/journal"
	"github.com/afq984/noclip/internal/box/wire"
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
