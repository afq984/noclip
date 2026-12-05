package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
)

const ghostSuggestion = "inspect the imaginary moon cheese"
const composerPrompt = "realagent composer delivery sentinel"

var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)
var tracedIP = regexp.MustCompile(`(?:inet_addr\(|inet_pton\(AF_INET6, )"([^"]+)"`)

const realClaudeVersion = "2.1.332"

// The outer test only resolves Bazel runfiles. Everything that can run an agent,
// herdr, hub or coord happens in a private mount/PID/network namespace. Fail
// closed if bubblewrap or strace is unavailable; never fall back to host access.
func realAgentNamespace(t *testing.T, agent string) bool {
	t.Helper()
	if os.Getenv("NOCLIP_REALAGENT_INSIDE") == "1" {
		if exe, err := os.Executable(); err != nil || exe != "/opt/probe" {
			t.Fatalf("isolated test must run from its namespace mount: %q %v", exe, err)
		}
		return false
	}
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Fatal("missing Bazel runfiles. Run the real-agent target with bazel test.")
	}
	dir, err := os.MkdirTemp("", "hub-real-agent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Detached tracees can finish namespace teardown a moment after
		// bubblewrap returns. Retry a racing removal of the evidence mount.
		deadline := time.Now().Add(time.Second)
		for {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if !errors.Is(err, syscall.ENOTEMPTY) || time.Now().After(deadline) {
				t.Errorf("remove isolated evidence directory: %v", err)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts", "--new-session",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/sbin", "/sbin",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev",
		"--tmpfs", "/tmp", "--dir", "/home", "--dir", "/etc", "--dir", "/run", "--dir", "/opt",
		"--bind", dir, "/evidence", "--ro-bind", exe, "/opt/probe"}
	env := []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp", "TERM=xterm-256color", "NOCLIP_REALAGENT_INSIDE=1"}
	type binding struct{ key, path string }
	binaries := []binding{{"NOCLIP_HERDR_BIN", "/opt/herdr"}, {"NOCLIP_BIN", "/opt/noclip"}}
	switch agent {
	case "agy", "agy-channel":
		binaries = append(binaries, binding{"NOCLIP_AGY_BIN", "/opt/agy"})
	case "claude", "codex", "both":
	default:
		t.Fatalf("unknown real agent %q", agent)
	}
	if agent == "claude" || agent == "both" || agent == "agy-channel" {
		binaries = append(binaries, binding{"NOCLIP_CLAUDE_BIN", "/opt/claude"})
	}
	if agent == "both" {
		binaries = append(binaries, binding{"NOCLIP_COORD_BIN", "/opt/coord"})
	}
	if agent == "codex" || agent == "both" {
		binaries = append(binaries,
			binding{"NOCLIP_CODEX_BIN", "/opt/codex-cli/bin/codex"},
			binding{"NOCLIP_CODEX_CODE_MODE_HOST", "/opt/codex-cli/bin/codex-code-mode-host"},
			binding{"NOCLIP_CODEX_EXEC_SERVER", "/opt/codex-cli/bin/codex-exec-server"},
			binding{"NOCLIP_CODEX_PACKAGE", "/opt/codex-cli/codex-package.json"},
			binding{"NOCLIP_CODEX_RG", "/opt/codex-cli/codex-path/rg"},
			binding{"NOCLIP_CODEX_BWRAP", "/opt/codex-cli/codex-resources/bwrap"})
	}
	for _, item := range binaries {
		path := testherdr.Binary(item.key)
		if path == "" {
			t.Fatalf("%s must be a Bazel-pinned runfile", item.key)
		}
		path, err = filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, "--ro-bind", path, item.path)
		if agent == "agy-channel" && item.key == "NOCLIP_AGY_BIN" {
			args = append(args, "--ro-bind", path, "/opt/antigravity")
		}
		env = append(env, item.key+"="+item.path)
	}
	pattern := strings.Split(t.Name(), "/")
	for i, name := range pattern {
		pattern[i] = "^" + regexp.QuoteMeta(name) + "$"
	}
	// Keep the test as bubblewrap's main child. Its exit tears down the PID
	// namespace, including detached descendants and the daemonized tracer.
	trace := "trace=connect,sendto,sendmsg,sendmmsg"
	if t.Name() == "TestRealCodexAgentSocket" {
		trace += ",getsockopt"
	}
	timeout := "90s"
	capTime := 100 * time.Second
	if agent == "both" || agent == "agy" || agent == "agy-channel" {
		timeout = "120s"
		capTime = 130 * time.Second
	}
	wakeLifetime := strings.HasPrefix(t.Name(), "TestRealClaudeWakeLifetime/")
	traceHookExit := wakeLifetime || strings.HasPrefix(t.Name(), "TestRealClaudeTerminalAnswersHeld/")
	if traceHookExit {
		trace += ",kill,tgkill,wait4,waitid"
	}
	if wakeLifetime {
		timeout = "175s"
		capTime = 185 * time.Second
	}
	args = append(args, "--chdir", "/tmp", "/usr/bin/strace", "-D", "-f")
	if traceHookExit {
		args = append(args, "-ttt")
	}
	if agent == "agy-channel" {
		// These scenarios assert CLI behavior and do not inspect syscalls
		// blocked by the agent sandbox's seccomp filter.
		args = append(args, "--seccomp-bpf")
	}
	args = append(args, "-e", trace, "-s", "0", "-o", "/evidence/network.log", "/opt/probe", "-test.run="+strings.Join(pattern, "/"), "-test.v", "-test.timeout="+timeout)
	ctx, cancel := context.WithTimeout(context.Background(), capTime)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Run()
	files, evidenceErr := os.ReadDir(dir)
	if evidenceErr != nil {
		t.Fatal(evidenceErr)
	}
	traceFound := false
	for _, file := range files {
		if !file.Type().IsRegular() {
			continue
		}
		name := file.Name()
		b, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); out != "" && len(b) > 0 {
			write(t, filepath.Join(out, t.Name(), name), b, 0600)
		}
		if name == "network.log" {
			traceFound = len(b) > 0
			for _, line := range strings.Split(string(b), "\n") {
				for _, match := range tracedIP.FindAllStringSubmatch(line, -1) {
					if !net.ParseIP(match[1]).IsLoopback() {
						t.Log("non-loopback network:", line)
					}
				}
			}
		}
	}
	if err != nil {
		t.Fatalf("isolated real-agent scenario: %v", err)
	}
	if !traceFound {
		t.Fatal("missing isolated network trace")
	}
	return true
}

type messageStub struct {
	t                  *testing.T
	mu                 sync.Mutex
	turns, suggestions int
	delivered          bool
	unexpected         []string
}

func (s *messageStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var req struct {
		Model     string            `json:"model"`
		Stream    bool              `json:"stream"`
		Messages  []json.RawMessage `json:"messages"`
		Tools     []json.RawMessage `json:"tools"`
		MaxTokens int               `json:"max_tokens"`
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err == nil && len(b) > 0 {
		err = json.Unmarshal(b, &req)
	}
	// Match only the last user message, not old prompts carried in history.
	last := ""
	if len(req.Messages) > 0 {
		last = string(req.Messages[len(req.Messages)-1])
	}
	kind, text := "unrecognised", ""
	switch {
	case strings.Contains(last, "[SUGGESTION MODE:"):
		kind, text = "suggestion", ghostSuggestion
	case strings.Contains(last, "Please describe imaginary moon cheese step 1"):
		kind, text = "turn", "The imaginary cheese is pale blue. Next we can describe its texture."
	case strings.Contains(last, "Please describe imaginary moon cheese step 2"):
		kind, text = "turn", "The imaginary cheese has a soft texture. Next we can inspect it."
	case strings.Contains(last, composerPrompt):
		kind, text = "composer", "The composer text reached the real CLI and local API."
	}
	path := r.URL.Path
	if r.Method == "CONNECT" {
		path = r.Host
	}
	// Only method/path/model and counts are logged, never headers or raw bodies.
	s.t.Logf("API %s %s model=%q kind=%s stream=%v messages=%d tools=%d max_tokens=%d", r.Method, path, req.Model, kind, req.Stream, len(req.Messages), len(req.Tools), req.MaxTokens)
	if r.Method != "POST" || r.URL.Path != "/v1/messages" || req.Model != "claude-sonnet-4-6" || text == "" || err != nil {
		entry := r.Method + " " + path
		s.unexpected = append(s.unexpected, entry)
		http.Error(w, "unrecognised realagent stub request", http.StatusNotImplemented)
		return
	}
	if kind == "suggestion" {
		s.suggestions++
	} else {
		s.turns++
		if kind == "composer" {
			s.delivered = true
		}
	}
	usage := map[string]any{"input_tokens": 20, "output_tokens": 0, "cache_read_input_tokens": 12000, "cache_creation_input_tokens": 0}
	message := map[string]any{"id": fmt.Sprintf("msg_stub_%d_%d", s.turns, s.suggestions), "type": "message", "role": "assistant", "model": req.Model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage}
	if !req.Stream {
		usage["output_tokens"] = 12
		message["content"] = []any{map[string]any{"type": "text", "text": text}}
		message["stop_reason"] = "end_turn"
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(message)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(typ string, data map[string]any) {
		data["type"] = typ
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
		w.(http.Flusher).Flush()
	}
	event("message_start", map[string]any{"message": message})
	event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 12}})
	event("message_stop", map[string]any{})
}

func realWait(t *testing.T, label string, fn func() bool) {
	t.Helper()
	if !realAwait(15*time.Second, fn) {
		t.Fatal("timed out: " + label)
	}
}

func realAwait(timeout time.Duration, fn func() bool) bool {
	end := time.Now().Add(timeout)
	for !fn() {
		if time.Now().After(end) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

func TestRealAgentGhostSuggestion(t *testing.T) {
	if realAgentNamespace(t, "claude") {
		return
	}
	start := time.Now()
	defer func() { t.Logf("scenario runtime: %s", time.Since(start)) }()
	m, handler := startRealAgent(t, nil, true)
	stub := handler.(*messageStub)
	for i := 0; i < 2; i++ {
		prompt := fmt.Sprintf("Please describe imaginary moon cheese step %d", i+1)
		if err := m.Client.SendText(context.Background(), m.Pane, prompt); err != nil {
			t.Fatal(err)
		}
		realWait(t, "prompt echo", func() bool {
			v, e := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
			return e == nil && strings.Contains(v, prompt)
		})
		time.Sleep(200 * time.Millisecond) // let Claude's paste detection settle before Enter
		if err := m.Client.SendKeys(context.Background(), m.Pane, []string{"Enter"}); err != nil {
			t.Fatal(err)
		}
		realWait(t, "scripted turn", func() bool { stub.mu.Lock(); defer stub.mu.Unlock(); return stub.turns >= i+1 })
		time.Sleep(700 * time.Millisecond)
	}
	realWait(t, "dim generated suggestion", func() bool {
		v, e := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
		return e == nil && strings.Contains(sgr.ReplaceAllString(v, ""), ghostSuggestion)
	})
	// Real screens and transcripts only. Reporting idle replaces the optional
	// user's herdr hooks, which are deliberately absent from this fresh config.
	m.Report(t, "claude", "idle")
	realAgentHubSend(t, m, composerPrompt)
	realWait(t, "composer prompt in next API request", func() bool { stub.mu.Lock(); defer stub.mu.Unlock(); return stub.delivered })
}

func startRealAgent(t *testing.T, handler http.Handler, suggestions bool) (*testherdr.Machine, http.Handler) {
	return startRealAgentWith(t, handler, suggestions, "", nil)
}

func startRealAgentWith(t *testing.T, handler http.Handler, suggestions bool, flags string, configure func(*testherdr.Machine, map[string]any)) (*testherdr.Machine, http.Handler) {
	t.Helper()
	m := testherdr.New(t)
	if handler == nil {
		handler = &messageStub{t: t}
	}
	api := httptest.NewServer(handler)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	project := m.Home + "/project"
	write(t, project+"/README.txt", []byte("An empty imaginary project for the isolated test.\n"), 0600)
	config := map[string]any{"hasCompletedOnboarding": true, "lastOnboardingVersion": realClaudeVersion, "theme": "dark", "autoUpdates": false, "customApiKeyResponses": map[string]any{"approved": []string{"realagent-dummy"}, "rejected": []string{}}, "projects": map[string]any{project: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}}
	write(t, m.Home+"/.claude/.claude.json", []byte(mustJSON(config)), 0600)
	settings := map[string]any{"promptSuggestionEnabled": suggestions, "alwaysThinkingEnabled": false, "spinnerTipsEnabled": false}
	if configure != nil {
		configure(m, settings)
	}
	write(t, m.Home+"/.claude/settings.json", []byte(mustJSON(settings)), 0600)
	cliEnv := append([]string{}, m.Env...)
	cliEnv = append(cliEnv, "CLAUDE_CONFIG_DIR="+m.Home+"/.claude", "ANTHROPIC_BASE_URL="+api.URL, "ANTHROPIC_API_KEY=realagent-dummy",
		"CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION="+fmt.Sprint(suggestions), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "DISABLE_AUTOUPDATER=1",
		"HTTP_PROXY="+api.URL, "HTTPS_PROXY="+api.URL, "ALL_PROXY="+api.URL, "NO_PROXY=127.0.0.1,localhost")
	version := exec.Command("/opt/claude", "--version")
	version.Env = cliEnv
	if out, err := version.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != realClaudeVersion+" (Claude Code)" {
		t.Fatalf("CLI pin: %q %v", out, err)
	}
	launchRealAgent(t, m, project, cliEnv, "/opt/claude --permission-mode default --model claude-sonnet-4-6 --debug-file /evidence/claude-debug.log "+flags)
	realWait(t, "Claude prompt", func() bool {
		screen := realScreen(m)
		return strings.Contains(screen, "❯") || strings.Contains(screen, "WARNING: Loading development channels")
	})
	return m, handler
}

func launchRealAgent(t *testing.T, m *testherdr.Machine, project string, cliEnv []string, invocation string) {
	t.Helper()
	command := "cd " + testherdr.Quote(project) + " && /usr/bin/env -i"
	for _, v := range cliEnv {
		command += " " + testherdr.Quote(v)
	}
	command += " " + invocation
	runRealPaneCommand(t, m, command)
	t.Cleanup(func() {
		v, _ := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
		os.WriteFile("/evidence/screen.txt", []byte(v), 0600)
		if t.Failed() {
			t.Logf("last screen: %q", v)
			b, _ := os.ReadFile("/evidence/claude-debug.log")
			for _, line := range strings.Split(string(b), "\n") {
				if strings.Contains(line, "[API REQUEST]") || strings.Contains(line, "prompt.suggest") {
					t.Log(line)
				}
			}
		}
	})
}

func runRealPaneCommand(t *testing.T, m *testherdr.Machine, command string) {
	t.Helper()
	realWait(t, "shell", func() bool {
		v, err := m.Client.PaneRead(t.Context(), m.Pane, "visible", 0)
		return err == nil && strings.Contains(v, "$")
	})
	if err := m.Client.SendText(t.Context(), m.Pane, command); err != nil {
		t.Fatal(err)
	}
	if err := m.Client.SendKeys(t.Context(), m.Pane, []string{"Enter"}); err != nil {
		t.Fatal(err)
	}
}

func startRealPhone(t *testing.T, m *testherdr.Machine) *phone {
	t.Helper()
	p := connectRealPhone(t, m, "http://127.0.0.1:4230")
	k := "local/" + m.Terminal
	p.until(t, func() bool { return p.agents[k].Conv != nil })
	return p
}

func connectRealPhone(t *testing.T, m *testherdr.Machine, origin string) *phone {
	t.Helper()
	dir := m.Home + "/noclip"
	write(t, dir+"/bin/herdr", []byte("#!/bin/sh\n[ \"$*\" = 'machine list --json' ] || exit 90\nprintf '[]\\n'\n"), 0700)
	write(t, dir+"/assets/index.html", []byte("<!doctype html><title>Isolated realagent</title>"), 0600)
	cfg := "listen = \"127.0.0.1:0\"\npublic_url = " + fmt.Sprintf("%q", origin) + "\nassets = " + fmt.Sprintf("%q", dir+"/assets") + "\ncoordinator_args = [\"--herdr-session\", \"v2\"]\n"
	write(t, dir+"/noclip.toml", []byte(cfg), 0600)
	socket := m.Home + "/admin.sock"
	cmd := exec.Command("/opt/noclip", "serve", "--state", dir+"/state", "--admin", socket, "--config", dir+"/noclip.toml")
	cmd.Env = append([]string{}, m.Env...)
	for i, v := range cmd.Env {
		if strings.HasPrefix(v, "PATH=") {
			cmd.Env[i] = "PATH=" + dir + "/bin:/usr/bin:/bin"
		}
	}
	log, err := os.Create(dir + "/hub.log")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-wait:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-wait
		}
		data, _ := os.ReadFile(dir + "/hub.log")
		os.WriteFile("/evidence/hub.log", data, 0600)
		log.Close()
	})
	var doctor struct {
		Listen string `json:"listen"`
	}
	realWait(t, "hub listen", func() bool {
		b, e := admin.Call(context.Background(), socket, admin.Request{Method: "doctor"})
		return e == nil && json.Unmarshal(b, &doctor) == nil && doctor.Listen != "" && !strings.HasSuffix(doctor.Listen, ":0")
	})
	b, err := admin.Call(context.Background(), socket, admin.Request{Method: "pair"})
	if err != nil {
		t.Fatal(err)
	}
	var pair map[string]string
	if err = json.Unmarshal(b, &pair); err != nil {
		t.Fatal(err)
	}
	frames, err := os.Create("/evidence/frames.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { frames.Close() })
	return connectPhoneObserved(t, "http://"+doctor.Listen, origin, pair["code"], http.DefaultClient, nil, func(b []byte) {
		frames.Write(append(append([]byte{}, b...), '\n'))
	})
}

func realAgentHubSend(t *testing.T, m *testherdr.Machine, text string) {
	p := startRealPhone(t, m)
	k := "local/" + m.Terminal
	p.send(t, map[string]any{"t": "conv.open", "m": "local", "key": p.agents[k].Conv.Key})
	p.until(t, func() bool { return p.last["conv.page"] != nil })
	lastPrompt := ""
	for _, event := range value[[]transcript.Event](p.last["conv.page"], "events") {
		if event.User != nil && event.User.Source == "prompt" {
			lastPrompt = event.ID.String()
		}
	}
	if lastPrompt == "" {
		t.Fatal("real CLI transcript must contain the setup prompts")
	}
	// Check the dim styling directly so an ordinary typed draft cannot pass as a suggestion.
	p.send(t, map[string]any{"t": "screen.view", "m": "local", "term": m.Terminal, "on": true, "rate": "normal"})
	p.until(t, func() bool { return p.last["screen.frame"] != nil })
	styles := value[[]map[string]any](p.last["screen.frame"], "styles")
	lines := value[[][]coordapi.Run](p.last["screen.frame"], "lines")
	ghostDim := false
	for _, line := range lines {
		var plain, dim string
		for _, run := range line {
			plain += run.Text
			if run.Style >= 0 && run.Style < len(styles) && styles[run.Style]["d"] == float64(1) {
				dim += run.Text
			}
		}
		if strings.Contains(plain, ghostSuggestion) && strings.Contains(dim, ghostSuggestion[1:]) {
			ghostDim = true
		}
	}
	if !ghostDim {
		t.Fatal("generated suggestion must be visibly dim in real coordinator frame")
	}
	t.Log("real coordinator frame contains generated dim suggestion")
	a := p.agents[k]
	p.send(t, map[string]any{"t": "send", "rid": "realagent-ghost-01", "m": a.M, "term": a.Term, "kind": "text", "aim": map[string]any{"conv": a.Conv.Key, "lastPrompt": lastPrompt, "dialog": nil}, "payload": map[string]any{"text": text}})
	p.until(t, func() bool { return value[string](p.sends["realagent-ghost-01"], "state") == "done" })
	result := p.sends["realagent-ghost-01"]
	t.Logf("composer result: %s", mustJSON(result))
	if value[string](result, "outcome") != "delivered" {
		t.Fatalf("composer send must be accepted and typed: %s", mustJSON(result))
	}
}
