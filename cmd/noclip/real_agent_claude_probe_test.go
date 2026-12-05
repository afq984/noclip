package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testherdr"
)

func TestRealClaudeWakeLifetime(t *testing.T) {
	for _, probe := range []struct {
		name    string
		timeout int
	}{
		{"enforcement", 20},
		{"long", 2000000},
		{"overflow", 2200000},
	} {
		t.Run(probe.name, func(t *testing.T) {
			if !scenarioStart(t) {
				return
			}
			f := newChannelFixture(t, false)
			path := f.config + "/settings.json"
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var settings map[string]json.RawMessage
			if err := json.Unmarshal(data, &settings); err != nil {
				t.Fatal(err)
			}
			var hooks map[string][]struct {
				Hooks []map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal(settings["hooks"], &hooks); err != nil {
				t.Fatal(err)
			}
			wrapper := f.planner.Home + "/observe-wake"
			write(t, wrapper, []byte(fmt.Sprintf(`#!/bin/sh
if [ "$HERDR_PANE_ID" = %s ]; then
  printf '%%s %%s\n' "$$" "$(date +%%s%%N)" > /evidence/wake-start
fi
exec %s "$@"
`, testherdr.Quote(f.builder.Pane), testherdr.Quote(f.launcher))), 0700)
			changed := 0
			for _, group := range hooks["SessionStart"] {
				for _, hook := range group.Hooks {
					if hook["asyncRewake"] == true {
						hook["command"], hook["timeout"] = wrapper, probe.timeout
						changed++
					}
				}
			}
			if changed != 1 {
				t.Fatalf("found %d startup wake hooks", changed)
			}
			settings["hooks"] = json.RawMessage(mustJSON(hooks))
			write(t, path, []byte(mustJSON(settings)), 0600)
			f.startHub(t, false)
			builder := channelStub(t, "builder", func(_ scenarioRequest, _ int) scenarioReply {
				return textReply("Wake fixture finished.")
			})
			f.launch(t, "builder", builder)
			var pid int
			var startedNS int64
			realWait(t, "startup waiter", func() bool {
				data, _ := os.ReadFile("/evidence/wake-start")
				_, err := fmt.Sscan(string(data), &pid, &startedNS)
				return err == nil
			})
			start := time.Unix(0, startedNS)
			alive := func() bool {
				stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
				if err != nil {
					return false
				}
				at := strings.LastIndexByte(string(stat), ')') + 2
				return at < len(stat) && stat[at] != 'Z' && stat[at] != 'X'
			}
			t.Logf("timeout=%d waiter_pid=%d claude_pid=%d first_observed=%s alive=%t", probe.timeout, pid, agentPID(t, f.builder), time.Since(start), alive())
			t.Cleanup(func() {
				var evidence strings.Builder
				_ = filepath.WalkDir(f.config+"/projects", func(path string, entry os.DirEntry, err error) error {
					if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".jsonl") {
						body, _ := os.ReadFile(path)
						fmt.Fprintf(&evidence, "\n%s\n%s", filepath.Base(path), body)
					}
					return nil
				})
				if evidence.Len() > 0 {
					write(t, "/evidence/transcript.txt", []byte(evidence.String()), 0600)
				}
			})
			if probe.name == "long" {
				planner := channelStub(t, "planner", func(_ scenarioRequest, n int) scenarioReply {
					if n == 0 {
						return bashReply("wake-send", f.launcher+" msg send --to builder wake-lifetime-fixture")
					}
					return textReply("Message sent.")
				})
				f.launch(t, "planner", planner)
				f.manage(t)
				time.Sleep(time.Until(start.Add(120 * time.Second)))
				elapsed := time.Since(start)
				if !alive() {
					t.Fatalf("waiter is gone at +%s", elapsed)
				}
				t.Logf("waiter alive at +%s", elapsed)
				ring := time.Now()
				realPrompt(t, f.planner, "Send the fixture message")
				waitResult(t, planner, "wake-send", "sent msg_")
				if !realAwait(5*time.Second, func() bool {
					builder.mu.Lock()
					defer builder.mu.Unlock()
					for _, request := range builder.requests {
						if currentContains(request, doorbellPattern) {
							t.Logf("doorbell reached the stub %s after prompting the sender", request.At.Sub(ring))
							return true
						}
					}
					return false
				}) || !traced("SessionStart.wake", "ring", agentPID(t, f.builder)) {
					t.Fatalf("startup wake did not ring; trace: %s", hookTrace())
				}
				return
			}
			end := start.Add(26 * time.Second)
			if probe.name == "overflow" {
				end = start.Add(8 * time.Second)
			}
			gone := realAwait(time.Until(end), func() bool { return !alive() })
			elapsed := time.Since(start)
			t.Logf("waiter gone=%t by +%s", gone, elapsed)
			if gone {
				_ = realAwait(time.Second, func() bool {
					trace, _ := os.ReadFile("/evidence/network.log")
					lines := strings.Split(string(trace), "\n")
					for _, line := range lines {
						if strings.HasPrefix(strings.TrimSpace(line), strconv.Itoa(pid)+" ") && strings.Contains(line, "+++") {
							t.Logf("waiter exit trace: %s", line)
							for _, signal := range lines {
								if strings.Contains(signal, fmt.Sprintf("kill(%d, SIG", pid)) || strings.Contains(signal, fmt.Sprintf("kill(-%d, SIG", pid)) {
									t.Logf("waiter signal trace: %s", signal)
								}
							}
							return true
						}
					}
					return false
				})
			}
			if probe.name == "enforcement" && (!gone || elapsed < 18*time.Second || elapsed > 24*time.Second) {
				t.Fatalf("expected Claude to stop the waiter around 20 seconds")
			}
		})
	}
}

const v2ClaudeCommand = "printf claude-fixture > fixture.txt && cat fixture.txt"

func v2StartClaude(t *testing.T, handler http.Handler, events []string, timeout int, flags string) (*testherdr.Machine, string) {
	t.Helper()
	log := v2Evidence(t, "hooks.jsonl")
	m, _ := startRealAgentWith(t, handler, false, flags, func(m *testherdr.Machine, settings map[string]any) {
		if strings.Contains(flags, "--dangerously-load-development-channels") {
			// Seed the channel rollout flag in the isolated cache without a remote feature lookup.
			m.Env = append(m.Env, "CLAUDE_CODE_GB_DISK_CACHE_WHEN_TELEMETRY_OFF=1")
			path := m.Home + "/.claude/.claude.json"
			var config map[string]any
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &config); err != nil {
				t.Fatal(err)
			}
			config["cachedGrowthBookFeatures"] = map[string]bool{"tengu_harbor": true}
			config["cachedGrowthBookFeaturesAt"] = time.Now().UnixMilli()
			write(t, path, []byte(mustJSON(config)), 0600)
		}
		hooks := map[string]any{}
		for _, event := range events {
			hooks[event] = []any{map[string]any{"hooks": []any{map[string]any{
				"type": "command", "command": "/opt/probe v2-record " + log, "timeout": timeout,
			}}}}
		}
		settings["hooks"] = hooks
	})
	return m, log
}

func v2ClaudeDecision(behavior string, updated any) json.RawMessage {
	decision := map[string]any{"behavior": behavior}
	if behavior == "deny" {
		decision["message"] = "Denied by the fixture"
	}
	if updated != nil {
		decision["updatedInput"] = updated
	}
	return json.RawMessage(mustJSON(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PermissionRequest", "decision": decision,
	}}))
}

func v2ClaudeOutput(stub *scenarioStub, id string) json.RawMessage {
	stub.mu.Lock()
	defer stub.mu.Unlock()
	for _, req := range stub.requests {
		if len(req.Messages) == 0 {
			continue
		}
		var blocks []json.RawMessage
		_ = json.Unmarshal(req.Messages[len(req.Messages)-1].Content, &blocks)
		for _, block := range blocks {
			var result struct {
				Type string
				ID   string `json:"tool_use_id"`
			}
			if json.Unmarshal(block, &result) == nil && result.Type == "tool_result" && result.ID == id {
				return block
			}
		}
	}
	return nil
}

func v2ClaudeResult(t *testing.T, m *testherdr.Machine, log string, stub *scenarioStub, id string) {
	t.Helper()
	realAwait(2*time.Second, func() bool { return len(v2ClaudeOutput(stub, id)) != 0 })
	t.Logf("tool_result = %s", v2ClaudeOutput(stub, id))
	var path string
	for _, call := range v2Calls(log, "") {
		t.Logf("hook %s = %s", call.event(), call.Input)
		var hook struct {
			TranscriptPath string `json:"transcript_path"`
		}
		if json.Unmarshal(call.Input, &hook) == nil && hook.TranscriptPath != "" {
			path = hook.TranscriptPath
		}
	}
	if path != "" {
		var data []byte
		realAwait(time.Second, func() bool {
			data, _ = os.ReadFile(path)
			return strings.Contains(string(data), `"type":"tool_result"`)
		})
		if len(data) != 0 {
			write(t, v2Evidence(t, "transcript.jsonl"), data, 0600)
		}
	}
	v2Screen(t, m, "result")
}

func v2ClaudeHookAlive(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	state := strings.LastIndexByte(string(stat), ')') + 2
	return err == nil && state < len(stat) && stat[state] != 'Z' && stat[state] != 'X'
}

func v2ClaudeHeldDialog(t *testing.T, m *testherdr.Machine, call v2HookCall, hookTimeout int, markers ...string) bool {
	t.Helper()
	window := min(3*time.Second, time.Duration(hookTimeout)*time.Second)
	return realAwait(time.Until(call.At.Add(window)), func() bool {
		screen := realScreen(m)
		elapsed := time.Since(call.At)
		if elapsed > window {
			return false
		}
		for _, marker := range markers {
			if !strings.Contains(screen, marker) {
				continue
			}
			// A dialog rendered after the hook exits is not a held dialog.
			if !v2ClaudeHookAlive(call.PID) {
				return false
			}
			t.Logf("dialog appeared at hook +%s (%q)", elapsed, marker)
			return true
		}
		return false
	})
}

func TestRealClaudePermissionHold(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	for _, answer := range []string{"terminal-first", "hook-allow", "hook-deny", "timeout"} {
		t.Run(answer, func(t *testing.T) {
			timeout := 5
			if answer == "timeout" {
				timeout = 1
			}
			stub := newScenarioStub(t, v2ClaudeBash("hold-permission"), textReply("Permission fixture finished."))
			m, log := v2StartClaude(t, stub, []string{"PermissionRequest", "PostToolUseFailure", "PermissionDenied"}, timeout, "")
			v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
			realPrompt(t, m, "Run the permission hold fixture")
			var calls []v2HookCall
			realWait(t, "PermissionRequest hook", func() bool {
				calls = v2Calls(log, "PermissionRequest")
				return len(calls) > 0
			})
			shown := v2ClaudeHeldDialog(t, m, calls[0], timeout, "Do you want to proceed?")
			t.Logf("dialog visible while hook holds = %t", shown)
			v2Screen(t, m, "holding")
			switch answer {
			case "terminal-first":
				v2Keys(t, m, "Enter")
				answered := realAwait(700*time.Millisecond, func() bool { return len(v2ClaudeOutput(stub, "hold-permission")) > 0 })
				t.Logf("Enter during hold resolved = %t; hook status before release = %s", answered, v2Lines(log+".status"))
				if !answered && realAwait(2*time.Second, func() bool { return strings.Contains(realScreen(m), "Do you want to proceed?") }) {
					call := v2Calls(log, "PermissionRequest")[0]
					_, err := os.Stat(fmt.Sprintf("/proc/%d", call.PID))
					t.Logf("dialog at hook +%s; hook still running = %t", time.Since(call.At), err == nil)
					v2Screen(t, m, "dialog-during-hold")
					v2Keys(t, m, "Enter")
					answered = realAwait(700*time.Millisecond, func() bool { return len(v2ClaudeOutput(stub, "hold-permission")) > 0 })
					t.Logf("Enter on the dialog before release resolved = %t; hook status = %s", answered, v2Lines(log+".status"))
				}
				v2Action(t, log, "PermissionRequest", v2HookAction{Output: v2ClaudeDecision("deny", nil)})
			case "hook-allow", "hook-deny":
				v2Action(t, log, "PermissionRequest", v2HookAction{Output: v2ClaudeDecision(strings.TrimPrefix(answer, "hook-"), nil)})
			}
			realAwait(2*time.Second, func() bool { return len(v2ClaudeOutput(stub, "hold-permission")) > 0 })
			if answer == "timeout" && strings.Contains(realScreen(m), "Do you want to proceed?") {
				t.Log("normal dialog active after timeout")
				v2Screen(t, m, "after-timeout")
				v2Keys(t, m, "Enter")
			}
			t.Logf("hook final status = %s", v2Lines(log+".status"))
			v2ClaudeResult(t, m, log, stub, "hold-permission")
		})
	}
}

func TestRealClaudePermissionRelease(t *testing.T) {
	for _, sample := range []struct{ name, key string }{{"release", ""}, {"escape", "Esc"}, {"ctrl-c", "ctrl+c"}} {
		t.Run(sample.name, func(t *testing.T) {
			if !scenarioStart(t) {
				return
			}
			const id = "permission-release"
			stub := newScenarioStub(t, v2ClaudeBash(id), textReply("Permission fixture finished."))
			m, log := v2StartClaude(t, stub, []string{"PermissionRequest", "Stop"}, 15, "")
			v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
			realPrompt(t, m, "Observe the Claude permission hook")
			v2PermissionObservation(t, m, log, "Do you want to proceed?", sample.key, func() json.RawMessage {
				return v2ClaudeOutput(stub, id)
			})
			v2ClaudeResult(t, m, log, stub, id)
		})
	}
}

func TestRealClaudeForegroundDelivery(t *testing.T) {
	for _, mode := range []string{"stop", "rewake"} {
		t.Run(mode, func(t *testing.T) {
			if !scenarioStart(t) {
				return
			}
			const commandID, sendID = "foreground-command", "foreground-send"
			f := newChannelFixture(t, false)
			if mode == "stop" {
				f.stopOnly(t)
			}
			f.startHub(t, false)
			builder := channelStub(t, "builder", func(_ scenarioRequest, n int) scenarioReply {
				if n == 0 {
					return bashReply(commandID, v2ForegroundCommand)
				}
				return textReply("Foreground fixture complete.")
			})
			planner := channelStub(t, "planner", func(_ scenarioRequest, n int) scenarioReply {
				if n == 0 {
					return bashReply(sendID, f.launcher+" msg send --to builder foreground-doorbell-fixture")
				}
				return textReply("Foreground message sent.")
			})
			f.launch(t, "builder", builder)
			f.launch(t, "planner", planner)
			f.manage(t)
			pid := agentPID(t, f.builder)
			realPrompt(t, f.builder, "Run the foreground command")
			project := f.builder.Home + "/builder"
			start := v2ForegroundStamp(t, project, "start", 10*time.Second)
			time.Sleep(time.Until(start.Add(5 * time.Second)))
			t.Logf("sender prompted at +%s", time.Since(start))
			v2Screen(t, f.builder, "foreground")
			realPrompt(t, f.planner, "Message the running fixture")
			waitResult(t, planner, sendID, "sent msg_", " in thread thr_")
			planner.mu.Lock()
			for _, req := range planner.requests {
				if receipt := toolResult(req, sendID); receipt != "" {
					t.Logf("send tool result at +%s: %s", req.At.Sub(start), receipt)
				}
			}
			planner.mu.Unlock()
			if mode == "rewake" {
				rang := realAwait(time.Second, func() bool {
					return traced("SessionStart.wake", "ring", pid) || traced("Stop.wake", "ring", pid)
				})
				t.Logf("Rewake ring observed by +%s = %t", time.Since(start), rang)
			}
			end := v2ForegroundStamp(t, project, "end", 65*time.Second)
			t.Logf("foreground command ended at +%s", end.Sub(start))
			realAwait(4*time.Second, func() bool {
				builder.mu.Lock()
				defer builder.mu.Unlock()
				for _, req := range builder.requests {
					if v2ClaudeSawDoorbell(req) {
						return true
					}
				}
				return false
			})
			builder.mu.Lock()
			for i, req := range builder.requests {
				t.Logf("builder request %d at +%s: before command end=%t, doorbell=%t, foreground result=%q", i+1,
					req.At.Sub(start), req.At.Before(end), v2ClaudeSawDoorbell(req), toolResult(req, commandID))
			}
			builder.mu.Unlock()
			trace := regexp.MustCompile(fmt.Sprintf(`(?m)^.* ppid=%d(?: .*)?$`, pid))
			t.Logf("builder hook trace:\n%s", strings.Join(trace.FindAllString(hookTrace(), -1), "\n"))
			v2Screen(t, f.builder, "after-foreground")
		})
	}
}

func v2ClaudeSawDoorbell(req scenarioRequest) bool {
	for _, message := range req.Messages {
		if doorbellPattern.Match(message.Content) {
			return true
		}
	}
	return false
}

func v2Question(multi, previews bool) map[string]any {
	options := []map[string]string{
		{"label": "Blue", "description": "First fixture option"},
		{"label": "Green", "description": "Second fixture option"},
	}
	if previews {
		options[0]["preview"], options[1]["preview"] = "Blue preview", "Green preview"
	}
	return map[string]any{"questions": []map[string]any{{
		"question": "Which fixture color?", "header": "Color", "multiSelect": multi,
		"options": options,
	}}}
}

func v2ClaudeBash(id string) scenarioReply {
	return v2ClaudeTool(id, "Bash", map[string]string{"command": v2ClaudeCommand, "description": "Run the permission fixture"})
}

func v2ClaudeTool(id, name string, input any) scenarioReply {
	return scenarioReply{blocks: []map[string]any{toolBlock(id, name, input)}}
}

func TestRealClaudeAskUserQuestion(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	for _, sample := range []struct {
		name, answer string
		multi        bool
	}{
		{"single", "Blue", false}, {"multi", "Blue, Green", true}, {"other", "Ultraviolet fixture answer", false},
	} {
		for _, terminal := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/terminal-%t", sample.name, terminal), func(t *testing.T) {
				const id = "question-fixture"
				input := v2Question(sample.multi, !terminal || sample.name == "multi")
				stub := newScenarioStub(t, v2ClaudeTool(id, "AskUserQuestion", input), textReply("Question fixture complete."))
				m, log := v2StartClaude(t, stub, []string{"PreToolUse", "PermissionRequest"}, 4, "")
				v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
				realPrompt(t, m, "Ask the question fixture")
				realWait(t, "held question hook", func() bool { return len(v2Calls(log, "PermissionRequest")) > 0 })
				shown := realAwait(2*time.Second, func() bool { return strings.Contains(realScreen(m), "Which fixture color?") })
				t.Logf("dialog visible while hook holds = %t", shown)
				v2Screen(t, m, "holding")
				if terminal {
					if shown {
						v2AnswerClaudeQuestion(t, m, sample.name)
						answered := realAwait(700*time.Millisecond, func() bool { return len(v2ClaudeOutput(stub, id)) > 0 })
						call := v2Calls(log, "PermissionRequest")[0]
						_, err := os.Stat(fmt.Sprintf("/proc/%d", call.PID))
						t.Logf("terminal resolved before releasing hook = %t; hook running = %t; status = %s", answered, err == nil, v2Lines(log+".status"))
					} else {
						v2Action(t, log, "PermissionRequest", v2HookAction{})
						realWait(t, "question after hook exits", func() bool { return strings.Contains(realScreen(m), "Which fixture color?") })
						v2AnswerClaudeQuestion(t, m, sample.name)
						v2ClaudeResult(t, m, log, stub, id)
						return
					}
				}
				answer := sample.answer
				if terminal {
					answer = "Late hook fixture answer"
				}
				input["answers"] = map[string]string{"Which fixture color?": answer}
				v2Action(t, log, "PermissionRequest", v2HookAction{Output: v2ClaudeDecision("allow", input)})
				if !terminal && realAwait(time.Second, func() bool { return len(v2ClaudeOutput(stub, id)) > 0 }) {
					t.Log("question resolved by hook")
				} else if !terminal && strings.Contains(realScreen(m), "Which fixture color?") {
					v2AnswerClaudeQuestion(t, m, sample.name)
				}
				v2ClaudeResult(t, m, log, stub, id)
				realAwait(350*time.Millisecond, func() bool {
					return len(v2Lines(log+".status")) >= 2
				})
				t.Logf("hook final status = %s", v2Lines(log+".status"))
			})
		}
	}
}

func v2AnswerClaudeQuestion(t *testing.T, m *testherdr.Machine, sample string) {
	t.Helper()
	switch sample {
	case "multi":
		for _, key := range []string{"Space", "Down", "Space", "Down", "Down", "Enter"} {
			v2Keys(t, m, key)
			time.Sleep(80 * time.Millisecond)
		}
		if strings.Contains(realScreen(m), "Submit answers") {
			v2Keys(t, m, "Enter")
		}
	case "other":
		v2Keys(t, m, "Down")
		time.Sleep(80 * time.Millisecond)
		v2Keys(t, m, "Down")
		time.Sleep(80 * time.Millisecond)
		v2Text(t, m, "Typed terminal fixture text")
		time.Sleep(80 * time.Millisecond)
		v2Keys(t, m, "Enter")
	default:
		v2Keys(t, m, "Down")
		time.Sleep(80 * time.Millisecond)
		v2Keys(t, m, "Enter")
		time.Sleep(150 * time.Millisecond)
		if strings.Contains(v2Screen(t, m, "single-after-enter"), "Which fixture color?") {
			v2Keys(t, m, "Enter")
		}
	}
}

type v2Dialog struct {
	name, tool, flags string
	input             any
}

func v2ClaudeDialogs(t *testing.T) []v2Dialog {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "Local fetch fixture")
	}))
	t.Cleanup(api.Close)
	return []v2Dialog{
		{name: "exit-plan", tool: "ExitPlanMode", flags: "--permission-mode plan", input: map[string]any{}},
		{name: "write", tool: "Write", input: map[string]string{"file_path": "fixture.txt", "content": "Claude write fixture"}},
		{name: "edit", tool: "Edit", input: map[string]string{"file_path": "README.txt", "old_string": "An empty imaginary project", "new_string": "An edited imaginary project"}},
		{name: "webfetch", tool: "WebFetch", input: map[string]string{"url": api.URL + "/fixture", "prompt": "Summarize this fixture"}},
		{name: "mcp-tool", tool: "mcp__fixture__fixture", input: map[string]any{}},
	}
}

func v2MCPFlags(log string) string {
	config := map[string]any{"mcpServers": map[string]any{"fixture": map[string]any{
		"command": "/opt/probe", "args": []string{"v2-mcp", log},
	}}}
	return "--mcp-config " + testherdr.Quote(mustJSON(config))
}

func TestRealClaudeOtherDialogs(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	for _, test := range v2ClaudeDialogs(t) {
		t.Run(test.name, func(t *testing.T) {
			flags := test.flags
			if test.name == "mcp-tool" {
				flags += " " + v2MCPFlags(v2Evidence(t, "mcp.jsonl"))
			}
			stub := newScenarioStub(t, v2ClaudeTool("other-dialog", test.tool, test.input), textReply("Other dialog fixture finished."))
			m, log := v2StartClaude(t, stub, []string{"PreToolUse", "PermissionRequest"}, 3, flags)
			realPrompt(t, m, "Check the other dialog fixture")
			realAwait(2300*time.Millisecond, func() bool {
				return len(v2Calls(log, "PermissionRequest")) > 0 || len(v2ClaudeOutput(stub, "other-dialog")) > 0
			})
			t.Logf("PreToolUse = %d, PermissionRequest = %d", len(v2Calls(log, "PreToolUse")), len(v2Calls(log, "PermissionRequest")))
			t.Logf("screen: %s", v2Screen(t, m, "dialog"))
			if test.name == "webfetch" {
				v2Keys(t, m, "Esc")
			} else {
				v2Keys(t, m, "Enter")
			}
			v2ClaudeResult(t, m, log, stub, "other-dialog")
		})
	}
}

func v2RelayCalls(log string) []string {
	var ids []string
	for _, line := range v2Lines(log) {
		var request struct {
			Method string
			Params struct {
				ID string `json:"request_id"`
			}
		}
		if json.Unmarshal(line, &request) == nil && request.Method == "notifications/claude/channel/permission_request" {
			ids = append(ids, request.Params.ID)
		}
	}
	return ids
}

func TestRealClaudeChannelRelay(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	tools := []v2Dialog{
		{name: "bash", tool: "Bash", input: map[string]string{"command": v2ClaudeCommand, "description": "Test channel relay"}},
		{name: "question", tool: "AskUserQuestion", input: v2Question(false, true)},
	}
	tools = append(tools, v2ClaudeDialogs(t)...)
	for _, tool := range tools {
		answers := []string{"relay"}
		if tool.name == "bash" {
			answers = append(answers, "terminal", "hook")
		}
		for _, winner := range answers {
			t.Run(tool.name+"/"+winner, func(t *testing.T) {
				const id = "channel-relay"
				mcp := v2Evidence(t, "mcp.jsonl")
				flags := strings.TrimSpace(tool.flags + " " + v2MCPFlags(mcp) + " --dangerously-load-development-channels server:fixture")
				stub := newScenarioStub(t, v2ClaudeTool(id, tool.tool, tool.input), textReply("Channel relay fixture finished."))
				oldDebug, _ := os.Stat("/evidence/claude-debug.log")
				m, log := v2StartClaude(t, stub, []string{"PermissionRequest"}, 5, flags)
				startup := v2Screen(t, m, "channel-startup")
				if strings.Contains(startup, "I am using this for local development") {
					time.Sleep(150 * time.Millisecond)
					v2Keys(t, m, "Enter")
					realWait(t, "development channel confirmation", func() bool {
						screen := realScreen(m)
						return strings.Contains(screen, "❯") && !strings.Contains(screen, "I am using this for local development")
					})
					startup = v2Screen(t, m, "channel-ready")
				}
				for _, line := range strings.Split(startup, "\n") {
					if strings.Contains(strings.ToLower(line), "channel") {
						t.Logf("startup: %s", strings.TrimSpace(line))
					}
				}
				if winner == "hook" {
					v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
				}
				realPrompt(t, m, "Run the channel permission fixture")
				realAwait(2*time.Second, func() bool { return len(v2RelayCalls(mcp)) > 0 })
				ids := v2RelayCalls(mcp)
				v2Screen(t, m, "waiting")
				t.Logf("relay requests = %v, PermissionRequest hooks = %d", ids, len(v2Calls(log, "PermissionRequest")))
				if winner == "hook" {
					v2Action(t, log, "PermissionRequest", v2HookAction{Output: v2ClaudeDecision("allow", nil)})
					realAwait(time.Second, func() bool { return len(v2ClaudeOutput(stub, id)) > 0 })
				}
				if winner == "terminal" || len(ids) == 0 && winner != "hook" {
					if tool.name == "webfetch" {
						v2Keys(t, m, "Esc")
					} else {
						v2Keys(t, m, "Enter")
					}
					realAwait(time.Second, func() bool { return len(v2ClaudeOutput(stub, id)) > 0 })
				}
				for _, request := range ids {
					write(t, mcp+"."+request, []byte("deny"), 0600)
				}
				v2ClaudeResult(t, m, log, stub, id)
				debug, _ := os.ReadFile("/evidence/claude-debug.log")
				if oldDebug != nil && oldDebug.Size() < int64(len(debug)) {
					debug = debug[oldDebug.Size():]
				}
				for _, line := range strings.Split(string(debug), "\n") {
					if strings.Contains(line, "[channel]") || strings.Contains(line, "Channel notification") || strings.Contains(line, "Skipping channel") {
						t.Log(line)
					}
				}
				for _, line := range v2Lines(mcp) {
					t.Logf("MCP: %s", line)
				}
			})
		}
	}
}

func TestRealClaudeNotification(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	for _, kind := range []string{"permission", "question", "idle"} {
		t.Run(kind, func(t *testing.T) {
			first := textReply("Idle fixture complete.")
			dialog := first.blocks[0]["text"].(string)
			switch kind {
			case "permission":
				first, dialog = v2ClaudeBash("notify-permission"), "Do you want to proceed?"
			case "question":
				first, dialog = v2ClaudeTool("notify-question", "AskUserQuestion", v2Question(false, true)), "Which fixture color?"
			}
			stub := newScenarioStub(t, first, textReply("Notification fixture finished."))
			m, log := v2StartClaude(t, stub, []string{"Notification"}, 3, "")
			realPrompt(t, m, "Watch the notification fixture")
			realWait(t, "notification fixture screen", func() bool { return strings.Contains(realScreen(m), dialog) })
			visible := time.Now()
			wait := 8 * time.Second
			if kind == "idle" {
				wait = 64 * time.Second
			}
			realAwait(wait, func() bool { return len(v2Calls(log, "Notification")) > 0 })
			for _, call := range v2Calls(log, "Notification") {
				t.Logf("%s after screen: %s", call.At.Sub(visible), call.Input)
			}
			if len(v2Calls(log, "Notification")) == 0 {
				t.Logf("no Notification in %s", wait)
			}
		})
	}
}

// Measure whether the withheld hook can gate these tools and deliver a decision.
func TestRealClaudeOtherDialogHolds(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	samples := append(v2ClaudeDialogs(t), v2Dialog{
		name: "notebook", tool: "NotebookEdit", input: map[string]string{
			"notebook_path": "fixture.ipynb", "edit_mode": "insert", "cell_type": "code", "new_source": "print('fixture')",
		},
	}, v2Dialog{
		name: "multi-edit", tool: "MultiEdit", input: map[string]any{
			"file_path": "README.txt", "edits": []map[string]string{{"old_string": "An empty", "new_string": "An edited"}},
		},
	})
	for _, sample := range samples {
		t.Run(sample.name, func(t *testing.T) {
			flags := sample.flags
			if sample.tool == "mcp__fixture__fixture" {
				flags += " " + v2MCPFlags(v2Evidence(t, "mcp.jsonl"))
			}
			stub := newScenarioStub(t, v2ClaudeTool("held-dialog", sample.tool, sample.input), textReply("Other dialog fixture finished."))
			const timeout = 5
			m, log := v2StartClaude(t, stub, []string{"PermissionRequest"}, timeout, flags)
			if sample.tool == "NotebookEdit" {
				write(t, m.Home+"/project/fixture.ipynb", []byte(`{"cells":[],"metadata":{},"nbformat":4,"nbformat_minor":5}`), 0600)
			}
			v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
			realPrompt(t, m, "Check whether the permission hook gates this fixture")
			var calls []v2HookCall
			if !realAwait(3*time.Second, func() bool {
				calls = v2Calls(log, "PermissionRequest")
				return len(calls) > 0
			}) {
				t.Logf("tool=%s permission_hook=false tool_result=%t", sample.tool, len(v2ClaudeOutput(stub, "held-dialog")) > 0)
				return
			}
			visible := v2ClaudeHeldDialog(t, m, calls[0], timeout, "Esc to cancel", "Do you want", "Exit plan mode?")
			resultBeforeDecision := len(v2ClaudeOutput(stub, "held-dialog")) > 0
			v2Action(t, log, "PermissionRequest", v2HookAction{Output: v2ClaudeDecision("deny", nil)})
			customDenial := realAwait(2*time.Second, func() bool {
				return strings.Contains(string(v2ClaudeOutput(stub, "held-dialog")), "Denied by the fixture")
			})
			t.Logf("tool=%s early_result=%t terminal_dialog=%t custom_denial=%t", sample.tool, resultBeforeDecision, visible, customDenial)
		})
	}
}

// Measure what the terminal can settle before the fixture releases its hook.
func TestRealClaudeTerminalAnswersHeld(t *testing.T) {
	for _, answer := range []string{"yes", "no"} {
		t.Run(answer, func(t *testing.T) {
			if !scenarioStart(t) {
				return
			}
			tools := append([]v2Dialog{{name: "bash", tool: "Bash"}}, v2ClaudeDialogs(t)...)
			for _, tool := range tools {
				t.Run(tool.name, func(t *testing.T) {
					v2ClaudeTerminalAnswerHeld(t, tool, answer)
				})
			}
		})
	}
}

var v2ClaudeNoOption = regexp.MustCompile(`(?m)^ +([1-9])\. No\b`)

func v2ClaudeTerminalAnswerHeld(t *testing.T, tool v2Dialog, answer string) {
	t.Helper()
	const id = "terminal-answer"
	const timeout = 6
	first := v2ClaudeTool(id, tool.tool, tool.input)
	if tool.tool == "Bash" {
		first = v2ClaudeBash(id)
	}
	flags := tool.flags
	if tool.name == "mcp-tool" {
		flags += " " + v2MCPFlags(v2Evidence(t, "mcp.jsonl"))
	}
	stub := newScenarioStub(t, first, textReply("Terminal answer fixture finished."))
	handler := http.Handler(stub)
	if tool.tool == "WebFetch" {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodConnect && r.Host == "api.anthropic.com:443" {
				t.Log("blocked WebFetch domain verification at the stub proxy")
				http.Error(w, "WebFetch domain verification is offline", http.StatusForbidden)
				return
			}
			stub.ServeHTTP(w, r)
		})
	}
	m, log := v2StartClaude(t, handler, []string{"PermissionRequest", "PostToolUse", "PostToolUseFailure", "PermissionDenied"}, timeout, flags)
	v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
	realPrompt(t, m, "Check whether a terminal answer resolves the held tool")
	var calls []v2HookCall
	if !realAwait(3*time.Second, func() bool {
		calls = v2Calls(log, "PermissionRequest")
		return len(calls) > 0
	}) {
		t.Logf("tool=%s answer=%s permission_hook=false", tool.tool, answer)
		return
	}
	defer v2ClaudeResult(t, m, log, stub, id)
	call := calls[0]
	if !v2ClaudeHeldDialog(t, m, call, timeout, "❯ 1. Yes") {
		t.Logf("tool=%s answer=%s held_dialog=false", tool.tool, answer)
		return
	}
	// Give the dialog time to finish installing its key handler after the first paint.
	time.Sleep(200 * time.Millisecond)
	key, selected := "Enter", "❯ 1. Yes"
	if answer == "no" {
		option := v2ClaudeNoOption.FindStringSubmatch(realScreen(m))
		if option == nil {
			key = "Esc"
		} else {
			noOption := int(option[1][0] - '0')
			for i := 1; i < noOption; i++ {
				v2Keys(t, m, "Down")
			}
			selected = fmt.Sprintf("❯ %d. No", noOption)
		}
	}
	if !realAwait(500*time.Millisecond, func() bool {
		return strings.Contains(realScreen(m), selected)
	}) {
		t.Logf("tool=%s answer=%s selection_missing=%q", tool.tool, answer, selected)
		v2Screen(t, m, "selection-missing")
		return
	}
	v2Screen(t, m, "before-answer")
	if !v2ClaudeHookAlive(call.PID) || v2ClaudeOutput(stub, id) != nil {
		t.Logf("tool=%s answer=%s resolved_before_key=true", tool.tool, answer)
		return
	}
	pressed := time.Now()
	v2Keys(t, m, key)
	t.Logf("tool=%s answer=%s key=%s hook_pid=%d hook_at=%s key_at=%s", tool.tool, answer, key, call.PID,
		call.At.Format(time.RFC3339Nano), pressed.Format(time.RFC3339Nano))

	deadline := call.At.Add(timeout * time.Second)
	var goneAfter, resultAfter time.Duration
	var resultBeforeTimeout, aliveAtResult bool
	var result json.RawMessage
	var screens strings.Builder
	var lastScreen string
	realAwait(time.Until(deadline.Add(time.Second)), func() bool {
		now := time.Now()
		alive := v2ClaudeHookAlive(call.PID)
		if !alive && goneAfter == 0 {
			goneAfter = now.Sub(pressed)
		}
		if result == nil {
			if result = v2ClaudeOutput(stub, id); result != nil {
				resultAfter = now.Sub(pressed)
				resultBeforeTimeout = now.Before(deadline)
				aliveAtResult = alive
			}
		}
		if screen := realScreen(m); screen != lastScreen {
			fmt.Fprintf(&screens, "\n--- after %s ---\n%s\n", now.Sub(pressed), screen)
			lastScreen = screen
		}
		return false
	})
	write(t, v2Evidence(t, "screens-after-answer.txt"), []byte(screens.String()), 0600)
	t.Logf("tool=%s answer=%s result_before_timeout=%t result_after=%s hook_alive_at_result=%t result=%s",
		tool.tool, answer, resultBeforeTimeout, resultAfter, aliveAtResult, result)
	t.Logf("hook gone after %s (zero means still running); hook status=%s", goneAfter, v2Lines(log+".status"))
}

func TestRealClaudeHeldApprovalEvidence(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	tools := append(v2ClaudeDialogs(t), v2Dialog{name: "late-bash-deny", tool: "Bash",
		input: map[string]string{"command": "touch started; sleep 4; printf completed > finished; cat finished", "description": "Run the timed fixture"}})
	for _, tool := range tools {
		if tool.name == "exit-plan" {
			continue
		}
		if tool.name == "webfetch" {
			tool.input = map[string]string{"url": "http://webfetch.invalid/fixture", "prompt": "Summarize this fixture"}
		}
		if tool.name == "mcp-tool" {
			tool.input = map[string]any{"sample": map[string]any{"enabled": false, "value": "fixture"}}
		}
		t.Run(tool.name, func(t *testing.T) {
			const id = "toolu_measure_hold"
			stub := newScenarioStub(t, v2ClaudeTool(id, tool.tool, tool.input), textReply("Evidence fixture completed."))
			var calls []v2HookCall
			lateDeny := tool.name != "mcp-tool"
			fetchStarted := make(chan struct{}, 1)
			fetch, finishFetch := context.WithCancel(t.Context())
			defer finishFetch()
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tool.name == "webfetch" && (r.Method == http.MethodConnect || r.URL.IsAbs()) {
					t.Logf("offline proxy blocked %s %s", r.Method, r.Host)
					if r.Method == http.MethodConnect && r.Host == "api.anthropic.com:443" {
						select {
						case fetchStarted <- struct{}{}:
						default:
						}
						select {
						case <-fetch.Done():
						case <-r.Context().Done():
						}
					}
					http.Error(w, "offline fixture", http.StatusForbidden)
					return
				}
				stub.ServeHTTP(w, r)
			})
			flags := tool.flags
			if tool.name == "mcp-tool" {
				flags += " " + v2MCPFlags(v2Evidence(t, "mcp.jsonl"))
			}
			const timeout = 8
			m, log := v2StartClaude(t, handler, []string{"PreToolUse", "PermissionRequest", "PostToolUse", "PostToolUseFailure"}, timeout, flags)
			v2Action(t, log, "PermissionRequest", v2HookAction{Hold: true})
			if tool.name == "edit" || tool.name == "write" {
				v2Action(t, log, "PostToolUse", v2HookAction{Hold: true})
			}
			origin := time.Now()
			realPrompt(t, m, "Measure the held approval")
			realWait(t, "permission hook", func() bool {
				calls = v2Calls(log, "PermissionRequest")
				return len(calls) != 0
			})
			call := calls[0]
			t.Logf("permission at +%s: %s", call.At.Sub(origin), call.Input)
			var permission struct {
				Path string `json:"transcript_path"`
			}
			if err := json.Unmarshal(call.Input, &permission); err != nil {
				t.Fatal(err)
			}
			record := func(label string) {
				data, _ := os.ReadFile(permission.Path)
				write(t, v2Evidence(t, label+".jsonl"), data, 0600)
				t.Logf("%s at +%s hook_alive=%t", label, time.Since(origin), v2ClaudeHookAlive(call.PID))
			}
			record("at-hook")
			if !v2ClaudeHeldDialog(t, m, call, timeout, "❯ 1. Yes") {
				t.Fatal("held dialog never appeared")
			}
			record("at-dialog")
			v2Screen(t, m, "before-key")
			time.Sleep(250 * time.Millisecond)
			record("at-key")
			v2Keys(t, m, "Enter")
			realWait(t, "dismissed dialog", func() bool { return !strings.Contains(realScreen(m), "❯ 1. Yes") })
			record("at-dismissal")
			v2Screen(t, m, "after-key")
			switch tool.name {
			case "edit", "write":
				realWait(t, "completed file operation in PostToolUse", func() bool {
					return len(v2Calls(log, "PostToolUse")) != 0
				})
				name, content := "fixture.txt", "Claude write fixture"
				if tool.name == "edit" {
					name, content = "README.txt", "An edited imaginary project"
				}
				data, err := os.ReadFile(filepath.Join(m.Home, "project", name))
				if err != nil || !strings.Contains(string(data), content) {
					t.Fatalf("%s did not change on disk: %q (%v)", name, data, err)
				}
				t.Logf("terminal Yes changed %s on disk: %q", name, data)
			case "webfetch":
				select {
				case <-fetchStarted:
				case <-time.After(3 * time.Second):
					t.Fatal("no WebFetch request reached the offline proxy")
				}
			case "late-bash-deny":
				realWait(t, "running Bash", func() bool {
					_, err := os.Stat(m.Home + "/project/started")
					return err == nil
				})
				time.Sleep(500 * time.Millisecond)
				if _, err := os.Stat(m.Home + "/project/finished"); !os.IsNotExist(err) {
					t.Fatalf("fixture was not in flight before the late denial: %v", err)
				}
			}
			if lateDeny {
				if !v2ClaudeHookAlive(call.PID) {
					t.Fatal("permission hook exited before the late deny")
				}
				record("late-denial")
				v2Action(t, log, "PermissionRequest", v2HookAction{Output: v2ClaudeDecision("deny", nil)})
				realWait(t, "permission hook wrote the late deny", func() bool {
					for _, line := range v2Lines(log + ".status") {
						var status struct {
							PID    int
							Event  string
							Stdout int `json:"stdout_bytes"`
						}
						if json.Unmarshal(line, &status) == nil && status.PID == call.PID && status.Event == "exit" && status.Stdout > 0 {
							t.Logf("late deny write confirmed: %s", line)
							return true
						}
					}
					return false
				})
				finishFetch()
				if tool.name == "edit" || tool.name == "write" {
					v2Action(t, log, "PostToolUse", v2HookAction{})
				}
			}
			realAwait(6*time.Second, func() bool { return v2ClaudeOutput(stub, id) != nil })
			record("at-result")
			t.Logf("hook status=%s", v2Lines(log+".status"))
			v2ClaudeResult(t, m, log, stub, id)
			if lateDeny {
				result := string(v2ClaudeOutput(stub, id))
				if strings.Contains(result, "Denied by the fixture") {
					t.Fatalf("Claude obeyed the late deny for %s: %s", tool.tool, result)
				}
				if tool.name == "webfetch" {
					if !strings.Contains(result, "Unable to verify if domain") {
						t.Fatalf("expected the offline WebFetch result: %s", result)
					}
				} else if result == "" || strings.Contains(result, `"is_error":true`) {
					t.Fatalf("expected a successful %s result: %s", tool.tool, result)
				}
			}
		})
	}
}
