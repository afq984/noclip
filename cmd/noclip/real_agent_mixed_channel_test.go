package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
)

const mixedOrigin = "http://127.0.0.1:4280"
const embeddedFlags = "--no-daemon -s workspace-write -a never -c sandbox_workspace_write.network_access=true"

func TestRealMixedChannel(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{"IdleCodexHandoff", func(t *testing.T) { mixedHandoff(t, "idle") }},
		{"BusyCodexHandoff", func(t *testing.T) { mixedHandoff(t, "busy") }},
		{"StopContinuationCap", mixedStopCap},
		{"PreserveCodexDraft", func(t *testing.T) { mixedHandoff(t, "draft") }},
		{"RefuseSharedDaemon", mixedDaemon},
		{"RefuseSandboxWithoutNetwork", mixedSandbox},
		{"HookNoticesPreservePromptAim", mixedPromptAim},
		{"CodexHookTrustAndUninstall", mixedInstall},
		{"ConcurrentWaits", mixedConcurrentWaits},
		{"ThirdPartyWaitInterrupt", func(t *testing.T) { mixedHandoff(t, "interrupt") }},
		{"HeadlessHandoffs", mixedHeadless},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runMixedCase(t, tc.run)
		})
	}
}

func TestRealMixedChannelRecovery(t *testing.T) {
	// Keep the subsecond PostToolUse budget independent of the other
	// local model, hub, and coordinator processes in this target.
	t.Run("ClaudeCompactionDoorbell", func(t *testing.T) {
		runMixedCase(t, func(t *testing.T) { mixedClaudeRering(t, true) })
	})
	t.Run("ClaudeIgnoredDoorbell", func(t *testing.T) {
		runMixedCase(t, func(t *testing.T) { mixedClaudeRering(t, false) })
	})
	t.Run("CodexIgnoredDoorbell", func(t *testing.T) {
		runMixedCase(t, mixedCodexRering)
	})
	t.Run("OwnerSendDuringCompaction", func(t *testing.T) {
		runMixedCase(t, mixedOwnerCompaction)
	})
	t.Run("CompactionLogMissingFlags", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		write(t, path, []byte("{\"type\":\"user\"}\n"), 0600)
		logClaudeCompactionShape(t, path)
	})
}

func runMixedCase(t *testing.T, run func(*testing.T)) {
	t.Helper()
	if realAgentNamespace(t, "both") {
		return
	}
	start := time.Now()
	t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
	run(t)
}

func mixedFixture(t *testing.T) *channelFixture {
	t.Helper()
	f := newChannelFixtureIn(t, false, "/home")
	f.coordinator = f.planner.Home + "/coord-observer"
	// The transport checks the bootstrap artifact's hash against hello.
	write(t, f.coordinator, []byte(`#!/bin/bash
sum=$(sha256sum "$0")
hash=${sum%% *}
tee >(sed -u -n -E 's/^\{"id":"[^"]+","method":"([^"]+)".*/\1/p' >> /evidence/coordinator-calls.txt) |
	/opt/coord "$@" | sed -u -E "s/(\"build_id\":\")[0-9a-f]+/\\1$hash/"
`), 0700)
	conf, err := os.ReadFile(f.conf)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.conf, append([]byte(fmt.Sprintf("public_url = %q\n", mixedOrigin)), conf...), 0600)
	t.Cleanup(func() {
		f.stopHub(t, false)
		data, err := os.ReadFile("/evidence/coordinator-calls.txt")
		if err != nil {
			t.Error(err)
			return
		}
		var input, screen int
		for _, method := range strings.Fields(string(data)) {
			switch method {
			case "screen.read":
				screen++
			case "input.send":
				input++
			}
		}
		if screen != 0 || input < f.expectedInputs || (input > f.expectedInputs && !f.allowInputRetry) {
			t.Errorf("unexpected coordinator calls, input.send=%d screen.read=%d", input, screen)
		}
	})
	return f
}

func (f *channelFixture) codexLaunch(t *testing.T, stub *responsesStub) func(*testherdr.Machine, string, string) {
	t.Helper()
	var role string
	start := prepareRealCodexLaunch(t, f.builder, stub, func(t *testing.T, pane *testherdr.Machine, project string, env []string, invocation string) {
		_, flags, _ := strings.Cut(invocation, " ")
		env = append(env, "NOCLIP_HOOK_TRACE=/evidence/hooks.log")
		f.launchNamed(t, pane, role, "codex", project, env, strings.Fields(flags)...)
	})

	return func(pane *testherdr.Machine, name, flags string) {
		t.Helper()
		role = name
		start(pane, flags)
	}
}

func (f *channelFixture) integration(t *testing.T, args ...string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), "/opt/noclip", append([]string{"integrations"}, args...)...)
	command.Env = append(append([]string{}, f.env...), "PATH=/opt:/opt/codex-cli/bin:/usr/bin:/bin", "CODEX_HOME="+f.planner.Home+"/.codex")
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("integrations %v: %s: %v", args, out, err)
	}
	return string(out)
}

func (f *channelFixture) phone(t *testing.T) *phone {
	t.Helper()
	info, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "doctor"})
	if err != nil {
		t.Fatal(err)
	}
	var doctor struct{ Listen string }
	if err = json.Unmarshal(info, &doctor); err != nil {
		t.Fatal(err)
	}
	data, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "pair"})
	if err != nil {
		t.Fatal(err)
	}
	var pair struct{ Code string }
	if err = json.Unmarshal(data, &pair); err != nil {
		t.Fatal(err)
	}
	p := connectPhone(t, "http://"+doctor.Listen, mixedOrigin, pair.Code, http.DefaultClient, nil)
	t.Cleanup(func() { p.c.CloseNow() })
	return p
}

func mixedExec(id, command string) responsesReply {
	return responsesReply{items: []map[string]any{responsesCustomTool("exec", id, "text(await tools.exec_command("+
		mustJSON(map[string]any{"cmd": command, "yield_time_ms": 30000})+"));")}}
}

func mixedResult(s *responsesStub, id string) string {
	for _, r := range s.snapshot() {
		if v := r.results()[id]; len(v) > 0 {
			return string(v)
		}
	}
	return ""
}

func codexDoorbells(r responsesRequest) int {
	count := 0
	for _, item := range r.Input {
		if item.Type == "message" && (item.Role == "user" || item.Role == "developer") {
			for _, part := range item.Content {
				count += len(doorbellPattern.FindAllString(part.Text, -1))
			}
		}
	}
	return count
}

func panePID(t *testing.T, pane *testherdr.Machine, kind string) int {
	t.Helper()
	procs, err := pane.Client.ProcessInfo(t.Context(), pane.Pane)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		if len(p.Argv) > 0 && filepath.Base(p.Argv[0]) == kind && !slices.Contains(p.Argv, "app-server") {
			return p.PID
		}
	}
	t.Fatalf("no %s process in pane: %+v", kind, procs)
	return 0
}

func mixedReplyCommand(launcher, body string) string {
	return `out=$(` + launcher + ` msg inbox); printf '%s\n' "$out"; id=$(printf '%s\n' "$out" | sed -n 's/^\[noclip\] message \(msg_[a-z2-7]*\) .*/\1/p' | head -1); ` +
		launcher + " msg reply \"$id\" " + testherdr.Quote(body)
}

func mixedHandoff(t *testing.T, mode string) {
	f := mixedFixture(t)
	f.headless = mode == "headless"
	const task = "compute 6*7 (mixed fixture)"
	const answer = "42 (mixed fixture)"
	inbox := mixedExec("inbox", mixedReplyCommand(f.launcher, answer))
	foreground := filepath.Join(f.builder.Home, "project", "foreground")
	prefix := responsesReply{text: "Builder ready."}
	if mode == "busy" {
		prefix = mixedExec("foreground", "touch "+foreground+"; sleep 20")
	}
	builder := newResponsesStub(t, prefix, inbox, responsesReply{text: "Builder finished."})
	launch := f.codexLaunch(t, builder)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	if f.headless {
		assertHeadlessChannel(t, f)
	}
	launch(f.builder, "builder", embeddedFlags)
	planner := channelStub(t, "planner", func(r scenarioRequest, n int) scenarioReply {
		switch n {
		case 0:
			return bashReply("toolu_wait", f.launcher+" msg send --to builder --wait --timeout 60s "+testherdr.Quote(task)+`; printf '\nwait_exit=%s\n' "$?"`)
		case 1:
			if mode == "interrupt" {
				return bashReply("toolu_other_inbox", f.launcher+" msg inbox")
			}
		case 2:
			if mode == "interrupt" {
				return bashReply("toolu_resume", waitResume(t, r, "toolu_wait"))
			}
		}
		return textReply("Planner finished.")
	})
	f.launch(t, "planner", planner)
	f.manage(t)
	if mode == "interrupt" {
		f.helper = f.planner.NewPane(t)
		helper := channelStub(t, "helper", func(r scenarioRequest, n int) scenarioReply {
			if n == 0 {
				return bashReply("toolu_note", f.launcher+" msg send --to planner "+testherdr.Quote("private note from helper"))
			}
			return textReply("Helper finished.")
		})
		f.launch(t, "helper", helper)
		f.managePane(t, f.helper, f.planner)
	}
	builderPID := panePID(t, f.builder, "codex")
	realPrompt(t, f.builder, "Start the builder fixture")
	if mode == "busy" {
		realWait(t, "foreground tool started", func() bool { _, err := os.Stat(foreground); return err == nil })
	} else {
		realWait(t, "builder finished its first turn", func() bool {
			return strings.Contains(realScreen(f.builder), "Builder ready.") && traced("Stop", "ok", builderPID)
		})
	}
	if mode == "draft" {
		if err := f.builder.Client.SendText(t.Context(), f.builder.Pane, "Keep this builder draft"); err != nil {
			t.Fatal(err)
		}
		realWait(t, "draft typed", func() bool { return strings.Contains(realScreen(f.builder), "Keep this builder draft") })
	}
	realPrompt(t, f.planner, "Send the builder a task")
	realWait(t, "planner wait registered", func() bool {
		log, _ := os.ReadFile("/evidence/hub.log")
		return bytes.Contains(log, []byte("channel wait thread=thr_"))
	})
	if mode == "interrupt" {
		realPrompt(t, f.helper, "Pass the planner a private note")
		waitResult(t, planner, "toolu_wait", "wait ended early", "helper (local/", "wait_exit=5", "--timeout 60s")
		assertBodiless(t, planner, "toolu_wait", "private note from helper")
		waitResult(t, planner, "toolu_other_inbox", "private note from helper")
	}
	if mode != "busy" {
		time.Sleep(750 * time.Millisecond)
		if requests := builder.snapshot(); len(requests) != 1 || codexDoorbells(requests[0]) != 0 {
			t.Fatalf("idle Codex received a doorbell: %d requests", len(requests))
		}
		if mode == "draft" {
			if !strings.Contains(realScreen(f.builder), "Keep this builder draft") {
				t.Fatal("channel disturbed the Codex composer")
			}
			if err := f.builder.Client.SendKeys(t.Context(), f.builder.Pane, []string{"Enter"}); err != nil {
				t.Fatal(err)
			}
		} else {
			realPrompt(t, f.builder, "Check for the builder task")
		}
	}
	tool := "toolu_wait"
	if mode == "interrupt" {
		tool = "toolu_resume"
	}
	waitResult(t, planner, tool, answer)
	realWait(t, "builder Stop returned", func() bool {
		return strings.Contains(realScreen(f.builder), "Builder finished.") && traced("Stop", "ok", builderPID)
	})
	requests := builder.snapshot()
	event := "UserPromptSubmit"
	if mode == "busy" {
		event = "PostToolUse"
	}
	if len(requests) != 3 || codexDoorbells(requests[0]) != 0 || codexDoorbells(requests[1]) != 1 || codexDoorbells(requests[2]) != 1 ||
		!traced(event, "output", builderPID) || traced("Stop", "output", builderPID) {
		t.Fatalf("expected exactly one %s ring; requests=%d\n%s", event, len(requests), hookTrace())
	}
	if !strings.Contains(mixedResult(builder, "inbox"), task) {
		t.Fatalf("missing task in inbox: %s", mixedResult(builder, "inbox"))
	}
	for _, r := range requests {
		for _, item := range r.Input {
			for _, part := range item.Content {
				if item.Type == "message" && strings.Contains(part.Text, task) {
					t.Fatal("message body arrived outside a tool result")
				}
			}
		}
	}
	rows := channelMetadata(t, f)
	checked := 0
	for _, row := range rows {
		if row["from"] == "agent:local/"+f.builder.Terminal || row["to"] == "agent:local/"+f.builder.Terminal {
			checked++
			if row["state"] != "read" || row["wiped"] != 1 || row["auto"] != 0 ||
				(row["to"] == "agent:local/"+f.builder.Terminal && row["rings"] != 1) ||
				(row["from"] == "agent:local/"+f.builder.Terminal && row["rings"] != 0) {
				t.Fatal(rows)
			}
		}
	}
	if checked != 2 {
		t.Fatal(rows)
	}
}

func waitResume(t *testing.T, r scenarioRequest, id string) string {
	t.Helper()
	for _, m := range r.Messages {
		var blocks []struct {
			ID      string `json:"tool_use_id"`
			Content string `json:"content"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.ID == id {
				if line := waitResumePattern.FindStringSubmatch(block.Content); line != nil {
					return line[1]
				}
			}
		}
	}
	t.Errorf("no resume command from %s", id)
	return "false"
}

var waitResumePattern = regexp.MustCompile(`(?m)^\[noclip\] then resume with: ([^\r\n]+)`)

func assertBodiless(t *testing.T, stub *scenarioStub, id, forbidden string) {
	t.Helper()
	stub.mu.Lock()
	defer stub.mu.Unlock()
	for _, r := range stub.requests {
		if strings.Contains(toolResult(r, id), forbidden) {
			t.Fatalf("body leaked into %s", id)
		}
	}
}

func mixedStopCap(t *testing.T) {
	f := mixedFixture(t)
	const cycles = 5
	dir := f.builder.Home
	replies := make([]responsesReply, cycles+2)
	for i := range cycles {
		replies[i] = responsesReply{text: fmt.Sprintf("Builder continuation %d.", i),
			before: func(ctx context.Context) bool {
				if os.WriteFile(fmt.Sprintf("%s/step-%d", dir, i), nil, 0600) != nil {
					return false
				}
				return realAwait(12*time.Second, func() bool {
					_, err := os.Stat(fmt.Sprintf("%s/ready-%d", dir, i))
					return err == nil || ctx.Err() != nil
				}) && ctx.Err() == nil
			}}
	}
	replies[cycles] = mixedExec("all-messages", f.launcher+" msg inbox")
	replies[cycles+1] = responsesReply{text: "All queued messages read."}
	builder := newResponsesStub(t, replies...)
	launch := f.codexLaunch(t, builder)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	launch(f.builder, "builder", embeddedFlags)
	planner := channelStub(t, "planner", func(r scenarioRequest, n int) scenarioReply {
		if n != 0 {
			return textReply("Planner finished.")
		}
		command := fmt.Sprintf(`cd %s; for i in 0 1 2 3 4; do while [ ! -f "step-$i" ]; do sleep .02; done; %s msg send --to builder "cap message $i" || exit; if [ "$i" = 4 ]; then %s msg send --to builder "sixth cap message" || exit; fi; touch "ready-$i"; done`,
			dir, f.launcher, f.launcher)
		return bashReply("toolu_cap", command)
	})
	f.launch(t, "planner", planner)
	f.manage(t)
	realPrompt(t, f.planner, "Coordinate the continuation experiment")
	realPrompt(t, f.builder, "Finish the builder turn using text")
	waitResult(t, planner, "toolu_cap", "sent msg_")
	realWait(t, "Stop cap logged", func() bool {
		data, _ := os.ReadFile("/evidence/hub.log")
		return bytes.Contains(data, []byte("channel stop_cap"))
	})
	if requests := builder.snapshot(); len(requests) != cycles || codexDoorbells(requests[cycles-1]) != 4 {
		t.Fatalf("wanted four continuations in five requests, saw %d", len(requests))
	}
	rows := channelMetadata(t, f)
	unrung := 0
	for _, row := range rows {
		if row["rings"] == 0 {
			unrung++
		}
	}
	if len(rows) != 6 || unrung != 2 {
		t.Fatal(rows)
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	select {
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	case <-timer.C:
	}
	realPrompt(t, f.builder, "Read messages after cooldown")
	realWait(t, "messages after cap", func() bool {
		return strings.Contains(mixedResult(builder, "all-messages"), "sixth cap message")
	})
	if requests := builder.snapshot(); len(requests) != cycles+2 || codexDoorbells(requests[cycles]) != 5 {
		t.Fatalf("wanted a new ring after cooldown, saw %d requests", len(requests))
	}
	for _, row := range channelMetadata(t, f) {
		if row["state"] != "read" || row["wiped"] != 1 || row["rings"].(int) == 0 {
			t.Fatal(row)
		}
	}
}

func mixedDaemon(t *testing.T) {
	f := mixedFixture(t)
	who := func(id string) responsesReply {
		return mixedExec(id, f.launcher+" whoami; printf 'who_exit=%s\\n' \"$?\"; "+f.launcher+" msg inbox; printf 'msg_exit=%s\\n' \"$?\"")
	}
	stub := newResponsesStub(t, who("starter"), responsesReply{text: "Starter ready."},
		who("second"), responsesReply{text: "Builder ready."}, who("orphan"), responsesReply{text: "Builder still running."})
	launch := f.codexLaunch(t, stub)
	config := filepath.Join(f.planner.Home, ".codex", "config.toml")
	conf, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	write(t, config, append(conf, []byte("\n[sandbox_workspace_write]\nnetwork_access = true\n")...), 0600)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	starter := f.planner.NewPane(t)
	launch(starter, "starter", "-s workspace-write -a never")
	realPrompt(t, starter, "Start the shared daemon")
	assertDaemonCommand(t, stub, "starter")
	launch(f.builder, "builder", "-s workspace-write -a never")
	p := f.phone(t)
	p.until(t, func() bool { return p.agents["local/"+f.builder.Terminal].CodexMode == "daemon" })
	realPrompt(t, f.builder, "Use the shared daemon from a different pane")
	assertDaemonCommand(t, stub, "second")
	planner := channelStub(t, "planner", func(r scenarioRequest, n int) scenarioReply {
		if n == 0 {
			return bashReply("toolu_refuse", f.launcher+" msg send --to builder blocked; printf 'send_exit=%s\\n' \"$?\"")
		}
		return textReply("Planner finished.")
	})
	f.launch(t, "planner", planner)
	f.manage(t)
	realPrompt(t, f.planner, "Try the daemon recipient")
	waitResult(t, planner, "toolu_refuse", "codex_daemon", "send_exit=3")
	starter.Call(t, "pane.close", map[string]any{"pane_id": starter.Pane}, nil)
	realPrompt(t, f.builder, "Use the daemon after the starter exited")
	assertDaemonCommand(t, stub, "orphan")
	if len(channelMetadata(t, f)) != 0 || !strings.Contains(hookTrace(), "SessionStart codex_daemon") {
		t.Fatalf("daemon produced channel state or failed to refuse hooks: %s", hookTrace())
	}
}

func assertDaemonCommand(t *testing.T, stub *responsesStub, id string) {
	t.Helper()
	realWait(t, id+" command result", func() bool { return mixedResult(stub, id) != "" })
	if out := mixedResult(stub, id); strings.Count(out, "codex_daemon") != 2 || !strings.Contains(out, "who_exit=3") || !strings.Contains(out, "msg_exit=3") {
		t.Fatal(out)
	}
}

func mixedSandbox(t *testing.T) {
	f := mixedFixture(t)
	stub := newResponsesStub(t, mixedExec("blocked", f.launcher+" whoami; printf 'exit=%s\\n' \"$?\""), responsesReply{text: "Sandbox stayed active."})
	launch := f.codexLaunch(t, stub)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	launch(f.builder, "builder", "--no-daemon -s workspace-write -a never")
	realPrompt(t, f.builder, "Try the agent socket without network")
	realWait(t, "sandbox refusal", func() bool { return mixedResult(stub, "blocked") != "" })
	if out := mixedResult(stub, "blocked"); !strings.Contains(out, "sandbox_blocked:") || !strings.Contains(out, "exit=3") {
		t.Fatal(out)
	}
}

func mixedPromptAim(t *testing.T) {
	f := mixedFixture(t)
	f.expectedInputs = 1
	const prompt = "Finish a turn after its channel task arrives"
	const phonePrompt = "This owner prompt keeps its previous aim"
	stub := newResponsesStub(t,
		responsesReply{text: "Builder before the doorbell.", before: func(ctx context.Context) bool {
			return realAwait(15*time.Second, func() bool {
				_, err := os.Stat(f.builder.Home + "/let-stop-run")
				return err == nil || ctx.Err() != nil
			}) && ctx.Err() == nil
		}},
		mixedExec("read", f.launcher+" msg inbox"),
		responsesReply{text: "Builder after the doorbell."},
		responsesReply{text: "Owner prompt accepted."})
	launch := f.codexLaunch(t, stub)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	launch(f.builder, "builder", embeddedFlags)
	planner := channelStub(t, "planner", func(r scenarioRequest, n int) scenarioReply {
		if n == 0 {
			return bashReply("toolu_queue", f.launcher+" msg send --to builder 'task for the Stop hook'")
		}
		return textReply("Planner finished.")
	})
	f.launch(t, "planner", planner)
	f.manage(t)
	realPrompt(t, f.builder, prompt)
	realWait(t, "owner aim prompt reached the gated model request", func() bool {
		rs := stub.snapshot()
		return len(rs) == 1 && rs[0].promptCount(prompt) == 1
	})
	p := f.phone(t)
	path, key := codexRollout(t, f.builder, p)
	last := phonePromptByKey(t, p, key)
	realPrompt(t, f.planner, "Queue a task before Stop")
	waitResult(t, planner, "toolu_queue", "sent msg_")
	write(t, f.builder.Home+"/let-stop-run", nil, 0600)
	realWait(t, "builder processed Stop", func() bool { return strings.Contains(realScreen(f.builder), "Builder after the doorbell.") })
	buf, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	notice := 0
	for _, line := range bytes.Split(bytes.TrimSpace(buf), []byte{'\n'}) {
		row, err := transcript.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range codex.Parse(row, transcript.Context{}) {
			if ev.Notice != nil && ev.Notice.Code == "channel" {
				notice++
			}
			if ev.User != nil && doorbellPattern.MatchString(ev.User.Text) {
				t.Fatal("doorbell appeared as a user prompt")
			}
		}
	}
	if notice != 1 {
		t.Fatalf("wanted one Stop notice, got %d", notice)
	}
	p.send(t, map[string]any{"t": "send", "rid": "owner-prompt-after-hook", "m": "local", "term": f.builder.Terminal, "kind": "text",
		"aim": map[string]any{"conv": key, "lastPrompt": last, "dialog": nil}, "payload": map[string]any{"text": phonePrompt}})
	realDelivered(t, p, "owner-prompt-after-hook")
	realWait(t, "owner prompt reached the model", func() bool { return len(stub.snapshot()) == 4 && stub.snapshot()[3].promptCount(phonePrompt) == 1 })
}

func mixedInstall(t *testing.T) {
	f := mixedFixture(t)
	f.adminSocket = filepath.Join(f.planner.Home, "runtime_dir", "noclip", "admin.sock")
	stub := newResponsesStub(t, mixedExec("identity", f.launcher+" whoami"), responsesReply{text: "Trusted hooks ran."})
	launch := f.codexLaunch(t, stub)
	dir := filepath.Join(f.planner.Home, ".codex")
	config, err := os.ReadFile(dir + "/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	before := []byte("{\"hooks\":{}}\n")
	write(t, dir+"/hooks.json", before, 0600)
	f.integration(t, "install", "--codex")
	f.integration(t, "uninstall", "--codex")
	assertFileBytes(t, dir+"/config.toml", config)
	assertFileBytes(t, dir+"/hooks.json", before)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	launch(f.builder, "builder", embeddedFlags)
	realPrompt(t, f.builder, "Start with trusted hooks")
	realWait(t, "trusted hooks and attributed whoami", func() bool {
		return strings.Contains(mixedResult(stub, "identity"), "builder (local/")
	})
	pid := panePID(t, f.builder, "codex")
	realWait(t, "trusted SessionStart ran", func() bool { return traced("SessionStart", "output", pid) })
	hooks, err := os.ReadFile(dir + "/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	status := f.integration(t, "status", "--codex")
	if !strings.Contains(status, "codex mode local/"+f.builder.Terminal+": embedded") {
		t.Fatal(status)
	}
	changed := bytes.Replace(hooks, []byte(`"Stop": [`), []byte(`"Stop": [{"hooks":[{"type":"command","command":"foreign"}]},`), 1)
	if bytes.Equal(changed, hooks) {
		t.Fatal("did not move the Stop hook index")
	}
	write(t, dir+"/hooks.json", changed, 0600)
	status = f.integration(t, "status", "--codex")
	if !strings.Contains(status, "hooks.json: stale") || !strings.Contains(status, "config.toml: stale") {
		t.Fatal(status)
	}
	write(t, dir+"/hooks.json", hooks, 0600)
	// Codex writes its UI preferences on startup. Selective uninstall must
	// preserve those edits, while a clean install/uninstall round trip is exact.
	edited, err := os.ReadFile(dir + "/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	flag := regexp.MustCompile(`(?m)^screen_reader_detection_done = .+$`).Find(edited)
	f.integration(t, "uninstall", "--codex")
	assertFileBytes(t, dir+"/hooks.json", before)
	remaining, err := os.ReadFile(dir + "/config.toml")
	if len(flag) == 0 || err != nil || !bytes.Contains(remaining, flag) || bytes.Contains(remaining, []byte("trusted_hash")) {
		t.Fatalf("uninstall did not preserve Codex edits or remove hook trust: %s %v", remaining, err)
	}
	if _, err := os.Stat(f.launcher); err != nil {
		t.Fatal("selective uninstall removed Claude launcher:", err)
	}
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) {
		t.Fatalf("%s was not restored: %s %v", filepath.Base(path), data, err)
	}
}

func mixedConcurrentWaits(t *testing.T) {
	f := mixedFixture(t)
	f.helper = f.planner.NewPane(t)
	f.startHub(t, false)
	dir := f.planner.Home
	stub := func(role, other string) *scenarioStub {
		return channelStub(t, role, func(r scenarioRequest, n int) scenarioReply {
			switch n {
			case 0:
				command := fmt.Sprintf(`cd %s; touch %s-start; while [ ! -f %s-start ]; do sleep .02; done; %s msg send --to %s --wait --timeout 45s 'body from %s'; printf '\nwait_exit=%%s\n' "$?"`,
					dir, role, other, f.launcher, other, role)
				return bashReply("toolu_cross", command)
			case 1:
				return bashReply("toolu_read", f.launcher+" msg inbox")
			case 2:
				id := messageIDPattern.FindStringSubmatch(toolResult(r, "toolu_read"))
				if id == nil {
					t.Error("inbox returned no message")
					return textReply("Missing inbox message.")
				}
				command := fmt.Sprintf(`cd %s; touch %s-read; while [ ! -f %s-read ]; do sleep .02; done; %s msg reply %s 'answer from %s'`,
					dir, role, other, f.launcher, id[1], role)
				return bashReply("toolu_answer", command)
			case 3:
				return bashReply("toolu_resume", waitResume(t, r, "toolu_cross"))
			}
			return textReply("Crossed messages finished.")
		})
	}
	p, h := stub("planner", "helper"), stub("helper", "planner")
	f.launch(t, "planner", p)
	f.launch(t, "helper", h)
	f.managePane(t, f.helper, f.planner)
	start := time.Now()
	realPrompt(t, f.planner, "Send a task and wait")
	realPrompt(t, f.helper, "Send a task and wait")
	for _, pair := range []struct {
		agent *scenarioStub
		other string
	}{{p, "helper"}, {h, "planner"}} {
		waitResult(t, pair.agent, "toolu_cross", "wait ended early", pair.other+" (local/", "wait_exit=5")
		assertBodiless(t, pair.agent, "toolu_cross", "body from "+pair.other)
		waitResult(t, pair.agent, "toolu_read", "body from "+pair.other)
		waitResult(t, pair.agent, "toolu_resume", "answer from "+pair.other)
	}
	if time.Since(start) >= 25*time.Second {
		t.Fatal("crossed waits did not finish promptly")
	}
	for _, row := range channelMetadata(t, f) {
		if row["state"] != "read" || row["wiped"] != 1 {
			t.Fatal(row)
		}
	}
}

func assertHeadlessChannel(t *testing.T, f *channelFixture) {
	t.Helper()
	doctor, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "doctor"})
	if err != nil || !bytes.Contains(doctor, []byte(`"listen":""`)) || !bytes.Contains(doctor, []byte(`"headless":true`)) {
		t.Fatal(string(doctor), err)
	}
	if listener, err := net.DialTimeout("tcp", "127.0.0.1:4280", 50*time.Millisecond); err == nil {
		listener.Close()
		t.Fatal("headless hub opened a web listener")
	}
	pair := exec.CommandContext(t.Context(), "/opt/noclip", "pair", "--admin", f.adminSocket)
	pair.Env = f.env
	text, err := pair.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || string(text) != "headless\n" {
		t.Fatal(string(text), err)
	}
}

func mixedHeadless(t *testing.T) {
	t.Run("Claude", func(t *testing.T) { runChannelHandoffMode(t, "IdleHandoff", true) })
	t.Run("Codex", func(t *testing.T) { mixedHandoff(t, "headless") })
}

const reringTask = "Recover this unread fixture task"
const reringRead = "Read the recovered fixture task."
const compactSummary = "<summary>Earlier work finished in the isolated fixture.</summary>"

func mixedReringPlanner(t *testing.T, f *channelFixture) *scenarioStub {
	stub := channelStub(t, "planner", func(_ scenarioRequest, n int) scenarioReply {
		if n == 0 {
			return bashReply("toolu_queue_rering", f.launcher+" msg send --to builder "+testherdr.Quote(reringTask))
		}
		return textReply("Queued the recovery task.")
	})
	f.launch(t, "planner", stub)
	return stub
}

func queueReringTask(t *testing.T, f *channelFixture, planner *scenarioStub) {
	t.Helper()
	realPrompt(t, f.planner, "Queue one unread task")
	waitResult(t, planner, "toolu_queue_rering", "sent msg_")
}

func hookCount(event, outcome, suffix string, pid int) int {
	pattern := regexp.MustCompile(fmt.Sprintf("(?m)^%s %s ms=[0-9]+ ppid=%d %s$", event, outcome, pid, suffix))
	return len(pattern.FindAllString(hookTrace(), -1))
}

func assertReringRead(t *testing.T, f *channelFixture) {
	t.Helper()
	rows := channelMetadata(t, f)
	if len(rows) != 1 || rows[0]["rings"] != 2 || rows[0]["state"] != "read" {
		t.Fatalf("want one read delivery with two rings, got %+v", rows)
	}
}

func claudeDoorbellCount(r scenarioRequest) int {
	count := len(doorbellPattern.FindAll(r.System, -1))
	for _, m := range r.Messages {
		count += len(doorbellPattern.FindAll(m.Content, -1))
	}
	return count
}

func mixedClaudeRering(t *testing.T, compact bool) {
	f := mixedFixture(t)
	f.pruneClaudeHooks(t)
	project := f.builder.Home + "/builder"
	var firstRing, secondRing, stopPrompt int
	builder := channelStub(t, "builder", func(r scenarioRequest, n int) scenarioReply {
		switch n {
		case 0:
			return bashReply("toolu_gate_rering", "touch bash-started; for i in $(seq 1 200); do test -f release-bash && exit 0; sleep 0.1; done; exit 1")
		case 1:
			firstRing = claudeDoorbellCount(r)
			return textReply("The first doorbell was ignored.")
		case 2:
			if compact {
				return textReply(compactSummary)
			}
			stopPrompt = claudeDoorbellCount(r)
			return textReply("The next fresh Stop should ring.")
		case 3:
			secondRing = claudeDoorbellCount(r)
			return bashReply("toolu_read_rering", f.launcher+" msg inbox")
		default:
			return textReply(reringRead)
		}
	})
	f.startHub(t, false)
	f.launch(t, "builder", builder)
	planner := mixedReringPlanner(t, f)
	f.manage(t)
	pid := agentPID(t, f.builder)
	realPrompt(t, f.builder, "Start gated work before the doorbell")
	realWait(t, "Bash reached the gate", func() bool {
		_, err := os.Stat(project + "/bash-started")
		return err == nil
	})
	queueReringTask(t, f, planner)
	write(t, project+"/release-bash", nil, 0600)
	realWait(t, "first doorbell delivered through PostToolUse and ignored at Stop", func() bool {
		return traced("PostToolUse", "output", pid) && hookCount("Stop", "ok", "active=false", pid) >= 1
	})
	if compact {
		realPrompt(t, f.builder, "/compact")
		realWait(t, "Claude compacted and invoked SessionStart", func() bool {
			return hookCount("SessionStart", "output", "active=false source=compact", pid) == 1
		})
		realPrompt(t, f.builder, "Continue after compaction")
	} else {
		realPrompt(t, f.builder, "Finish the next turn without reading")
	}
	waitResult(t, builder, "toolu_read_rering", reringTask)
	realWait(t, "the inbox turn finished without another ring", func() bool {
		return strings.Contains(realScreen(f.builder), reringRead) &&
			hookCount("Stop", "ok", "active=false", pid)+hookCount("Stop", "ok", "active=true", pid) >= 2
	})
	builder.mu.Lock()
	defer builder.mu.Unlock()
	if firstRing != 1 || compact && secondRing != 1 || !compact && (secondRing != stopPrompt+1 || hookCount("Stop", "output", "active=false", pid) != 1) ||
		len(builder.requests) != 5 {
		t.Fatalf("Claude requests=%d first ring=%d next turn before Stop=%d recovery=%d", len(builder.requests), firstRing, stopPrompt, secondRing)
	}
	assertReringRead(t, f)
}

func mixedCodexRering(t *testing.T) {
	f := mixedFixture(t)
	stub := newResponsesStub(t,
		responsesReply{text: "Codex warmed up."},
		responsesReply{text: "The first doorbell was ignored."},
		responsesReply{text: "The next fresh Stop should ring."},
		mixedExec("read_rering", f.launcher+" msg inbox"),
		responsesReply{text: reringRead})
	launch := f.codexLaunch(t, stub)
	f.integration(t, "install", "--codex")
	f.startHub(t, false)
	launch(f.builder, "builder", embeddedFlags)
	planner := mixedReringPlanner(t, f)
	f.manage(t)
	pid := panePID(t, f.builder, "codex")
	realPrompt(t, f.builder, "Warm up before receiving the doorbell")
	realWait(t, "warm Codex turn ended", func() bool { return hookCount("Stop", "ok", "active=false", pid) >= 1 })
	queueReringTask(t, f, planner)
	realPrompt(t, f.builder, "Ignore the first doorbell")
	realWait(t, "Codex ignores the first ring and finishes", func() bool {
		return hookCount("Stop", "ok", "active=false", pid) >= 2
	})
	realPrompt(t, f.builder, "Finish the next turn without reading")
	realWait(t, "Codex read the task and stopped", func() bool {
		return strings.Contains(mixedResult(stub, "read_rering"), reringTask) &&
			strings.Contains(realScreen(f.builder), reringRead) && hookCount("Stop", "ok", "active=true", pid) >= 1
	})
	rs := stub.snapshot()
	if len(rs) != 5 || codexDoorbells(rs[0]) != 0 || codexDoorbells(rs[1]) != 1 ||
		codexDoorbells(rs[3]) != codexDoorbells(rs[2])+1 || hookCount("Stop", "output", "active=false", pid) != 1 {
		t.Fatalf("Codex requests=%d doorbells=%v", len(rs), reringCodexCounts(rs))
	}
	assertReringRead(t, f)
}

func reringCodexCounts(rs []responsesRequest) []int {
	counts := make([]int, 0, len(rs))
	for _, r := range rs {
		counts = append(counts, codexDoorbells(r))
	}
	return counts
}

func mixedOwnerCompaction(t *testing.T) {
	f := mixedFixture(t)
	f.expectedInputs = 2
	// The owner queue may retry an RPC that returned busy before typing.
	f.allowInputRetry = true
	const sent = "Owner fixture submitted during compaction"
	const second = "Owner fixture follow-up from the same device"
	compacting, release := make(chan struct{}), make(chan struct{})
	builder := channelStub(t, "builder", func(_ scenarioRequest, n int) scenarioReply {
		switch n {
		case 0:
			return textReply("Claude is ready to compact.")
		case 1:
			summary := textReply(compactSummary)
			summary.before = func(ctx context.Context) bool {
				close(compacting)
				select {
				case <-release:
					return true
				case <-ctx.Done():
					return false
				}
			}
			return summary
		case 2:
			return textReply("The first owner prompt reached Claude.")
		default:
			return textReply("The second owner prompt reached Claude.")
		}
	})
	f.startHub(t, false)
	f.launch(t, "builder", builder)
	pid := agentPID(t, f.builder)
	realPrompt(t, f.builder, "Prepare a conversation for compaction")
	realWait(t, "initial Claude turn stopped", func() bool { return traced("Stop", "ok", pid) })
	p := f.phone(t)
	agentKey := "local/" + f.builder.Terminal
	p.until(t, func() bool {
		conv := p.agents[agentKey].Conv
		return conv != nil && conv.Liveness == "live"
	})
	key := p.agents[agentKey].Conv.Key
	last := phonePromptByKey(t, p, key)
	sid, ok := strings.CutPrefix(key, "claude/")
	if !ok {
		t.Fatalf("unexpected Claude conversation key %q", key)
	}
	path, err := claude.Find(f.builder.Home, sid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			logClaudeCompactionShape(t, path)
		}
	})
	realPrompt(t, f.builder, "/compact")
	realWait(t, "Claude entered the compaction API request", func() bool {
		select {
		case <-compacting:
			return true
		default:
			return false
		}
	})
	send := func(rid, prompt string) {
		p.send(t, map[string]any{"t": "send", "rid": rid, "m": "local", "term": f.builder.Terminal, "kind": "text",
			"aim": map[string]any{"conv": key, "lastPrompt": last, "dialog": nil}, "payload": map[string]any{"text": prompt}})
	}
	send("owner-during-compact", sent)
	p.until(t, func() bool { return p.sends["owner-during-compact"] != nil })
	t.Logf("K12 state while the summary request was held=%s", value[string](p.sends["owner-during-compact"], "state"))
	close(release)
	p.until(t, func() bool { return value[string](p.sends["owner-during-compact"], "state") == "done" })
	first := p.sends["owner-during-compact"]
	if outcome := value[string](first, "outcome"); outcome != "delivered" && outcome != "unconfirmed" {
		t.Fatalf("compact owner send: %s", mustJSON(first))
	}
	realWait(t, "first owner turn finished", func() bool {
		return strings.Contains(realScreen(f.builder), "The first owner prompt reached Claude.") &&
			hookCount("Stop", "ok", "active=false", pid) >= 2
	})
	got := 0
	for _, row := range claudeRolloutRows(t, path) {
		for _, ev := range claude.Parse(row, transcript.Context{}) {
			if ev.User != nil && ev.User.Source == "prompt" && ev.User.Text == sent {
				got++
			}
		}
	}
	if got != 1 {
		t.Fatalf("want one owner prompt in transcript, got %d", got)
	}
	send("owner-after-compact", second)
	realDelivered(t, p, "owner-after-compact")
	realWait(t, "second owner turn finished", func() bool {
		return strings.Contains(realScreen(f.builder), "The second owner prompt reached Claude.")
	})
	builder.mu.Lock()
	defer builder.mu.Unlock()
	if len(builder.requests) != 4 || strings.Count(latest(builder.requests[2]), sent) != 1 || strings.Count(latest(builder.requests[3]), second) != 1 {
		t.Fatalf("want two exactly-once owner submissions after the summary, got %d model requests", len(builder.requests))
	}
	t.Logf("K12 first outcome=%s second outcome=delivered", value[string](first, "outcome"))
}

func claudeRolloutRows(t *testing.T, path string) []*transcript.Value {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []*transcript.Value
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		row, err := transcript.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func logClaudeCompactionShape(t *testing.T, path string) {
	for i, row := range claudeRolloutRows(t, path) {
		var blocks []string
		for _, b := range row.Get("message").Get("content").List() {
			blocks = append(blocks, b.Get("type").String())
		}
		t.Logf("rollout[%d] type=%s subtype=%s meta=%v summary=%v attachment=%s operation=%s blocks=%v",
			i, row.Get("type").String(), row.Get("subtype").String(), row.Get("isMeta").Bool(),
			row.Get("isCompactSummary").Bool(), row.Get("attachment").Get("type").String(), row.Get("operation").String(), blocks)
	}
}
