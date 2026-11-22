package agentsock

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/herdrsock"
	"os"
	"path/filepath"
	"testing"
)

func TestAncestry(t *testing.T) {
	tree := map[int]process{
		5:  {pid: 5, parent: 1, start: 1, name: "claude", image: image{1, 2}},
		6:  {pid: 6, parent: 5, start: 2, name: "bash"},
		7:  {pid: 7, parent: 6, start: 3, name: "hub"},
		8:  {pid: 8, parent: 1, start: 3, name: "hub"},
		9:  {pid: 9, parent: 5, start: 3, name: "codex"},
		10: {pid: 10, parent: 9, start: 4, name: "hub"},
		11: {pid: 11, parent: 5, start: 0, name: "hub"},
	}
	anchors := map[int]anchor{5: {process: tree[5], term: "t1", label: "builder pane", name: "builder"}}
	read := func(pid int) (process, error) {
		if p, ok := tree[pid]; ok {
			return p, nil
		}
		return process{}, os.ErrNotExist
	}
	for _, tc := range []struct {
		pid            int
		term           string
		direct, nested bool
	}{
		{6, "t1", true, false}, {7, "t1", false, false}, {8, "", false, false}, {10, "t1", false, true}, {11, "", false, false},
	} {
		got := walk(tc.pid, anchors, read, func() bool { return false })
		if got.Term != tc.term || got.Direct != tc.direct || got.Nested != tc.nested ||
			tc.term != "" && (got.AgentName != "builder" || got.Label != "builder pane") {
			t.Fatalf("pid %d: %+v", tc.pid, got)
		}
	}
	if got := walk(7, anchors, read, func() bool { return true }); got.Term != "" {
		t.Fatal(got)
	}
	if got := walk(7, anchors, func(pid int) (process, error) {
		p, e := read(pid)
		if pid == 5 {
			q := tree[7]
			q.start++
			tree[7] = q
		}
		return p, e
	}, func() bool { return false }); got.Term != "" {
		t.Fatal(got)
	}
	for i := 12; i <= 69; i++ {
		tree[i] = process{pid: i, parent: i - 1, start: uint64(i)}
	}
	if got := walk(69, anchors, read, func() bool { return false }); got.Term != "" {
		t.Fatal(got)
	}
}

func TestProcStat(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "exe"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte("/bin/claude\x00-p\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	// Fields 5 through 21.
	stat := "42 (process ) with spaces) S 35 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 1 123456 0"
	p, e := parseProcess(42, dir, stat)
	if e != nil || p.parent != 35 || p.start != 123456 || p.name != "claude" {
		t.Fatal(p, e)
	}
}

type fakeAnchors struct {
	agents      atomic.Int32
	processes   []herdrsock.Process
	paneFailure atomic.Bool
	wait        chan struct{}
}

func (f *fakeAnchors) AgentList(ctx context.Context) ([]herdrsock.AgentInfo, error) {
	f.agents.Add(1)
	if f.wait != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-f.wait:
		}
	}
	if f.processes == nil {
		return nil, nil
	}
	return []herdrsock.AgentInfo{{Agent: "claude", Pane: "p", Terminal: "t"}}, nil
}

func (f *fakeAnchors) PaneList(context.Context) ([]herdrsock.PaneInfo, error) {
	if f.paneFailure.Load() {
		return nil, errors.New("pane unavailable")
	}
	return []herdrsock.PaneInfo{{ID: "p", Label: "sk-" + strings.Repeat("x", 30)}}, nil
}

func (f *fakeAnchors) ProcessInfo(context.Context, string) ([]herdrsock.Process, error) {
	return f.processes, nil
}

func TestAttributionRefreshCoalescesAndFailuresAreNotCached(t *testing.T) {
	client := &fakeAnchors{wait: make(chan struct{})}
	a := attribution{client: client}
	start := time.Now()
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() {
			if _, ok := a.list(t.Context(), start); !ok {
				t.Error("refresh failed")
			}
		})
	}
	close(client.wait)
	workers.Wait()
	if n := client.agents.Load(); n != 1 {
		t.Fatal(n)
	}
	client.paneFailure.Store(true)
	if _, ok := a.list(t.Context(), time.Now()); ok {
		t.Fatal("failed refresh cached")
	}
	client.paneFailure.Store(false)
	if _, ok := a.list(t.Context(), time.Now()); !ok || client.agents.Load() != 3 {
		t.Fatal(ok, client.agents.Load())
	}

	a.identify(t.Context(), os.Getpid(), func() bool { return false })
	first := client.agents.Load()
	a.identify(t.Context(), os.Getpid(), func() bool { return false })
	if client.agents.Load() != first {
		t.Fatal("negative cache missed")
	}
}

func TestAnchorLabelRedaction(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip(err)
	}
	cmd := exec.Command("/bin/bash", "-c", "exec -a claude /bin/bash -c 'read -r line'")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { input.Close(); cmd.Wait() })
	end := time.Now().Add(time.Second)
	for {
		p, e := readProcess(cmd.Process.Pid)
		if e == nil && p.name == "claude" {
			break
		}
		if time.Now().After(end) {
			t.Fatal(p, e)
		}
		time.Sleep(time.Millisecond)
	}
	source := &fakeAnchors{processes: []herdrsock.Process{{PID: cmd.Process.Pid, Argv0: "claude", Name: "claude"}}}
	a := attribution{client: source}
	anchors, ok := a.list(t.Context(), time.Time{})
	label := anchors[cmd.Process.Pid].label
	if !ok || !strings.Contains(label, "•") || strings.Contains(label, "xxxxx") {
		t.Fatal(label, ok)
	}
}

func TestTransientAcceptError(t *testing.T) {
	calls := 0
	_, err := acceptWithRetry(t.Context(), func() (*net.UnixConn, error) {
		calls++
		if calls == 1 {
			return nil, syscall.EMFILE
		}
		return nil, net.ErrClosed
	})
	if !errors.Is(err, net.ErrClosed) || calls != 2 {
		t.Fatal(calls, err)
	}
}

func TestSocketDoesNotReplaceRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub", "agent.sock")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const original = "user data"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOCLIP_AGENT_SOCK", path)
	s := New(herdrsock.Client{})
	if err := s.Serve(t.Context(), func(any) error { return nil }); err == nil || !strings.Contains(err.Error(), "non-socket") {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatal(string(data), err)
	}
}
