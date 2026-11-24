package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/testherdr"
)

const agyChannelOrigin = "http://127.0.0.1:4271"
const agyChannelTask = "Antigravity fixture task"
const agyChannelReply = "Antigravity fixture answer"

type agyChannelFixture struct {
	*channelFixture
	*agyFixture
	hooksPath string
}

func newAgyChannel(t *testing.T, reply func(int, agyRequest) agyReply) *agyChannelFixture {
	t.Helper()
	c := newChannelFixture(t, false)
	a := newAgyIn(t, c.builder, c.builder.Home+"/builder", true, reply)
	a.env = append(a.env, "NOCLIP_HOOK_TRACE=/evidence/hooks.log")
	config, err := os.ReadFile(c.conf)
	if err != nil {
		t.Fatal(err)
	}
	write(t, c.conf, append([]byte(fmt.Sprintf("public_url = %q\n", agyChannelOrigin)), config...), 0600)
	return &agyChannelFixture{c, a, a.config + "/hooks.json"}
}

func (f *agyChannelFixture) integration(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/opt/noclip", append([]string{"integrations"}, args...)...)
	cmd.Env = append(append([]string{}, f.agyFixture.env...), "PATH=/opt:/usr/bin:/bin")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("integrations %v: %s (%v)", args, out, err)
	}
	return string(out)
}

func (f *agyChannelFixture) extraHooks(t *testing.T, events ...string) {
	t.Helper()
	var root map[string]json.RawMessage
	data, err := os.ReadFile(f.hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	root["recorder"] = json.RawMessage(mustJSON(f.hookConfig(events, 0)["fixture"]))
	write(t, f.hooksPath, []byte(mustJSON(root)), 0600)
}

func (f *agyChannelFixture) open(t *testing.T, planner *scenarioStub, flags ...string) int {
	t.Helper()
	f.startHub(t, false)
	if planner != nil {
		f.channelFixture.launch(t, "planner", planner)
	}
	f.launchAgy(t, flags...)
	if planner != nil {
		f.manage(t)
	}
	return f.agyPID(t)
}

func (f *agyChannelFixture) launchAgy(t *testing.T, flags ...string) {
	t.Helper()
	f.agyFixture.launch(t, flags...)
	f.screen(t, "ready", "? for shortcuts")
	f.builder.Call(t, "pane.rename", map[string]any{"pane_id": f.builder.Pane, "label": "builder"}, nil)
	realWait(t, "herdr classified agy", func() bool {
		a, err := f.builder.Client.Resolve(t.Context(), f.builder.Terminal)
		return err == nil && a.Agent == "agy"
	})
}

func (f *agyChannelFixture) agyPID(t *testing.T) int {
	t.Helper()
	procs, err := f.builder.Client.ProcessInfo(t.Context(), f.builder.Pane)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		if len(p.Argv) > 0 && filepath.Base(p.Argv[0]) == "agy" {
			return p.PID
		}
	}
	t.Fatalf("no agy process in pane: %+v", procs)
	return 0
}

func (f *agyChannelFixture) phone(t *testing.T) *phone {
	t.Helper()
	raw, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "doctor"})
	var doctor struct{ Listen string }
	if err != nil || json.Unmarshal(raw, &doctor) != nil || doctor.Listen == "" {
		t.Fatalf("hub doctor: %s (%v)", raw, err)
	}
	raw, err = admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "pair"})
	var pair struct{ Code string }
	if err != nil || json.Unmarshal(raw, &pair) != nil || pair.Code == "" {
		t.Fatalf("hub pair: %s (%v)", raw, err)
	}
	p := connectPhone(t, "http://"+doctor.Listen, agyChannelOrigin, pair.Code, http.DefaultClient, nil)
	t.Cleanup(func() { p.c.CloseNow() })
	return p
}

func (f *agyChannelFixture) seed(t *testing.T, pid int) {
	t.Helper()
	f.prompt(t, "Start Antigravity fixture")
	f.screen(t, "seed", agyReplyText)
	realWait(t, "agy first Stop", func() bool { return traced("Stop", "ok", pid) })
}

func agyScenario(t *testing.T) bool {
	t.Helper()
	return !realAgentNamespace(t, "agy-channel")
}

func agyDoorbells(r agyRequest) int {
	var count int
	for _, content := range r.Body.Contents {
		for _, part := range content.Parts {
			count += len(doorbellPattern.FindAllString(part.Text, -1))
			count += len(doorbellPattern.FindAll(part.FunctionResponse, -1))
		}
	}
	return count
}

func agyToolResultHas(f *agyFixture, values ...string) bool {
	for _, req := range f.stub.snapshot() {
		for _, r := range agyToolResults(req) {
			text := string(r)
			match := true
			for _, value := range values {
				match = match && strings.Contains(text, value)
			}
			if match {
				return true
			}
		}
	}
	return false
}

func agyHookCount(event, outcome string, pid int) int {
	var matches int
	for _, line := range strings.Split(hookTrace(), "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 4 && parts[0] == event && (outcome == "" || parts[1] == outcome) &&
			parts[3] == fmt.Sprintf("ppid=%d", pid) {
			matches++
		}
	}
	return matches
}

func waitAgyStops(t *testing.T, pid, count int) {
	t.Helper()
	realWait(t, fmt.Sprintf("%d Antigravity Stops", count), func() bool {
		return agyHookCount("Stop", "", pid) >= count
	})
}

func agyChannelLog(text string) bool {
	raw, _ := os.ReadFile("/evidence/hub.log")
	return bytes.Contains(raw, []byte(text))
}

func (f *agyChannelFixture) builderAddress() string {
	return "local/" + f.builder.Terminal
}

func (f *agyChannelFixture) sender(t *testing.T, command string) *scenarioStub {
	t.Helper()
	return channelStub(t, "planner", func(_ scenarioRequest, index int) scenarioReply {
		if index == 0 {
			return bashReply("toolu_send", command)
		}
		return textReply("Planner fixture done.")
	})
}

func (f *agyChannelFixture) queue(t *testing.T, planner *scenarioStub) {
	t.Helper()
	realPrompt(t, f.planner, "Send one fixture message")
	waitResult(t, planner, "toolu_send", "sent msg_")
}

func agyHandoff(t *testing.T, headless bool) {
	t.Helper()
	var launcher string
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index == 1 {
			command := `out=$(` + launcher + ` msg inbox); printf '%s\n' "$out"; id=$(printf '%s\n' "$out" | sed -n 's/^\[noclip\] message \(msg_[a-z2-7]*\) .*/\1/p' | head -1); ` +
				launcher + " msg reply \"$id\" " + testherdr.Quote(agyChannelReply)
			return agyCommand(command, 5000)
		}
		return agyText(agyReplyText)
	})
	launcher = f.launcher
	f.headless = headless
	f.integration(t, "install", "--agy")
	planner := f.sender(t, launcher+" msg send --to "+f.builderAddress()+" --wait --timeout 25s "+testherdr.Quote(agyChannelTask))
	pid := f.open(t, planner, "--dangerously-skip-permissions")
	if headless {
		raw, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "doctor"})
		var doctor struct {
			Listen   *string
			Headless bool
		}
		if err != nil || json.Unmarshal(raw, &doctor) != nil || !doctor.Headless || doctor.Listen == nil || *doctor.Listen != "" {
			t.Fatalf("headless doctor: %s (%v)", raw, err)
		}
	}
	f.seed(t, pid)
	realPrompt(t, f.planner, "Send the Antigravity agent a fixture task")
	realWait(t, "Claude waits for reply", func() bool { return agyChannelLog("channel wait thread=thr_") })
	if realAwait(400*time.Millisecond, func() bool { return len(f.stub.snapshot()) > 1 }) {
		t.Fatal("idle agy received a model request")
	}
	f.prompt(t, "Check for a fixture message")
	waitResult(t, planner, "toolu_send", agyChannelReply)
	reqs := f.waitRequests(t, 3)
	waitAgyStops(t, pid, 2)
	if agyDoorbells(reqs[0]) != 0 || agyDoorbells(reqs[1]) != 1 || agyHookCount("PreInvocation", "output", pid) != 1 ||
		agyHookCount("Stop", "output", pid) != 0 || !agyToolResultHas(f.agyFixture, agyChannelTask, "sent msg_") {
		t.Fatalf("handoff did not ring and reply exactly once:\n%s", hookTrace())
	}
	for _, row := range channelMetadata(t, f.channelFixture) {
		if row["state"] != "read" || row["auto"] != 0 || row["wiped"] != 1 {
			t.Fatal(row)
		}
	}
}

func TestRealAgyY1IdleHandoff(t *testing.T) {
	if agyScenario(t) {
		agyHandoff(t, false)
	}
}

func TestRealAgyY2ToolLoop(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyCommand("touch active; until test -f release; do sleep .02; done; printf tool-finished", 10000)
		}
		return agyText(agyReplyText)
	})
	f.integration(t, "install", "--agy")
	planner := f.sender(t, f.launcher+" msg send --to "+f.builderAddress()+" "+testherdr.Quote(agyChannelTask))
	pid := f.open(t, planner, "--dangerously-skip-permissions")
	f.prompt(t, "Run the fixture's foreground tool")
	realWait(t, "agy tool started", func() bool { _, err := os.Stat(f.project + "/active"); return err == nil })
	f.queue(t, planner)
	write(t, f.project+"/release", nil, 0600)
	reqs := f.waitRequests(t, 2)
	f.screen(t, "finished", agyReplyText)
	realWait(t, "Stop hook ran", func() bool { return traced("Stop", "ok", pid) })
	if len(reqs) != 2 || agyDoorbells(reqs[0]) != 0 || agyDoorbells(reqs[1]) != 1 || !agyToolResultHas(f.agyFixture, "tool-finished") ||
		agyHookCount("PreInvocation", "output", pid) != 1 || agyHookCount("Stop", "output", pid) != 0 {
		t.Fatalf("one ring must reach the invocation following the tool:\n%s", hookTrace())
	}
}

func TestRealAgyY3StopCap(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	const calls = 5
	var project string
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index < calls {
			start := fmt.Sprintf("%s/invocation-%d", project, index)
			if err := os.WriteFile(start, nil, 0600); err != nil {
				t.Error(err)
			}
			if !realAwait(12*time.Second, func() bool {
				_, err := os.Stat(fmt.Sprintf("%s/sent-%d", project, index))
				return err == nil
			}) {
				t.Errorf("Claude did not send for invocation %d", index)
			}
		}
		return agyText(fmt.Sprintf("Fixture call %d complete.", index))
	})
	project = f.project
	f.integration(t, "install", "--agy")
	cmd := fmt.Sprintf(`cd %s; for i in 0 1 2 3 4; do while [ ! -f "invocation-$i" ]; do sleep .02; done; %s msg send --to %s "cap fixture $i" || exit; touch "sent-$i"; done`,
		testherdr.Quote(project), f.launcher, f.builderAddress())
	planner := f.sender(t, cmd)
	pid := f.open(t, planner)
	realPrompt(t, f.planner, "Send a fixture message during each model call")
	f.prompt(t, "Measure the continuation limit")
	waitResult(t, planner, "toolu_send", "sent msg_")
	realWait(t, "Stop cap logged", func() bool { return agyChannelLog("channel stop_cap") })
	capped := time.Now()
	waitAgyStops(t, pid, calls)
	if reqs := f.stub.snapshot(); len(reqs) != calls || agyDoorbells(reqs[calls-1]) != 4 || agyHookCount("Stop", "output", pid) != 4 {
		t.Fatalf("wanted four continuations and five invocations:\n%s", hookTrace())
	}
	f.prompt(t, "Check the active cooldown")
	reqs := f.waitRequests(t, calls+1)
	f.screen(t, "cooldown", "Fixture call 5 complete.")
	waitAgyStops(t, pid, calls+1)
	if agyDoorbells(reqs[calls]) != 4 || agyHookCount("PreInvocation", "output", pid) != 0 ||
		agyHookCount("Stop", "output", pid) != 4 {
		t.Fatalf("unexpected ring during cooldown:\n%s", hookTrace())
	}
	timer := time.NewTimer(time.Until(capped.Add(time.Minute)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	f.prompt(t, "Check after cooldown expiration")
	reqs = f.waitRequests(t, calls+2)
	if agyDoorbells(reqs[calls+1]) != 5 || agyHookCount("PreInvocation", "output", pid) != 1 {
		t.Fatalf("unread set did not ring after cooldown:\n%s", hookTrace())
	}
}

func TestRealAgyY4InterruptedWait(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	var launcher string
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyCommand(launcher+` msg send --to manager --wait --timeout 25s 'await this reply'; printf '\nwait_exit=%s\n' "$?"`, 10000)
		}
		return agyText(agyReplyText)
	})
	launcher = f.launcher
	f.integration(t, "install", "--agy")
	planner := f.sender(t, "printf 'manager fixture ready'")
	f.open(t, planner, "--dangerously-skip-permissions")
	f.helper = f.planner.NewPane(t)
	helper := channelStub(t, "helper", func(_ scenarioRequest, index int) scenarioReply {
		if index == 0 {
			return bashReply("toolu_interruption", launcher+" msg send --to "+f.builderAddress()+" 'private fixture body'")
		}
		return textReply(agyReplyText)
	})
	f.channelFixture.launch(t, "helper", helper)
	f.managePane(t, f.helper, f.builder)
	f.prompt(t, "Wait for the managing agent")
	realWait(t, "agy wait registered", func() bool { return agyChannelLog("channel wait thread=thr_") })
	realPrompt(t, f.helper, "Interrupt the agy wait with a fixture message")
	waitResult(t, helper, "toolu_interruption", "sent msg_")
	f.waitRequests(t, 2)
	if !agyToolResultHas(f.agyFixture, "wait ended early", "helper (local/", "wait_exit=5",
		f.launcher+" msg wait --thread thr_", "--from local/"+f.planner.Terminal+" --timeout 25s") ||
		agyToolResultHas(f.agyFixture, "private fixture body") {
		t.Fatal("the tool result did not contain a bodiless interruption and the exact resume arguments")
	}
}

func TestRealAgyY5HubRestart(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	const restartedReply = "Restarted fixture reply."
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyText(agyReplyText)
		}
		return agyText(restartedReply)
	})
	f.integration(t, "install", "--agy")
	planner := f.sender(t, f.launcher+" msg send --to "+f.builderAddress()+" "+testherdr.Quote(agyChannelTask))
	pid := f.open(t, planner)
	f.seed(t, pid)
	f.queue(t, planner)
	f.stopHub(t, false)
	f.startHub(t, false)
	p := f.phone(t)
	p.until(t, func() bool { return p.agents[f.builderAddress()].Kind == "agy" })
	f.prompt(t, "Read after the hub restart")
	reqs := f.waitRequests(t, 2)
	f.screen(t, "restarted", restartedReply)
	waitAgyStops(t, pid, 2)
	if agyDoorbells(reqs[1]) != 1 || agyHookCount("SessionStart", "output", pid) != 1 ||
		agyHookCount("PreInvocation", "output", pid) != 1 || agyHookCount("Stop", "output", pid) != 0 {
		t.Fatalf("restart did not rebind and ring once:\n%s", hookTrace())
	}
}

func TestRealAgyResumedBeforeAttribution(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	const resumedReply = "Resumed fixture reply."
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index == 0 {
			return agyText(agyReplyText)
		}
		return agyText(resumedReply)
	})
	f.agyFixture.hooks(t, f.agyFixture.config, []string{"SessionStart"}, 5)
	agyRequireRun(t, f.agyFixture, "-p", "Prepare a conversation to resume")
	id := f.conversation(t, "SessionStart")
	f.integration(t, "install", "--agy")
	planner := f.sender(t, f.launcher+" msg send --to "+f.builderAddress()+" 'queued for the resumed conversation'")
	pid := f.open(t, planner, "--conversation", id)
	f.queue(t, planner)
	plannerPID := agentPID(t, f.planner)
	realWait(t, "planner finished sending", func() bool { return traced("Stop", "ok", plannerPID) })
	// Expire the anchor cached by the planner's last hook, then let the first
	// coordinator lookup see an empty foreground list for the resumed pane.
	v2Text(t, f.builder, "Prompt the resumed conversation")
	time.Sleep(1100 * time.Millisecond)
	f.withholdBuilderProcessThrough.Store(time.Now().Add(500 * time.Millisecond).UnixNano())
	v2Keys(t, f.builder, "Enter")
	reqs := f.waitRequests(t, 2)
	f.screen(t, "resumed", resumedReply)
	realWait(t, "resumed Stop", func() bool { return traced("Stop", "ok", pid) })
	if agyDoorbells(reqs[1]) != 1 || agyHookCount("SessionStart", "output", pid) != 0 ||
		agyHookCount("PreInvocation", "output", pid) != 1 || agyHookCount("Stop", "output", pid) != 0 {
		t.Fatalf("resumed PreInvocation did not bind and ring once:\n%s", hookTrace())
	}
	for _, line := range strings.Split(hookTrace(), "\n") {
		var ms, parent int
		if _, err := fmt.Sscanf(line, "PreInvocation output ms=%d ppid=%d", &ms, &parent); err == nil && parent == pid && ms >= 600 {
			return
		}
	}
	t.Fatalf("PreInvocation did not wait for delayed attribution:\n%s", hookTrace())
}

func TestRealAgyY10HeadlessHandoff(t *testing.T) {
	if agyScenario(t) {
		agyHandoff(t, true)
	}
}

func TestRealAgyY6Sandbox(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	for _, mode := range []string{"flag", "settings"} {
		t.Run(mode, func(t *testing.T) {
			var launcher string
			f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
				if index == 0 {
					return agyCommand("timeout 2s "+launcher+` whoami; printf 'nested_exit=%s\n' "$?"; exec `+launcher+" whoami", 5000)
				}
				return agyText(agyReplyText)
			})
			launcher = f.launcher
			bin := f.builder.Home + "/data_home/noclip/binary"
			data, err := os.ReadFile("/opt/noclip")
			if err != nil {
				t.Fatal(err)
			}
			write(t, bin, data, 0700)
			f.integration(t, "install", "--agy", "--bin", bin)
			f.extraHooks(t, "SessionStart", "PreInvocation", "Stop")
			var flags []string
			if mode == "flag" {
				flags = []string{"--sandbox"}
			} else {
				f.settings(t, true, map[string]any{"enableTerminalSandbox": true})
			}
			planner := f.sender(t, f.launcher+" msg send --to "+f.builderAddress()+" 'sandbox fixture'")
			pid := f.open(t, planner, flags...)
			phone := f.phone(t)
			pane := "local/" + f.builder.Terminal
			phone.until(t, func() bool { return phone.agents[pane].AgyMode != "" && phone.agents[pane].Chat != nil })
			agent := phone.agents[pane]
			f.prompt(t, "Check whether the sandbox hides the fixture socket")
			realWait(t, "Antigravity sandbox command permission", func() bool {
				return agyPermissionScreen(realScreen(f.builder))
			})
			v2Keys(t, f.builder, "Enter")
			f.waitRequests(t, 2)
			call := f.waitCalls(t, "PreInvocation", 1)[0]
			if len(call.Chain) == 0 || call.Chain[0].PID != pid {
				t.Fatalf("hook did not have the outer TUI as its parent: %+v", call)
			}
			t.Logf("mode setting %s, hub mode %q, hook PPID %d, tool result %s", mode, agent.AgyMode, call.Chain[0].PID, agyToolResults(f.stub.snapshot()[1]))
			if !agyToolResultHas(f.agyFixture, "Command exited with code 3", "nested_exit=3",
				"sandbox_blocked: the Antigravity terminal sandbox hides the noclip socket",
				"start agy without --sandbox and with enableTerminalSandbox off") {
				t.Fatal("sandbox did not report the Antigravity socket hint")
			}
			if agent.AgyMode != "sandbox" || agent.Chat.State != "unavailable" || agent.Chat.Reason != "agy_chat" || agent.Chat.IdleWake {
				t.Fatalf("unexpected sandbox and chat fields: %+v, %+v", agent, agent.Chat)
			}
			realWait(t, "sandbox hook refused", func() bool {
				return traced("SessionStart", "sandbox_blocked", pid) && traced("PreInvocation", "sandbox_blocked", pid)
			})
			realPrompt(t, f.planner, "Attempt to message the sandboxed agent")
			waitResult(t, planner, "toolu_send", "sandbox_blocked")
			if rows := channelMetadata(t, f.channelFixture); len(rows) != 0 {
				t.Fatal(rows)
			}
		})
	}
}

func TestRealAgyY7NestedAndACP(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	var launcher string
	f := newAgyChannel(t, func(_ int, request agyRequest) agyReply {
		// Only the first invocation of each conversation needs to run the tool.
		if len(agyToolResults(request)) == 0 {
			return agyCommand("exec "+launcher+" whoami", 5000)
		}
		return agyText(agyReplyText)
	})
	launcher = f.launcher
	f.integration(t, "install", "--agy")
	f.extraHooks(t, "SessionStart", "PreInvocation", "Stop")
	f.startHub(t, false)

	// Keep the home and stub provider the same when agy is invoked as a tool.
	command := "cd " + testherdr.Quote(f.project) + " && /usr/bin/env"
	for _, entry := range f.agyFixture.env {
		command += " " + testherdr.Quote(entry)
	}
	const seedReply = "Outer Claude is bound."
	planner := channelStub(t, "planner", func(_ scenarioRequest, index int) scenarioReply {
		switch index {
		case 0:
			return textReply(seedReply)
		case 1:
			return bashReply("toolu_send", command+" /opt/antigravity --dangerously-skip-permissions -p 'Test the nested Antigravity identity'")
		default:
			return textReply("Outer Claude finished.")
		}
	})
	f.channelFixture.launch(t, "planner", planner)
	outerPID := agentPID(t, f.planner)
	realPrompt(t, f.planner, "Seed the outer Claude binding")
	realWait(t, "Claude's seed Stop", func() bool {
		return strings.Contains(realScreen(f.planner), seedReply) && traced("Stop", "ok", outerPID)
	})
	db, err := sql.Open("sqlite", "file:"+f.state+"/hub.db?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	type binding struct {
		session, boot string
		pid           int
		start         uint64
	}
	readBinding := func() (b binding) {
		t.Helper()
		err := db.QueryRowContext(t.Context(), `SELECT session, boot_id, pid, start
			FROM channel_sessions WHERE principal=?`, "agent:local/"+f.planner.Terminal).Scan(&b.session, &b.boot, &b.pid, &b.start)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := readBinding()
	if before.pid != outerPID || before.session == "" {
		t.Fatalf("unexpected outer binding: %+v", before)
	}
	realPrompt(t, f.planner, "Run Antigravity as a nested print command")
	realWait(t, "nested whoami refused", func() bool { return agyToolResultHas(f.agyFixture, "nested_agent") })
	waitResult(t, planner, "toolu_send", agyReplyText)
	call := f.waitCalls(t, "PreInvocation", 1)[0]
	if len(call.Chain) == 0 || call.Chain[0].PID == outerPID {
		t.Fatalf("missing separately attributed Antigravity process: %+v", call.Chain)
	}
	nestedPID := call.Chain[0].PID
	for _, event := range []string{"SessionStart", "PreInvocation", "Stop"} {
		if count := agyHookCount(event, "", nestedPID); count == 0 || count != agyHookCount(event, "bad_request", nestedPID) {
			t.Fatalf("%s was not refused for the nested Antigravity process:\n%s", event, hookTrace())
		}
	}
	if after := readBinding(); after != before {
		t.Fatalf("nested hooks changed the outer binding: %+v to %+v", before, after)
	}

	acpLog := f.project + "/acp-results.jsonl"
	runRealPaneCommand(t, f.builder, command+" /opt/agy acp --stdio --disable-telemetry --dangerously-skip-permissions > "+testherdr.Quote(acpLog))
	realWait(t, "ACP foreground process", func() bool {
		ps, err := f.builder.Client.ProcessInfo(t.Context(), f.builder.Pane)
		if err != nil {
			return false
		}
		for _, p := range ps {
			if len(p.Argv) > 1 && filepath.Base(p.Argv[0]) == "agy" && p.Argv[1] == "acp" {
				return true
			}
		}
		return false
	})
	// Exercise the exclusion even when herdr supplies an agy candidate.
	f.builder.Report(t, "agy", "idle")
	rpc := func(id int, method string, params any) json.RawMessage {
		t.Helper()
		msg := mustJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		v2Text(t, f.builder, msg)
		v2Keys(t, f.builder, "Enter")
		var result json.RawMessage
		realWait(t, method, func() bool {
			for _, row := range v2Lines(acpLog) {
				var response struct {
					ID     int
					Result json.RawMessage
					Error  json.RawMessage
				}
				if json.Unmarshal(row, &response) == nil && response.ID == id {
					if response.Error != nil {
						t.Fatalf("%s: %s", method, response.Error)
					}
					result = response.Result
					return true
				}
			}
			return false
		})
		return result
	}
	rpc(1, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	var session struct{ SessionID string }
	raw := rpc(2, "session/new", map[string]any{"cwd": f.project, "mcpServers": []any{}})
	if err := json.Unmarshal(raw, &session); err != nil || session.SessionID == "" {
		t.Fatalf("ACP session: %s (%v)", raw, err)
	}
	rpc(3, "session/prompt", map[string]any{"sessionId": session.SessionID, "prompt": []any{map[string]string{"type": "text", "text": "Test the ACP fixture identity"}}})
	if !agyToolResultHas(f.agyFixture, "not_an_agent") {
		t.Fatal("ACP shell peer was not refused")
	}
}

func TestRealAgyY8Compaction(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	var launcher string
	f := newAgyChannel(t, func(index int, _ agyRequest) agyReply {
		if index == 3 {
			return agyCommand("exec "+launcher+" msg inbox", 5000)
		}
		text := agyReplyText
		if index != 0 {
			text = fmt.Sprintf("Compaction response %d.", index)
		}
		reply := agyText(text)
		if index == 5 {
			reply.input = 1_010_000
		}
		return reply
	})
	launcher = f.launcher
	f.integration(t, "install", "--agy")
	f.extraHooks(t, "SessionStart", "PreInvocation", "PostInvocation", "Stop")
	planner := f.sender(t, f.launcher+" msg send --to "+f.builderAddress()+" 'unread through compaction'")
	pid := f.open(t, planner, "--dangerously-skip-permissions")
	f.seed(t, pid)
	f.queue(t, planner)
	// The unread set first rings in the manual compaction turn's predecessor.
	f.prompt(t, "Ring before manual compaction")
	f.waitRequests(t, 2)
	f.screen(t, "before-manual", "Compaction response 1.")
	waitAgyStops(t, pid, 2)
	f.submit(t, "/compact")
	f.screen(t, "compacted", "Conversation compacted")
	waitAgyStops(t, pid, 3)
	if agyHookCount("PreInvocation", "output", pid) != 1 || agyHookCount("Stop", "output", pid) != 0 {
		t.Fatalf("/compact rang an unread set:\n%s", hookTrace())
	}
	f.prompt(t, "Ring after manual compaction")
	// The summarization call itself consumes a response slot.
	reqs := f.waitRequests(t, 5)
	f.screen(t, "after-manual", "Compaction response 4.")
	if agyDoorbells(reqs[3]) != 1 || agyHookCount("PreInvocation", "output", pid) != 2 || agyHookCount("SessionStart", "output", pid) != 1 ||
		!agyToolResultHas(f.agyFixture, "unread through compaction") {
		t.Fatalf("next turn did not re-ring after /compact:\n%s", hookTrace())
	}
	// Use a separate forced-usage turn so the automatic summary starts from
	// ordinary model history following the manual compaction.
	f.prompt(t, "Create a high-usage turn")
	f.waitRequests(t, 6)
	f.screen(t, "high-usage", "Compaction response 5.")
	f.prompt(t, "Force automatic compaction")
	reqs = f.waitRequests(t, 8)
	f.screen(t, "after-auto", "Compaction response 7.")
	if !strings.Contains(mustJSON(reqs[6].Body.Contents), "Write a continuation summary") ||
		!strings.Contains(mustJSON(reqs[7].Body.Contents), "CONTEXT_SUMMARY") ||
		!strings.Contains(mustJSON(reqs[7].Body.Contents), "Compaction response 6.") {
		t.Fatal("automatic compaction summary was not carried forward")
	}
	f.prompt(t, "Measure the next invocation")
	f.waitRequests(t, 9)
	f.screen(t, "next", "Compaction response 8.")
	for _, call := range agyCalls(f.hookLog, "") {
		if call.Argv[3] == "PreInvocation" || call.Argv[3] == "PostInvocation" {
			t.Logf("compaction invocation: %s", call.Input)
		}
	}
}

func TestRealAgyY9Installer(t *testing.T) {
	if !agyScenario(t) {
		return
	}
	f := newAgyChannel(t, nil)
	const foreign = `{"foreign":{"PreInvocation":[{"command":"true","timeout":3}]}}`
	original := append([]byte{0xef, 0xbb, 0xbf}, []byte(foreign+"\n")...)
	write(t, f.hooksPath, original, 0600)
	planner := f.sender(t, f.launcher+" msg send --to "+f.builderAddress()+" 'read after install'")
	pid := f.open(t, planner)
	f.prompt(t, "Start before the installation")
	f.waitRequests(t, 1)
	f.screen(t, "first", agyReplyText)
	f.integration(t, "install", "--agy")
	status := f.integration(t, "status", "--agy")
	if !strings.Contains(status, f.hooksPath+": current") || !strings.Contains(status, "agy: 1.5.13") {
		t.Fatal(status)
	}
	data, err := os.ReadFile(f.hooksPath)
	if err != nil || !json.Valid(data) || !bytes.Contains(data, []byte(`"foreign"`)) {
		t.Fatalf("merged hooks: %s (%v)", data, err)
	}
	f.queue(t, planner)
	f.prompt(t, "Deliver using the installed hook")
	reqs := f.waitRequests(t, 2)
	if agyDoorbells(reqs[1]) != 1 || agyHookCount("PreInvocation", "output", pid) != 1 ||
		agyHookCount("SessionStart", "output", pid) != 0 {
		t.Fatalf("running agy did not activate the hooks at its next turn:\n%s", hookTrace())
	}
	f.integration(t, "uninstall", "--agy")
	data, err = os.ReadFile(f.hooksPath)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("uninstall did not restore the original: %s (%v)", data, err)
	}
	if _, err := os.Stat(f.launcher); err != nil {
		t.Fatal("Claude still uses the shared launcher:", err)
	}
}
