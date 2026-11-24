package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afq984/noclip/internal/testherdr"
)

func init() {
	if len(os.Args) >= 3 && os.Args[0] == "/opt/probe" && os.Args[1] == "v17-command" {
		os.Exit(v17Command(os.Args[2]))
	}
}

func v17Command(marker string) int {
	if err := os.WriteFile(marker, []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for range 1500 {
		if _, err := os.Stat(marker + ".go"); err == nil {
			fmt.Println("daemon command fixture returned")
			return 0
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Fprintln(os.Stderr, "daemon command fixture timed out")
	return 1
}

type v17Control struct {
	ws  *websocket.Conn
	log string
	id  int
}

func v17ControlSocket(c *v2Codex) string {
	return c.home + "/app-server-control/app-server-control.sock"
}

func v17OpenControl(t *testing.T, c *v2Codex) *v17Control {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	socket := v17ControlSocket(c)
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(8 << 20)
	t.Cleanup(func() { ws.CloseNow() })
	control := &v17Control{ws: ws, log: v2Evidence(t, "control.jsonl")}
	control.call(t, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "fixture", "version": "1.0.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	})
	control.write(t, ctx, map[string]any{"method": "initialized"})
	return control
}

func (c *v17Control) write(t *testing.T, ctx context.Context, frame map[string]any) {
	t.Helper()
	v2Append(c.log, map[string]any{"direction": "send", "at": time.Now(), "frame": frame})
	if err := c.ws.Write(ctx, websocket.MessageText, []byte(mustJSON(frame))); err != nil {
		t.Fatal(err)
	}
}

func (c *v17Control) call(t *testing.T, method string, params map[string]any) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	c.id++
	request := map[string]any{"id": c.id, "method": method, "params": params}
	c.write(t, ctx, request)
	for {
		_, raw, err := c.ws.Read(ctx)
		if err != nil {
			t.Fatalf("control %s: %v", method, err)
		}
		var reply struct {
			ID     int
			Result json.RawMessage
			Error  json.RawMessage
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatal(err)
		}
		v2Append(c.log, map[string]any{"direction": "receive", "at": time.Now(), "frame": json.RawMessage(raw)})
		if reply.ID == c.id {
			if reply.Error != nil {
				t.Logf("%s error: %s", method, reply.Error)
			} else {
				t.Logf("%s %s -> %s", method, mustJSON(params), raw)
			}
			return reply.Result
		}
	}
}

func v17ProtoSchema(t *testing.T, c *v2Codex) {
	t.Helper()
	dir := c.Home + "/schema"
	cmd := exec.Command(os.Getenv("NOCLIP_CODEX_BIN"), "app-server", "generate-json-schema", "--out", dir, "--experimental")
	cmd.Env = c.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("experimental schema export: %s (%v)", out, err)
		cmd = exec.Command(os.Getenv("NOCLIP_CODEX_BIN"), "app-server", "generate-json-schema", "--out", dir)
		cmd.Env = c.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("schema export: %s (%v)", out, err)
		}
	}
	var methods []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		switch entry.Name() {
		case "ClientRequest.json", "ServerNotification.json", "ThreadItem.json", "ThreadReadResponse.json", "ThreadBackgroundTerminalsListResponse.json", "ThreadItemsListResponse.json":
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			write(t, v2Evidence(t, "schema-"+strings.ReplaceAll(rel, "/", "-")), raw, 0600)
			if entry.Name() == "ClientRequest.json" {
				var schema struct {
					OneOf []struct {
						Properties map[string]struct{ Enum []string }
					}
				}
				if err := json.Unmarshal(raw, &schema); err != nil {
					return err
				}
				for _, option := range schema.OneOf {
					methods = append(methods, option.Properties["method"].Enum...)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(methods) == 0 {
		t.Fatal("schema contained no client request methods")
	}
	sort.Strings(methods)
	t.Logf("pinned client methods: %s", mustJSON(methods))
}

func v17Process(t *testing.T, marker, thread string) []v2Process {
	t.Helper()
	var chain []v2Process
	realWait(t, "daemon command PID in outer namespace", func() bool {
		chain = v2FindPeer("v17-command", marker)
		return len(chain) >= 2
	})
	type info struct {
		v2Process
		Cwd    string   `json:"cwd"`
		Cgroup string   `json:"cgroup"`
		Codex  []string `json:"codex_env"`
		UIDs   string   `json:"uids"`
	}
	var processes []info
	for _, proc := range chain {
		dir := fmt.Sprintf("/proc/%d", proc.PID)
		cwd, _ := os.Readlink(dir + "/cwd")
		cgroup, _ := os.ReadFile(dir + "/cgroup")
		environment, _ := os.ReadFile(dir + "/environ")
		status, _ := os.ReadFile(dir + "/status")
		record := info{v2Process: proc, Cwd: cwd, Cgroup: strings.TrimSpace(string(cgroup))}
		for _, value := range strings.Split(string(environment), "\x00") {
			if strings.HasPrefix(value, "CODEX_") {
				record.Codex = append(record.Codex, value)
			}
		}
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "Uid:") {
				record.UIDs = strings.TrimSpace(strings.TrimPrefix(line, "Uid:"))
			}
		}
		processes = append(processes, record)
		for i, arg := range proc.Argv {
			if j := strings.Index(arg, thread); j >= 0 {
				t.Logf("pid %d argv[%d] thread match: %q", proc.PID, i, arg[max(j-55, 0):min(j+len(thread)+28, len(arg))])
			}
		}
		if len(proc.Argv) > 0 {
			t.Logf("pid %d %s cwd=%q cgroup=%q uid=%s CODEX_*=%s", proc.PID, proc.Argv[0], cwd, record.Cgroup, record.UIDs, mustJSON(record.Codex))
		}
	}
	write(t, v2Evidence(t, filepath.Base(marker)+"-processes.json"), []byte(mustJSON(processes)), 0600)
	return chain
}

func v17CommandReply(id, marker string, tty bool) responsesReply {
	command := "/opt/probe v17-command " + testherdr.Quote(marker)
	js := `// @exec: {"yield_time_ms": 30000}
let result = await tools.exec_command(` + mustJSON(map[string]any{"cmd": command, "yield_time_ms": 1000, "tty": tty}) + `);
while (result.session_id != null) {
  result = await tools.write_stdin({session_id: result.session_id, chars: "", yield_time_ms: 5000});
}
text(result);`
	return responsesReply{items: []map[string]any{responsesCustomTool("exec", id, js)}}
}

func v17ObserveCommand(t *testing.T, ctl *v17Control, thread, marker string) {
	t.Helper()
	realWait(t, "daemon command fixture started", func() bool { _, err := os.Stat(marker); return err == nil })
	chain := v17Process(t, marker, thread)
	ctl.call(t, "thread/read", map[string]any{"threadId": thread, "includeTurns": true})
	ctl.call(t, "thread/loaded/list", map[string]any{})
	// Let unified exec return its session handle while Code Mode waits on it.
	time.Sleep(1200 * time.Millisecond)
	var terminals struct {
		Data []struct {
			ItemID    string
			ProcessID string
			OsPID     *int
		}
	}
	background := ctl.call(t, "thread/backgroundTerminals/list", map[string]any{"threadId": thread})
	if err := json.Unmarshal(background, &terminals); err != nil {
		t.Fatalf("read background terminal list: %s (%v)", background, err)
	}
	for _, terminal := range terminals.Data {
		var hop string
		if terminal.OsPID != nil {
			for _, step := range chain {
				if step.PID == *terminal.OsPID {
					hop = step.Comm
					break
				}
			}
		}
		t.Logf("background item %s processId=%s osPid=%s matches chain hop=%q", terminal.ItemID,
			terminal.ProcessID, mustJSON(terminal.OsPID), hop)
	}
	ctl.call(t, "thread/items/list", map[string]any{"threadId": thread})
	write(t, marker+".go", nil, 0600)
}

func v17Turn(t *testing.T, ctl *v17Control, thread, prompt string) time.Time {
	t.Helper()
	start := time.Now()
	ctl.call(t, "turn/start", map[string]any{
		"threadId": thread, "input": []any{map[string]string{"type": "text", "text": prompt}},
	})
	return start
}

func v17WaitIdle(t *testing.T, ctl *v17Control, thread string) {
	t.Helper()
	realWait(t, "daemon thread idle", func() bool {
		var read struct {
			Thread struct{ Status struct{ Type string } }
		}
		result := ctl.call(t, "thread/read", map[string]any{"threadId": thread, "includeTurns": false})
		if err := json.Unmarshal(result, &read); err != nil {
			t.Fatalf("read idle status: %s (%v)", result, err)
		}
		return read.Thread.Status.Type == "idle"
	})
}

func v17Seen(stub *responsesStub, message string, after time.Time) time.Time {
	for _, req := range stub.snapshot() {
		if !req.At.Before(after) && req.promptCount(message) > 0 {
			return req.At
		}
	}
	return time.Time{}
}

func v17Wake(t *testing.T, stub *responsesStub, pane *testherdr.Machine, message, reply string, start time.Time) {
	t.Helper()
	var model time.Time
	seen := realAwait(4*time.Second, func() bool {
		model = v17Seen(stub, message, start)
		return !model.IsZero()
	})
	if !seen {
		t.Logf("wake %q: no model request within 4s", message)
		return
	}
	shown := realAwait(4*time.Second, func() bool { return strings.Contains(realScreen(pane), reply) })
	t.Logf("wake %q: model after %s, attached TUI reply=%t at %s", message, model.Sub(start), shown, time.Since(start))
	v2Screen(t, pane, strings.ReplaceAll(strings.ToLower(message), " ", "-"))
}

func TestRealCodexDaemonIdentity(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	const prompt = "Inspect the resumed daemon thread"
	const commandReply = "Daemon command fixture finished."
	const queueResume, rpcPrompt, queuePlain = "Wake with queue resume", "Wake with turn start", "Wake with plain queue"
	const queueResumeReply, rpcReply, queuePlainReply = "Resume queue delivered.", "RPC wake delivered.", "Plain queue delivered."
	stub := newResponsesStub(t, responsesReply{}, responsesReply{}, responsesReply{text: commandReply},
		responsesReply{text: queueResumeReply}, responsesReply{text: rpcReply}, responsesReply{text: queuePlainReply})
	c := v2NewCodex(t, stub, []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"}, 4)
	pipeMarker, ttyMarker := c.project+"/daemon-pipe-ready", c.project+"/daemon-tty-ready"
	stub.replies[0] = v17CommandReply("daemon-pipe", pipeMarker, false)
	stub.replies[1] = v17CommandReply("daemon-tty", ttyMarker, true)
	c.launch(t, c.Machine, "-s workspace-write -a never")
	ready := func() bool {
		info, err := os.Stat(v17ControlSocket(c))
		return err == nil && info.Mode()&os.ModeSocket != 0
	}
	var starterThread string
	if !realAwait(2*time.Second, ready) {
		const startup = "Start the daemon control socket fixture"
		const reply = "Daemon starter fixture finished."
		stub.mu.Lock()
		stub.replies = append([]responsesReply{{text: reply}}, stub.replies...)
		stub.mu.Unlock()
		realPrompt(t, c.Machine, startup)
		realWait(t, "daemon starter reply", func() bool { return strings.Contains(realScreen(c.Machine), reply) })
		_, starterThread = c.rollout(t, startup)
		t.Logf("starter pane primed control socket, starter thread %s", starterThread)
	}
	realWait(t, "daemon control socket", ready)
	ctl := v17OpenControl(t, c)
	v17ProtoSchema(t, c)

	var started struct {
		Thread struct{ ID string }
	}
	startedJSON := ctl.call(t, "thread/start", map[string]any{
		"cwd": c.project, "modelProvider": "fixture", "approvalPolicy": "never", "sandbox": "workspace-write",
	})
	if err := json.Unmarshal(startedJSON, &started); err != nil || started.Thread.ID == "" {
		t.Fatalf("thread/start returned no thread: %s (%v)", startedJSON, err)
	}
	thread := started.Thread.ID
	attach := func() (*testherdr.Machine, bool) {
		t.Helper()
		pane := v2WorkspacePane(t, c.Machine)
		t.Logf("attach in pane %s: codex resume %s", pane.Pane, thread)
		c.start(pane, "resume "+testherdr.Quote(thread))
		ok := realAwait(4*time.Second, func() bool {
			screen := realScreen(pane)
			return strings.Contains(screen, "›") && strings.Contains(screen, "? for shortcuts") &&
				!strings.Contains(screen, "Resuming session")
		})
		return pane, ok
	}
	pane, attached := attach()
	if !attached {
		t.Logf("fresh thread did not reach a composer:\n%s", v2Screen(t, pane, "fresh-attach"))
		stub.mu.Lock()
		stub.replies = append([]responsesReply{{text: "Daemon thread primed."}}, stub.replies...)
		stub.mu.Unlock()
		start := v17Turn(t, ctl, thread, "Prime the daemon thread")
		realWait(t, "API primer model request", func() bool { return !v17Seen(stub, "Prime the daemon thread", start).IsZero() })
		realWait(t, "API primer Stop", func() bool { return len(v2Calls(c.log, "Stop")) > 0 })
		pane, attached = attach()
	}
	if !attached {
		t.Fatalf("could not attach to daemon thread: %s", v2Screen(t, pane, "attach-failed"))
	}
	v2Screen(t, pane, "attached")
	realPrompt(t, pane, prompt)
	v17ObserveCommand(t, ctl, thread, pipeMarker)
	v17ObserveCommand(t, ctl, thread, ttyMarker)
	realWait(t, "resumed pane reply", func() bool { return strings.Contains(realScreen(pane), commandReply) })
	path, actual := c.rollout(t, prompt)
	if actual != thread {
		t.Fatalf("resumed prompt rollout id = %s, API thread id = %s", actual, thread)
	}
	t.Logf("resumed prompt written under API thread id %s", actual)
	ctl.call(t, "thread/backgroundTerminals/list", map[string]any{"threadId": thread})
	realWait(t, "daemon Stop hook", func() bool {
		for _, call := range v2Calls(c.log, "Stop") {
			if strings.Contains(string(call.Input), commandReply) {
				return true
			}
		}
		return false
	})
	v17WaitIdle(t, ctl, thread)
	v17Wake(t, stub, pane, queueResume, queueResumeReply, c.queue(t, thread, queueResume, true))
	v17WaitIdle(t, ctl, thread)
	v17Wake(t, stub, pane, rpcPrompt, rpcReply, v17Turn(t, ctl, thread, rpcPrompt))
	v17WaitIdle(t, ctl, thread)
	v17Wake(t, stub, pane, queuePlain, queuePlainReply, c.queue(t, thread, queuePlain, false))
	ctl.call(t, "thread/read", map[string]any{"threadId": thread, "includeTurns": true})
	for _, call := range v2Calls(c.log, "") {
		var input struct {
			SessionID string `json:"session_id"`
			TurnID    string `json:"turn_id"`
		}
		if err := json.Unmarshal(call.Input, &input); err != nil {
			t.Fatal(err)
		}
		if starterThread != "" && input.SessionID == starterThread {
			continue
		}
		if input.SessionID != thread {
			t.Errorf("%s session_id = %q, API thread id = %q", call.event(), input.SessionID, thread)
		}
		t.Logf("%s session_id=%s turn_id=%s parent=%s", call.event(), input.SessionID, input.TurnID, call.Chain[0].Comm)
	}
	c.saveTurn(t, path, stub)
}
