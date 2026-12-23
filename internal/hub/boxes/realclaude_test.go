package boxes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

const insideReal = "NOCLIP_TEST_REAL_CLAUDE"

// The pinned Claude Code, started as agent.start does in a real box process,
// against a stand-in for Claude's API: it comes up, takes a message and is gone
// once its box is stopped. The box process runs without the launcher's sandbox,
// under a stand-in for the service manager. Everything runs where the only
// network is loopback, with a home of its own and a dummy key.
func TestRealClaudeInBox(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	model := &scriptedModel{}
	f, id := realFleet(t, model)
	begun := time.Now()
	started, state := realAgent(t, f, id, model)
	agent := started.Agent
	t.Logf("live after %s", time.Since(begun).Round(time.Millisecond))

	// Messages, the way box.send will write them.
	say := func(key, text string) {
		t.Helper()
		var k child
		check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts WHERE agent=?", agent).
			Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
		r := f.opened(t, id)
		held, err := r.holdPrompt(t.Context(), k, message(key), []promptBlock{{"text", "", []byte(text)}})
		check(t, err)
		_, err = r.dispatchPrompt(t.Context(), held, func(claude.Queue) (bool, error) { return true, nil })
		check(t, err)
	}
	say("first", "hello from the phone")
	frames := func(kind string) (n int) {
		for _, frame := range f.told(id, agent) {
			var is struct{ Type string }
			if json.Unmarshal([]byte(frame), &is) == nil && is.Type == kind {
				n++
			}
		}
		return n
	}
	until(t, "the turn's result", func() bool { return frames("result") == 1 })
	if !model.asked("hello from the phone") || frames("assistant") == 0 {
		t.Fatal("the message didn't reach the model and come back", model.requests(), f.told(id, agent))
	}
	if got := state(); got != "live " {
		t.Fatal("after its turn the agent reads", got)
	}

	// Stop, with a turn under way.
	say("second", "@slow")
	until(t, "the second turn", func() bool { return model.asked("@slow") })
	if len(claudes(t)) == 0 {
		t.Fatal("no Claude process was found while one runs")
	}
	check(t, f.m.SetRunning(t.Context(), id, f.s, false))
	f.shows(t, id, "stopped  ")
	if got := state(); got != "stopped " {
		t.Fatal("after the Stop the agent reads", got)
	}
	var inputs string
	check(t, f.db.DB.QueryRow("SELECT group_concat(outcome, ' ') FROM box_inputs").Scan(&inputs))
	t.Log("after the Stop: startup, input, exit, release and disposition:", f.run(t, id, agent), "; writes:", inputs)
	if left := claudes(t); len(left) != 0 {
		t.Fatal("Claude Code outlived its box", left)
	}
	var pending int
	check(t, f.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_starts WHERE outcome='pending')
		+(SELECT count(*) FROM box_inputs WHERE outcome='pending')`).Scan(&pending))
	if pending != 0 {
		t.Fatal(pending, "starts or writes still read pending")
	}
}

// realFleet is an open box whose agents are the pinned CLI, and ask model.
func realFleet(t *testing.T, model *scriptedModel) (*fleet, string) {
	t.Helper()
	ifs, err := net.Interfaces()
	check(t, err)
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			t.Fatalf("network interface %s is reachable; refusing to run the CLI", i.Name)
		}
	}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })

	f := newFleet(t, 1)
	f.hear()
	unit := f.s.Unit
	f.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op == "stop" {
			f.mu.Lock()
			box := f.units[id]
			f.mu.Unlock()
			if box != nil {
				terminate(t, box.Process.Pid)
			}
		}
		return unit(ctx, id, op)
	}
	// Where the hub looks for the CLI, with what points it at the stand-in added
	// to the hub's own environment for it.
	pointClaude(t, f.s.Home, api.URL)
	q := creation()
	q.Key, q.Harnesses = "Claude-1", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	id := made.ID
	f.ids = append(f.ids, id)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.opened(t, id)
	return f, id
}

// realAgent starts one and waits until it's live. state is its driver's.
func realAgent(t *testing.T, f *fleet, id string, model *scriptedModel) (started StartedAgent, state func() string) {
	t.Helper()
	started, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "one", Box: id, Harness: "claude"})
	check(t, err)
	agent := started.Agent
	t.Cleanup(func() {
		if t.Failed() {
			for _, frame := range f.told(id, agent) {
				t.Logf("frame: %.300s", frame)
			}
			for _, said := range model.requests() {
				t.Logf("asked: %.300s", said)
			}
			t.Log("run:", f.run(t, id, agent))
		}
	})
	state = func() string {
		agents, bad, err := Agents(t.Context(), f.db, id, untold)
		check(t, bad)
		check(t, err)
		if len(agents) != 1 || agents[0].Term != agent || agents[0].Driver.Run != started.Run {
			t.Fatal("the box's agents are", agents)
		}
		return agents[0].Driver.State + " " + agents[0].Driver.Reason
	}
	until(t, "the agent to be live", func() bool { return state() == "live " })
	return started, state
}

// pointClaude puts the pinned CLI where the hub looks for one, with what points
// it at the stand-in added to the hub's own environment for it.
func pointClaude(t *testing.T, home, api string) {
	t.Helper()
	cli := filepath.Join(home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte(fmt.Sprintf(`#!/bin/sh
export ANTHROPIC_BASE_URL=%[1]s ANTHROPIC_API_KEY=noclip-test-dummy HTTP_PROXY=%[1]s HTTPS_PROXY=%[1]s NO_PROXY=127.0.0.1,localhost
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1
exec /opt/claude "$@"
`, api)), 0700))
}

// terminate does what stopping the box's unit does (KillMode=control-group): a
// SIGTERM to every process in it, which all end on it.
func terminate(t *testing.T, box int) {
	t.Helper()
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	check(t, err)
	children := map[int][]int{}
	for _, name := range stats {
		data, _ := os.ReadFile(name)
		var pid, parent int
		var state string
		if _, err := fmt.Sscan(string(data), &pid); err != nil {
			continue
		}
		if _, err := fmt.Sscan(string(data[bytes.LastIndexByte(data, ')')+1:]), &state, &parent); err == nil {
			children[parent] = append(children[parent], pid)
		}
	}
	all := []int{box}
	for i := 0; i < len(all); i++ {
		all = append(all, children[all[i]]...)
	}
	begun := time.Now()
	for _, pid := range all {
		syscall.Kill(pid, syscall.SIGTERM)
	}
	until(t, "the box's processes to end on SIGTERM", func() bool {
		return !slices.ContainsFunc(all, func(pid int) bool {
			data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			return err == nil && !bytes.Contains(data, []byte(") Z "))
		})
	})
	t.Logf("%d processes ended %s after SIGTERM", len(all), time.Since(begun).Round(time.Millisecond))
}

// claudes lists the running processes of the pinned CLI.
func claudes(t *testing.T) (found []string) {
	t.Helper()
	all, err := filepath.Glob("/proc/[0-9]*/cmdline")
	check(t, err)
	for _, name := range all {
		if line, _ := os.ReadFile(name); bytes.HasPrefix(line, []byte("/opt/claude\x00")) {
			found = append(found, name)
		}
	}
	return found
}

// isolateClaude reruns this test inside bubblewrap, with the box program and the
// pinned CLI and no network but loopback.
func isolateClaude(t *testing.T) {
	bin := testherdr.RequireBinary(t, "NOCLIP_CLAUDE_BIN")
	program := testherdr.RequireBinary(t, "NOCLIP_BOX_BIN")
	exe, err := os.Executable()
	check(t, err)
	limit := 90 * time.Second
	rounds := os.Getenv(interruptRounds)
	if rounds != "" {
		limit = 4 * time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit+10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-net",
		"--unshare-ipc", "--unshare-uts", "--new-session", "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin",
		"--symlink", "usr/sbin", "/sbin", "--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--proc", "/proc",
		"--dev", "/dev", "--tmpfs", "/tmp", "--dir", "/etc", "--dir", "/run", "--dir", "/home",
		"--ro-bind", bin, "/opt/claude", "--ro-bind", program, "/opt/noclip-box", "--ro-bind", exe, "/opt/probe",
		"--chdir", "/tmp", "/opt/probe", "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout="+limit.String())
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp", "NOCLIP_BOX_BIN=/opt/noclip-box", insideReal + "=1", interruptRounds + "=" + rounds}
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+t.Name()+" ")) {
		t.Fatalf("isolated run: %v", err)
	}
}

// scriptedModel answers every message with one word, and one that says @slow
// not until the CLI has gone. The rest of an answer waits for hold, if there is one.
type scriptedModel struct {
	hold func(ctx context.Context, said string)
	// act says something else, and has a tool used if it names one.
	act  func(said string) (text, tool string, input map[string]any)
	mu   sync.Mutex
	seen []string // each request's messages
}

func (m *scriptedModel) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.seen)
}

func (m *scriptedModel) asked(text string) bool {
	return slices.ContainsFunc(m.requests(), func(said string) bool { return strings.Contains(said, text) })
}

func (m *scriptedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model    string
		Stream   bool
		Messages json.RawMessage
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" || json.Unmarshal(body, &req) != nil {
		http.NotFound(w, r)
		return
	}
	said := string(req.Messages) // the CLI adds messages of its own after the user's
	m.mu.Lock()
	m.seen = append(m.seen, said)
	m.mu.Unlock()
	if !req.Stream {
		json.NewEncoder(w).Encode(map[string]any{"id": "msg_stub", "type": "message", "role": "assistant", "model": req.Model,
			"content": []any{map[string]string{"type": "text", "text": "ok"}}, "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(typ string, data map[string]any) {
		data["type"] = typ
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
		w.(http.Flusher).Flush()
	}
	event("message_start", map[string]any{"message": map[string]any{"id": "msg_stub", "type": "message", "role": "assistant",
		"model": req.Model, "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	text, tool, input, reason := "ok", "", map[string]any(nil), "end_turn"
	if m.act != nil {
		text, tool, input = m.act(said)
	}
	event("content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": text}})
	if strings.Contains(said, "@slow") {
		<-r.Context().Done()
		return
	}
	if m.hold != nil {
		m.hold(r.Context(), said)
	}
	event("content_block_stop", map[string]any{"index": 0})
	if tool != "" {
		reason = "tool_use"
		b, _ := json.Marshal(input)
		id := "toolu_" + tool
		for strings.Contains(said, `"`+id+`"`) { // used before
			id += "+"
		}
		event("content_block_start", map[string]any{"index": 1, "content_block": map[string]any{"type": "tool_use", "id": id, "name": tool, "input": map[string]any{}}})
		event("content_block_delta", map[string]any{"index": 1, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(b)}})
		event("content_block_stop", map[string]any{"index": 1})
	}
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": reason}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]any{})
}

// The pinned Claude Code saves a conversation from its first message on. An
// agent stopped before that is resumed, and one whose conversation is gone says
// so once and is then started afresh under the same ID.
func TestRealClaudeResumeUnsaved(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	model := &scriptedModel{}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	f := hostFleet(t)
	pointClaude(t, f.s.Home, api.URL)
	started, err := f.m.StartAgent(t.Context(), f.s,
		AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude"})
	check(t, err)
	agent := started.Agent
	driver := func() *hub.Driver {
		got, err := readAgent(t.Context(), f.db, launch.HostID, agent)
		check(t, err)
		return got.Driver
	}
	live := func() {
		t.Helper()
		until(t, "a live agent", func() bool { return driver().State == "live" })
	}
	stop := func(key string) {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{"dev_phone", key, launch.HostID, agent, driver().Run}))
		until(t, "an ended run", func() bool { d := driver(); return d.State == "stopped" && d.Resume })
	}
	resume := func(key string) {
		t.Helper()
		_, err := f.m.ResumeAgent(context.Background(), f.s, AgentResume{Device: "dev_phone", Key: key,
			Box: launch.HostID, Agent: agent, Run: driver().Run, AcceptIncompleteScan: true})
		check(t, err)
	}
	said := 0
	say := func(text string) {
		t.Helper()
		var k child
		check(t, f.db.DB.QueryRow(`SELECT s.box,s.job,s.instance,s.start_id,s.process FROM box_drivers d
			JOIN box_starts s USING(box,job) WHERE d.agent=?`, agent).Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
		r := f.opened(t, launch.HostID)
		said++
		held, err := r.holdPrompt(t.Context(), k, message(fmt.Sprint("said", said)), []promptBlock{{"text", "", []byte(text)}})
		check(t, err)
		_, err = r.dispatchPrompt(t.Context(), held, func(claude.Queue) (bool, error) { return true, nil })
		check(t, err)
		until(t, "the model to be asked", func() bool { return model.asked(text) })
		until(t, "the turn's result", func() bool {
			var n int
			check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_events WHERE kind='result' AND process=?`, k.Process).Scan(&n))
			return n > 0
		})
	}

	live()
	stop("stop1")
	resume("unsent")
	live()
	say("remember the heron")
	stop("stop2")
	resume("saved")
	live()
	say("and the second thing")
	if !slices.ContainsFunc(model.requests(), func(asked string) bool {
		return strings.Contains(asked, "remember the heron") && strings.Contains(asked, "and the second thing")
	}) {
		t.Fatal("the resumed session forgot", model.requests())
	}
	stop("stop3")
	projects := filepath.Join(f.s.Home, ".claude/projects")
	check(t, os.Rename(projects, projects+".gone"))
	resume("gone")
	until(t, "the refusal", func() bool { d := driver(); return d.State == "failed" && d.Resume })
	resume("afresh")
	live()
}

// After a Stop on a waiting plan the pinned Claude Code is out of plan mode, so that
// "Go ahead" has it act. It may be written before the Stop or after it.
func TestRealClaudePlanStop(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	for _, first := range []string{"message", "stop"} {
		t.Run(first+" first", func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			file := regexp.MustCompile(`/[^"\\ ]*/\.claude/plans/[\w-]+\.md`)
			model := &scriptedModel{act: func(said string) (string, string, map[string]any) {
				used := func(tool string) bool { return strings.Contains(said, "toolu_"+tool) }
				switch {
				case strings.Contains(said, "Go ahead") && used("Bash"):
					return "done", "", nil
				case strings.Contains(said, "Go ahead"):
					return "I will.", "Bash", map[string]any{"command": "touch " + ran, "description": "act"}
				case !used("EnterPlanMode"):
					return "I'll plan.", "EnterPlanMode", map[string]any{}
				case !used("Write"):
					return "I'll write it.", "Write", map[string]any{"file_path": file.FindString(said), "content": "# The plan"}
				}
				return "Look.", "ExitPlanMode", map[string]any{}
			}}
			f, id := realFleet(t, model)
			f.paired(t, "device")
			started, _ := realAgent(t, f, id, model)
			read := func() hub.Agent {
				a, err := readAgent(t.Context(), f.db, id, started.Agent)
				check(t, err)
				return a
			}
			send := func(q Send) {
				t.Helper()
				q.Device, q.RID, q.Box, q.Agent, q.Run = "device", randomRID(), id, started.Agent, started.Run
				s, err := f.m.Send(t.Context(), q, 1<<10, 8)
				check(t, err)
				if s.State == "done" && s.Outcome != "delivered" {
					t.Fatalf("reads %+v", s)
				}
			}
			send(Send{Kind: "text", Text: "Make a plan"})
			until(t, "the plan", func() bool { return len(read().Questions) == 1 })
			if a := read(); a.Mode != "plan" || a.Status != "blocked" {
				t.Fatalf("the agent is %s in mode %q", a.Status, a.Mode)
			}
			goAhead := func() { send(Send{Kind: "text", Text: "Go ahead"}) }
			if first == "message" {
				goAhead()
			}
			send(Send{Kind: "interrupt", Turn: read().Turn})
			if first == "stop" {
				until(t, "the turn's end", func() bool { return read().Status == "idle" })
				if got := read().Mode; got != "" {
					t.Fatalf("the agent is in mode %q", got)
				}
				goAhead()
			}
			until(t, "the command", func() bool { _, err := os.Stat(ran); return err == nil })
			until(t, "the last turn's end", func() bool { return read().Status == "idle" })
			if a := read(); a.Mode != "" || !model.asked("doesn't want to proceed") {
				t.Errorf("mode %q; or the plan wasn't turned down", a.Mode)
			}
		})
	}
}

// The pinned Claude Code takes the user's answers to its question, and hands them
// to the model as they were given.
func TestRealClaudeAnswer(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	for name, c := range map[string]struct {
		Send
		want []string
	}{
		"picks": {Send{Answers: []agentwire.Answer{{Q: 0, Picks: []int{1}}, {Q: 1, Picks: []int{0, 1}, Text: "and <L>"}}},
			[]string{`color?`, `Blue & green`, `Which sizes?`, `S, M, and <L>`}},
		"words": {Send{Text: "Neither.\nAsk me later."}, []string{`Neither.`, `Ask me later.`}},
	} {
		t.Run(name, func(t *testing.T) {
			var got atomic.Value
			model := &scriptedModel{act: func(said string) (string, string, map[string]any) {
				if strings.Contains(said, "toolu_AskUserQuestion") {
					got.Store(said)
					return "Thanks.", "", nil
				}
				option := func(label string) map[string]any {
					return map[string]any{"label": label, "description": "about " + label}
				}
				return "I'll ask.", "AskUserQuestion", map[string]any{"questions": []any{
					map[string]any{"question": json.RawMessage(`"Which \ud83c color?"`), "header": "Color", "multiSelect": false, "options": []any{option("Red"), option("Blue & green")}},
					map[string]any{"question": "Which sizes?", "header": "Size", "multiSelect": true, "options": []any{option("S"), option("M")}}}}
			}}
			f, id := realFleet(t, model)
			f.paired(t, "device")
			started, _ := realAgent(t, f, id, model)
			read := func() hub.Agent {
				a, err := readAgent(t.Context(), f.db, id, started.Agent)
				check(t, err)
				return a
			}
			send := func(q Send) (s SendState, reads func() SendState) {
				t.Helper()
				q.Device, q.RID, q.Box, q.Agent, q.Run = "device", randomRID(), id, started.Agent, started.Run
				s, err := f.m.Send(t.Context(), q, 1<<10, 8)
				check(t, err)
				return s, func() SendState {
					s, _, err := ReadSend(t.Context(), f.db, "device", q.RID)
					check(t, err)
					return s
				}
			}
			send(Send{Kind: "text", Text: "Begin"})
			until(t, "the question", func() bool { return len(read().Questions) == 1 })
			asked := read().Questions[0]
			if asked.Kind != "ask" || len(asked.Parts) != 2 || !asked.Parts[1].Multiple {
				t.Fatalf("asked %+v", asked)
			}
			c.Send.Kind, c.Send.Question = "ask", asked.ID
			if s, _ := send(c.Send); s.State != "sending" {
				t.Fatalf("reads %+v", s)
			}
			if s, _ := send(c.Send); s.Reason != "question_answered" {
				t.Errorf("a second answer reads %+v", s)
			}
			until(t, "the turn's end", func() bool { return read().Status == "idle" })
			said, _ := got.Load().(string)
			_, said, _ = strings.Cut(said, `"tool_result"`) // without the question itself
			for _, want := range c.want {
				if b := asJSON(want); !strings.Contains(said, want) && !strings.Contains(said, string(b[1:len(b)-1])) {
					t.Errorf("the model wasn't told %q", want)
				}
			}
			all := f.appSays(t, "device")
			for _, s := range all {
				if s.Kind == "ask" && s.Reason == "" && s.Outcome != "delivered" {
					t.Errorf("reads %+v", s)
				}
			}
		})
	}
}

// The pinned Claude Code takes the user's words about a plan as what to change, and
// stays in plan mode. Once the next plan is approved, it acts.
func TestRealClaudePlanAnswer(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	ran := filepath.Join(t.TempDir(), "ran")
	file := regexp.MustCompile(`/[^"\\ ]*/\.claude/plans/[\w-]+\.md`)
	plan := func(said, text string) map[string]any {
		return map[string]any{"file_path": file.FindString(said), "content": text + "\n\n- One\n"}
	}
	model := &scriptedModel{act: func(said string) (string, string, map[string]any) {
		used := func(tool string) bool { return strings.Contains(said, "toolu_"+tool) }
		switch {
		case !used("EnterPlanMode"):
			return "I'll plan.", "EnterPlanMode", map[string]any{}
		case !used("Write"):
			return "I'll write it.", "Write", plan(said, "# The plan")
		case !used("ExitPlanMode"):
			return "Look.", "ExitPlanMode", map[string]any{}
		case strings.Contains(said, "Make it smaller") && !strings.Contains(said, "# A smaller plan"):
			return "I'll change it.", "Write", plan(said, "# A smaller plan")
		case !strings.Contains(said, "has approved your plan"):
			return "Look again.", "ExitPlanMode", map[string]any{}
		case !used("Bash"):
			return "I will.", "Bash", map[string]any{"command": "touch " + ran, "description": "act"}
		}
		return "done", "", nil
	}}
	f, id := realFleet(t, model)
	f.paired(t, "device")
	started, _ := realAgent(t, f, id, model)
	read := func() hub.Agent {
		a, err := readAgent(t.Context(), f.db, id, started.Agent)
		check(t, err)
		return a
	}
	send := func(q Send) (rid string) {
		t.Helper()
		q.Device, q.RID, q.Box, q.Agent, q.Run = "device", randomRID(), id, started.Agent, started.Run
		s, err := f.m.Send(t.Context(), q, 1<<10, 8)
		check(t, err)
		if s.State == "done" && s.Outcome != "delivered" {
			t.Fatalf("reads %+v", s)
		}
		return q.RID
	}
	// shown waits for this plan, and returns the question's ID.
	shown := func(text string) (question string) {
		t.Helper()
		until(t, text, func() bool {
			a := read()
			if len(a.Questions) != 1 || a.Questions[0].Kind != "plan" || strings.TrimSpace(a.Questions[0].Parts[0].Question) != text+"\n\n- One" {
				return false
			}
			question = a.Questions[0].ID
			return a.Mode == "plan"
		})
		return question
	}
	send(Send{Kind: "text", Text: "Make a plan"})
	first := send(Send{Kind: "ask", Question: shown("# The plan"), Text: "Make it smaller"})
	second := shown("# A smaller plan")
	if _, err := os.Stat(ran); err == nil {
		t.Error("words approved the plan")
	}
	last := send(Send{Kind: "ask", Question: second, Approve: true})
	until(t, "the command", func() bool { _, err := os.Stat(ran); return err == nil })
	until(t, "the turn's end", func() bool { return read().Status == "idle" })
	if a := read(); a.Mode != "" {
		t.Errorf("the agent is in mode %q", a.Mode)
	}
	for _, rid := range []string{first, last} {
		if s := f.appSays(t, "device")[rid]; s.Outcome != "delivered" {
			t.Errorf("reads %+v", s)
		}
	}
	// The conversation tells what became of each plan.
	saved := model.requests()
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(file.FindString(saved[len(saved)-1])), "../projects/*/*.jsonl"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	data, err := os.ReadFile(files[0])
	check(t, err)
	var plans []string
	sum := ""
	for line := range bytes.Lines(data) {
		row, err := transcript.Decode(line)
		check(t, err)
		for _, e := range rows.Parse(row, transcript.Context{}) {
			switch {
			case e.Call != nil && e.Call.Proposal != nil:
				plans, sum = append(plans, e.Call.Title), e.Call.Proposal.Sum
			case e.Result != nil && e.Result.Said != nil:
				plans = append(plans, e.Result.Status, e.Result.Said.Text)
			case e.Result != nil && e.Result.Approved != nil:
				plans = append(plans, e.Result.Status, fmt.Sprint(e.Result.Approved.Sum == sum))
			case e.Result != nil && e.Result.Status == "denied":
				plans = append(plans, e.Result.Status)
			}
		}
	}
	if got := strings.Join(plans, ", "); got != "The plan, denied, Make it smaller, A smaller plan, ok, true" {
		t.Errorf("the conversation tells %s", got)
	}
}
