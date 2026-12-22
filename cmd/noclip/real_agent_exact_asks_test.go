package main

import (
	"bufio"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
)

const exactOrigin = "http://127.0.0.1:4260"
const exactPrompt = "Run the approval fixture"
const exactSentinel = "approved-by-fixture"

func TestRealExactAsks(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(*testing.T)
	}{
		{"A1/exact-preview", exactObserveClaude},
		{"A1/repeated-observation", exactObserveClaudeTwice},
		{"A2/default-terminal-edit", func(t *testing.T) { exactDefaultHoldClaude(t, "Edit") }},
		{"A2/default-terminal-write", func(t *testing.T) { exactDefaultHoldClaude(t, "Write") }},
		{"A2/default-terminal-slow-bash", func(t *testing.T) { exactDefaultHoldClaude(t, "Bash") }},
		{"A2/default-terminal-no", func(t *testing.T) { exactDefaultHoldClaude(t, "No") }},
		{"A2/terminal-no-then-phone-allow", func(t *testing.T) { exactLateClaude(t, "No", "allow") }},
		{"A2/terminal-yes-then-phone-deny", func(t *testing.T) { exactLateClaude(t, "Yes", "deny") }},
		{"A2/subagent-phone-deny", func(t *testing.T) { exactSubagentClaude(t, "deny") }},
		{"A2/subagent-phone-allow", func(t *testing.T) { exactSubagentClaude(t, "allow") }},
		{"A2/phone-allow-then-stopped", exactStoppedClaude},
		{"A2/phone-deny-then-next-command", exactNextClaude},
		{"A2/wrapped-approval-phone", exactWrappedClaudeApproval},
		{"A2/keepalive-and-allow", func(t *testing.T) { exactHoldClaude(t, "keepalive") }},
		{"A2/deny-and-competing-device", func(t *testing.T) { exactHoldClaude(t, "deny") }},
		{"A2/device-release", func(t *testing.T) { exactHoldClaude(t, "device") }},
		{"A2/admin-release", func(t *testing.T) { exactHoldClaude(t, "admin") }},
		{"A2/timeout", func(t *testing.T) { exactHoldClaude(t, "timeout") }},
		{"A2/hub-killed", func(t *testing.T) { exactHoldClaude(t, "killed") }},
		{"A2/agent-exit-and-terminal-reuse", exactReuseAfterExit},
		{"A3/device-first", func(t *testing.T) { exactQuestionScenario(t, "device") }},
		{"A3/terminal-first", func(t *testing.T) { exactQuestionScenario(t, "terminal") }},
		{"A3/terminal-before-status", func(t *testing.T) { exactQuestionScenario(t, "early") }},
		{"A3/hook-timeout", func(t *testing.T) { exactQuestionScenario(t, "hook-timeout") }},
		{"A6", exactHubStopped},
		{"A7", exactTwoPushes},
	}
	for _, tool := range []struct{ name, wire string }{{"edit", "Edit"}, {"write", "Write"}, {"webfetch", "WebFetch"}, {"mcp", "mcp__fixture__fixture"}} {
		for _, hold := range []bool{false, true} {
			mode := "observe"
			if hold {
				mode = "hold"
			}
			scenarios = append(scenarios, struct {
				name string
				run  func(*testing.T)
			}{"A5/" + tool.name + "_" + mode, func(t *testing.T) { exactOther(t, tool.wire, hold) }})
		}
	}
	for _, tool := range []string{"exec", "patch"} {
		for _, hold := range []bool{false, true} {
			for _, answer := range []string{"allow", "deny"} {
				mode := "observe"
				if hold {
					mode = "hold"
				}
				scenarios = append(scenarios, struct {
					name string
					run  func(*testing.T)
				}{"A4/" + tool + "/" + mode + "/" + answer, func(t *testing.T) { exactCodex(t, tool, answer, hold) }})
			}
		}
	}
	slots := make(chan struct{}, 3)
	for _, group := range []string{"A1", "A2", "A3", "A4", "A5", "A6", "A7"} {
		t.Run(group, func(t *testing.T) {
			if os.Getenv("NOCLIP_REALAGENT_INSIDE") != "1" {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
			}
			for _, scenario := range scenarios {
				name, test, nested := strings.Cut(scenario.name, "/")
				if name != group {
					continue
				}
				run := func(t *testing.T) {
					agent := "claude"
					if name == "A4" {
						agent = "both"
					}
					if realAgentNamespace(t, agent) {
						return
					}
					start := time.Now()
					t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
					scenario.run(t)
				}
				if nested {
					t.Run(strings.ReplaceAll(test, "/", "_"), run)
				} else {
					run(t)
				}
			}
		})
	}
}

func approvalFixture(t *testing.T, opts string) *channelFixture {
	t.Helper()
	f := newChannelFixtureIn(t, false, "/home")
	cfg, err := os.ReadFile(f.conf)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.conf, []byte(fmt.Sprintf("public_url = %q\n%s\n%s", exactOrigin, cfg, opts)), 0600)
	return f
}

func approvalPhone(t *testing.T, f *channelFixture) *phone {
	t.Helper()
	info, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "doctor"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := admin.Call(t.Context(), f.adminSocket, admin.Request{Method: "pair"})
	if err != nil {
		t.Fatal(err)
	}
	var d struct{ Listen string }
	var p struct{ Code string }
	_ = json.Unmarshal(info, &d)
	_ = json.Unmarshal(pair, &p)
	return connectPhone(t, "http://"+d.Listen, exactOrigin, p.Code, http.DefaultClient, nil)
}

func approvalActor(t *testing.T, f *channelFixture, stub http.Handler, hold bool, flags ...string) *phone {
	t.Helper()
	p := startApprovalActor(t, f, stub, flags...)
	setApprovalHold(t, f, p, f.planner, hold)
	return p
}

func startApprovalActor(t *testing.T, f *channelFixture, stub http.Handler, flags ...string) *phone {
	t.Helper()
	f.startHub(t, false)
	if len(flags) == 0 {
		flags = []string{"--permission-mode", "default"}
	}
	f.launch(t, "planner", stub, flags...)
	p := approvalPhone(t, f)
	p.until(t, func() bool { return p.agents["local/"+f.planner.Terminal].Kind == "claude" })
	return p
}

func setApprovalHold(t *testing.T, f *channelFixture, p *phone, m *testherdr.Machine, hold bool) {
	t.Helper()
	db, err := sql.Open("sqlite", f.state+"/hub.db?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	realWait(t, "attributed approval settings session", func() bool {
		var count int
		return db.QueryRow("SELECT COUNT(*) FROM channel_sessions WHERE principal=?", "agent:local/"+m.Terminal).Scan(&count) == nil && count == 1
	})
	p.until(t, func() bool {
		return !p.agents["local/"+m.Terminal].Approvals.ProcessUnavailable
	})
	p.send(t, map[string]any{"t": "approvals.set", "m": "local", "term": m.Terminal, "hold": hold})
	p.until(t, func() bool {
		approval := p.agents["local/"+m.Terminal].Approvals
		return approval.Overridden && approval.Hold == hold
	})
}

func waitApprovalAsk(t *testing.T, p *phone, m *testherdr.Machine, valid func(*hub.Dialog) bool) *hub.Dialog {
	t.Helper()
	p.until(t, func() bool {
		a := p.agents["local/"+m.Terminal]
		return a.Status == "blocked" && a.Ask != nil && valid(a.Ask)
	})
	return p.agents["local/"+m.Terminal].Ask
}

func sendApproval(t *testing.T, p *phone, m *testherdr.Machine, ask *hub.Dialog, rid string, payload map[string]any) map[string]json.RawMessage {
	t.Helper()
	aim := map[string]any{"dialog": ask.ID}
	if ask.InputSHA != "" {
		aim["inputSha"] = ask.InputSHA
	}
	if ask.Hold == nil {
		aim["hash"] = ask.Hash
	}
	p.send(t, map[string]any{"t": "send", "rid": rid, "m": "local", "term": m.Terminal, "kind": "ask", "aim": aim, "payload": payload})
	p.until(t, func() bool { return value[string](p.sends[rid], "state") == "done" })
	result := p.sends[rid]
	return result
}

func submitApproval(t *testing.T, p *phone, m *testherdr.Machine, ask *hub.Dialog, rid string, payload map[string]any, outcome, reason string) map[string]json.RawMessage {
	t.Helper()
	result := sendApproval(t, p, m, ask, rid, payload)
	if value[string](result, "outcome") != outcome || value[string](result, "reason") != reason {
		t.Fatalf("send outcome=%s reason=%s, want %s/%s", value[string](result, "outcome"), value[string](result, "reason"), outcome, reason)
	}
	return result
}

func assertApprovalKeys(t *testing.T, f *channelFixture) func(...string) {
	t.Helper()
	var mu sync.Mutex
	var sent []string
	f.expectedInputs = 1
	f.observeKeys = func(keys []string) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, keys...)
	}
	return func(want ...string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(sent, want) {
			t.Fatalf("approval keys=%v, want %v", sent, want)
		}
	}
}

func bashApprovalDialog(t *testing.T, m *testherdr.Machine) {
	t.Helper()
	realWait(t, "normal Claude permission dialog", func() bool {
		return strings.Contains(realScreen(m), "Do you want to proceed?")
	})
}

func exactObserveClaude(t *testing.T) {
	const command = "printf approved-by-fixture > approval.marker\ncat approval.marker\n# line 3\n# line 4\n# line 5\n# line 6\n# line 7\n# line 8\n# line 9\n# line 10\n# line 11\n# line 12"
	f := approvalFixture(t, "")
	keys := assertApprovalKeys(t, f)
	stub := newScenarioStub(t, bashReply("toolu_exact", command), textReply("Approval completed."))
	p := approvalActor(t, f, stub, false)
	realPrompt(t, f.planner, exactPrompt)
	bashApprovalDialog(t, f.planner)
	f.planner.Report(t, "claude", "blocked")
	ask := waitApprovalAsk(t, p, f.planner, func(d *hub.Dialog) bool { return d.Source == "hook" })
	if ask.Hold != nil || ask.Tool.Name != "Bash" || !strings.HasPrefix(ask.ID, "dlg_") || strings.HasPrefix(ask.Hash, "h") ||
		approvalInputString(ask, "command") != command {
		t.Fatal("matched approval does not carry the exact 12-line input and screen identity")
	}
	// A ready menu lets the pinned CLI register its shortcuts after rendering.
	time.Sleep(750 * time.Millisecond)
	result := sendApproval(t, p, f.planner, ask, "observed-allow", map[string]any{"option": "allow"})
	keys("1")
	if outcome := value[string](result, "outcome"); outcome != "delivered" {
		exactKeys(t, f.planner, "1")
		executed := realAwait(500*time.Millisecond, func() bool { return len(stub.results()["toolu_exact"]) > 0 })
		t.Logf("desk numeric shortcut executed the command=%t", executed)
		if !executed {
			exactKeys(t, f.planner, "Enter")
			executed = realAwait(time.Second, func() bool { return len(stub.results()["toolu_exact"]) > 0 })
			t.Logf("desk Enter executed the command=%t", executed)
		}
		t.Fatalf("observed approval outcome=%s", outcome)
	}
	realWait(t, "tool executed", func() bool { return strings.Contains(string(stub.results()["toolu_exact"]), exactSentinel) })
}

// Exercise the live conflict path with two genuine observe hooks.
func exactObserveClaudeTwice(t *testing.T) {
	f := approvalFixture(t, "")
	settingsPath := f.config + "/settings.json"
	data, err := os.ReadFile(settingsPath)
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
	groups := hooks["PermissionRequest"]
	if len(groups) != 1 || len(groups[0].Hooks) != 1 {
		t.Fatal("expected one installed permission hook")
	}
	original := groups[0].Hooks[0]
	duplicate := f.launcher + "-duplicate"
	if err := os.Symlink(f.launcher, duplicate); err != nil {
		t.Fatal(err)
	}
	groups[0].Hooks = append(groups[0].Hooks, map[string]any{
		"type": original["type"], "command": duplicate, "args": original["args"], "timeout": original["timeout"],
	})
	settings["hooks"], _ = json.Marshal(hooks)
	write(t, settingsPath, []byte(mustJSON(settings)), 0600)

	keys := assertApprovalKeys(t, f)
	stub := newScenarioStub(t, bashReply("toolu_duplicate", "printf "+exactSentinel+" > approval.marker && cat approval.marker"), textReply("Completed."))
	p := approvalActor(t, f, stub, false)
	realPrompt(t, f.planner, exactPrompt)
	bashApprovalDialog(t, f.planner)
	f.planner.Report(t, "claude", "blocked")
	realWait(t, "two observed hooks and metadata conflict", func() bool {
		body, _ := os.ReadFile(f.log.Name())
		return strings.Count(hookTrace(), "PermissionRequest observe ") == 2 && strings.Contains(string(body), "exact_conflict")
	})
	ask := waitApprovalAsk(t, p, f.planner, func(d *hub.Dialog) bool { return d.Source == "screen" })
	if ask.InputSHA != "" || ask.Tool != nil || len(ask.Input) != 0 || len(ask.Options) == 0 || ask.Options[0].N != "1" {
		t.Fatalf("conflict retained hook content: %+v", ask)
	}
	time.Sleep(750 * time.Millisecond)
	p.send(t, map[string]any{"t": "send", "rid": "screen-allow", "m": "local", "term": f.planner.Terminal, "kind": "ask",
		"aim": map[string]any{"dialog": ask.ID, "hash": ask.Hash}, "payload": map[string]any{"option": "1"}})
	p.until(t, func() bool { return value[string](p.sends["screen-allow"], "state") == "done" })
	keys("1")
	realWait(t, "the displayed command ran", func() bool { return strings.Contains(string(stub.results()["toolu_duplicate"]), exactSentinel) })
}

func exactDefaultHoldClaude(t *testing.T, tool string) {
	f := approvalFixture(t, "[delays]\nneeds_you_s = 3\n")
	m := f.planner
	const id = "toolu_default_hold"
	first := bashReply(id, "printf "+exactSentinel+" > approval.marker && cat approval.marker")
	wantResult := exactSentinel
	switch tool {
	case "Edit":
		first = scenarioReply{blocks: []map[string]any{toolBlock(id, tool, map[string]string{
			"file_path": "README.txt", "old_string": "Isolated channel fixture.", "new_string": "Edited by terminal approval.",
		})}}
		wantResult = "updated successfully"
	case "Write":
		first = scenarioReply{blocks: []map[string]any{toolBlock(id, tool, map[string]string{
			"file_path": "terminal.txt", "content": exactSentinel,
		})}}
		wantResult = "File created successfully"
	case "Bash":
		first = bashReply(id, "touch approval.started; sleep 20; printf "+exactSentinel+" > approval.marker && cat approval.marker")
	}
	replies := []scenarioReply{first}
	if tool == "Bash" {
		replies = append(replies, bashReply("toolu_later_hold", "printf later-approval > later.marker"))
	}
	stub := newScenarioStub(t, append(replies, textReply("Approval completed."))...)
	p := startApprovalActor(t, f, stub)
	realPrompt(t, m, exactPrompt)
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil })
	if approval := p.agents["local/"+m.Terminal].Approvals; !approval.Hold || !approval.DefaultHold || approval.Overridden {
		t.Fatalf("tool did not inherit the Claude default: %+v", approval)
	}
	if remaining := time.Until(time.UnixMilli(ask.Hold.Until)); remaining < 9*time.Minute {
		t.Fatalf("default hold should have the ten-minute deadline, got %s remaining", remaining)
	}
	realWait(t, "Claude Yes option", func() bool { return strings.Contains(realScreen(m), "❯ 1. Yes") })
	agentKey := "local/" + m.Terminal
	seq := p.agents[agentKey].StateSeq
	m.Report(t, "claude", "blocked")
	p.until(t, func() bool { return p.agents[agentKey].StateSeq != seq })
	time.Sleep(200 * time.Millisecond)
	noOption := regexp.MustCompile(`❯ [1-9]\. No\b`)
	if tool == "No" {
		exactKeys(t, m, "Up")
		realWait(t, "Claude No option", func() bool {
			return noOption.MatchString(realScreen(m))
		})
	}
	if hookOutcome("release") || len(stub.results()[id]) != 0 {
		t.Fatal("the hold ended before the terminal answer")
	}
	pressed := time.Now()
	exactKeys(t, m, "Enter")
	var racingOption string
	if tool == "Bash" {
		realWait(t, "slow tool has started", func() bool {
			_, err := os.Stat(m.Home + "/planner/approval.started")
			return err == nil
		})
		racingOption = "deny"
	} else if tool == "No" {
		realWait(t, "Claude has accepted No", func() bool { return !noOption.MatchString(realScreen(m)) })
		racingOption = "allow"
	}
	checkNoPhone := func(result map[string]json.RawMessage) {
		t.Helper()
		var detail struct{ By string }
		if raw := result["detail"]; len(raw) != 0 {
			if err := json.Unmarshal(raw, &detail); err != nil {
				t.Fatal(err)
			}
		}
		if detail.By != "" {
			t.Fatalf("terminal answer attributed to the refused phone: %+v", result)
		}
	}
	unknown := false
	if racingOption != "" {
		result := sendApproval(t, p, m, ask, "race-held-card", map[string]any{"option": racingOption})
		outcome, reason := value[string](result, "outcome"), value[string](result, "reason")
		// On a loaded machine the screen check can run out of time. The hub
		// then can't tell while the command runs, and must not say that the
		// deny was used.
		unknown = tool == "Bash" && outcome == "unknown"
		if a := p.agents["local/"+m.Terminal]; unknown && a.Answered != nil && !a.Answered.Elsewhere {
			t.Fatalf("an unconfirmed deny has a receipt: %+v", a.Answered)
		}
		if !unknown && (outcome != "refused" || reason != "dialog_gone") {
			t.Fatalf("send outcome=%s reason=%s, want refused/dialog_gone", outcome, reason)
		}
		checkNoPhone(result)
	}
	if !unknown {
		p.until(t, func() bool {
			a := p.agents["local/"+m.Terminal]
			return a.Ask == nil && a.Answered != nil && a.Answered.Dialog == ask.ID && a.Answered.Elsewhere
		})
		if tool != "No" && !realAwait(time.Until(pressed.Add(2*time.Second)), func() bool { return hookOutcome("release") }) {
			t.Fatal("the held hook was not released within two seconds of the terminal answer")
		}
		if elapsed := time.Since(pressed); elapsed > 2*time.Second {
			t.Fatalf("the card did not close promptly after the terminal answer: %s", elapsed)
		}
		t.Logf("terminal answer closed the card in %s", time.Since(pressed))
		checkNoPhone(submitApproval(t, p, m, ask, "stale-held-card", map[string]any{"option": "allow"}, "refused", "dialog_gone"))
	} else {
		// An unknown card stays until herdr stops reporting a block.
		m.Report(t, "claude", "working")
	}

	// Keep herdr blocked through the explicit screen check and periodic
	// reads, across the notification delay.
	time.Sleep(4250 * time.Millisecond)
	p.send(t, map[string]any{"t": "ping"})
	p.until(t, func() bool { return p.last["pong"] != nil })
	if a := p.agents[agentKey]; a.Ask != nil || a.Status != "working" {
		t.Errorf("terminal answer left the agent %s with card %+v", a.Status, a.Ask)
	}
	db, err := sql.Open("sqlite", f.state+"/hub.db?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reopened, notices int
	if err := db.QueryRow(`SELECT count(*) FROM asks WHERE machine='local' AND terminal=? AND opened_at>=? AND id<>?`,
		m.Terminal, pressed.UnixMilli(), ask.ID).Scan(&reopened); err != nil || reopened != 0 {
		t.Errorf("terminal answer reopened %d approval cards: %v", reopened, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notifications
		WHERE machine='local' AND terminal=? AND kind='needs_you' AND decided_at>=?`,
		m.Terminal, pressed.UnixMilli()).Scan(&notices); err != nil || notices != 0 && !unknown {
		t.Errorf("terminal answer left %d needs_you notifications: %v", notices, err)
	}
	if tool == "No" {
		if _, err := os.Stat(m.Home + "/planner/approval.marker"); !os.IsNotExist(err) {
			t.Fatalf("the refused command ran: %v", err)
		}
		return
	}
	if tool == "Bash" {
		if len(stub.results()[id]) != 0 {
			t.Fatal("the slow command should still be running after the card closes")
		}
	}
	if !realAwait(25*time.Second, func() bool { return strings.Contains(string(stub.results()[id]), wantResult) }) {
		t.Fatal("the tool did not run to completion")
	}
	if tool == "Bash" {
		later := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.ID != ask.ID && d.Hold != nil })
		if later.Tool == nil || later.Tool.Name != "Bash" || approvalInputString(later, "command") != "printf later-approval > later.marker" {
			t.Fatalf("later approval bound to the wrong tool: %+v", later)
		}
		if err := db.QueryRow(`SELECT count(*) FROM notifications
			WHERE machine='local' AND terminal=? AND kind='needs_you' AND decided_at>=? AND decided_at<?`,
			m.Terminal, ask.OpenedAt, later.OpenedAt).Scan(&notices); err != nil || notices != 0 && !unknown {
			t.Fatalf("the old card left a needs_you notification: count=%d err=%v", notices, err)
		}
	}
}

func exactWrappedClaudeApproval(t *testing.T) {
	f := approvalFixture(t, "")
	m := f.planner
	content := strings.Repeat("wrapped fixture ", 18) + "end"
	command := "printf '" + content + "' > approval.marker"
	stub := newScenarioStub(t, bashReply("toolu_wrapped_hold", command), textReply("Wrapped approval completed."))
	p := startApprovalActor(t, f, stub)
	realPrompt(t, m, exactPrompt)
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil })
	realWait(t, "Claude menu with a wrapped Bash command", func() bool {
		view := realScreen(m)
		return strings.Contains(view, "❯ 1. Yes") && strings.Contains(view, "wrapped fixture") &&
			strings.Contains(view, "end' > approval.marker") && !strings.Contains(view, command)
	})
	submitApproval(t, p, m, ask, "allow-wrapped-command", map[string]any{"option": "allow"}, "delivered", "")
	realWait(t, "the approved command writes its marker", func() bool {
		data, err := os.ReadFile(m.Home + "/planner/approval.marker")
		return err == nil && string(data) == content
	})
	lastReply(t, m, "Wrapped approval completed.")
}

func exactHoldClaude(t *testing.T, mode string) {
	opts := ""
	if mode == "timeout" {
		opts = "[approvals]\nhold_s = 5\n"
	}
	f := approvalFixture(t, opts)
	m := f.planner
	stub := newScenarioStub(t, bashReply("toolu_hold", "printf "+exactSentinel+" > approval.marker && cat approval.marker"), textReply("Approval completed."))
	p := approvalActor(t, f, stub, true)
	var second *phone
	if mode == "deny" {
		second = approvalPhone(t, f)
	}
	realPrompt(t, m, exactPrompt)
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil })
	switch mode {
	case "keepalive":
		timer := time.NewTimer(11 * time.Second)
		<-timer.C
		submitApproval(t, p, m, ask, "held-approved", map[string]any{"option": "allow"}, "delivered", "")
		realWait(t, "tool executed", func() bool { return strings.Contains(string(stub.results()["toolu_hold"]), exactSentinel) })
	case "deny":
		stale := *ask
		stale.InputSHA = strings.Repeat("0", 64)
		submitApproval(t, p, m, &stale, "stale-binding", map[string]any{"option": "allow"}, "refused", "dialog_changed")
		const reason = "Please use the local fixture database instead."
		submitApproval(t, p, m, ask, "held-denied", map[string]any{"option": "deny", "reason": reason}, "delivered", "")
		result := submitApproval(t, second, m, ask, "competing-device", map[string]any{"option": "allow"}, "refused", "dialog_gone")
		if value[string](value[map[string]json.RawMessage](result, "detail"), "by") == "" {
			t.Fatal("second device did not receive the winning device name")
		}
		realWait(t, "denial reason in tool result", func() bool { return approvalRejected(stub, "toolu_hold", reason) })
		db, err := sql.Open("sqlite", f.state+"/hub.db?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var cleared bool
		var keys []byte
		if err := db.QueryRow("SELECT text IS NULL,keys FROM sends WHERE rid='held-denied'").Scan(&cleared, &keys); err != nil || !cleared || strings.Contains(string(keys), reason) {
			t.Fatalf("denial text not wiped: %v", err)
		}
	case "killed":
		start := time.Now()
		f.stopHub(t, true)
		if !realAwait(20*time.Second-time.Since(start), func() bool {
			return strings.Contains(realScreen(m), "Do you want to proceed?") && hookOutcome("release", "hub_unreachable", "error")
		}) {
			t.Fatal("hub loss did not release the approval within 20 seconds")
		}
	default:
		if mode == "device" {
			p.send(t, map[string]any{"t": "ask.release", "dialog": ask.ID})
			p.until(t, func() bool { return p.last["ok"] != nil && value[string](p.last["ok"], "re") == strconv.Itoa(p.id) })
		}
		if mode == "admin" {
			cmd := exec.CommandContext(t.Context(), "/opt/noclip", "--admin", f.adminSocket, "approvals", "release", m.Terminal)
			cmd.Env = f.env
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), `"released":1`) {
				t.Fatalf("admin release: %v", err)
			}
		}
		bashApprovalDialog(t, m)
		m.Report(t, "claude", "blocked")
		fallback := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "screen" && d.Prev == ask.ID && d.State == "fallback" })
		if fallback.ID == ask.ID {
			t.Fatal("fallback reused the held id")
		}
		submitApproval(t, p, m, ask, "after-release", map[string]any{"option": "allow"}, "refused", "dialog_changed")
		realWait(t, "hook released silently", func() bool { return hookOutcome("release") })
	}
}

func exactReuseAfterExit(t *testing.T) {
	f := approvalFixture(t, "")
	m := f.planner
	stub := newScenarioStub(t, bashReply("toolu_exit", "printf first > first.marker && cat first.marker"), textReply("Completed."))
	p := approvalActor(t, f, stub, false)
	realPrompt(t, m, exactPrompt)
	bashApprovalDialog(t, m)
	m.Report(t, "claude", "blocked")
	first := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold == nil })
	if err := syscall.Kill(agentPID(t, m), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	p.until(t, func() bool { _, exists := p.agents["local/"+m.Terminal]; return !exists })

	replacement := newScenarioStub(t, bashReply("toolu_reuse", "printf replacement > replacement.marker && cat replacement.marker"), textReply("Completed."))
	f.launchIn(t, m, "replacement", m.Home+"/planner", replacement, "--permission-mode", "default")
	m.Report(t, "claude", "idle")
	p.until(t, func() bool {
		a := p.agents["local/"+m.Terminal]
		return a.Kind == "claude" && a.Status == "idle" && a.Ask == nil && a.Approvals.Hold && !a.Approvals.Overridden
	})
	realPrompt(t, m, exactPrompt)
	bashApprovalDialog(t, m)
	m.Report(t, "claude", "blocked")
	waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool {
		return d.ID != first.ID && d.Source == "hook" && d.Hold != nil
	})
}

func hookOutcome(want ...string) bool {
	body, _ := os.ReadFile("/evidence/hooks.log")
	for _, text := range strings.Split(string(body), "\n") {
		fields := strings.Fields(text)
		if len(fields) >= 3 && fields[0] == "PermissionRequest" && slices.Contains(want, fields[1]) {
			return true
		}
	}
	return false
}

func exactQuestionScenario(t *testing.T, mode string) {
	options := []map[string]string{{"label": "Blue", "description": "First option"}, {"label": "Green", "description": "Second option"}}
	if mode != "hook-timeout" {
		options[0]["preview"], options[1]["preview"] = "Blue preview", "Green preview"
	}
	questions := []map[string]any{{"question": "Which fixture color?", "header": "Color", "multiSelect": mode == "device", "options": options}}
	if mode == "device" {
		questions = append(questions, map[string]any{"question": "What is the fixture name?", "header": "Name", "multiSelect": false, "options": options})
	}
	f := approvalFixture(t, "")
	f.withholdBlockedStatus.Store(mode == "early")
	if mode == "hook-timeout" {
		f.expectedInputs = 1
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
		groups := hooks["PermissionRequest"]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 || groups[0].Hooks[0]["timeout"] != float64(3600) {
			t.Fatal("expected the installed one-hour question hook")
		}
		groups[0].Hooks[0]["timeout"] = 5
		settings["hooks"], _ = json.Marshal(hooks)
		write(t, path, []byte(mustJSON(settings)), 0600)
	}
	m := f.planner
	stub := newScenarioStub(t, scenarioReply{blocks: []map[string]any{toolBlock("toolu_question", "AskUserQuestion", map[string]any{"questions": questions})}}, textReply("Question completed."))
	p := approvalActor(t, f, stub, false)
	realPrompt(t, m, "Ask a fixture question")
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil && d.Kind == "question" })
	if mode == "device" {
		if len(ask.Questions) != 2 || !ask.Questions[0].MultiSelect || ask.Questions[0].Options[0].Preview != "" {
			t.Fatal("question preview or shape in the agent snapshot is wrong")
		}
		p.send(t, map[string]any{"t": "ask.fetch", "dialog": ask.ID})
		p.until(t, func() bool { return p.last["ask.detail"] != nil })
		detail := value[[]agentwire.Question](p.last["ask.detail"], "questions")
		if len(detail) != 2 || detail[0].Options[0].Preview != "Blue preview" {
			t.Fatal("question detail is missing previews")
		}
		submitApproval(t, p, m, ask, "question-answer", map[string]any{"answers": []agentwire.Answer{{Q: 0, Picks: []int{0, 1}}, {Q: 1, Picks: []int{}, Text: "Ultraviolet"}}}, "delivered", "")
		realWait(t, "question results", func() bool {
			result := string(stub.results()["toolu_question"])
			return strings.Contains(result, "Blue, Green") && strings.Contains(result, "Ultraviolet")
		})
		p.until(t, func() bool {
			a := p.agents["local/"+m.Terminal]
			return a.Answered != nil || a.Ask != nil && a.Ask.State == "unknown"
		})
		agent := p.agents["local/"+m.Terminal]
		answerCount := transcriptAnswerCount(t, m, agent, "toolu_question")
		if answerCount == 0 {
			if agent.Answered != nil || agent.Ask.State != "unknown" {
				t.Fatal("question without transcript answer evidence did not stay unknown")
			}
		} else if agent.Answered == nil || agent.Answered.Elsewhere != (answerCount != 2) {
			t.Fatalf("question receipt disagrees with transcript answer evidence: opened call=%q, answers=%d, receipt=%+v", ask.CallID, answerCount, agent.Answered)
		}
		t.Logf("question transcript answer count=%d (open call=%q)", answerCount, ask.CallID)
		return
	}
	realWait(t, "terminal question", func() bool { return strings.Contains(realScreen(m), "Which fixture color?") })
	if mode == "hook-timeout" {
		m.Report(t, "claude", "blocked")
		d := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool {
			return d.Source == "screen" && d.State == "fallback" && d.Prev == ask.ID
		})
		if d.ID == ask.ID || d.Exact == "" || len(d.Options) == 0 || d.FallbackCause != "interrupted" || !strings.Contains(realScreen(m), "Which fixture color?") {
			t.Fatalf("timed-out hook did not leave a fresh screen question: %+v", d)
		}
		submitApproval(t, p, m, ask, "expired-hook", map[string]any{"answers": []agentwire.Answer{{Q: 0, Picks: []int{0}}}}, "refused", "dialog_changed")
		submitApproval(t, p, m, d, "screen-question", map[string]any{"option": d.Options[0].N}, "delivered", "")
		realWait(t, "screen answer result", func() bool { return strings.Contains(string(stub.results()["toolu_question"]), "Blue") })
		return
	}
	if mode == "terminal" {
		m.Report(t, "claude", "blocked")
		waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.ID == ask.ID && !strings.HasPrefix(d.Hash, "h") })
	}
	exactKeys(t, m, "Enter")
	time.Sleep(200 * time.Millisecond)
	if strings.Contains(realScreen(m), "Which fixture color?") {
		exactKeys(t, m, "Enter")
	}
	realWait(t, "terminal question result", func() bool { return strings.Contains(string(stub.results()["toolu_question"]), "Blue") })
	p.until(t, func() bool {
		a := p.agents["local/"+m.Terminal]
		return a.Answered != nil && a.Answered.Dialog == ask.ID && a.Answered.Elsewhere
	})
	realWait(t, "terminal question hook released", func() bool { return hookOutcome("release") })
	if mode == "early" {
		db, err := sql.Open("sqlite", f.state+"/hub.db?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var dialogHash string
		if err := db.QueryRow("SELECT dialog_hash FROM asks WHERE id=?", ask.ID).Scan(&dialogHash); err != nil ||
			dialogHash != "h"+ask.InputSHA[:31] {
			t.Fatalf("the early answer followed a screen merge: %v", err)
		}
	}
}

func transcriptAnswerCount(t *testing.T, m *testherdr.Machine, a hub.Agent, call string) int {
	t.Helper()
	if a.Conv == nil {
		t.Fatal("missing question transcript")
	}
	path, err := claude.Find(m.Home, strings.TrimPrefix(a.Conv.Key, "claude/"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	in := bufio.NewScanner(f)
	in.Buffer(make([]byte, 4096), 1<<20)
	for in.Scan() {
		record, err := transcript.Decode(in.Bytes())
		if err != nil {
			continue
		}
		for _, event := range claude.Parse(record, transcript.Context{}) {
			if event.Result != nil && event.Result.CallID == call {
				return len(event.Result.Answers)
			}
		}
	}
	t.Fatal("missing question result in the transcript")
	return 0
}

func exactKeys(t *testing.T, m *testherdr.Machine, keys ...string) {
	t.Helper()
	if err := m.Client.SendKeys(t.Context(), m.Pane, keys); err != nil {
		t.Fatal(err)
	}
}

// exactLateClaude answers at the terminal and at once on the phone, so the
// phone's decision often reaches the hook before the dialog leaves the screen.
func exactLateClaude(t *testing.T, terminal, phoneOption string) {
	f := approvalFixture(t, "")
	m := f.planner
	stub := newScenarioStub(t, bashReply("toolu_late", "touch approval.started; sleep 20"), textReply("Approval completed."))
	p := startApprovalActor(t, f, stub)
	realPrompt(t, m, exactPrompt)
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil })
	realWait(t, "Claude Yes option", func() bool { return strings.Contains(realScreen(m), "❯ 1. Yes") })
	time.Sleep(200 * time.Millisecond) // A key pressed sooner can be dropped.
	if terminal == "No" {
		exactKeys(t, m, "Up")
		realWait(t, "Claude No option", func() bool { return regexp.MustCompile(`❯ [1-9]\. No\b`).MatchString(realScreen(m)) })
	}
	exactKeys(t, m, "Enter")
	result := sendApproval(t, p, m, ask, "late-phone-answer", map[string]any{"option": phoneOption})
	outcome := value[string](result, "outcome")
	time.Sleep(time.Second)
	p.send(t, map[string]any{"t": "ping"})
	p.until(t, func() bool { return p.last["pong"] != nil })
	a := p.agents["local/"+m.Terminal]
	_, err := os.Stat(m.Home + "/planner/approval.started")
	ran := err == nil
	t.Logf("terminal %s, phone %s: outcome=%s ran=%t receipt=%+v", terminal, phoneOption, outcome, ran, a.Answered)
	// The keys can also lose the race, so the command shows which answer won.
	phoneWon := ran == (phoneOption == "allow")
	if phoneOption == "deny" && !phoneWon && outcome == "delivered" {
		t.Fatal("a deny was reported as delivered while the command runs")
	}
	if a.Answered == nil && outcome != "unknown" || a.Answered != nil && a.Answered.Elsewhere == phoneWon {
		t.Fatalf("the receipt names the wrong answer: phone won=%t, %+v", phoneWon, a.Answered)
	}
}

// exactAnswered waits until the phone's own answer is the agent's receipt.
func exactAnswered(t *testing.T, p *phone, m *testherdr.Machine, ask *hub.Dialog, label string) {
	t.Helper()
	p.until(t, func() bool {
		a := p.agents["local/"+m.Terminal]
		return a.Answered != nil && a.Answered.Dialog == ask.ID
	})
	if a := p.agents["local/"+m.Terminal].Answered; a.Elsewhere || a.Label != label {
		t.Fatalf("receipt %+v, want the phone's %s", a, label)
	}
}

// exactSubagentClaude answers a subagent's command, whose rows are in a
// transcript of their own.
func exactSubagentClaude(t *testing.T, option string) {
	f := approvalFixture(t, "")
	m := f.planner
	stub := channelStub(t, "subagent", func(r scenarioRequest, _ int) scenarioReply {
		all, _ := json.Marshal(r.Messages)
		last := string(r.Messages[len(r.Messages)-1].Content)
		switch {
		case strings.Contains(last, "toolu_sub"):
			return textReply("Subagent finished.")
		case strings.Contains(string(all), "toolu_agent"):
			return textReply("Main finished.")
		case strings.Contains(last, "SUBTASK"):
			return bashReply("toolu_sub", "touch approval.started; sleep 5")
		}
		return scenarioReply{blocks: []map[string]any{toolBlock("toolu_agent", "Agent", map[string]any{
			"description": "Do it", "prompt": "SUBTASK", "subagent_type": "general-purpose", "run_in_background": false,
		})}}
	})
	p := startApprovalActor(t, f, stub)
	realPrompt(t, m, exactPrompt)
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil })
	time.Sleep(500 * time.Millisecond)
	// The hub takes an allow at once, because nobody can answer a hidden dialog.
	if screen := realScreen(m); strings.Contains(screen, "1. Yes") {
		t.Fatalf("Claude shows a subagent's dialog while the hook waits:\n%s", screen)
	}
	start := time.Now()
	submitApproval(t, p, m, ask, "subagent-answer", map[string]any{"option": option}, "delivered", "")
	t.Logf("subagent %s took %s", option, time.Since(start))
	started := func() bool { _, err := os.Stat(m.Home + "/planner/approval.started"); return err == nil }
	if option == "deny" {
		exactAnswered(t, p, m, ask, "No")
		time.Sleep(time.Second)
		if started() {
			t.Fatal("the denied command ran")
		}
		lastReply(t, m, "Main finished.")
		return
	}
	exactAnswered(t, p, m, ask, "Yes")
	realWait(t, "the subagent's command", started)
	lastReply(t, m, "Main finished.")
}

// exactStoppedClaude stops a command that the phone allowed. That isn't an
// answer at the terminal.
func exactStoppedClaude(t *testing.T) {
	f := approvalFixture(t, "")
	m := f.planner
	stub := newScenarioStub(t, bashReply("toolu_stopped", "touch approval.started; sleep 20"), textReply("Approval completed."))
	p := startApprovalActor(t, f, stub)
	realPrompt(t, m, exactPrompt)
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil })
	bashApprovalDialog(t, m)
	submitApproval(t, p, m, ask, "allow-then-stop", map[string]any{"option": "allow"}, "delivered", "")
	realWait(t, "the command", func() bool { _, err := os.Stat(m.Home + "/planner/approval.started"); return err == nil })
	exactKeys(t, m, "Escape")
	realWait(t, "Claude to stop it", func() bool { return strings.Contains(realScreen(m), "Interrupted") })
	time.Sleep(time.Second) // A late result corrects a receipt within this time.
	p.send(t, map[string]any{"t": "ping"})
	p.until(t, func() bool { return p.last["pong"] != nil })
	exactAnswered(t, p, m, ask, "Yes")
}

// exactNextClaude denies the first of two commands in one message. The second
// asks at once, and the phone must get to hold it too.
func exactNextClaude(t *testing.T) {
	f := approvalFixture(t, "")
	m := f.planner
	both := bashReply("toolu_first", "touch first.started")
	both.blocks = append(both.blocks, bashReply("toolu_second", "touch second.started").blocks...)
	stub := newScenarioStub(t, both, textReply("Approval completed."))
	p := startApprovalActor(t, f, stub)
	realPrompt(t, m, exactPrompt)
	held := func(d *hub.Dialog) bool { return d.Source == "hook" && d.Hold != nil }
	first := waitApprovalAsk(t, p, m, held)
	bashApprovalDialog(t, m)
	submitApproval(t, p, m, first, "first-command", map[string]any{"option": "deny"}, "delivered", "")
	second := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.ID != first.ID && held(d) })
	submitApproval(t, p, m, second, "second-command", map[string]any{"option": "allow"}, "delivered", "")
	realWait(t, "the second command", func() bool { _, err := os.Stat(m.Home + "/planner/second.started"); return err == nil })
	if _, err := os.Stat(m.Home + "/planner/first.started"); err == nil {
		t.Fatal("the denied command ran")
	}
	lastReply(t, m, "Approval completed.")
}

// lastReply waits for the text of the last scripted reply. A scenario that ends
// sooner can cut Claude's request off, and the stub counts that as unexpected.
func lastReply(t *testing.T, m *testherdr.Machine, text string) {
	t.Helper()
	realWait(t, "Claude's last reply", func() bool { return strings.Contains(realScreen(m), text) })
}

func exactCodex(t *testing.T, tool, answer string, hold bool) {
	f := approvalFixture(t, "")
	m := f.builder
	script := "text(await tools.exec_command(" + mustJSON(map[string]string{
		"cmd": "printf " + exactSentinel, "sandbox_permissions": "require_escalated", "justification": "Print fixture sentinel",
	}) + "));"
	flags := "--no-daemon -a on-request -s workspace-write"
	dialog := "Would you like to run the following command?"
	if tool == "patch" {
		script = "text(await tools.apply_patch(" + mustJSON("*** Begin Patch\n*** Add File: approved.txt\n+"+exactSentinel+"\n*** End Patch\n") + "));"
		flags = "--no-daemon -a on-request -s read-only"
		dialog = "Would you like to make the following edits?"
	}
	replies := []responsesReply{{items: []map[string]any{responsesCustomTool("exec", "approval", script)}}, {text: "Approval completed."}}
	if hold {
		replies = append([]responsesReply{{text: "Ready for the approval fixture."}}, replies...)
	}
	stub := newResponsesStub(t, replies...)
	launch := f.codexLaunch(t, stub)
	f.integration(t, "install", "--codex")
	var keys func(...string)
	if !hold {
		keys = assertApprovalKeys(t, f)
	}
	f.startHub(t, false)
	launch(m, "builder", flags)
	p := approvalPhone(t, f)
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Kind == "codex" })
	if hold {
		realPrompt(t, m, "Initialize the fixture session")
		realWait(t, "Codex session start and initial reply", func() bool {
			return strings.Contains(realScreen(m), "Ready for the approval fixture.")
		})
		setApprovalHold(t, f, p, m, true)
	}
	realPrompt(t, m, exactPrompt)
	if !hold {
		realWait(t, "Codex permission dialog", func() bool { return strings.Contains(realScreen(m), dialog) })
		m.Report(t, "codex", "blocked")
	}
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Source == "hook" && (d.Hold != nil) == hold })
	const reason = "Use the alternate local fixture instead."
	payload := map[string]any{"option": answer}
	if hold && answer == "deny" {
		payload["reason"] = reason
	}
	submitApproval(t, p, m, ask, "codex-approval", payload, "delivered", "")
	if !hold {
		if answer == "deny" {
			keys("Escape")
		} else {
			keys("y")
		}
	}
	if answer == "deny" && !hold {
		realWait(t, "Codex rejected the terminal approval", func() bool {
			return strings.Contains(realScreen(m), "Conversation interrupted") &&
				!strings.Contains(realScreen(m), dialog)
		})
	} else {
		realWait(t, "Codex tool result", func() bool { return mixedResult(stub, "approval") != "" })
	}
	got := mixedResult(stub, "approval")
	if hold && answer == "deny" {
		carried := false
		for _, request := range stub.snapshot() {
			for _, item := range request.Input {
				if strings.Contains(mustJSON(item), reason) {
					carried = true
				}
			}
		}
		t.Logf("held Codex denial carries its reason in the next model request=%t", carried)
		if !carried {
			t.Fatal("Codex did not forward the held denial reason")
		}
	}
	if tool == "patch" {
		var input struct{ Files []struct{ Path, Op string } }
		if json.Unmarshal(ask.Input, &input) != nil || len(input.Files) != 1 || input.Files[0].Path != "approved.txt" || input.Files[0].Op != "add" {
			t.Fatal("missing Codex patch subject")
		}
		_, err := os.Stat(m.Home + "/project/approved.txt")
		if (err == nil) != (answer == "allow") {
			t.Fatal("Codex patch did not match the answer")
		}
	} else if approvalInputString(ask, "reason") != "Print fixture sentinel" || strings.Contains(got, exactSentinel) != (answer == "allow") {
		t.Fatal("Codex execution did not match the answer")
	}
}

func init() {
	if len(os.Args) == 2 && os.Args[0] == "/opt/probe" && os.Args[1] == "approval-fixture-mcp" {
		os.Exit(approvalFixtureMCP())
	}
}

func approvalFixtureMCP() int {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var req struct {
			ID     json.RawMessage
			Method string
		}
		if json.Unmarshal(in.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		result := map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-03-26", "serverInfo": map[string]string{"name": "fixture", "version": "1.0.0"}, "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result["tools"] = []any{map[string]any{"name": "fixture", "description": "Return a fixture sentinel", "inputSchema": map[string]any{"type": "object"}}}
		case "tools/call":
			result["content"] = []map[string]string{{"type": "text", "text": "Fixture tool ran"}}
		}
		fmt.Println(mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}))
	}
	return 0
}

func exactOther(t *testing.T, tool string, hold bool) {
	f := approvalFixture(t, "")
	m := f.planner
	flags := []string{"--permission-mode", "default"}
	var input map[string]any
	switch tool {
	case "Edit":
		input = map[string]any{"file_path": "README.txt", "old_string": "Isolated channel fixture.", "new_string": "Edited fixture."}
	case "Write":
		input = map[string]any{"file_path": "fixture.txt", "content": "New fixture."}
	case "WebFetch":
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "Local fixture") }))
		t.Cleanup(api.Close)
		input = map[string]any{"url": api.URL + "/fixture", "prompt": "Summarize the fixture"}
	default:
		config := mustJSON(map[string]any{"mcpServers": map[string]any{"fixture": map[string]any{"command": "/opt/probe", "args": []string{"approval-fixture-mcp"}}}})
		flags = append(flags, "--mcp-config", config)
		input = map[string]any{}
	}
	stub := newScenarioStub(t, scenarioReply{blocks: []map[string]any{toolBlock("toolu_other", tool, input)}}, textReply("Fixture completed."))
	p := approvalActor(t, f, stub, hold, flags...)
	realPrompt(t, m, exactPrompt)
	if hold {
		ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Hold != nil && d.Source == "hook" })
		if ask.Tool == nil || ask.Tool.Name != tool || len(ask.Input) == 0 || len(stub.results()["toolu_other"]) != 0 {
			t.Fatal("held tool omitted the exact subject or ran before the decision")
		}
		const reason = "Stop the fixture tool."
		submitApproval(t, p, m, ask, "other-tool-denied", map[string]any{"option": "deny", "reason": reason}, "delivered", "")
		realWait(t, "held tool used the decision", func() bool { return approvalRejected(stub, "toolu_other", reason) })
		t.Logf("tool=%s source=%s hold=%t", tool, ask.Source, true)
		return
	}
	realWait(t, "tool dialog or product result", func() bool {
		screen := realScreen(m)
		return strings.Contains(screen, "Do you want") || strings.Contains(screen, "Esc to cancel") || len(stub.results()["toolu_other"]) > 0
	})
	if len(stub.results()["toolu_other"]) > 0 {
		t.Fatalf("%s returned directly without an approval dialog", tool)
	}
	m.Report(t, "claude", "blocked")
	ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Parsed && d.Kind == "permission" })
	if ask.Hold != nil || ask.Source == "hook" && ask.Tool.Name != tool {
		t.Fatal("tool had an unexpected hold or exact subject")
	}
	if ask.Source == "hook" {
		var input map[string]json.RawMessage
		if json.Unmarshal(ask.Input, &input) != nil || len(input) == 0 {
			t.Fatal("missing structured input")
		}
	}
	t.Logf("tool=%s source=%s hold=%t", tool, ask.Source, ask.Hold != nil)
}

func exactHubStopped(t *testing.T) {
	f := approvalFixture(t, "")
	m := f.planner
	stub := newScenarioStub(t, bashReply("toolu_offline", "printf "+exactSentinel+" > approval.marker && cat approval.marker"), textReply("Fixture completed."))
	approvalActor(t, f, stub, true)
	f.stopHub(t, false)
	realPrompt(t, m, exactPrompt)
	bashApprovalDialog(t, m)
	realWait(t, "offline hook trace", func() bool { return hookOutcome("hub_unreachable") })
	body, _ := os.ReadFile("/evidence/hooks.log")
	match := regexp.MustCompile(`(?m)^PermissionRequest hub_unreachable ms=([0-9]+)`).FindSubmatch(body)
	if len(match) != 2 {
		t.Fatal("missing offline hook timing")
	}
	ms, err := strconv.Atoi(string(match[1]))
	if err != nil || ms > 1000 {
		t.Fatalf("offline hook took %d ms", ms)
	}
}

func exactTwoPushes(t *testing.T) {
	var pushes atomic.Int64
	sink := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.Header.Get("Content-Encoding") == "aes128gcm" {
			pushes.Add(1)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(sink.Close)
	f := approvalFixture(t, "")
	cfg, err := os.ReadFile(f.conf)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.conf, append([]byte("push_subject = \"mailto:fixture@example.invalid\"\n"), append(cfg, []byte("\n[delays]\nneeds_you_s = 1\n")...)...), 0600)
	cert := f.planner.Home + "/push-cert.pem"
	write(t, cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: sink.Certificate().Raw}), 0600)
	f.env = append(f.env, "SSL_CERT_FILE="+cert)
	m := f.planner
	stub := newScenarioStub(t, bashReply("toolu_first", "printf approval-first > first.marker"), bashReply("toolu_second", "printf approval-second > second.marker"), textReply("Both approvals completed."))
	p := approvalActor(t, f, stub, true)
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p.send(t, map[string]any{"t": "push.subscribe", "endpoint": sink.URL + "/push", "keys": map[string]string{"p256dh": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(make([]byte, 16))}})
	p.until(t, func() bool { return p.last["ok"] != nil && value[string](p.last["ok"], "re") == strconv.Itoa(p.id) })
	realPrompt(t, m, exactPrompt)
	prior := ""
	db, err := sql.Open("sqlite", f.state+"/hub.db?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := range 2 {
		ask := waitApprovalAsk(t, p, m, func(d *hub.Dialog) bool { return d.Hold != nil && d.ID != prior })
		prior = ask.ID
		realWait(t, "distinct hook-only push episode", func() bool {
			var pushed int
			return db.QueryRow("SELECT pushed FROM notifications WHERE machine='local' AND terminal=? AND episode=? AND kind='needs_you'", m.Terminal, "a"+ask.ID).Scan(&pushed) == nil && pushed == 1 && pushes.Load() == int64(i+1)
		})
		submitApproval(t, p, m, ask, "answer-push-"+strconv.Itoa(i), map[string]any{"option": "allow"}, "delivered", "")
	}
	// The second answer sends one more request. Ending first cuts it off, and the stub counts it as unexpected.
	realWait(t, "second approval result", func() bool { return stub.results()["toolu_second"] != nil })
}

func approvalInputString(ask *hub.Dialog, field string) string {
	var input map[string]json.RawMessage
	_ = json.Unmarshal(ask.Input, &input)
	return value[string](input, field)
}

func approvalRejected(stub *scenarioStub, id, reason string) bool {
	stub.mu.Lock()
	defer stub.mu.Unlock()
	for _, req := range stub.requests {
		if len(req.Messages) == 0 {
			continue
		}
		var blocks []struct {
			Type    string
			ID      string `json:"tool_use_id"`
			IsError bool   `json:"is_error"`
			Content json.RawMessage
		}
		_ = json.Unmarshal(req.Messages[len(req.Messages)-1].Content, &blocks)
		for _, block := range blocks {
			if block.Type == "tool_result" && block.ID == id && block.IsError && strings.Contains(string(block.Content), reason) {
				return true
			}
		}
	}
	return false
}
