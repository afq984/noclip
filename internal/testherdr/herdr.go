// Package testherdr starts only isolated, short-path herdr fixtures. Never inherit
// HERDR_* or a user's HOME/XDG directories when invoking the real binary.
package testherdr

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/herdrsock"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type Machine struct {
	Home                       string
	Env                        []string
	Client                     herdrsock.Client
	Pane, Terminal, TTY, Input string
	seq                        int
}

func Binary(name string) string {
	p := os.Getenv(name)
	if p != "" && !filepath.IsAbs(p) && os.Getenv("TEST_SRCDIR") != "" {
		p = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), p)
	}
	return p
}

// RequireBinary locates a runtime dependency declared by the Bazel test target.
func RequireBinary(t testing.TB, name string) string {
	t.Helper()
	path := Binary(name)
	if !filepath.IsAbs(path) {
		t.Fatalf("%s is missing from Bazel runfiles. Run this test with bazel test.", name)
	}
	return path
}

// EachClaude runs f with each Claude Code that MODULE.bazel has for the tests
// of host agents and boxes: what noclip relies on must hold in both.
func EachClaude(t *testing.T, f func(t *testing.T, bin string)) {
	t.Helper()
	t.Run("older", func(t *testing.T) { f(t, RequireBinary(t, "NOCLIP_CLAUDE_BIN")) })
	t.Run("newer", func(t *testing.T) { f(t, RequireBinary(t, "NOCLIP_CLAUDE_NEWER_BIN")) })
}

func New(t *testing.T) *Machine {
	t.Helper()
	return NewIn(t, "/tmp")
}

// NewIn places the isolated fixture home below root, which must allow short
// Unix socket paths. Some tools refuse to install helpers under /tmp.
func NewIn(t *testing.T, root string) *Machine {
	t.Helper()
	bin := RequireBinary(t, "NOCLIP_HERDR_BIN")
	home, e := os.MkdirTemp(root, "hv")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	m := &Machine{Home: home, Env: []string{"HOME=" + home, "PATH=/usr/bin:/bin", "SHELL=/bin/sh", "TERM=xterm-256color"}}
	for _, k := range []string{"CONFIG_HOME", "CACHE_HOME", "DATA_HOME", "STATE_HOME", "RUNTIME_DIR"} {
		dir := home + "/" + strings.ToLower(k)
		if e = os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
		m.Env = append(m.Env, "XDG_"+k+"="+dir)
	}
	config := home + "/config_home/herdr"
	os.MkdirAll(config, 0700)
	e = os.WriteFile(config+"/config.toml", []byte("onboarding = false\n[update]\nversion_check = false\nmanifest_check = false\n[terminal]\ndefault_shell = '/bin/sh'\nshell_mode = 'non_login'\n"), 0600)
	if e != nil {
		t.Fatal(e)
	}
	log, e := os.Create(home + "/herdr.log")
	if e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(bin, "--session", "v2", "server")
	cmd.Dir = home
	cmd.Env = m.Env
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); cmd.Wait(); log.Close() })
	m.Client = herdrsock.Client{Socket: config + "/sessions/v2/herdr.sock"}
	Wait(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, e := m.Client.Call(ctx, "ping", struct{}{})
		return e == nil
	})
	var created struct {
		Root struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	m.Call(t, "workspace.create", map[string]any{"cwd": home, "label": "v2"}, &created)
	m.Pane = created.Root.ID
	if m.Pane == "" {
		t.Fatal("no pane")
	}
	p, e := m.Client.PaneGet(context.Background(), m.Pane)
	if e != nil {
		t.Fatal(e)
	}
	m.Terminal = p.Terminal

	return m
}
func (m *Machine) Call(t *testing.T, method string, p, out any) {
	t.Helper()
	b, e := m.Client.Call(context.Background(), method, p)
	if e != nil {
		t.Fatal(method, e)
	}
	if out != nil {
		if e = json.Unmarshal(b, out); e != nil {
			t.Fatal(e)
		}
	}
}
func Wait(t *testing.T, fn func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for {
		if fn() {
			return
		}
		if time.Now().After(end) {
			t.Fatal("isolated herdr condition timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
func (m *Machine) Report(t *testing.T, agent, status string) {
	t.Helper()
	m.seq++
	m.Call(t, "pane.report_agent", map[string]any{"pane_id": m.Pane, "source": "testherdr", "agent": agent, "state": status, "seq": m.seq}, nil)
}
func (m *Machine) Replay(t *testing.T, ansi string) {
	t.Helper()
	path := m.Home + "/capture"
	m.Input = m.Home + "/input"
	if e := os.WriteFile(path, []byte(ansi), 0600); e != nil {
		t.Fatal(e)
	}
	cmd := "stty raw -echo; printf '\\033[2J\\033[H'; cat " + Quote(path) + "; exec cat > " + Quote(m.Input)
	Wait(t, func() bool {
		s, e := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
		return e == nil && strings.Contains(s, "$")
	})
	if e := m.Client.SendText(context.Background(), m.Pane, cmd); e != nil {
		t.Fatal(e)
	}
	if e := m.Client.SendKeys(context.Background(), m.Pane, []string{"Enter"}); e != nil {
		t.Fatal(e)
	}
	Wait(t, func() bool { _, e := os.Stat(m.Input); return e == nil })
	ps, e := m.Client.ProcessInfo(context.Background(), m.Pane)
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range ps {
		tty, e := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", p.PID))
		if e == nil && strings.HasPrefix(tty, "/dev/pts/") {
			m.TTY = tty
			break
		}
	}
	if m.TTY == "" {
		t.Fatal("isolated cat has no PTY")
	}

}
func (m *Machine) Paint(t *testing.T, ansi string) {
	t.Helper()
	f, e := os.OpenFile(m.TTY, os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if _, e = fmt.Fprint(f, "\x1b[2J\x1b[H"+ansi); e != nil {
		t.Fatal(e)
	}
}
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// NewPane splits an existing pane within the isolated herdr instance.
func (m *Machine) NewPane(t *testing.T) *Machine {
	t.Helper()
	var result struct {
		Pane herdrsock.PaneInfo `json:"pane"`
	}
	m.Call(t, "pane.split", map[string]any{"pane_id": m.Pane, "direction": "down", "cwd": m.Home}, &result)
	if result.Pane.ID == "" || result.Pane.Terminal == "" {
		t.Fatalf("split returned no pane: %+v", result)
	}
	return &Machine{Home: m.Home, Env: m.Env, Client: m.Client, Pane: result.Pane.ID, Terminal: result.Pane.Terminal}
}
