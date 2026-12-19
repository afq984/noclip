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

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/herdrsock"
	"os"
	"path/filepath"
	"testing"
)

func TestAncestry(t *testing.T) {
	tree := map[int]process{
		5:  {pid: 5, parent: 1, start: 1, name: "claude", image: image{1, 2}},
		6:  {pid: 6, parent: 5, start: 2, name: "bash", image: image{2, 1}},
		7:  {pid: 7, parent: 6, start: 3, name: "hub"},
		8:  {pid: 8, parent: 1, start: 3, name: "hub"},
		9:  {pid: 9, parent: 5, start: 3, name: "codex", image: image{2, 2}},
		10: {pid: 10, parent: 9, start: 4, name: "hub"},
		11: {pid: 11, parent: 5, start: 0, name: "hub"},
		12: {pid: 12, parent: 5, start: 2, name: "antigravity", exeName: "antigravity", argv: []string{"antigravity", "-p", "question"}, image: image{2, 3}},
		13: {pid: 13, parent: 12, start: 3, name: "noclip"},
		14: {pid: 14, parent: 5, start: 2, name: "helper", exeName: "antigravity", argv: []string{"helper", "-p", "question"}, image: image{2, 3}},
		15: {pid: 15, parent: 14, start: 3, name: "noclip"},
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
		{13, "t1", false, true}, {15, "t1", false, true},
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

// claudeProcess starts a process named claude that herdr would anchor, and
// returns its PID.
func claudeProcess(t *testing.T) int {
	t.Helper()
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
			return cmd.Process.Pid
		}
		if time.Now().After(end) {
			t.Fatal(p, e)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAnchorLabelIsUnchanged(t *testing.T) {
	pid := claudeProcess(t)
	source := &fakeAnchors{processes: []herdrsock.Process{{PID: pid, Argv0: "claude", Name: "claude"}}}
	a := attribution{client: source}
	anchors, ok := a.list(t.Context(), time.Time{})
	label := anchors[pid].label
	if !ok || label != "sk-"+strings.Repeat("x", 30) {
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

func TestCancelledSocketBindLeavesExistingListener(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "agent-lock-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "agent.sock")
	owner := New(herdrsock.Client{})
	listener, lock, err := owner.listen(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Leave a socket path in place with the lock available. The cancelled
	// bind must get past flock before it checks whether it can replace it.
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	contender := New(herdrsock.Client{})
	if replacement, replacementLock, err := contender.listen(ctx, path); !errors.Is(err, context.Canceled) {
		if err == nil {
			replacement.Close()
			replacementLock.Close()
		}
		t.Fatalf("cancelled bind: %v", err)
	}
	if current, err := os.Stat(path); err != nil || !os.SameFile(original, current) {
		t.Fatalf("original socket was changed: %v", err)
	}
}

func TestCloseListenerPreventsBindDuringShutdown(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "agent-stop-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "agent.sock")
	s := New(herdrsock.Client{})
	s.CloseListener()
	listener, lock, err := s.listen(t.Context(), path)
	if err == nil {
		listener.Close()
		lock.Close()
		t.Fatal("listener started after shutdown")
	}
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("bind during shutdown: %v", err)
	}
}

func TestCodexAncestry(t *testing.T) {
	exe := image{1, 1}
	tree := map[int]process{
		2: {pid: 2, parent: 1, start: 1, name: "codex", image: exe},
		3: {pid: 3, parent: 2, start: 2, name: "codex-linux-sandbox", image: exe},
		4: {pid: 4, parent: 3, start: 3, name: "bwrap", exeName: "bwrap", image: image{1, 2}},
		5: {pid: 5, parent: 4, start: 4, name: "codex-linux-sandbox", image: exe},
		6: {pid: 6, parent: 5, start: 5, name: "noclip"},
		7: {pid: 7, parent: 2, start: 6, name: "codex", argv: []string{"codex", "app-server"}},
		8: {pid: 8, parent: 7, start: 7, name: "noclip"},
	}
	read := func(pid int) (process, error) { return tree[pid], nil }
	anchorFor := func(kind string) map[int]anchor {
		return map[int]anchor{2: {process: tree[2], kind: kind, term: "t1"}}
	}
	check := func(pid int, anchors map[int]anchor) (term string, nested, daemon bool) {
		who := walk(pid, anchors, read, func() bool { return false })
		return who.Term, who.Nested, who.Daemon
	}
	if term, nested, daemon := check(6, anchorFor("codex")); term != "t1" || nested || daemon {
		t.Fatal(term, nested, daemon)
	}
	if term, nested, _ := check(6, anchorFor("claude")); term != "t1" || !nested {
		t.Fatal(term, nested)
	}
	top := tree[3]
	top.exeName, top.image = "claude", image{1, 3}
	tree[3] = top
	if term, nested, _ := check(6, anchorFor("codex")); term != "t1" || !nested {
		t.Fatal(term, nested)
	}
	top.exeName, top.image, top.parent = "codex", exe, 9
	tree[3] = top
	tree[9] = process{pid: 9, parent: 2, start: 1, name: "bash", image: image{1, 4}}
	if term, nested, _ := check(6, anchorFor("codex")); term != "t1" || !nested {
		t.Fatal(term, nested)
	}
	for _, anchors := range []map[int]anchor{anchorFor("codex"), nil} {
		for _, pid := range []int{7, 8} {
			if term, _, daemon := check(pid, anchors); term != "" || !daemon {
				t.Fatal(pid, term, daemon)
			}
		}
	}
	top = tree[7]
	top.argv, top.argvCapped = []string{"codex"}, true
	tree[7] = top
	if term, _, _ := check(7, anchorFor("codex")); term != "" {
		t.Fatal("direct peer with truncated Codex argv was attributed", term)
	}
	if term, nested, _ := check(8, anchorFor("codex")); term != "t1" || !nested {
		t.Fatal("truncated Codex ancestor was not rejected as nested", term, nested)
	}
	top = tree[2]
	top.argvCapped = true
	tree[2] = top
	if term, _, _ := check(6, anchorFor("codex")); term != "" {
		t.Fatal("truncated Codex argv matched an existing anchor", term)
	}
}

func TestDaemonDoesNotChargePaneLimit(t *testing.T) {
	s := New(&fakeAnchors{})
	daemon := agentwire.Attribution{Term: "starter", Daemon: true}
	for range maxAgentConnections + 1 {
		conn := &peerConn{}
		if code := s.reserveAgent(conn, daemon); code != "codex_daemon" || conn.term != "" {
			t.Fatal(code, conn.term)
		}
	}
	if len(s.agents) != 0 {
		t.Fatal(s.agents)
	}
	if code := s.reserveAgent(&peerConn{}, agentwire.Attribution{Kind: "codex", Term: "starter"}); code != "" {
		t.Fatal(code)
	}
}

func TestHerdrIdentityHasNoTerminalOperations(t *testing.T) {
	identity := (herdrsock.Client{}).Identity()
	if _, ok := identity.(interface {
		SendText(context.Context, string, string) error
	}); ok {
		t.Fatal("identity can send text")
	}
	if _, ok := identity.(interface {
		PaneRead(context.Context, string, string, int) (string, error)
	}); ok {
		t.Fatal("identity can read panes")
	}
}

func TestAgyAnchor(t *testing.T) {
	for _, subcommand := range []string{"acp", "agent", "agents", "changelog", "help", "install", "mcp",
		"mic-serve", "models", "plugin", "plugins", "remote-control", "update"} {
		t.Run(subcommand, func(t *testing.T) {
			foreground := []herdrsock.Process{{PID: 6, Name: "agy"}, {PID: 5, Name: "antigravity"}, {PID: 4, Name: "agy"}}
			tree := map[int]process{
				4: {pid: 4, start: 1, name: "agy", comm: "agy", argv: []string{"agy", subcommand}, image: image{1, 1}},
				5: {pid: 5, start: 2, name: "antigravity", comm: "antigravity", argv: []string{"/bin/antigravity", "-p", "question"}, image: image{1, 1}},
				6: {pid: 6, start: 2, name: "agy", comm: "agy", argv: []string{"agy", "--sandbox"}, image: image{1, 1}},
			}
			read := func(pid int) (process, error) { return tree[pid], nil }
			got, err := selectAnchor("agy", foreground, read)
			if err != nil || got.pid != 5 {
				t.Fatalf("oldest valid anchor: %+v, %v", got, err)
			}
			got, err = selectAnchor("agy", foreground[2:], read)
			if err != nil || got.pid != 0 || got.agyMode(func(string) ([]byte, error) { return nil, os.ErrNotExist }) != "" {
				t.Fatalf("subcommand anchor: %+v, %v", got, err)
			}
			got, err = selectAnchor("agy", foreground[:1], read)
			if err != nil || got.agyMode(func(string) ([]byte, error) { return nil, os.ErrNotExist }) != "sandbox" {
				t.Fatalf("sandbox anchor: %+v, %v", got, err)
			}
		})
	}
}

func TestAgyAnchorIgnoresSandboxInit(t *testing.T) {
	foreground := []herdrsock.Process{{PID: 5, Argv: []string{"antigravity"}}}
	got, err := selectAnchor("agy", foreground, func(pid int) (process, error) {
		return process{pid: pid, comm: "exe", name: "antigravity", image: image{1, 1}}, nil
	})
	if err != nil || got.pid != 0 {
		t.Fatal(got, err)
	}
}

func TestAgyAncestry(t *testing.T) {
	anchorProcess := process{pid: 2, parent: 1, start: 1, name: "agy", comm: "agy", argv: []string{"agy", "--sandbox"}, image: image{1, 1}}
	tree := map[int]process{
		2: anchorProcess,
		3: {pid: 3, parent: 2, start: 2, name: "noclip"},
		4: {pid: 4, parent: 2, start: 2, name: "sh", exeName: "agy", image: image{2, 2}},
		5: {pid: 5, parent: 4, start: 3, name: "noclip"},
		6: {pid: 6, parent: 2, start: 2, name: "agy", argv: []string{"agy", "-p"}, image: image{1, 1}},
		7: {pid: 7, parent: 6, start: 3, name: "noclip"},
	}
	anchors := map[int]anchor{2: {process: anchorProcess, term: "t", kind: "agy"}}
	read := func(pid int) (process, error) { return tree[pid], nil }
	for _, tc := range []struct {
		pid            int
		direct, nested bool
	}{{3, true, false}, {5, false, true}, {7, false, true}} {
		got := walk(tc.pid, anchors, read, func() bool { return false })
		if got.Term != "t" || got.Kind != "agy" || got.AgyMode != "sandbox" || got.Direct != tc.direct || got.Nested != tc.nested {
			t.Errorf("pid %d: %+v", tc.pid, got)
		}
	}
}

func TestAgyAnchorSandboxSetting(t *testing.T) {
	p := process{pid: 5, argv: []string{"agy", "--dangerously-skip-permissions"}}
	const home = "UNRELATED=test\x00HOME=/fixture/home\x00"
	for _, tc := range []struct {
		name, env, settings, mode string
		envErr, settingsErr       error
	}{
		{"enabled", home, `{"enableTerminalSandbox":true,"irrelevant":1}`, "sandbox", nil, nil},
		{"BOM", home, "\xef\xbb\xbf" + `{"enableTerminalSandbox":true}`, "sandbox", nil, nil},
		{"disabled", home, `{"enableTerminalSandbox":false}`, "plain", nil, nil},
		{"missing key", home, `{}`, "plain", nil, nil},
		{"missing file", home, "", "plain", nil, os.ErrNotExist},
		{"missing home", "UNRELATED=test\x00", "", "", nil, nil},
		{"unreadable environment", "", "", "", os.ErrPermission, nil},
		{"unreadable settings", home, "", "", nil, os.ErrPermission},
		{"malformed settings", home, `{"enableTerminalSandbox":"yes"}`, "", nil, nil},
		{"invalid settings document", home, `null`, "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := p.agyMode(func(path string) ([]byte, error) {
				switch path {
				case "/proc/5/environ":
					return []byte(tc.env), tc.envErr
				case "/fixture/home/.gemini/antigravity-cli/settings.json":
					return []byte(tc.settings), tc.settingsErr
				default:
					t.Fatalf("unexpected file %s", path)
					return nil, os.ErrNotExist
				}
			})
			if got != tc.mode {
				t.Fatal(got)
			}
		})
	}
}

func TestAgySubcommandFollowsGlobalFlags(t *testing.T) {
	p := process{pid: 5, name: "antigravity", comm: "antigravity", image: image{1, 2}}
	for _, tc := range []struct {
		args   []string
		anchor bool
	}{
		{[]string{"--disable-slash-commands", "acp", "--stdio"}, false},
		{[]string{"--resume", "session", "acp"}, false},
		{[]string{"-r", "session", "acp"}, false},
		{[]string{"conversations", "list"}, false},
		{[]string{"usage"}, false},
		{[]string{"--model", "value", "acp", "--stdio"}, false},
		{[]string{"--model=value", "--settings", "settings.json", "acp"}, false},
		{[]string{"--print", "acp"}, true},
		{[]string{"-p=acp"}, true},
		{[]string{"--", "acp"}, true},
	} {
		p.argv = append([]string{"antigravity"}, tc.args...)
		if got := p.isAnchor("agy"); got != tc.anchor {
			t.Errorf("%v: anchor=%t, want %t", tc.args, got, tc.anchor)
		}
	}
}

func TestAgySandboxArgvAndSettings(t *testing.T) {
	for _, tc := range []struct {
		name, global, mode string
		args               []string
	}{
		{"flag", `{}`, "sandbox", []string{"--sandbox"}},
		{"true flag", `{}`, "sandbox", []string{"--sandbox=true"}},
		{"false flag", `{}`, "plain", []string{"--sandbox=false"}},
		{"malformed flag", `{}`, "", []string{"--sandbox=invalid"}},
		{"after separator", `{}`, "plain", []string{"--", "--sandbox"}},
		{"after positional", `{}`, "plain", []string{"prompt", "--sandbox"}},
		{"flag used as prompt", `{}`, "plain", []string{"-p", "--sandbox"}},
		{"inline true", `{}`, "sandbox", []string{"--settings", `{"enableTerminalSandbox":true}`}},
		{"inline false overrides global", `{"enableTerminalSandbox":true}`, "plain", []string{`--settings={"enableTerminalSandbox":false}`}},
		{"missing override key", `{"enableTerminalSandbox":true}`, "sandbox", []string{"--settings", `{}`}},
		{"relative file", `{"enableTerminalSandbox":true}`, "plain", []string{"--settings=../session.json"}},
		{"absolute file", `{}`, "sandbox", []string{"--settings", "/fixture/session.json"}},
		{"missing file override", `{}`, "", []string{"--settings=/fixture/absent.json"}},
		{"unreadable file override", `{}`, "", []string{"--settings", "/fixture/protected.json"}},
		{"invalid file override", `{}`, "", []string{"--settings", "/fixture/invalid.json"}},
		{"invalid inline override", `{}`, "", []string{"--settings={"}},
		{"override after separator", `{}`, "plain", []string{"--", "--settings", `{"enableTerminalSandbox":true}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := process{pid: 5, argv: append([]string{"antigravity"}, tc.args...)}
			got := p.agyMode(func(path string) ([]byte, error) {
				switch path {
				case "/proc/5/environ":
					return []byte("HOME=/fixture/home\x00"), nil
				case "/fixture/home/.gemini/antigravity-cli/settings.json":
					return []byte(tc.global), nil
				case "/proc/5/cwd/../session.json":
					return []byte(`{"enableTerminalSandbox":false}`), nil
				case "/fixture/session.json":
					return []byte(`{"enableTerminalSandbox":true}`), nil
				case "/fixture/protected.json":
					return nil, os.ErrPermission
				case "/fixture/invalid.json":
					return []byte(`{"enableTerminalSandbox":1}`), nil
				case "/fixture/absent.json":
					return nil, os.ErrNotExist
				default:
					t.Fatalf("unexpected file %q", path)
					return nil, os.ErrNotExist
				}
			})
			if got != tc.mode {
				t.Fatalf("mode %q, want %q", got, tc.mode)
			}
		})
	}
}

func TestAgyModeReadRejectsFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAgyModeFile(path); err == nil {
		t.Fatal("accepted a non-regular mode file")
	}
}
