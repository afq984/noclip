package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/codex"
)

func codexScenario(t *testing.T) bool {
	t.Helper()
	if realAgentNamespace(t, "codex") {
		return false
	}
	start := time.Now()
	t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
	return true
}

func startRealCodex(t *testing.T, s *responsesStub, flags string) *testherdr.Machine {
	t.Helper()
	m := testherdr.NewIn(t, "/home")
	prepareRealCodex(t, m, s)(m, flags)
	return m
}

func prepareRealCodex(t *testing.T, m *testherdr.Machine, s *responsesStub) func(*testherdr.Machine, string) {
	return prepareRealCodexLaunch(t, m, s, func(t *testing.T, pane *testherdr.Machine, project string, env []string, invocation string) {
		launchRealAgent(t, pane, project, env, invocation)
		realWait(t, "Codex composer", func() bool {
			v := realScreen(pane)
			return strings.Contains(v, "›") && strings.Contains(v, "? for shortcuts")
		})
	})
}

func prepareRealCodexLaunch(t *testing.T, m *testherdr.Machine, s http.Handler, launch func(*testing.T, *testherdr.Machine, string, []string, string)) func(*testherdr.Machine, string) {
	t.Helper()
	api := httptest.NewServer(s)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	project := filepath.Join(m.Home, "project")
	write(t, filepath.Join(project, "README.txt"), []byte("An imaginary project for the isolated Codex fixture.\n"), 0600)
	home := filepath.Join(m.Home, ".codex")
	config := fmt.Sprintf(`model_provider = "fixture"
check_for_update_on_startup = false

[model_providers.fixture]
name = "Local test fixture"
wire_api = "responses"
base_url = %q
env_key = "NOCLIP_REALAGENT_DUMMY_KEY"

[projects.%q]
trust_level = "trusted"

[analytics]
enabled = false

[feedback]
enabled = false

[otel]
exporter = "none"
trace_exporter = "none"
metrics_exporter = "none"
`, api.URL+"/v1", project)
	write(t, filepath.Join(home, "config.toml"), []byte(config), 0600)
	write(t, filepath.Join(home, "app-server-daemon", "settings.json"), []byte(`{"updater":{"autoUpdateEnabled":false}}`), 0600)
	cliEnv := append(append([]string{}, m.Env...), "CODEX_HOME="+home, "NOCLIP_REALAGENT_DUMMY_KEY=realagent-dummy",
		"HTTP_PROXY="+api.URL, "HTTPS_PROXY="+api.URL, "ALL_PROXY="+api.URL, "NO_PROXY=127.0.0.1,localhost")
	bin := os.Getenv("NOCLIP_CODEX_BIN")
	version := exec.Command(bin, "--version")
	version.Env = cliEnv
	if out, err := version.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "codex-cli 0.167.0" {
		t.Fatalf("CLI pin: %q %v", out, err)
	}
	t.Cleanup(func() {
		for _, name := range []string{"log/codex-tui.log", "app-server-daemon/daemon.stderr.log"} {
			if data, err := os.ReadFile(filepath.Join(home, name)); err == nil {
				write(t, filepath.Join("/evidence", filepath.Base(name)), data, 0600)
			}
		}
	})
	return func(pane *testherdr.Machine, flags string) {
		t.Helper()
		launch(t, pane, project, cliEnv, testherdr.Quote(bin)+" "+flags)
	}
}

func codexPhone(t *testing.T, m *testherdr.Machine) *phone {
	t.Helper()
	p := connectRealPhone(t, m, "http://127.0.0.1:4250")
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Kind == "codex" })
	return p
}

func codexRollout(t *testing.T, m *testherdr.Machine, p *phone) (string, string) {
	t.Helper()
	agentKey := "local/" + m.Terminal
	p.until(t, func() bool { return p.agents[agentKey].Conv != nil })
	key := p.agents[agentKey].Conv.Key
	id, ok := strings.CutPrefix(key, "codex/")
	if !ok {
		t.Fatalf("invalid Codex conversation key: %s", key)
	}
	path, err := codex.Find(m.Home, id)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := m.Client.ProcessInfo(context.Background(), m.Pane)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, proc := range ps {
		pids = append(pids, proc.PID)
	}
	var daemon struct{ PID int }
	data, err := os.ReadFile(filepath.Join(m.Home, ".codex/app-server-daemon/daemon.pid"))
	if err == nil && json.Unmarshal(data, &daemon) == nil {
		pids = append(pids, daemon.PID)
	}
	for _, pid := range pids {
		dir := fmt.Sprintf("/proc/%d/fd", pid)
		fds, _ := os.ReadDir(dir)
		for _, fd := range fds {
			if target, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil && target == path {
				t.Logf("phone conversation %s matches an open rollout fd held by PID %d", key, pid)
				return path, key
			}
		}
	}
	t.Fatalf("phone conversation %s must match an open rollout fd", key)
	return "", ""
}

func realDelivered(t *testing.T, p *phone, rid string) {
	t.Helper()
	p.until(t, func() bool { return value[string](p.sends[rid], "state") == "done" })
	if got := p.sends[rid]; value[string](got, "outcome") != "delivered" {
		t.Fatalf("phone send %s must deliver: %s", rid, mustJSON(got))
	}
}

func awaitCodexReply(t *testing.T, m *testherdr.Machine, p *phone, text string) {
	t.Helper()
	_, key := codexRollout(t, m, p)
	delete(p.last, "conv.page")
	p.send(t, map[string]any{"t": "conv.open", "m": "local", "key": key})
	p.until(t, func() bool {
		for _, e := range value[[]transcript.Event](p.last["conv.page"], "events") {
			if e.Text != nil && e.Text.Text == text {
				return true
			}
		}
		for _, e := range value[[]transcript.Event](p.last["conv.events"], "events") {
			if e.Text != nil && e.Text.Text == text {
				return true
			}
		}
		return false
	})
}

func TestRealCodexBasic(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Send the first imaginary Codex prompt from the phone"
	const reply = "The first Codex prompt reached the fixture."
	s := newResponsesStub(t, responsesReply{text: reply})
	m := startRealCodex(t, s, "")
	m.Report(t, "codex", "idle")
	p := codexPhone(t, m)
	p.send(t, map[string]any{"t": "screen.view", "m": "local", "term": m.Terminal, "on": true, "rate": "normal"})
	p.until(t, func() bool { return p.last["screen.frame"] != nil })
	var composer string
	for _, row := range value[[][]coordapi.Run](p.last["screen.frame"], "lines") {
		var line strings.Builder
		for _, run := range row {
			line.WriteString(run.Text)
		}
		if text, ok := strings.CutPrefix(strings.TrimSpace(line.String()), "› "); ok {
			composer = strings.TrimSpace(text)
		}
	}
	if composer == "" {
		t.Fatal("phone screen must show the stock Codex placeholder")
	}
	t.Logf("startup composer placeholder: %q", composer)
	ansi, err := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
	if err != nil {
		t.Fatal(err)
	}
	write(t, "/evidence/startup-screen.txt", []byte(ansi), 0600)
	input := profile.For("codex").Analyze(screen.Parse(ansi)).Input
	t.Logf("production composer analysis: %s", mustJSON(input))
	// A new Codex session may not have a rollout yet. Screen Type mode is
	// the phone's documented send when there is no conversation to aim at.
	p.send(t, map[string]any{"t": "send", "rid": "codex-basic", "m": "local", "term": m.Terminal, "kind": "raw",
		"aim":     map[string]any{"stable": value[string](p.last["screen.frame"], "stable")},
		"payload": map[string]any{"text": prompt, "submit": true}})
	if !input.Found || !input.Empty {
		t.Errorf("startup placeholder must be parsed as an empty composer: %s", mustJSON(input))
	}
	realDelivered(t, p, "codex-basic")
	realWait(t, "phone prompt at Responses stub", func() bool {
		r := s.snapshot()
		return len(r) == 1 && r[0].promptCount(prompt) == 1
	})
	realWait(t, "real Codex reply", func() bool { return strings.Contains(realScreen(m), reply) })
	awaitCodexReply(t, m, p, reply)
}

func codexDialog(t *testing.T, m *testherdr.Machine, title, kind string) *phone {
	t.Helper()
	realWait(t, title, func() bool { return strings.Contains(realScreen(m), title) })
	ansi, err := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
	if err != nil {
		t.Fatal(err)
	}
	write(t, "/evidence/dialog-screen.txt", []byte(ansi), 0600)
	m.Report(t, "codex", "blocked")
	p := codexPhone(t, m)
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Status == "blocked" })
	a := p.agents["local/"+m.Terminal]
	write(t, "/evidence/dialog.json", []byte(mustJSON(a.Ask)+"\n"), 0600)
	t.Logf("phone dialog: %s", mustJSON(a.Ask))
	if a.Ask == nil || !a.Ask.Parsed || a.Ask.Kind != kind {
		t.Fatalf("expected parsed %s dialog: %s", kind, mustJSON(a))
	}
	return p
}

func codexResult(t *testing.T, s *responsesStub, prompt, id, want string) {
	t.Helper()
	realWait(t, "next Responses request with tool output", func() bool { return len(s.snapshot()) >= 2 })
	r := s.snapshot()
	if r[0].promptCount(prompt) != 1 {
		t.Fatalf("first request must include %q once", prompt)
	}
	if output := string(r[1].results()[id]); !strings.Contains(output, want) {
		t.Fatalf("next request output for %s must contain %q, got %d output bytes", id, want, len(output))
	}
}

func TestRealCodexCommandApproval(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Execute the imaginary command approval fixture"
	const reply = "The command approval fixture finished."
	s := newResponsesStub(t, responsesReply{items: []map[string]any{
		responsesCustomTool("exec", "approve-command", `text((await tools.exec_command({
			cmd: "printf codex-shell-approved",
			sandbox_permissions: "require_escalated",
			justification: "Print a fixture sentinel"
		})).output);`),
	}}, responsesReply{text: reply})
	m := startRealCodex(t, s, "--ask-for-approval on-request")
	realPrompt(t, m, prompt)
	p := codexDialog(t, m, "Would you like to run the following command?", "permission")
	answerReal(t, m, p, "1", "")
	codexResult(t, s, prompt, "approve-command", "codex-shell-approved")
}

func TestRealCodexEditApproval(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Apply the imaginary patch approval fixture"
	const reply = "The edit approval fixture finished."
	const after = "codex-edit-approved"
	patch := "*** Begin Patch\n*** Add File: approved.txt\n+" + after + "\n*** End Patch\n"
	s := newResponsesStub(t, responsesReply{items: []map[string]any{
		responsesCustomTool("exec", "approve-edit", "text(await tools.apply_patch("+mustJSON(patch)+"));"),
	}}, responsesReply{text: reply})
	m := startRealCodex(t, s, "--sandbox read-only --ask-for-approval on-request")
	realPrompt(t, m, prompt)
	p := codexDialog(t, m, "Would you like to make the following edits?", "permission")
	file := filepath.Join(m.Home, "project", "approved.txt")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file must be absent before approval: %v", err)
	}
	answerReal(t, m, p, "1", "")
	codexResult(t, s, prompt, "approve-edit", "Script completed")
	if data, err := os.ReadFile(file); err != nil || string(data) != after+"\n" {
		t.Fatalf("patch must write the approved file: %q %v", data, err)
	}
}

func TestRealCodexQuestion(t *testing.T) {
	t.Run("Option", func(t *testing.T) { codexQuestion(t, false) })
	t.Run("Typed", func(t *testing.T) { codexQuestion(t, true) })
}

func codexQuestion(t *testing.T, typed bool) {
	t.Helper()
	if !codexScenario(t) {
		return
	}
	const prompt = "Ask the imaginary Codex fixture question"
	const reply = "The Codex question was answered."
	s := newResponsesStub(t, responsesReply{items: []map[string]any{
		responsesFunction("request_user_input", "question", map[string]any{"questions": []any{
			map[string]any{"id": "cheese", "header": "Cheese", "question": "Which imaginary cheese should we inspect?",
				"options": []map[string]string{{"label": "Blue Moon", "description": "A blue fixture"}, {"label": "Green Comet", "description": "A green fixture"}}},
		}}),
	}}, responsesReply{text: reply})
	m := startRealCodex(t, s, "")
	realPrompt(t, m, "/plan "+prompt)
	p := codexDialog(t, m, "Green Comet", "question")
	option, text, want := "2", "", "Green Comet"
	if typed {
		text = "Purple meteor typed sentinel"
		want = text
		option = ""
		for _, o := range p.agents["local/"+m.Terminal].Ask.Options {
			if o.NeedsText {
				option = o.N
				break
			}
		}
		if option == "" {
			t.Fatal("phone did not expose a typed answer for the Codex notes option")
		}
	}
	answerReal(t, m, p, option, text)
	codexResult(t, s, prompt, "question", want)
}

const codexSlowPrompt = "Begin the imaginary Codex slow turn"
const codexSlowReply = "The held Codex turn ended."

func codexSlow(t *testing.T, s *responsesStub) (*testherdr.Machine, *phone) {
	t.Helper()
	m := startRealCodex(t, s, "")
	realPrompt(t, m, codexSlowPrompt)
	realWait(t, "streaming deltas", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.deltas >= 6
	})
	m.Report(t, "codex", "working")
	p := codexPhone(t, m)
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Status == "working" })
	return m, p
}

func TestRealCodexStop(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	s := newResponsesStub(t, responsesReply{text: codexSlowReply, slow: true})
	m, p := codexSlow(t, s)
	a := p.agents["local/"+m.Terminal]
	aim := map[string]any{}
	if a.Conv != nil {
		aim["conv"] = a.Conv.Key
	}
	p.send(t, map[string]any{"t": "send", "rid": "codex-stop", "m": "local", "term": m.Terminal, "kind": "interrupt",
		"aim": aim, "payload": map[string]any{"key": "Escape"}})
	realDelivered(t, p, "codex-stop")
	realWait(t, "abandoned Responses stream", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.abandoned == 1
	})
	realWait(t, "real Codex interruption", func() bool { return strings.Contains(strings.ToLower(realScreen(m)), "interrupted") })
	m.Report(t, "codex", "idle")
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Status == "idle" })
	if r := s.snapshot(); len(r) != 1 || r[0].promptCount(codexSlowPrompt) != 1 {
		t.Fatalf("stub must receive exactly one slow turn, saw %d requests", len(r))
	}
}

func TestRealCodexQueuedSend(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const text = "The queued Codex phone sentinel"
	const reply = "The queued phone prompt reached the fixture."
	s := newResponsesStub(t, responsesReply{text: codexSlowReply, slow: true}, responsesReply{text: reply})
	m, p := codexSlow(t, s)
	_, key := codexRollout(t, m, p)
	last := phonePromptByKey(t, p, key)
	p.send(t, map[string]any{"t": "send", "rid": "codex-queued", "m": "local", "term": m.Terminal, "kind": "text",
		"aim": map[string]any{"conv": key, "lastPrompt": last, "dialog": nil}, "payload": map[string]any{"text": text}})
	p.until(t, func() bool {
		state := value[string](p.sends["codex-queued"], "state")
		return state == "queued" || state == "done"
	})
	if got := p.sends["codex-queued"]; value[string](got, "state") != "queued" {
		t.Fatalf("phone must see queued state during the running turn: %s", mustJSON(got))
	}
	if r := s.snapshot(); len(r) != 1 || r[0].promptCount(codexSlowPrompt) != 1 || r[0].promptCount(text) != 0 {
		t.Fatal("the hub must keep queued text out of the running Codex turn")
	}
	close(s.release)
	realWait(t, "prior Codex turn finished", func() bool {
		v := realScreen(m)
		return strings.Contains(v, codexSlowReply) && !strings.Contains(v, "esc to interrupt")
	})
	m.Report(t, "codex", "idle")
	realDelivered(t, p, "codex-queued")
	awaitCodexReply(t, m, p, reply)
	if r := s.snapshot(); len(r) != 2 || r[1].promptCount(text) != 1 {
		t.Fatalf("stub must receive queued text exactly once on the next turn, saw %d requests", len(r))
	}
}

func TestRealCodexLongTurn(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Read the imaginary large fixture sixty times"
	const reply = "All sixty Codex fixture reads finished."
	const count = 60
	first := responsesReply{}
	for i := 0; i < count; i++ {
		first.items = append(first.items, responsesCustomTool("exec", fmt.Sprintf("read-%02d", i),
			`text((await tools.exec_command({cmd: "cat large.txt", max_output_tokens: 3000})).output);`))
	}
	s := newResponsesStub(t, first, responsesReply{text: reply})
	m := startRealCodex(t, s, "")
	large := strings.Repeat("Imaginary transcript payload: abcdefghijklmnopqrstuvwxyz 0123456789.\n", 96)
	write(t, filepath.Join(m.Home, "project", "large.txt"), []byte(large), 0600)
	realPrompt(t, m, prompt)
	// A busy machine can take more than realWait's 15 s for sixty commands.
	if !realAwait(60*time.Second, func() bool { return len(s.snapshot()) >= 2 }) {
		t.Fatal("timed out: sixty tool outputs in the next Responses request")
	}
	r := s.snapshot()
	if r[0].promptCount(prompt) != 1 {
		t.Fatalf("first request must contain %q once", prompt)
	}
	outputs := r[1].results()
	if len(outputs) != count {
		t.Fatalf("expected %d command outputs, got %d", count, len(outputs))
	}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("read-%02d", i)
		if got := string(outputs[id]); len(got) < 4<<10 || !strings.Contains(got, "Imaginary transcript payload:") {
			t.Fatalf("%s must carry large fixture output, got %d bytes", id, len(got))
		}
	}
	realWait(t, "long Codex turn finished", func() bool { return strings.Contains(realScreen(m), reply) })
	m.Report(t, "codex", "idle")
	p := codexPhone(t, m)
	path, key := codexRollout(t, m, p)
	// Each Code Mode call and its nested shell command have their own events.
	assertRealPaging(t, p, key, path, count, 2*count, codex.Parse)
}

func TestRealCodexConcurrentSessions(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const common = "A shared prompt in both sessions"
	const first = "Identify the first session only"
	const second = "Identify the second session only"
	const embedded = "Identify the in-process session only"
	const firstReply = "This reply belongs to the first daemon session."
	const secondReply = "This reply belongs to the second daemon session."
	const embeddedReply = "This reply belongs to the in-process session."
	s := newResponsesStub(t, responsesReply{text: "First common reply."}, responsesReply{text: "Second common reply."},
		responsesReply{text: firstReply}, responsesReply{text: secondReply}, responsesReply{text: embeddedReply})
	m := testherdr.NewIn(t, "/home")
	launch := prepareRealCodex(t, m, s)
	anotherPane := func() *testherdr.Machine {
		var created struct {
			Root struct {
				ID string `json:"pane_id"`
			} `json:"root_pane"`
		}
		m.Call(t, "workspace.create", map[string]any{"cwd": m.Home, "label": "Codex"}, &created)
		pane, err := m.Client.PaneGet(context.Background(), created.Root.ID)
		if err != nil {
			t.Fatal(err)
		}
		return &testherdr.Machine{Home: m.Home, Env: m.Env, Client: m.Client, Pane: created.Root.ID, Terminal: pane.Terminal}
	}
	other := anotherPane()
	local := anotherPane()
	turn := func(pane *testherdr.Machine, prompt, reply string) {
		realPrompt(t, pane, prompt)
		realWait(t, "Codex fixture reply", func() bool { return strings.Contains(realScreen(pane), reply) })
		pane.Report(t, "codex", "idle")
	}
	launch(m, "")
	turn(m, common, "First common reply.")
	launch(other, "")
	turn(other, common, "Second common reply.")
	p := codexPhone(t, m)
	p.until(t, func() bool { return p.agents["local/"+other.Terminal].Kind == "codex" })
	if p.agents["local/"+m.Terminal].Conv != nil || p.agents["local/"+other.Terminal].Conv != nil {
		t.Fatal("identical pane evidence must leave both sessions unattributed")
	}
	turn(m, first, firstReply)
	turn(other, second, secondReply)
	awaitCodexReply(t, m, p, firstReply)
	awaitCodexReply(t, other, p, secondReply)
	if p.agents["local/"+m.Terminal].Conv.Key == p.agents["local/"+other.Terminal].Conv.Key {
		t.Fatal("two daemon panes reported the same conversation")
	}

	launch(local, "--no-daemon")
	turn(local, embedded, embeddedReply)
	awaitCodexReply(t, local, p, embeddedReply)
	r := s.snapshot()
	if len(r) != 5 || r[0].promptCount(common) != 1 || r[1].promptCount(common) != 1 ||
		r[2].promptCount(first) != 1 || r[3].promptCount(second) != 1 || r[4].promptCount(embedded) != 1 {
		t.Fatal("each fixture turn must reach the stub once in its own session")
	}
}
