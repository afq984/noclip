package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testherdr"
	_ "modernc.org/sqlite"
)

const agyVersion = "1.5.23"
const agyReplyText = "Antigravity fixture reply."

var agyEvents = []string{"SessionStart", "PreInvocation", "PostInvocation", "PreToolUse", "PostToolUse", "Stop"}

func init() {
	if len(os.Args) < 4 {
		return
	}
	switch os.Args[1] {
	case "agy-hook":
		if os.Args[0] == "/opt/probe" {
			os.Exit(agyRecordHook(os.Args[2], os.Args[3]))
		}
	case "agy-peer":
		if filepath.Base(os.Args[0]) == "agy-peer" {
			os.Exit(agySocketPeer(os.Args[2], os.Args[3]))
		}
	}
}

func agySocketPeer(release, launcher string) int {
	if err := json.NewEncoder(os.Stdout).Encode(v2Ancestry(os.Getpid())); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for range 800 {
		if _, err := os.Stat(release); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := syscall.Exec(launcher, []string{launcher, "whoami"}, os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return 1
}

func agyRecordHook(path, event string) int {
	call := v2HookCall{At: time.Now(), Argv: os.Args, PID: os.Getpid(), Chain: v2Ancestry(os.Getppid()), Env: map[string]*string{}}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{"HERDR_", "GEMINI_", "GOOGLE_", "AGY_", "ANTIGRAVITY_"} {
			if strings.HasPrefix(key, prefix) {
				call.Env[key] = nil
				switch key {
				case "HERDR_PANE_ID", "HERDR_TERMINAL_ID", "AGY_SESSION_ID", "AGY_CONVERSATION_ID", "ANTIGRAVITY_SESSION_ID", "ANTIGRAVITY_CONVERSATION_ID":
					call.Env[key] = &value
				}
				break
			}
		}
	}
	if err := json.NewDecoder(os.Stdin).Decode(&call.Input); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	v2Append(path, call)
	control := path + "." + event
	action := v2ReadAction(control)
	for action.Hold {
		time.Sleep(10 * time.Millisecond)
		action = v2ReadAction(control)
	}
	if action.MaxCalls > 0 && len(agyCalls(path, event)) > action.MaxCalls {
		return 0
	}
	if action.Output != nil {
		fmt.Println(string(action.Output))
	}
	if action.Stderr != "" {
		fmt.Fprintln(os.Stderr, action.Stderr)
	}
	return action.Exit
}

func agyCalls(path, event string) []v2HookCall {
	var calls []v2HookCall
	for _, line := range v2Lines(path) {
		var call v2HookCall
		if json.Unmarshal(line, &call) == nil && (event == "" || (len(call.Argv) > 3 && call.Argv[3] == event)) {
			calls = append(calls, call)
		}
	}
	return calls
}

type agyPart struct {
	Text             string          `json:"text,omitempty"`
	FunctionCall     json.RawMessage `json:"functionCall,omitempty"`
	FunctionResponse json.RawMessage `json:"functionResponse,omitempty"`
}

type agyContent struct {
	Role  string    `json:"role,omitempty"`
	Parts []agyPart `json:"parts"`
}

type agyRequest struct {
	Path string `json:"path"`
	Body struct {
		Contents          []agyContent `json:"contents"`
		SystemInstruction agyContent   `json:"systemInstruction"`
	} `json:"body"`
}

type agyReply struct {
	parts []agyPart
	input int
}

func agyText(text string) agyReply {
	return agyReply{parts: []agyPart{{Text: text}}}
}

func agyCommand(command string, waitMs int) agyReply {
	return agyReply{parts: []agyPart{{FunctionCall: json.RawMessage(mustJSON(map[string]any{
		"name": "run_command",
		"args": map[string]any{"CommandLine": command, "WaitMsBeforeAsync": waitMs, "toolSummary": "Fixture command"},
	}))}}}
}

type agyStub struct {
	log      string
	mu       sync.Mutex
	requests []agyRequest
	reply    func(int, agyRequest) agyReply
}

func (s *agyStub) snapshot() []agyRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agyRequest(nil), s.requests...)
}

func (s *agyStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "CONNECT" || r.URL.IsAbs() || !strings.HasPrefix(r.URL.Path, "/v1beta/models/") {
		v2Append(s.log+".outbound", map[string]string{"method": r.Method, "target": r.RequestURI})
		http.Error(w, "fixture endpoint unavailable", http.StatusBadGateway)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	var request agyRequest
	request.Path = r.URL.RequestURI()
	if err != nil || json.Unmarshal(body, &request.Body) != nil {
		http.Error(w, "invalid Gemini fixture request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	index := len(s.requests)
	title := false
	for _, part := range request.Body.SystemInstruction.Parts {
		title = title || strings.Contains(part.Text, "You are a conversation title generator")
	}
	if !title {
		s.requests = append(s.requests, request)
	}
	v2Append(s.log, map[string]any{"path": request.Path, "body": json.RawMessage(body)})
	s.mu.Unlock()
	reply := agyText("Antigravity fixture title")
	if !title {
		reply = s.reply(index, request)
	}
	if reply.input == 0 {
		reply.input = 12
	}
	response := map[string]any{
		"candidates": []any{map[string]any{
			"content": agyContent{Role: "model", Parts: reply.parts}, "finishReason": "STOP", "index": 0,
		}},
		"usageMetadata": map[string]int{"promptTokenCount": reply.input, "candidatesTokenCount": 5, "totalTokenCount": reply.input + 5},
	}
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", mustJSON(response))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

type agyFixture struct {
	*testherdr.Machine
	project, config, data, hookLog string
	env                            []string
	stub                           *agyStub
}

func newAgy(t *testing.T, setup bool, reply func(int, agyRequest) agyReply) *agyFixture {
	t.Helper()
	m := testherdr.New(t)
	return newAgyIn(t, m, m.Home+"/project", setup, reply)
}

func newAgyIn(t *testing.T, m *testherdr.Machine, project string, setup bool, reply func(int, agyRequest) agyReply) *agyFixture {
	t.Helper()
	f := &agyFixture{
		Machine: m, project: project, config: m.Home + "/.gemini/config",
		data: m.Home + "/.gemini/antigravity-cli", hookLog: v2Evidence(t, "hooks.jsonl"),
	}
	write(t, f.project+"/README.txt", []byte("A temporary Antigravity test project.\n"), 0600)
	f.settings(t, setup, nil)
	f.stub = &agyStub{log: v2Evidence(t, "requests.jsonl"), reply: func(index int, r agyRequest) agyReply {
		if reply == nil {
			return agyText(agyReplyText)
		}
		return reply(index, r)
	}}
	api := httptest.NewServer(f.stub)
	t.Cleanup(api.Close)
	f.env = append(append([]string{}, m.Env...),
		"GEMINI_API_KEY=stub-only", "GOOGLE_GEMINI_BASE_URL="+api.URL, "AGY_CLI_DISABLE_AUTO_UPDATE=true",
		"HTTP_PROXY="+api.URL, "HTTPS_PROXY="+api.URL, "NO_PROXY=127.0.0.1,localhost",
	)
	t.Cleanup(func() {
		v2Screen(t, m, "final-screen")
		log, err := os.ReadFile(f.data + "/cli.log")
		if err == nil {
			write(t, v2Evidence(t, "cli.log"), log, 0600)
		}
		if t.Failed() {
			t.Logf("last screen:\n%s", realScreen(m))
		}
	})
	return f
}

func (f *agyFixture) settings(t *testing.T, setup bool, extra map[string]any) {
	t.Helper()
	settings := map[string]any{"modelProvider": "gemini", "enableTelemetry": false}
	if setup {
		settings["trustedWorkspaces"] = []string{f.project}
		write(t, f.data+"/cache/onboarding.json", []byte(`{"onboardingComplete":true}`), 0600)
	}
	for key, value := range extra {
		settings[key] = value
	}
	write(t, f.data+"/settings.json", []byte(mustJSON(settings)), 0600)
}

func (f *agyFixture) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/opt/agy", args...)
	cmd.Env, cmd.Dir = f.env, f.project
	return cmd
}

func (f *agyFixture) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	out, err := f.command(ctx, args...).CombinedOutput()
	return string(out), err
}

func (f *agyFixture) launch(t *testing.T, args ...string) {
	t.Helper()
	// testherdr's shell starts inside the namespace with an isolated env.
	// Preserve its injected pane identity and overlay the stub settings.
	command := "cd " + testherdr.Quote(f.project) + " && /usr/bin/env"
	for _, v := range f.env {
		command += " " + testherdr.Quote(v)
	}
	command += " /opt/agy"
	for _, arg := range args {
		command += " " + testherdr.Quote(arg)
	}
	runRealPaneCommand(t, f.Machine, command)
}

func (f *agyFixture) screen(t *testing.T, name, contains string) string {
	t.Helper()
	realWait(t, contains, func() bool { return strings.Contains(realScreen(f.Machine), contains) })
	return v2Screen(t, f.Machine, name)
}

func (f *agyFixture) prompt(t *testing.T, text string) {
	t.Helper()
	realPrompt(t, f.Machine, text)
}

func (f *agyFixture) submit(t *testing.T, text string) {
	t.Helper()
	v2Text(t, f.Machine, text)
	time.Sleep(200 * time.Millisecond)
	v2Keys(t, f.Machine, "Enter")
}

func (f *agyFixture) hookMenu(t *testing.T) {
	t.Helper()
	f.submit(t, "/hooks")
	time.Sleep(350 * time.Millisecond)
	v2Screen(t, f.Machine, "hook-menu")
	v2Keys(t, f.Machine, "Escape")
	f.screen(t, "closed-hook-menu", "Exited /hooks command")
	time.Sleep(200 * time.Millisecond)
}

func (f *agyFixture) hooks(t *testing.T, dir string, events []string, timeout int) {
	t.Helper()
	write(t, dir+"/hooks.json", []byte(mustJSON(f.hookConfig(events, timeout))), 0600)
}

func (f *agyFixture) hookConfig(events []string, timeout int) map[string]any {
	config := map[string]any{}
	for _, event := range events {
		handler := map[string]any{"command": "/opt/probe agy-hook " + f.hookLog + " " + event}
		if timeout > 0 {
			handler["timeout"] = timeout
		}
		if event == "PreToolUse" || event == "PostToolUse" {
			config[event] = []any{map[string]any{"matcher": "run_command", "hooks": []any{handler}}}
		} else {
			config[event] = []any{handler}
		}
	}
	return map[string]any{"fixture": config}
}

func (f *agyFixture) action(t *testing.T, event, output string) {
	t.Helper()
	v2Action(t, f.hookLog, event, v2HookAction{Output: json.RawMessage(output)})
}

func (f *agyFixture) waitCalls(t *testing.T, event string, count int) []v2HookCall {
	t.Helper()
	var calls []v2HookCall
	realWait(t, fmt.Sprintf("%d %s hooks", count, event), func() bool {
		calls = agyCalls(f.hookLog, event)
		return len(calls) >= count
	})
	return calls
}

func (f *agyFixture) waitRequests(t *testing.T, count int) []agyRequest {
	t.Helper()
	var requests []agyRequest
	realWait(t, fmt.Sprintf("%d Gemini requests", count), func() bool {
		requests = f.stub.snapshot()
		return len(requests) >= count
	})
	return requests
}

func agyRequireRun(t *testing.T, f *agyFixture, args ...string) string {
	t.Helper()
	out, err := f.run(t, args...)
	if err != nil {
		t.Fatalf("agy %v: %v\n%s", args, err, out)
	}
	return out
}

func TestRealAgyG11NewConversation(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	f := newAgy(t, true, nil)
	events := []string{"SessionStart", "PreInvocation", "Stop"}
	f.hooks(t, f.config, events, 10)
	f.launch(t)
	f.screen(t, "ready", "? for shortcuts")
	seen := make(map[string]bool)
	var pid int
	var lastPrompt string
	for i, command := range []string{"", "/new", "/clear"} {
		if command != "" {
			f.submit(t, command)
			realWait(t, command+" clears the transcript", func() bool {
				return !strings.Contains(realScreen(f.Machine), lastPrompt)
			})
		}
		lastPrompt = fmt.Sprintf("Fixture conversation prompt %d", i)
		f.prompt(t, lastPrompt)
		f.waitCalls(t, "Stop", i+1)
		var conversation string
		for _, event := range events {
			calls := agyCalls(f.hookLog, event)
			if len(calls) != i+1 {
				t.Fatalf("%s: %d hooks after prompt %d", event, len(calls), i)
			}
			call := calls[i]
			var in struct {
				ID         string `json:"conversationId"`
				Invocation *int   `json:"invocationNum"`
			}
			if err := json.Unmarshal(call.Input, &in); err != nil || in.ID == "" || len(call.Chain) == 0 {
				t.Fatalf("%s: invalid conversation input %s (%v)", event, call.Input, err)
			}
			if pid == 0 {
				pid = call.Chain[0].PID
			}
			if call.Chain[0].PID != pid {
				t.Fatalf("%s parent %d, want unchanged TUI PID %d", event, call.Chain[0].PID, pid)
			}
			if event == "SessionStart" {
				conversation = in.ID
				if seen[conversation] {
					t.Fatalf("%s reused conversation %s", command, conversation)
				}
				seen[conversation] = true
			}
			if in.ID != conversation || event == "PreInvocation" && (in.Invocation == nil || *in.Invocation != 0) {
				t.Fatalf("%s: unexpected conversation input %s", event, call.Input)
			}
			t.Logf("%s: %s with conversation %s, TUI PID %d", command, event, conversation, pid)
		}
	}
}

func TestRealAgyG1Startup(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	t.Run("first-run", func(t *testing.T) {
		f := newAgy(t, false, nil)
		f.launch(t)
		f.screen(t, "theme", "Choose your color scheme")
		v2Keys(t, f.Machine, "Enter")
		f.screen(t, "data-use", "Terms of Service & Data Use")
	})
	t.Run("sign-in", func(t *testing.T) {
		f := newAgy(t, true, nil)
		f.settings(t, true, map[string]any{"modelProvider": ""})
		f.launch(t)
		f.screen(t, "sign-in", "Select login method")
	})
	t.Run("workspace-trust", func(t *testing.T) {
		f := newAgy(t, true, nil)
		f.settings(t, true, map[string]any{"trustedWorkspaces": []string{}})
		f.launch(t)
		f.screen(t, "folder-trust", "trust")
	})
	t.Run("preseeded", func(t *testing.T) {
		release := make(chan struct{})
		f := newAgy(t, true, func(_ int, _ agyRequest) agyReply {
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
			return agyText(agyReplyText)
		})
		if got := strings.TrimSpace(agyRequireRun(t, f, "--version")); got != agyVersion {
			t.Fatalf("version = %q, want %q", got, agyVersion)
		}
		f.launch(t)
		f.screen(t, "ready", "Gemini")
		f.herdr(t, "before-prompt")
		f.prompt(t, "Antigravity startup probe")
		f.waitRequests(t, 1)
		f.herdr(t, "during-request")
		close(release)
		f.screen(t, "reply", agyReplyText)
		realAwait(4*time.Second, func() bool {
			agent, _ := f.Client.Resolve(t.Context(), f.Terminal)
			return agent.Status == "idle"
		})
		f.herdr(t, "after-reply")
	})
}

func (f *agyFixture) herdr(t *testing.T, phase string) {
	t.Helper()
	pane, err := f.Client.PaneGet(t.Context(), f.Pane)
	if err != nil {
		t.Fatal(err)
	}
	agents, err := f.Client.AgentList(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	processes, err := f.Client.ProcessInfo(t.Context(), f.Pane)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s pane agent=%q agents=%s", phase, pane.Agent, mustJSON(agents))
	write(t, v2Evidence(t, phase+"-herdr.json"), []byte(mustJSON(map[string]any{"pane": pane, "agents": agents, "processes": processes})), 0600)
}

func TestRealAgyG2Hooks(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	t.Run("global", func(t *testing.T) {
		f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
			if index == 0 {
				return agyCommand("printf agy-hook-tool-result", 1000)
			}
			return agyText(agyReplyText)
		})
		f.hooks(t, f.config, agyEvents, 0)
		f.action(t, "PreToolUse", `{"decision":"auto_approve"}`)
		f.launch(t)
		f.screen(t, "before-turn", "Gemini")
		f.hookMenu(t)
		t.Logf("hooks before first prompt: %d", len(agyCalls(f.hookLog, "")))
		f.prompt(t, "Antigravity hook tree probe")
		f.screen(t, "first-reply", agyReplyText)
		f.waitCalls(t, "Stop", 1)
		for _, event := range agyEvents {
			calls := agyCalls(f.hookLog, event)
			if len(calls) == 0 {
				t.Errorf("%s hook did not fire", event)
				continue
			}
			t.Logf("%s first hook=%s", event, mustJSON(calls[0]))
		}
		before := len(agyCalls(f.hookLog, "PreInvocation"))
		f.hooks(t, f.config, []string{"Stop"}, 0)
		f.prompt(t, "Antigravity hook reload probe")
		f.waitCalls(t, "Stop", 2)
		after := len(agyCalls(f.hookLog, "PreInvocation"))
		agyRequireRun(t, f, "-p", "Antigravity restarted hook probe")
		t.Logf("PreInvocation hooks before rewrite, after rewrite, and after restart: %d %d %d", before, after, len(agyCalls(f.hookLog, "PreInvocation")))
	})
	for _, source := range []string{"project", "settings-file", "settings-flag"} {
		t.Run(source, func(t *testing.T) {
			f := newAgy(t, true, nil)
			switch source {
			case "project":
				f.hooks(t, f.project+"/.agents", []string{"PreInvocation"}, 0)
			case "settings-file":
				f.settings(t, true, map[string]any{"hooks": f.hookConfig([]string{"PreInvocation"}, 0)})
			case "settings-flag":
				content := mustJSON(map[string]any{"hooks": f.hookConfig([]string{"PreInvocation"}, 0)})
				path := f.project + "/session-settings.json"
				write(t, path, []byte(content), 0600)
				for _, arg := range []string{content, path} {
					out, err := f.run(t, "--settings", arg, "-p", "Antigravity hook source probe")
					t.Logf("settings override: %q (%v)", out, err)
					if err == nil || !strings.Contains(out, `unknown setting "hooks"`) {
						t.Errorf("unexpected --settings hook result")
					}
				}
				return
			}
			f.launch(t)
			f.screen(t, "initial", "Gemini")
			f.hookMenu(t)
			f.prompt(t, "Antigravity hook source probe")
			f.screen(t, "reply", agyReplyText)
			t.Logf("%s PreInvocation calls: %d", source, len(agyCalls(f.hookLog, "PreInvocation")))
		})
	}
	for _, mode := range []string{"nonzero", "explicit-timeout", "default-timeout"} {
		t.Run(mode, func(t *testing.T) {
			f := newAgy(t, true, nil)
			timeout := 0
			action := v2HookAction{Hold: true}
			if mode == "nonzero" {
				action = v2HookAction{Exit: 9, Stderr: "hook-nonzero-stderr", Output: json.RawMessage(`{"terminationBehavior":"terminate"}`)}
			}
			if mode == "explicit-timeout" {
				timeout = 1
			}
			f.hooks(t, f.config, []string{"PreInvocation", "Stop"}, timeout)
			v2Action(t, f.hookLog, "PreInvocation", action)
			out := agyRequireRun(t, f, "-p", "Antigravity hook failure probe")
			before := f.waitCalls(t, "PreInvocation", 1)[0]
			after := f.waitCalls(t, "Stop", 1)[0]
			_, state := os.Stat(fmt.Sprintf("/proc/%d", before.PID))
			t.Logf("%s: elapsed=%v hook process=%v output=%q", mode, after.At.Sub(before.At), state, out)
		})
	}
}

func TestRealAgyG3Socket(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	for _, mode := range []string{"default", "sandbox", "dangerously-skip-permissions"} {
		t.Run(mode, func(t *testing.T) {
			var install, runtimeDir string
			var peerArgs []string
			f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
				if index == 0 {
					path := testherdr.Quote(install)
					var quoted []string
					for _, arg := range peerArgs {
						quoted = append(quoted, testherdr.Quote(arg))
					}
					command := `printf 'runtime=%s\n' "$XDG_RUNTIME_DIR"; test -x ` + path +
						` && echo launcher-executable; ` + path + ` msg whoami; timeout 2s ` + path + ` whoami; ` +
						`printf 'native-whoami-exit=%s\n' "$?"; ` +
						"test -S " + testherdr.Quote(runtimeDir+"/noclip/agent.sock") + " && echo fixture-socket-visible || echo fixture-socket-missing; " +
						"XDG_RUNTIME_DIR=" + testherdr.Quote(runtimeDir) + " " + strings.Join(quoted, " ")
					return agyCommand(command, 10_000)
				}
				return agyText(agyReplyText)
			})
			install = f.Home + "/data_home/noclip/agent-bin/noclip"
			runtimeDir = f.Home + "/runtime_dir"
			release := f.project + "/agy-peer.release"
			peer := f.project + "/agy-peer"
			peerArgs = []string{peer, "agy-peer", release, install}
			for path, source := range map[string]string{install: "/opt/noclip", peer: "/opt/probe"} {
				binary, err := os.ReadFile(source)
				if err != nil {
					t.Fatal(err)
				}
				write(t, path, binary, 0700)
			}
			connectRealPhone(t, f.Machine, "http://127.0.0.1:4271")
			socket := runtimeDir + "/noclip/agent.sock"
			realWait(t, "coordinator agent socket", func() bool {
				info, err := os.Stat(socket)
				return err == nil && info.Mode()&os.ModeSocket != 0
			})
			f.hooks(t, f.config, agyEvents, 0)
			var args []string
			if mode != "default" {
				args = []string{"--" + mode}
			}
			f.launch(t, args...)
			f.screen(t, "ready", "Gemini")
			f.prompt(t, "Antigravity agent socket probe")
			var chain []v2Process
			approved := false
			realAwait(8*time.Second, func() bool {
				if !approved && agyPermissionScreen(realScreen(f.Machine)) {
					v2Screen(t, f.Machine, "permission")
					v2Keys(t, f.Machine, "Enter")
					approved = true
				}
				chain = v2FindProcess(peerArgs...)
				return len(chain) > 0 || len(f.stub.snapshot()) >= 2
			})
			if len(chain) > 0 {
				v2Append(v2Evidence(t, "peer-outer.jsonl"), chain)
				write(t, release, nil, 0600)
			}
			requests := f.waitRequests(t, 2)
			t.Logf("peer ancestry in coordinator PID namespace = %s", mustJSON(chain))
			results := agyToolResults(requests[1])
			if len(results) == 0 {
				t.Fatal("Gemini received no shell tool result")
			}
			t.Logf("tool result = %s", results)
			f.herdr(t, "after-command")
		})
	}
}

func agyToolResults(request agyRequest) []json.RawMessage {
	var results []json.RawMessage
	for _, content := range request.Body.Contents {
		for _, part := range content.Parts {
			if part.FunctionResponse != nil {
				results = append(results, part.FunctionResponse)
			}
		}
	}
	return results
}

func agyPermissionScreen(screen string) bool {
	return strings.Contains(screen, "Allow once") || strings.Contains(screen, "Allow Once") ||
		strings.Contains(screen, "Run command?") || strings.Contains(screen, "Permission Required") ||
		strings.Contains(screen, "Run this command") || strings.Contains(screen, "Approve")
}

func (f *agyFixture) conversation(t *testing.T, event string) string {
	t.Helper()
	calls := f.waitCalls(t, event, 1)
	var id struct {
		ID string `json:"conversationId"`
	}
	if err := json.Unmarshal(calls[0].Input, &id); err != nil || id.ID == "" {
		t.Fatalf("missing conversationId: %s (%v)", calls[0].Input, err)
	}
	return id.ID
}

func (f *agyFixture) inspectDB(t *testing.T, id, stage string, sentinels ...string) {
	t.Helper()
	path := f.data + "/conversations/" + id + ".db"
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := []string{"file " + filepath.Base(path), "journal_mode " + journal}
	rows, err := db.QueryContext(ctx, "SELECT name, sql FROM sqlite_schema WHERE type='table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, definition)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, "SELECT trajectory_id, cascade_id, trajectory_type, source FROM trajectory_meta")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var trajectory, cascade string
		var kind, source int
		if err := rows.Scan(&trajectory, &cascade, &kind, &source); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf("trajectory=%s cascade=%s type=%d source=%d", trajectory, cascade, kind, source))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, "SELECT idx,step_type,status,step_format,metadata,step_payload FROM steps ORDER BY idx")
	if err != nil {
		t.Fatal(err)
	}
	var records int
	for rows.Next() {
		var index, kind, status, format int
		var metadata, payload []byte
		if err := rows.Scan(&index, &kind, &status, &format, &metadata, &payload); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("step idx=%d type=%d status=%d format=%d metadata_bytes=%d payload_bytes=%d", index, kind, status, format, len(metadata), len(payload))
		for _, marker := range sentinels {
			if bytes.Contains(payload, []byte(marker)) {
				line += fmt.Sprintf(" payload_contains=%q", marker)
			}
			if bytes.Contains(metadata, []byte(marker)) {
				line += fmt.Sprintf(" metadata_contains=%q", marker)
			}
		}
		lines = append(lines, line)
		records++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	t.Logf("%s db: %d rows, journal=%s", stage, records, journal)
	write(t, v2Evidence(t, stage+"-sqlite.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0600)
	// Snapshot through SQLite so the exported file also includes committed WAL rows.
	backup := v2Evidence(t, stage+".db")
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", backup); err != nil {
		t.Logf("database snapshot failed: %v", err)
	}
}

func TestRealAgyG4Transcript(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	const prompt = "Antigravity transcript owner prompt"
	const tool = "agy-transcript-tool-output"
	f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyCommand("printf "+tool, 1000)
		}
		return agyText(agyReplyText)
	})
	f.hooks(t, f.config, agyEvents, 10)
	f.action(t, "PreToolUse", `{"decision":"auto_approve"}`)
	v2Action(t, f.hookLog, "PostToolUse", v2HookAction{Hold: true})
	f.launch(t)
	f.screen(t, "ready", "Gemini")
	f.prompt(t, prompt)
	f.waitCalls(t, "PostToolUse", 1)
	id := f.conversation(t, "SessionStart")
	f.inspectDB(t, id, "during-turn", prompt, tool, agyReplyText)
	v2Action(t, f.hookLog, "PostToolUse", v2HookAction{})
	f.screen(t, "reply", agyReplyText)
	f.waitCalls(t, "Stop", 1)
	f.inspectDB(t, id, "after-turn", prompt, tool, agyReplyText)
	var hook struct {
		Transcript string `json:"transcriptPath"`
	}
	if err := json.Unmarshal(agyCalls(f.hookLog, "SessionStart")[0].Input, &hook); err != nil {
		t.Fatal(err)
	}
	if hook.Transcript != "" {
		data, err := os.ReadFile(hook.Transcript)
		t.Logf("advertised transcriptPath: %s, read error=%v, bytes=%d", hook.Transcript, err, len(data))
		if err == nil {
			write(t, v2Evidence(t, "transcript.jsonl"), data, 0600)
		}
	}
	f.submit(t, "/quit")
	realWait(t, "TUI exited", func() bool {
		ps, _ := f.Client.ProcessInfo(t.Context(), f.Pane)
		for _, p := range ps {
			if p.Argv0 == "/opt/agy" {
				return false
			}
		}
		return true
	})
	for _, args := range [][]string{{"--continue"}, {"--conversation", id}} {
		out := agyRequireRun(t, f, append(args, "-p", "Antigravity resume "+args[0])...)
		t.Logf("resume %v output=%q SessionStart calls=%d", args, out, len(agyCalls(f.hookLog, "SessionStart")))
	}
	for _, call := range agyCalls(f.hookLog, "PreInvocation") {
		t.Logf("invocation: %s", call.Input)
	}
	f.inspectDB(t, id, "after-resume", prompt, tool, agyReplyText, "Antigravity resume --continue", "Antigravity resume --conversation")
}

func agyMentions(t *testing.T, requests []agyRequest, markers ...string) {
	t.Helper()
	for requestIndex, request := range requests {
		for itemIndex, content := range request.Body.Contents {
			for partIndex, part := range content.Parts {
				for _, marker := range markers {
					if strings.Contains(part.Text, marker) {
						t.Logf("request %d contents[%d].parts[%d] role=%q text=%q", requestIndex, itemIndex, partIndex, content.Role, part.Text)
					}
				}
			}
		}
		for i, part := range request.Body.SystemInstruction.Parts {
			for _, marker := range markers {
				if strings.Contains(part.Text, marker) {
					t.Logf("request %d systemInstruction.parts[%d] contains=%q", requestIndex, i, marker)
				}
			}
		}
	}
}

func TestRealAgyG5Stop(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	const marker = "agy-stop-doorbell"
	for _, ring := range []bool{false, true} {
		t.Run(fmt.Sprintf("ring-%t", ring), func(t *testing.T) {
			f := newAgy(t, true, nil)
			f.hooks(t, f.config, []string{"SessionStart", "Stop"}, 0)
			if ring {
				v2Action(t, f.hookLog, "Stop", v2HookAction{
					Output: json.RawMessage(`{"decision":"continue","reason":"agy-stop-doorbell"}`), MaxCalls: 12,
				})
			}
			f.launch(t)
			f.screen(t, "ready", "Gemini")
			f.prompt(t, "Antigravity Stop probe")
			f.waitCalls(t, "Stop", 1)
			if ring {
				realAwait(8*time.Second, func() bool { return len(agyCalls(f.hookLog, "Stop")) >= 13 })
			}
			reqs := f.stub.snapshot()
			calls := agyCalls(f.hookLog, "Stop")
			t.Logf("requests=%d Stop calls=%d", len(reqs), len(calls))
			for _, call := range calls {
				t.Logf("Stop: %s", call.Input)
			}
			agyMentions(t, reqs[:min(2, len(reqs))], marker)
			if len(reqs) < 2 && ring {
				t.Error("continuation did not reach the model")
			}
			f.inspectDB(t, f.conversation(t, "SessionStart"), "stop", marker)
			screen := v2Screen(t, f.Machine, "stopped")
			t.Logf("TUI contains Stop hook marker: %t", strings.Contains(screen, marker))
		})
	}
}

func TestRealAgyG6Context(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	const start = "agy-session-context"
	const pre = "agy-preinvocation-context"
	const preUser = "agy-injected-user-context"
	const post = "agy-posttool-context"
	const after = "agy-postinvocation-context"
	f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyCommand("printf agy-context-tool", 1000)
		}
		return agyText(agyReplyText)
	})
	f.hooks(t, f.config, agyEvents, 0)
	f.action(t, "PreToolUse", `{"decision":"auto_approve"}`)
	f.action(t, "SessionStart", `{"injectSteps":[{"systemMessage":{"systemMessage":"agy-session-context"}}]}`)
	v2Action(t, f.hookLog, "PreInvocation", v2HookAction{
		Output: json.RawMessage(`{"injectSteps":[{"systemMessage":{"systemMessage":"agy-preinvocation-context"}},{"userMessage":"agy-injected-user-context"}]}`), MaxCalls: 1,
	})
	v2Action(t, f.hookLog, "PostInvocation", v2HookAction{
		Output: json.RawMessage(`{"injectSteps":[{"systemMessage":{"systemMessage":"agy-postinvocation-context"}}]}`), MaxCalls: 1,
	})
	f.action(t, "PostToolUse", `{"injectSteps":[{"systemMessage":{"systemMessage":"agy-posttool-context"}}],"additionalContext":"agy-posttool-context","hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"agy-posttool-context"}}`)
	f.launch(t)
	f.screen(t, "ready", "Gemini")
	f.prompt(t, "Antigravity context probe")
	f.waitCalls(t, "Stop", 1)
	reqs := f.waitRequests(t, 2)
	agyMentions(t, reqs, start, pre, preUser, post, after)
	f.inspectDB(t, f.conversation(t, "SessionStart"), "context", start, pre, preUser, post, after)
	v2Screen(t, f.Machine, "context")
}

func TestRealAgyG7IdleWake(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	f := newAgy(t, true, nil)
	f.hooks(t, f.config, []string{"SessionStart", "Stop"}, 0)
	f.launch(t)
	f.screen(t, "ready", "Gemini")
	f.prompt(t, "Antigravity idle TUI seed")
	f.screen(t, "seed", agyReplyText)
	f.waitCalls(t, "Stop", 1)
	id := f.conversation(t, "SessionStart")
	t.Logf("remote-control help: %s", agyRequireRun(t, f, "remote-control", "--help"))
	status, err := f.run(t, "remote-control", "status")
	t.Logf("remote-control status: %q (%v)", status, err)
	status, err = f.run(t, "--remote-control")
	t.Logf("--remote-control with stub provider: %q (%v)", status, err)
	t.Logf("ACP help: %s", agyRequireRun(t, f, "acp", "--help"))
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cmd := f.command(ctx, "acp", "--stdio", "--disable-telemetry")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		cancel()
		cmd.Wait()
		write(t, v2Evidence(t, "acp-stderr.txt"), stderr.Bytes(), 0600)
	}()
	reader := bufio.NewScanner(out)
	reader.Buffer(make([]byte, 4096), 1<<20)
	rpcLog := v2Evidence(t, "acp.jsonl")
	rpc := func(id int, method string, params any) bool {
		request := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
		v2Append(rpcLog, request)
		if err := json.NewEncoder(in).Encode(request); err != nil {
			return false
		}
		for reader.Scan() {
			var response struct {
				ID    int             `json:"id"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(reader.Bytes(), &response) != nil {
				continue
			}
			v2Append(rpcLog, json.RawMessage(reader.Bytes()))
			if response.ID == id {
				t.Logf("ACP %s: %s", method, reader.Text())
				return response.Error == nil
			}
		}
		return false
	}
	if rpc(1, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}}) &&
		rpc(2, "session/load", map[string]any{"sessionId": id, "cwd": f.project, "mcpServers": []any{}}) {
		rpc(3, "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "agy-acp-wake-marker"}}})
	}
	paneUpdated := realAwait(2*time.Second, func() bool { return strings.Contains(realScreen(f.Machine), "agy-acp-wake-marker") })
	t.Logf("after ACP: requests=%d, retained TUI rendered external prompt=%t", len(f.stub.snapshot()), paneUpdated)
	v2Screen(t, f.Machine, "after-acp")
}

func TestRealAgyG8Compaction(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	for _, command := range []string{"/compact", "Antigravity high-token follow-up"} {
		t.Run(strings.ReplaceAll(strings.TrimPrefix(command, "/"), " ", "-"), func(t *testing.T) {
			f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
				reply := agyText(fmt.Sprintf("Antigravity compaction fixture reply %d", index+1))
				if command != "/compact" && index == 0 {
					reply.input = 1_010_000
				}
				return reply
			})
			f.hooks(t, f.config, agyEvents, 0)
			f.launch(t)
			f.screen(t, "ready", "Gemini")
			f.prompt(t, "Antigravity compaction seed")
			f.screen(t, "seed", "compaction fixture reply")
			f.waitCalls(t, "Stop", 1)
			f.submit(t, command)
			f.waitCalls(t, "Stop", 2)
			if command == "/compact" {
				f.waitRequests(t, 2)
				f.screen(t, "after-compaction", "? for shortcuts")
				f.prompt(t, "Antigravity manual compaction follow-up")
				f.waitCalls(t, "Stop", 3)
			}
			t.Logf("compaction request count=%d", len(f.stub.snapshot()))
			for _, call := range agyCalls(f.hookLog, "") {
				t.Logf("compaction hook: %s", call.Input)
			}
			v2Screen(t, f.Machine, "compaction-attempt")
		})
	}
}

func TestRealAgyG9Permission(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	for _, answer := range []string{"rule-allow", "allow", "deny", "escape", "hook-allow", "hook-deny"} {
		t.Run(answer, func(t *testing.T) {
			f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
				if index == 0 {
					return agyCommand("touch permission-fixture-marker", 1000)
				}
				return agyText(agyReplyText)
			})
			f.hooks(t, f.config, agyEvents, 0)
			switch answer {
			case "rule-allow":
				f.settings(t, true, map[string]any{"permissions": map[string]any{"ask": []string{"command(touch permission-fixture-marker)"}}})
				f.action(t, "PreToolUse", `{"decision":"allow"}`)
			case "hook-allow":
				f.action(t, "PreToolUse", `{"decision":"auto_approve"}`)
			case "hook-deny":
				f.action(t, "PreToolUse", `{"decision":"deny","reason":"Fixture hook denial"}`)
			default:
				v2Action(t, f.hookLog, "PreToolUse", v2HookAction{Hold: true})
			}
			f.launch(t)
			f.screen(t, "ready", "Gemini")
			f.prompt(t, "Antigravity permission probe")
			f.waitCalls(t, "PreToolUse", 1)
			if answer == "allow" || answer == "deny" || answer == "escape" {
				time.Sleep(300 * time.Millisecond)
				v2Screen(t, f.Machine, "held")
				f.action(t, "PreToolUse", `{"decision":"force_ask","reason":"Fixture requests approval"}`)
			}
			if answer == "rule-allow" || answer == "allow" || answer == "deny" || answer == "escape" {
				if answer == "rule-allow" && !realAwait(3*time.Second, func() bool { return agyPermissionScreen(realScreen(f.Machine)) }) {
					t.Log("scoped ask rule did not display a dialog")
				} else {
					f.screen(t, "dialog", "Run this command?")
					switch answer {
					case "deny":
						v2Keys(t, f.Machine, "4")
						if !realAwait(400*time.Millisecond, func() bool { return !agyPermissionScreen(realScreen(f.Machine)) }) {
							v2Keys(t, f.Machine, "Enter")
						}
					case "escape":
						v2Keys(t, f.Machine, "Escape")
					default:
						v2Keys(t, f.Machine, "Enter")
					}
				}
			}
			if answer == "escape" || answer == "deny" {
				f.screen(t, "after-cancel", "? for shortcuts")
				realAwait(time.Second, func() bool { return len(agyCalls(f.hookLog, "Stop")) > 0 })
			} else {
				f.waitCalls(t, "Stop", 1)
			}
			for _, event := range []string{"PreToolUse", "PostToolUse", "Stop"} {
				for _, call := range agyCalls(f.hookLog, event) {
					t.Logf("%s: %s", event, call.Input)
				}
			}
			_, err := os.Stat(f.project + "/permission-fixture-marker")
			t.Logf("command marker: %v, Gemini requests: %d", err, len(f.stub.snapshot()))
		})
	}
}

func TestRealAgyG10Foreground(t *testing.T) {
	if realAgentNamespace(t, "agy") {
		return
	}
	f := newAgy(t, true, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyCommand(v2ForegroundCommand, 65_000)
		}
		return agyText(agyReplyText)
	})
	f.hooks(t, f.config, agyEvents, 0)
	f.action(t, "PreToolUse", `{"decision":"auto_approve"}`)
	f.launch(t)
	f.screen(t, "ready", "Gemini")
	f.prompt(t, "Antigravity foreground command probe")
	f.waitCalls(t, "PreToolUse", 1)
	start := v2ForegroundStamp(t, f.project, "start", 10*time.Second)
	f.action(t, "PreInvocation", `{"injectSteps":[{"systemMessage":{"systemMessage":"agy-command-in-flight"}}]}`)
	end := v2ForegroundStamp(t, f.project, "end", 68*time.Second)
	t.Logf("foreground command ran %s", end.Sub(start))
	var during []string
	f.waitCalls(t, "Stop", 1)
	realAwait(time.Second, func() bool { return len(agyCalls(f.hookLog, "Stop")) > 1 })
	for _, call := range agyCalls(f.hookLog, "") {
		if call.At.After(start) && call.At.Before(end) {
			during = append(during, call.Argv[3])
		}
		t.Logf("hook %s relative to start: %s", call.Argv[3], call.At.Sub(start))
		if call.Argv[3] == "Stop" {
			t.Logf("Stop input: %s", call.Input)
		}
	}
	t.Logf("hooks during the command: %v", during)
	requests := f.stub.snapshot()
	agyMentions(t, requests, "agy-command-in-flight")
	for i, request := range requests {
		if results := agyToolResults(request); len(results) > 0 {
			t.Logf("request %d tool results: %s", i, results)
		}
	}
}
