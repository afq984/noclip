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
			if realAgentNamespace(t, "both") {
				return
			}
			start := time.Now()
			t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
			tc.run(t)
		})
	}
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
		if screen != 0 || input != 0 && !f.allowInput || f.allowInput && input != 1 {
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
	f.manage(t)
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
	f.manage(t)
	planner := channelStub(t, "planner", func(r scenarioRequest, n int) scenarioReply {
		if n != 0 {
			return textReply("Planner finished.")
		}
		command := fmt.Sprintf(`cd %s; for i in 0 1 2 3 4; do while [ ! -f "step-$i" ]; do sleep .02; done; %s msg send --to builder "cap message $i" || exit; if [ "$i" = 4 ]; then %s msg send --to builder "sixth cap message" || exit; fi; touch "ready-$i"; done`,
			dir, f.launcher, f.launcher)
		return bashReply("toolu_cap", command)
	})
	f.launch(t, "planner", planner)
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
	f.manage(t)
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
	f.allowInput = true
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
	f.manage(t)
	planner := channelStub(t, "planner", func(r scenarioRequest, n int) scenarioReply {
		if n == 0 {
			return bashReply("toolu_queue", f.launcher+" msg send --to builder 'task for the Stop hook'")
		}
		return textReply("Planner finished.")
	})
	f.launch(t, "planner", planner)
	realPrompt(t, f.builder, prompt)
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
	write(t, dir+"/hooks.json", append(bytes.Clone(hooks), ' '), 0600)
	if status := f.integration(t, "status", "--codex"); !strings.Contains(status, "hooks.json: stale") {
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

func TestRealCodexEmbeddedConfiguration(t *testing.T) {
	if realAgentNamespace(t, "both") {
		return
	}
	start := time.Now()
	t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
	f := mixedFixture(t)
	stub := newResponsesStub(t, mixedExec("embedded", f.launcher+" whoami"), responsesReply{text: "Embedded configuration worked."})
	launch := f.codexLaunch(t, stub)
	path := filepath.Join(f.builder.Home, ".codex", "config.toml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	original = append(original, []byte("\n[sandbox_workspace_write]\nnetwork_access = true\n")...)
	write(t, path, original, 0600)
	f.integration(t, "install", "--codex", "--embedded")
	f.integration(t, "uninstall", "--codex")
	assertFileBytes(t, path, original)
	f.integration(t, "install", "--codex", "--embedded")
	f.startHub(t, false)
	launch(f.builder, "builder", "")
	realPrompt(t, f.builder, "Use the embedded mode setting")
	realWait(t, "plain Codex command", func() bool { return mixedResult(stub, "embedded") != "" })
	if text := mixedResult(stub, "embedded"); !strings.Contains(text, "builder (local/") {
		t.Errorf("plain Codex could not use the channel: %s", text)
	}
	p := f.phone(t)
	key := "local/" + f.builder.Terminal
	p.until(t, func() bool { return p.agents[key].CodexMode != "" })
	if mode := p.agents[key].CodexMode; mode != "embedded" {
		t.Errorf("plain Codex mode = %q, wanted embedded", mode)
	}
	f.integration(t, "uninstall", "--codex")
	if data, err := os.ReadFile(path); err != nil || bytes.Contains(data, []byte("daemon_auto_start")) {
		t.Fatal(string(data), err)
	}
}

func mixedConcurrentWaits(t *testing.T) {
	f := mixedFixture(t)
	f.helper = f.planner.NewPane(t)
	f.startHub(t, false)
	f.managePane(t, f.helper, f.planner)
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
