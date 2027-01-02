package boxes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/testbin"
	"github.com/afq984/noclip/internal/transcript/conv"
)

const insideViews = "NOCLIP_TEST_REAL_VIEWS"

// A conversation of the pinned Claude Code, run in a real box process against a
// stand-in for Claude's API, as its open views give it: the text as it grows,
// then the same entries from the file, a reader that comes in the middle, a hub
// restart, and /clear. Everything runs where the only network is loopback.
func TestViewsRealClaude(t *testing.T) {
	if os.Getenv(insideViews) == "" {
		isolateViews(t)
		return
	}
	ifs, err := net.Interfaces()
	check(t, err)
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			t.Fatalf("network interface %s is reachable; refusing to run the CLI", i.Name)
		}
	}
	model := &gatedModel{gate: make(chan struct{})}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })

	f := newFleet(t, 1)
	unit := f.s.Unit
	f.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op == "stop" {
			f.mu.Lock()
			box := f.units[id]
			f.mu.Unlock()
			if box != nil { // as KillMode=control-group does
				endAll(t, box.Process.Pid)
			}
		}
		return unit(ctx, id, op)
	}
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte(fmt.Sprintf(`#!/bin/sh
export ANTHROPIC_BASE_URL=%[1]s ANTHROPIC_API_KEY=noclip-test-dummy HTTP_PROXY=%[1]s HTTPS_PROXY=%[1]s NO_PROXY=127.0.0.1,localhost
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1
exec /opt/claude "$@"
`, api.URL)), 0700))
	q := creation()
	q.Key, q.Harnesses = "Claude-1", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	id := made.ID
	f.ids = append(f.ids, id)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	intent := agentIntent("a", "a", "")
	intent.Harness, intent.Operation = "claude", "create"
	_, err = f.opened(t, id).startClaude(t.Context(), intent, scanRegistry, messaging{})
	check(t, err)
	say := func(key, text string) {
		t.Helper()
		var k child
		check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts WHERE agent='a' ORDER BY start_id DESC LIMIT 1").
			Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
		r := f.opened(t, id)
		held, err := r.holdPrompt(t.Context(), k, message(key), []promptBlock{{"text", "", []byte(text)}})
		check(t, err)
		_, err = r.dispatchPrompt(t.Context(), held, func(claude.Queue) (bool, error) { return true, nil })
		check(t, err)
	}
	open := func() *eyes {
		r, err := f.m.Converse(id, "a")
		check(t, err)
		return &eyes{r: r, have: map[int64]conv.Entry{}}
	}
	// shows waits until a reader's entries, told as below, are these.
	shows := func(e *eyes, what string, want ...string) {
		t.Helper()
		var got []string
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			e.look()
			if got = saidBy(e); slices.Equal(got, want) {
				return
			}
		}
		t.Fatalf("%s: the reader has %q, want %q (state %q)", what, got, want, e.state)
	}

	// Opened as the app does, before the agent is ready: it's empty, never at fault.
	first := open()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) || first.state != conv.Empty ||
		!strings.HasPrefix(f.run(t, id, "a"), "ready"); time.Sleep(10 * time.Millisecond) {
		first.look()
		if first.state != conv.Reading && first.state != conv.Empty {
			t.Fatalf("a starting agent's conversation is %q", first.state)
		}
		if time.Now().After(end.Add(20 * time.Second)) {
			t.Fatal("not ready and empty:", first.state, f.run(t, id, "a"))
		}
	}
	say("one", "@grow please")
	shows(first, "the text starts", "user @grow please", "text alpha  (writing)")
	growing := uids(first)
	second := open() // in the middle of the turn
	shows(second, "a second reader", "user @grow please", "text alpha  (writing)")
	model.gate <- struct{}{}
	shows(first, "the text grows", "user @grow please", "text alpha beta  (writing)")
	shows(second, "and for the second", "user @grow please", "text alpha beta  (writing)")
	if got := uids(first); !slices.Equal(got, growing) || slices.Contains(got, "") {
		t.Fatal("the uids changed as it grew:", growing, got)
	}
	model.gate <- struct{}{}
	whole := []string{"user @grow please", "text alpha beta gamma", "call Bash", "result tool-ran", "text done."}
	shows(first, "the turn", whole...)
	shows(second, "the turn, second", whole...)
	// Another view, so another read: all from the file.
	all := uids(first)
	first.r.Close()
	second.r.Close()
	f.hub(t) // the views and the manager end, and the box goes on
	f.opened(t, id)
	again := open()
	shows(again, "after a restart of the hub", whole...)
	if got := uids(again); !slices.Equal(got, all) || !slices.Equal(got[:2], growing) {
		t.Fatal("the uids from the file are", got, "and live they were", all, growing)
	}

	say("two", "and again")
	whole = append(whole, "user and again", "text done.")
	shows(again, "a turn after the restart", whole...)
	all, gen := uids(again), again.gen
	f.hub(t) // with the view open
	select {
	case <-again.r.News():
	default:
	}
	f.opened(t, id)
	again = open()
	shows(again, "after a restart with a view open", whole...)
	if got := uids(again); !slices.Equal(got, all) || again.gen == gen {
		t.Fatal("uids", got, "were", all, "gen", again.gen, gen)
	}

	// The agent goes on in another session, also for a new hub, a Stop and a Resume.
	before := again.of
	say("clear", "/clear")
	shows(again, "after /clear", "user /clear")
	say("three", "anew")
	whole = []string{"user /clear", "user anew", "text done."}
	shows(again, "a turn after /clear", whole...)
	if again.of == before || slices.Contains(uids(again), "") {
		t.Error("the conversation", again.of, "was", before, "with", uids(again))
	}
	f.hub(t)
	f.opened(t, id)
	again = open()
	shows(again, "after /clear and a restart", whole...)
	var run string
	check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE agent='a'").Scan(&run))
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop", Box: id, Agent: "a", Run: run}))
	until(t, "the stop", func() bool { return strings.HasSuffix(f.run(t, id, "a"), " ended") })
	_, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "resume", Box: id, Agent: "a", Run: run})
	check(t, err)
	until(t, "the resumed agent to be ready", func() bool {
		var ready bool
		err := f.db.DB.QueryRow("SELECT startup='ready' FROM box_drivers JOIN box_starts USING(box,job) JOIN box_processes USING(box,instance,process) WHERE disposition='live'").Scan(&ready)
		return err == nil && ready
	})
	say("four", "once more")
	shows(again, "after a Resume", append(whole, "user once more", "text done.")...)
	check(t, f.m.SetRunning(t.Context(), id, f.s, false))
	f.shows(t, id, "stopped  ")
}

// saidBy is a line for each event a reader has, in order.
func saidBy(e *eyes) (out []string) {
	for _, id := range slices.Sorted(maps.Keys(e.have)) {
		entry := e.have[id]
		for _, x := range entry.Events {
			line := "other"
			switch {
			case x.User != nil:
				line = "user " + x.User.Text
			case x.Text != nil:
				line = "text " + x.Text.Text
			case x.Call != nil:
				line = "call " + x.Call.Name
			case x.Result != nil:
				line = "result " + x.Result.Text
			case x.Notice != nil:
				line = "notice " + x.Notice.Code
			case x.Thinking != nil:
				line = "thinking"
			}
			if entry.Writing {
				line += " (writing)"
			}
			out = append(out, line)
		}
	}
	return out
}

func uids(e *eyes) (out []string) {
	for _, id := range slices.Sorted(maps.Keys(e.have)) {
		for _, x := range e.have[id].Events {
			out = append(out, x.UID)
		}
	}
	return out
}

// endAll sends SIGTERM to a box and all under it, and waits for them to end.
func endAll(t *testing.T, box int) {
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
	for _, pid := range all {
		syscall.Kill(pid, syscall.SIGTERM)
	}
	until(t, "the box's processes to end", func() bool {
		return !slices.ContainsFunc(all, func(pid int) bool {
			data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			return err == nil && !bytes.Contains(data, []byte(") Z "))
		})
	})
}

// isolateViews reruns this test with each pinned CLI, inside bubblewrap with the
// box program and no network but loopback.
func isolateViews(t *testing.T) {
	name := t.Name()
	testbin.EachClaude(t, func(t *testing.T, bin string) { isolateView(t, name, bin) })
}

func isolateView(t *testing.T, name, bin string) {
	program := testbin.RequireBinary(t, "NOCLIP_BOX_BIN")
	exe, err := os.Executable()
	check(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-net",
		"--unshare-ipc", "--unshare-uts", "--new-session", "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin",
		"--symlink", "usr/sbin", "/sbin", "--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--proc", "/proc",
		"--dev", "/dev", "--tmpfs", "/tmp", "--dir", "/etc", "--dir", "/run", "--dir", "/home",
		"--ro-bind", bin, "/opt/claude", "--ro-bind", program, "/opt/noclip-box", "--ro-bind", testbin.RequireBinary(t, "NOCLIP_OPS_BIN"), "/opt/noclip-ops", "--ro-bind", exe, "/opt/probe",
		"--chdir", "/tmp", "/opt/probe", "-test.run=^"+name+"$", "-test.v", "-test.timeout=90s")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp", "NOCLIP_BOX_BIN=/opt/noclip-box", "NOCLIP_OPS_BIN=/opt/noclip-ops", insideViews + "=1"}
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+name+" ")) {
		t.Fatalf("isolated run: %v", err)
	}
}

// gatedModel answers a message that says @grow with a text in three pieces, each
// after the test lets it through, and a command to run; and every other request
// with "done.".
type gatedModel struct {
	gate chan struct{}
}

func (m *gatedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model    string
		Stream   bool
		Messages []json.RawMessage
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" || json.Unmarshal(body, &req) != nil || len(req.Messages) == 0 {
		http.NotFound(w, r)
		return
	}
	// The CLI adds messages of its own, so the newest one needn't be the prompt.
	all := string(body)
	id := "msg_" + claude.LineID("test", "message", string(req.Messages[len(req.Messages)-1]))[:8]
	message := map[string]any{"id": id, "type": "message", "role": "assistant", "model": req.Model,
		"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}
	if !req.Stream {
		message["content"], message["stop_reason"] = []any{map[string]string{"type": "text", "text": "ok"}}, "end_turn"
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
	message["content"], message["stop_reason"] = []any{}, nil
	event("message_start", map[string]any{"message": message})
	block := func(index int, start map[string]any, deltas ...map[string]any) {
		event("content_block_start", map[string]any{"index": index, "content_block": start})
		for _, d := range deltas {
			event("content_block_delta", map[string]any{"index": index, "delta": d})
		}
	}
	text := func(s string) map[string]any { return map[string]any{"type": "text_delta", "text": s} }
	stop := "end_turn"
	if strings.Contains(all, "@grow") && !strings.Contains(all, "tool_result") {
		block(0, map[string]any{"type": "text", "text": ""}, text("alpha "))
		for _, piece := range []string{"beta ", "gamma"} {
			select {
			case <-m.gate:
			case <-r.Context().Done():
				return
			}
			event("content_block_delta", map[string]any{"index": 0, "delta": text(piece)})
		}
		event("content_block_stop", map[string]any{"index": 0})
		block(1, map[string]any{"type": "tool_use", "id": "toolu_views", "name": "Bash", "input": map[string]any{}},
			map[string]any{"type": "input_json_delta", "partial_json": `{"command":"echo tool-ran"}`})
		event("content_block_stop", map[string]any{"index": 1})
		stop = "tool_use"
	} else {
		block(0, map[string]any{"type": "text", "text": ""}, text("done."))
		event("content_block_stop", map[string]any{"index": 0})
	}
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]any{})
}
