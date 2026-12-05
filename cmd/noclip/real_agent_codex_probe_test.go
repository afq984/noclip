package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/codex"

	_ "modernc.org/sqlite"
)

const v2Flags = "-s workspace-write -a never -c sandbox_workspace_write.network_access=true -c model_reasoning_effort=high"

type v2Codex struct {
	*testherdr.Machine
	home, project, log string
	hookCommand        string
	env                []string
	start              func(*testherdr.Machine, string)
}

func v2NewCodex(t *testing.T, stub http.Handler, events []string, timeout int) *v2Codex {
	t.Helper()
	m := testherdr.NewIn(t, "/home")
	c := &v2Codex{Machine: m, home: m.Home + "/.codex", project: m.Home + "/project", log: v2Evidence(t, "hooks.jsonl")}
	c.hookCommand = "/opt/probe v2-record " + c.log
	c.start = prepareRealCodexLaunch(t, m, stub, func(t *testing.T, pane *testherdr.Machine, project string, env []string, command string) {
		c.env = append(append([]string{}, env...), "HERDR_PANE_ID="+pane.Pane)
		launchRealAgent(t, pane, project, c.env, command)
	})
	if len(events) > 0 {
		v2AppendConfig(t, c.home+"/config.toml", "[features]\nhooks = true\n")
		c.writeHooks(t, events, timeout, "")
		if !strings.HasPrefix(t.Name(), "TestRealCodexHookTrust") {
			v2AppendConfig(t, c.home+"/config.toml", c.trustRecords(events, timeout))
		}
	}
	t.Cleanup(func() {
		if data, err := os.ReadDir(c.home); err == nil {
			var names []string
			for _, entry := range data {
				names = append(names, entry.Name())
			}
			write(t, v2Evidence(t, "codex-home.json"), []byte(mustJSON(names)), 0600)
		}
	})
	return c
}

func (c *v2Codex) writeHooks(t *testing.T, events []string, timeout int, suffix string) {
	t.Helper()
	config := map[string]any{}
	for _, event := range events {
		config[event] = []any{map[string]any{"hooks": []any{map[string]any{
			"type": "command", "command": c.hookCommand + suffix, "timeout": timeout,
		}}}}
	}
	write(t, c.home+"/hooks.json", []byte(mustJSON(map[string]any{"hooks": config})), 0600)
}

func (c *v2Codex) trustRecords(events []string, timeout int) string {
	names := map[string]string{
		"SessionStart": "session_start", "UserPromptSubmit": "user_prompt_submit",
		"PreToolUse": "pre_tool_use", "PermissionRequest": "permission_request",
		"PostToolUse": "post_tool_use", "Stop": "stop",
	}
	var config strings.Builder
	for _, event := range events {
		identity := map[string]any{"event_name": names[event], "hooks": []any{map[string]any{
			"async": false, "command": c.hookCommand, "timeout": timeout, "type": "command",
		}}}
		digest := sha256.Sum256([]byte(mustJSON(identity)))
		fmt.Fprintf(&config, "[hooks.state.%q]\ntrusted_hash = \"sha256:%x\"\n", c.home+"/hooks.json:"+names[event]+":0:0", digest)
	}
	return config.String()
}

func (c *v2Codex) launch(t *testing.T, pane *testherdr.Machine, flags string) {
	t.Helper()
	c.start(pane, flags)
	realWait(t, "Codex composer", func() bool {
		screen := realScreen(pane)
		return strings.Contains(screen, "›") && strings.Contains(screen, "? for shortcuts")
	})
	if realAwait(250*time.Millisecond, func() bool { return strings.Contains(realScreen(pane), "Hooks need review") }) {
		t.Fatalf("unexpected hook trust review: %s", v2Screen(t, pane, "unexpected-review"))
	}
}

func v2WorkspacePane(t *testing.T, m *testherdr.Machine) *testherdr.Machine {
	t.Helper()
	var created struct {
		Root struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	m.Call(t, "workspace.create", map[string]any{"cwd": m.Home, "label": "Fixture"}, &created)
	pane, err := m.Client.PaneGet(t.Context(), created.Root.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &testherdr.Machine{Home: m.Home, Env: m.Env, Client: m.Client, Pane: created.Root.ID, Terminal: pane.Terminal}
}

func (c *v2Codex) rollout(t *testing.T, prompt string) (string, string) {
	t.Helper()
	path := ""
	realWait(t, "rollout containing "+prompt, func() bool {
		_ = filepath.WalkDir(c.home+"/sessions", func(p string, d os.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(p, ".jsonl") {
				data, _ := os.ReadFile(p)
				if strings.Contains(string(data), prompt) {
					path = p
					return filepath.SkipAll
				}
			}
			return nil
		})
		return path != ""
	})
	for _, record := range v2Lines(path) {
		var meta struct {
			Type    string
			Payload struct{ ID string }
		}
		if json.Unmarshal(record, &meta) == nil && meta.Type == "session_meta" {
			return path, meta.Payload.ID
		}
	}
	t.Fatalf("missing session metadata in %s", path)
	return "", ""
}

func (c *v2Codex) saveTurn(t *testing.T, path string, stub *responsesStub) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, v2Evidence(t, "rollout.jsonl"), data, 0600)
	var requests [][]responsesItem
	for _, request := range stub.snapshot() {
		requests = append(requests, request.Input)
	}
	write(t, v2Evidence(t, "model-input.json"), []byte(mustJSON(requests)), 0600)
}

func TestRealCodexHookTree(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	for _, mode := range []struct{ name, flags string }{
		{"flags", v2Flags}, {"no-daemon", "--no-daemon -s workspace-write"},
		{"daemon", "-s workspace-write"}, {"daemon-other-pane", "-s workspace-write"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			const prompt = "Inspect the hook process fixture"
			const reply = "The hook process fixture finished."
			stub := newResponsesStub(t, v2CodexExec("tree", "printf hook-tree", mode.name != "flags"), responsesReply{text: reply})
			c := v2NewCodex(t, stub, []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PermissionRequest", "PostToolUse", "Stop"}, 3)
			v2Action(t, c.log, "PermissionRequest", v2HookAction{Output: json.RawMessage(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}`)})
			pane := c.Machine
			if mode.name == "daemon-other-pane" {
				c.launch(t, c.Machine, mode.flags)
				pane = v2WorkspacePane(t, c.Machine)
				t.Logf("daemon starter pane = %s", c.Pane)
			}
			flags := mode.flags
			if mode.name == "flags" {
				write(t, c.Home+"/extra/fixture", nil, 0600)
				flags += " --add-dir " + testherdr.Quote(c.Home+"/extra")
			}
			c.launch(t, pane, flags)
			realPrompt(t, pane, prompt)
			realWait(t, "hook process fixture reply", func() bool { return strings.Contains(realScreen(pane), reply) })
			realAwait(time.Second, func() bool { return len(v2Calls(c.log, "Stop")) > 0 })
			pane.Report(t, "codex", "idle")
			p := connectRealPhone(t, pane, "http://127.0.0.1:4291")
			path, key := codexRollout(t, pane, p)
			t.Logf("pane = %s; hub = %s; rollout = %s", pane.Pane, key, path)
			for _, call := range v2Calls(c.log, "") {
				var hook struct {
					Session string `json:"session_id"`
					Path    string `json:"transcript_path"`
				}
				if err := json.Unmarshal(call.Input, &hook); err != nil || "codex/"+hook.Session != key || hook.Path != path {
					t.Errorf("hook does not match the hub rollout: %s (%v)", call.Input, err)
				}
				t.Logf("%s %s", call.event(), mustJSON(call))
			}
			c.saveTurn(t, path, stub)
		})
	}
}

func TestRealCodexHookTrust(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	stub := newResponsesStub(t, responsesReply{text: "Trust fixture complete."})
	c := v2NewCodex(t, stub, []string{"SessionStart"}, 3)
	config := c.home + "/config.toml"
	read := func() string {
		data, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	original := read()
	c.start(c.Machine, "--no-daemon")
	realWait(t, "initial trust screen", func() bool { return strings.Contains(realScreen(c.Machine), "Hooks need review") })
	v2Screen(t, c.Machine, "initial-review")
	time.Sleep(150 * time.Millisecond)
	v2Keys(t, c.Machine, "Enter")
	realWait(t, "hook review browser", func() bool { return strings.Contains(realScreen(c.Machine), "trust all") })
	v2Screen(t, c.Machine, "review-browser")
	v2Text(t, c.Machine, "t")
	realWait(t, "trust record", func() bool { return strings.Contains(read(), "trusted_hash") })
	trusted := read()
	write(t, v2Evidence(t, "trusted-config.toml"), []byte(trusted), 0600)
	write(t, config, []byte(original), 0600)
	v2AppendConfig(t, config, c.trustRecords([]string{"SessionStart"}, 3))
	second := v2WorkspacePane(t, c.Machine)
	c.launch(t, second, "--no-daemon")
	t.Logf("prewritten trust review shown = %v", strings.Contains(v2Screen(t, second, "prewritten"), "Hooks need review"))
	realPrompt(t, second, "Run with the prewritten trust record")
	realWait(t, "trusted hook", func() bool { return len(v2Calls(c.log, "SessionStart")) > 0 })
	c.writeHooks(t, []string{"SessionStart"}, 3, " changed")
	third := v2WorkspacePane(t, c.Machine)
	c.start(third, "--no-daemon")
	realWait(t, "review after command change", func() bool { return strings.Contains(realScreen(third), "Hooks need review") })
	t.Logf("changed command review shown = %v", strings.Contains(v2Screen(t, third, "changed"), "Hooks need review"))
}

func v2CodexExec(id, command string, escalate bool) responsesReply {
	options := map[string]any{"cmd": command}
	if escalate {
		options["sandbox_permissions"] = "require_escalated"
		options["justification"] = "Print a fixture sentinel"
	}
	return responsesReply{items: []map[string]any{
		responsesCustomTool("exec", id, "text(await tools.exec_command("+mustJSON(options)+"));"),
	}}
}

func TestRealCodexAgentSocket(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	for _, mode := range []string{"embedded", "daemon", "daemon-other-pane"} {
		for _, network := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/network-%t", mode, network), func(t *testing.T) {
				const prompt = "Inspect the sandbox agent socket"
				const reply = "Agent socket fixture finished."
				stub := newResponsesStub(t, responsesReply{}, responsesReply{text: reply})
				c := v2NewCodex(t, stub, nil, 0)
				marker := c.project + "/peer-ready"
				command := `printf 'XDG_RUNTIME_DIR=%s\n' "$XDG_RUNTIME_DIR"; /opt/probe v2-whoami ` + testherdr.Quote(marker)
				stub.replies[0] = v2CodexExec("whoami", command, false)
				v2AppendConfig(t, c.home+"/config.toml", fmt.Sprintf("[sandbox_workspace_write]\nnetwork_access = %t\n", network))
				flags := "-s workspace-write -a never"
				if mode == "embedded" {
					flags += " --no-daemon"
				}
				pane := c.Machine
				if mode == "daemon-other-pane" {
					c.launch(t, pane, flags)
					pane = v2WorkspacePane(t, c.Machine)
					t.Logf("target pane = %s; daemon starter pane = %s", pane.Pane, c.Pane)
				}
				c.launch(t, pane, flags)
				pane.Report(t, "codex", "idle")
				connectRealPhone(t, pane, "http://127.0.0.1:4291")
				socket := filepath.Join(c.Home, "runtime_dir/noclip/agent.sock")
				realWait(t, "coordinator agent socket", func() bool {
					info, err := os.Stat(socket)
					return err == nil && info.Mode()&os.ModeSocket != 0
				})
				realPrompt(t, pane, prompt)
				realWait(t, "sandbox peer is ready", func() bool { _, err := os.Stat(marker); return err == nil })
				var chain []v2Process
				realWait(t, "peer in coordinator PID namespace", func() bool {
					chain = v2FindPeer("v2-whoami", marker)
					return len(chain) > 0
				})
				// The observer and the isolated coordinator share a UID and PID namespace.
				exe := mustJSON(v2ObserveExe(chain))
				t.Logf("V13 stat and readlink = %s", exe)
				write(t, v2Evidence(t, "peer-exe.json"), []byte(exe), 0600)
				chain[0].Comm = "hub"
				chain[0].Argv = []string{"/opt/noclip", "whoami"}
				t.Logf("peer ancestry = %s", mustJSON(chain))
				write(t, v2Evidence(t, "peer.jsonl"), []byte(mustJSON(chain)), 0600)
				write(t, marker+".go", nil, 0600)
				realWait(t, "whoami tool result", func() bool { return len(stub.snapshot()) >= 2 })
				t.Logf("whoami result = %s", stub.snapshot()[1].results()["whoami"])
				path, _ := c.rollout(t, prompt)
				c.saveTurn(t, path, stub)
			})
		}
	}
}

func TestRealCodexStopDoorbell(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Ring the Stop fixture"
	const reason = "The Stop fixture has another task."
	replies := make([]responsesReply, 16)
	for i := range replies {
		replies[i].text = fmt.Sprintf("Stop fixture model reply %d.", i+1)
	}
	stub := newResponsesStub(t, replies...)
	c := v2NewCodex(t, stub, []string{"Stop"}, 3)
	v2Action(t, c.log, "Stop", v2HookAction{Output: json.RawMessage(mustJSON(map[string]string{"decision": "block", "reason": reason})), MaxCalls: 12})
	c.launch(t, c.Machine, "--no-daemon -a never")
	realPrompt(t, c.Machine, prompt)
	path, _ := c.rollout(t, prompt)
	realAwait(5*time.Second, func() bool { return len(v2Calls(c.log, "Stop")) >= 13 })
	t.Logf("requests = %d, Stop hooks = %d", len(stub.snapshot()), len(v2Calls(c.log, "Stop")))
	if requests := stub.snapshot(); len(requests) > 1 {
		for _, item := range requests[1].Input {
			for _, content := range item.Content {
				if strings.Contains(content.Text, reason) {
					t.Logf("model turn continuation: role=%q content=%s", item.Role, mustJSON(content))
				}
			}
		}
	}
	c.saveTurn(t, path, stub)
}

func TestRealCodexStopMessage(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Check the Codex Stop message"
	replies := []responsesReply{{text: "First Stop fixture.\n\nSecond line."}, {text: "Continued Stop fixture."}}
	stub := newResponsesStub(t, replies...)
	c := v2NewCodex(t, stub, []string{"Stop"}, 3)
	v2Action(t, c.log, "Stop", v2HookAction{Output: json.RawMessage(`{"decision":"block","reason":"Continue the Stop fixture once."}`), MaxCalls: 1})
	c.launch(t, c.Machine, "--no-daemon -a never")
	realPrompt(t, c.Machine, prompt)
	var calls []v2HookCall
	realWait(t, "initial and continued Stop hook", func() bool {
		calls = v2Calls(c.log, "Stop")
		return len(calls) == len(replies)
	})
	for i, call := range calls {
		var input map[string]json.RawMessage
		if err := json.Unmarshal(call.Input, &input); err != nil {
			t.Fatal(err)
		}
		t.Logf("V1 Stop %d: last_assistant_message=%s exact=%t; hook=%s", i+1,
			input["last_assistant_message"], string(input["last_assistant_message"]) == mustJSON(replies[i].text), mustJSON(call))
	}
	path, _ := c.rollout(t, prompt)
	for _, row := range v2Lines(path) {
		if strings.Contains(string(row), `"type":"agent_message"`) {
			t.Logf("rollout assistant row: %s", row)
		}
	}
	c.saveTurn(t, path, stub)
}

func (c *v2Codex) queue(t *testing.T, id, message string, resume bool) time.Time {
	t.Helper()
	args := []string{"queue", "--thread", id, "--message", message}
	if resume {
		args = append(args, "--resume")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("NOCLIP_CODEX_BIN"), args...)
	cmd.Env, cmd.Dir = c.env, c.project
	start := time.Now()
	out, err := cmd.CombinedOutput()
	t.Logf("queue %q (--resume=%t) took %s: %s (%v)", message, resume, time.Since(start), out, err)
	if err != nil {
		t.Fail()
	}
	return start
}

func (c *v2Codex) logQueue(t *testing.T, thread string) {
	t.Helper()
	path := c.home + "/queue_1.sqlite"
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, payload_json FROM queued_items WHERE thread_id=? ORDER BY queue_order`, thread)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatal(err)
		}
		t.Logf("queue_1.sqlite queued_items id=%s payload_json=%s", id, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func v2WaitForMessage(t *testing.T, stub *responsesStub, text string, start time.Time, wait time.Duration) bool {
	t.Helper()
	seen := realAwait(wait, func() bool {
		for _, r := range stub.snapshot() {
			if r.promptCount(text) > 0 {
				return true
			}
		}
		return false
	})
	t.Logf("model received %q = %t after %s", text, seen, time.Since(start))
	return seen
}

func (c *v2Codex) turnStart(t *testing.T, id, text string) time.Time {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	path := c.home + "/app-server-control/app-server-control.sock"
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	send := func(value any) {
		if err := ws.Write(ctx, websocket.MessageText, []byte(mustJSON(value))); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(id int) {
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var response struct{ ID int }
			if json.Unmarshal(data, &response) == nil && response.ID == id {
				t.Logf("app-server reply: %s", data)
				return
			}
		}
	}
	send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]string{"name": "fixture", "version": "1.0.0"}}})
	wait(1)
	send(map[string]any{"method": "initialized"})
	start := time.Now()
	send(map[string]any{"id": 2, "method": "turn/start", "params": map[string]any{
		"threadId": id, "input": []any{map[string]any{"type": "text", "text": text}},
	}})
	wait(2)
	return start
}

func TestRealCodexWake(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	for _, mode := range []struct{ name, flags string }{{"embedded", "--no-daemon"}, {"daemon", "-s workspace-write"}} {
		for _, resume := range []bool{false, true} {
			for _, state := range []string{"idle", "busy", "draft"} {
				t.Run(fmt.Sprintf("%s/%s/resume-%t", mode.name, state, resume), func(t *testing.T) {
					v2QueueMode(t, mode.flags, state, resume)
				})
			}
		}
	}
	t.Run("daemon-rpc", func(t *testing.T) {
		const prompt, queued = "Prime the app-server fixture", "Request the app-server turn"
		stub := newResponsesStub(t, responsesReply{text: "App-server primed."}, responsesReply{text: "App-server turn ended."})
		c := v2NewCodex(t, stub, nil, 0)
		c.launch(t, c.Machine, "-s workspace-write")
		realPrompt(t, c.Machine, prompt)
		realWait(t, "initial reply", func() bool { return strings.Contains(realScreen(c.Machine), "App-server primed.") })
		path, id := c.rollout(t, prompt)
		start := c.turnStart(t, id, queued)
		v2WaitForMessage(t, stub, queued, start, 3*time.Second)
		t.Logf("TUI showed RPC reply = %t", realAwait(2*time.Second, func() bool { return strings.Contains(realScreen(c.Machine), "App-server turn ended.") }))
		c.saveTurn(t, path, stub)
	})
}

func v2QueueMode(t *testing.T, flags, state string, resume bool) {
	t.Helper()
	const prompt, queued, draft = "Prime the queue fixture", "Deliver the queued fixture message", "Leave my incoming draft here"
	stub := newResponsesStub(t, responsesReply{text: "Queue fixture primed.", slow: state == "busy"}, responsesReply{text: "Queue reply arrived."})
	c := v2NewCodex(t, stub, []string{"SessionStart"}, 3)
	v2Action(t, c.log, "SessionStart", v2HookAction{Output: json.RawMessage(`{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"Context cannot submit an idle turn."}}`)})
	c.launch(t, c.Machine, flags)
	startedWithoutPrompt := realAwait(500*time.Millisecond, func() bool { return len(stub.snapshot()) > 0 })
	if state == "idle" && !resume {
		t.Logf("500ms idle after startup: SessionStart hooks = %d; model turn = %t", len(v2Calls(c.log, "SessionStart")), startedWithoutPrompt)
		v2Screen(t, c.Machine, "startup-composer")
	}
	realPrompt(t, c.Machine, prompt)
	if state == "busy" {
		realWait(t, "held streaming reply", func() bool {
			stub.mu.Lock()
			defer stub.mu.Unlock()
			return stub.deltas >= 6
		})
	} else {
		realWait(t, "initial reply", func() bool { return strings.Contains(realScreen(c.Machine), "Queue fixture primed.") })
	}
	path, id := c.rollout(t, prompt)
	if state == "draft" {
		v2Text(t, c.Machine, draft)
		realWait(t, "typed composer draft", func() bool { return strings.Contains(realScreen(c.Machine), draft) })
	}
	start := c.queue(t, id, queued, resume)
	if state == "busy" || state == "idle" && flags == "--no-daemon" {
		c.logQueue(t, id)
	}
	if state == "busy" {
		t.Logf("normal model requests before release = %d", len(stub.snapshot()))
		close(stub.release)
		t.Logf("released held turn after %s", time.Since(start))
	}
	if v2WaitForMessage(t, stub, queued, start, 2100*time.Millisecond) {
		realAwait(time.Second, func() bool { return strings.Contains(realScreen(c.Machine), "Queue reply arrived.") })
	}
	if state == "draft" {
		t.Logf("draft still visible = %t", strings.Contains(v2Screen(t, c.Machine, "draft"), draft))
	}
	c.saveTurn(t, path, stub)
}

func TestRealCodexRolloutShapes(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt, queued = "The actual owner typed this", "Externally queued fixture text"
	stub := newResponsesStub(t, responsesReply{text: "First shape."}, responsesReply{text: "Stop shape."}, responsesReply{text: "Queue shape."})
	c := v2NewCodex(t, stub, []string{"SessionStart", "Stop"}, 3)
	v2Action(t, c.log, "SessionStart", v2HookAction{Output: json.RawMessage(`{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"SessionStart fixture context"}}`)})
	v2Action(t, c.log, "Stop", v2HookAction{Output: json.RawMessage(`{"decision":"block","reason":"Stop continuation fixture reason"}`), MaxCalls: 1})
	c.launch(t, c.Machine, "-s workspace-write")
	realPrompt(t, c.Machine, prompt)
	realWait(t, "continued turn reply", func() bool { return strings.Contains(realScreen(c.Machine), "Stop shape.") })
	path, id := c.rollout(t, prompt)
	start := c.queue(t, id, queued, true)
	v2WaitForMessage(t, stub, queued, start, 4*time.Second)
	realAwait(time.Second, func() bool { return strings.Contains(realScreen(c.Machine), "Queue shape.") })
	c.saveTurn(t, path, stub)
	for _, line := range v2Lines(path) {
		if strings.Contains(string(line), prompt) || strings.Contains(string(line), queued) ||
			strings.Contains(string(line), "fixture context") || strings.Contains(string(line), "fixture reason") {
			t.Logf("rollout: %s", line)
		}
	}
	var hubPrompts []string
	for _, line := range v2Lines(path) {
		record, err := transcript.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range codex.Parse(record, transcript.Context{}) {
			if event.User != nil && event.User.Source == "prompt" {
				hubPrompts = append(hubPrompts, event.User.Text)
			}
		}
	}
	if found, err := codex.Find(c.Home, id); err != nil || found != path {
		t.Fatalf("hub rollout finder = %q (%v), want %q", found, err, path)
	}
	t.Logf("hub parsed owner prompts = %q", hubPrompts)
}

func TestRealCodexApprovals(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	for _, tool := range []string{"exec", "patch"} {
		for _, answer := range []string{"allow", "deny", "terminal-first", "timeout", "exit-2", "exit-2-empty"} {
			t.Run(tool+"/"+answer, func(t *testing.T) { v2CodexApproval(t, tool, answer) })
		}
	}
}

func v2CodexApprovalFixture(tool string) (responsesReply, string, string) {
	const execCommand = "printf approved-by-fixture"
	const patch = "*** Begin Patch\n*** Add File: approved.txt\n+approved-by-fixture\n*** End Patch\n"
	first, flags, dialog := v2CodexExec("approval", execCommand, true), "--no-daemon -a on-request", "Would you like to run the following command?"
	if tool == "patch" {
		first = responsesReply{items: []map[string]any{responsesCustomTool("exec", "approval", "text(await tools.apply_patch("+mustJSON(patch)+"));")}}
		flags += " -s read-only"
		dialog = "Would you like to make the following edits?"
	}
	return first, flags, dialog
}

func v2CodexApproval(t *testing.T, tool, answer string) {
	t.Helper()
	const prompt = "Open the approval fixture"
	first, flags, dialog := v2CodexApprovalFixture(tool)
	stub := newResponsesStub(t, first, responsesReply{text: "Approval fixture complete."})
	timeout := 4
	if answer == "timeout" {
		timeout = 1
	}
	c := v2NewCodex(t, stub, []string{"PermissionRequest"}, timeout)
	action := v2HookAction{}
	switch answer {
	case "terminal-first", "timeout":
		action.Hold = true
	case "exit-2":
		action.Exit, action.Stderr = 2, "Fixture exit 2 denial"
	case "exit-2-empty":
		action.Exit = 2
	default:
		decision := map[string]string{"behavior": answer}
		if answer == "deny" {
			decision["message"] = "Denied by the fixture"
		}
		action.Output = json.RawMessage(mustJSON(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PermissionRequest", "decision": decision,
		}}))
	}
	v2Action(t, c.log, "PermissionRequest", action)
	c.launch(t, c.Machine, flags)
	realPrompt(t, c.Machine, prompt)
	path, _ := c.rollout(t, prompt)
	seen := realAwait(2*time.Second, func() bool { return len(v2Calls(c.log, "PermissionRequest")) > 0 })
	t.Logf("hook fired = %t", seen)
	if seen {
		for _, call := range v2Calls(c.log, "PermissionRequest") {
			t.Logf("hook input = %s", call.Input)
		}
	}
	if action.Hold && seen {
		shown := realAwait(350*time.Millisecond, func() bool { return strings.Contains(realScreen(c.Machine), dialog) })
		t.Logf("dialog during hold = %t", shown)
		v2Screen(t, c.Machine, "holding")
		if answer == "terminal-first" {
			v2Keys(t, c.Machine, "Enter")
			answered := realAwait(300*time.Millisecond, func() bool { return len(stub.snapshot()) > 1 })
			call := v2Calls(c.log, "PermissionRequest")[0]
			_, err := os.Stat(fmt.Sprintf("/proc/%d", call.PID))
			t.Logf("Enter during hold resolved = %t; hook still running = %t; status = %s", answered, err == nil, v2Lines(c.log+".status"))
			v2Action(t, c.log, "PermissionRequest", v2HookAction{Output: json.RawMessage(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"Late fixture denial"}}}`)})
		}
	}
	realAwait(3*time.Second, func() bool {
		return len(stub.snapshot()) > 1 || strings.Contains(realScreen(c.Machine), dialog)
	})
	if strings.Contains(v2Screen(t, c.Machine, "resolved"), dialog) && len(stub.snapshot()) < 2 {
		t.Log("normal review dialog appeared")
		v2Keys(t, c.Machine, "Enter")
	}
	if realAwait(2*time.Second, func() bool { return len(stub.snapshot()) > 1 }) {
		t.Logf("tool result = %s", stub.snapshot()[1].results()["approval"])
	}
	if tool == "patch" {
		data, _ := os.ReadFile(c.project + "/approved.txt")
		t.Logf("patched file = %q", data)
	}
	if action.Hold && seen {
		call := v2Calls(c.log, "PermissionRequest")[0]
		_, err := os.Stat(fmt.Sprintf("/proc/%d", call.PID))
		t.Logf("hook still running after resolution = %t; status = %s", err == nil, v2Lines(c.log+".status"))
	}
	c.saveTurn(t, path, stub)
}

func TestRealCodexPermissionRelease(t *testing.T) {
	for _, tool := range []string{"exec", "patch"} {
		for _, sample := range []struct{ name, key string }{{"release", ""}, {"escape", "Esc"}, {"ctrl-c", "ctrl+c"}} {
			t.Run(tool+"/"+sample.name, func(t *testing.T) {
				if !codexScenario(t) {
					return
				}
				const prompt = "Observe the Codex permission hook"
				first, flags, dialog := v2CodexApprovalFixture(tool)
				stub := newResponsesStub(t, first, responsesReply{text: "Approval fixture complete."})
				c := v2NewCodex(t, stub, []string{"PermissionRequest"}, 15)
				v2Action(t, c.log, "PermissionRequest", v2HookAction{Hold: true})
				c.launch(t, c.Machine, flags)
				realPrompt(t, c.Machine, prompt)
				v2PermissionObservation(t, c.Machine, c.log, dialog, sample.key, func() json.RawMessage {
					for _, req := range stub.snapshot() {
						if result := req.results()["approval"]; result != nil {
							return result
						}
					}
					return nil
				})
				path, _ := c.rollout(t, prompt)
				for _, row := range v2Lines(path) {
					if strings.Contains(string(row), `"type":"turn_aborted"`) || strings.Contains(string(row), `"type":"task_complete"`) {
						t.Logf("turn lifecycle: %s", row)
					}
				}
				c.saveTurn(t, path, stub)
			})
		}
	}
}

func TestRealCodexForegroundDelivery(t *testing.T) {
	for _, mode := range []struct{ name, flags string }{
		{"embedded", "--no-daemon -s workspace-write -a never"},
		{"daemon", "-s workspace-write -a never"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if !codexScenario(t) {
				return
			}
			const prompt = "Run the foreground Codex command"
			const queued, stop = "Foreground queue fixture message", "Foreground Stop fixture message"
			const id = "foreground-command"
			// Keep Code Mode waiting for the command even if unified exec first yields a session ID.
			js := `// @exec: {"yield_time_ms": 75000}
let result = await tools.exec_command(` + mustJSON(map[string]any{"cmd": v2ForegroundCommand, "yield_time_ms": 1000}) + `);
while (result.session_id != null) {
  result = await tools.write_stdin({session_id: result.session_id, chars: "", yield_time_ms: 65000});
}
text(result);`
			first := responsesReply{items: []map[string]any{responsesCustomTool("exec", id, js)}}
			stub := newResponsesStub(t, first, responsesReply{text: "Foreground Codex command complete."},
				responsesReply{text: "Foreground notice delivered."}, responsesReply{text: "Foreground message delivered."})
			c := v2NewCodex(t, stub, []string{"Stop"}, 3)
			c.launch(t, c.Machine, mode.flags)
			realPrompt(t, c.Machine, prompt)
			start := v2ForegroundStamp(t, c.project, "start", 10*time.Second)
			path, thread := c.rollout(t, prompt)
			time.Sleep(time.Until(start.Add(5 * time.Second)))
			v2Action(t, c.log, "Stop", v2HookAction{Output: json.RawMessage(mustJSON(map[string]string{"decision": "block", "reason": stop})), MaxCalls: 1})
			queuedAt := c.queue(t, thread, queued, true)
			t.Logf("queue sent at +%s", queuedAt.Sub(start))
			c.logQueue(t, thread)
			v2Screen(t, c.Machine, "foreground")
			end := v2ForegroundStamp(t, c.project, "end", 65*time.Second)
			t.Logf("foreground command ended at +%s", end.Sub(start))
			realAwait(4*time.Second, func() bool { return len(stub.snapshot()) >= 4 })
			for i, req := range stub.snapshot() {
				var stopNotice bool
				for _, item := range req.Input {
					for _, content := range item.Content {
						stopNotice = stopNotice || strings.Contains(content.Text, stop)
					}
				}
				t.Logf("model request %d at +%s: before command end=%t, queue=%t, Stop=%t, foreground result=%s", i+1,
					req.At.Sub(start), req.At.Before(end), req.promptCount(queued) > 0, stopNotice, req.results()[id])
			}
			for _, call := range v2Calls(c.log, "Stop") {
				t.Logf("Stop hook at +%s: %s", call.At.Sub(start), call.Input)
			}
			v2Screen(t, c.Machine, "after-foreground")
			c.saveTurn(t, path, stub)
		})
	}
}

func TestRealCodexCompaction(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const warm = "Create a little conversation history for compaction"
	const summary = "The compaction fixture summary."
	const continued = "Continued after compacting."
	const hookContext = "SessionStart fixture context after compaction."
	stub := newResponsesStub(t, responsesReply{text: "Recorded the fixture history."},
		responsesReply{text: summary}, responsesReply{text: continued})
	events := []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PermissionRequest", "Stop"}
	c := v2NewCodex(t, stub, events, 3)
	c.launch(t, c.Machine, "--no-daemon "+v2Flags)
	realPrompt(t, c.Machine, warm)
	realWait(t, "the first Stop hook", func() bool { return len(v2Calls(c.log, "Stop")) == 1 })
	path, _ := c.rollout(t, warm)
	before := len(v2Calls(c.log, ""))
	v2Action(t, c.log, "SessionStart", v2HookAction{Output: json.RawMessage(mustJSON(map[string]any{
		"hookSpecificOutput": map[string]string{"hookEventName": "SessionStart", "additionalContext": hookContext},
	}))})
	realWait(t, "Codex finished the first turn", func() bool {
		return strings.Contains(realScreen(c.Machine), "Worked for ")
	})
	realPrompt(t, c.Machine, "/compact")
	t.Cleanup(func() { v2Screen(t, c.Machine, "compaction") })
	realWait(t, "Codex recorded compaction in its rollout", func() bool {
		for _, line := range v2Lines(path) {
			row, _ := transcript.Decode(line)
			if row.Get("type").String() == "compacted" {
				return true
			}
		}
		return false
	})
	realWait(t, "Codex displayed compaction completion", func() bool {
		return strings.Contains(strings.ToLower(realScreen(c.Machine)), "compacted")
	})
	after := len(v2Calls(c.log, ""))
	realPrompt(t, c.Machine, "Continue after manual compaction")
	realWait(t, "the next Codex turn also stopped", func() bool {
		return strings.Contains(realScreen(c.Machine), continued) && len(v2Calls(c.log, "Stop")) >= 2
	})
	calls := v2Calls(c.log, "")
	var shapes []string
	for _, call := range calls[before:] {
		var input struct {
			Source string `json:"source"`
		}
		if err := json.Unmarshal(call.Input, &input); err != nil {
			t.Fatal(err)
		}
		shapes = append(shapes, fmt.Sprintf("%s(source=%q)", call.event(), input.Source))
	}
	rs := stub.snapshot()
	if len(rs) != 3 {
		t.Fatalf("want normal, compaction, and normal model requests, got %d", len(rs))
	}
	var metadata struct {
		Kind string `json:"request_kind"`
	}
	if err := json.Unmarshal([]byte(rs[1].ClientMetadata["x-codex-turn-metadata"]), &metadata); err != nil || metadata.Kind != "compaction" {
		t.Fatalf("middle request did not identify compaction: %v %+v", err, metadata)
	}
	want := []string{`SessionStart(source="compact")`, `UserPromptSubmit(source="")`, `Stop(source="")`}
	if after != before || !slices.Equal(shapes, want) || !strings.Contains(mustJSON(rs[2].Input), hookContext) {
		t.Fatalf("hooks during compaction=%d, subsequent hook shapes=%v, post-compaction model context=%t",
			after-before, shapes, strings.Contains(mustJSON(rs[2].Input), hookContext))
	}
	t.Logf("Compacted rollout recorded, request kind=%s, hooks during compaction=%d, subsequent hook shapes=%v; SessionStart context reached the model",
		metadata.Kind, after-before, shapes)
	c.saveTurn(t, path, stub)
}
