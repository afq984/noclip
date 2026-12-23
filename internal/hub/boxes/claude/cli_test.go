package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/testherdr"
)

// pixel is a one-pixel PNG.
var pixel = []byte("\x89\x50\x4e\x47\x0d\x0a\x1a\x0a\x00\x00\x00\x0d\x49\x48\x44\x52\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90\x77\x53\xde" +
	"\x00\x00\x00\x0c\x49\x44\x41\x54\x78\x9c\x63\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\xc9\xfe\x92\xef\x00\x00\x00\x00\x49\x45\x4e\x44\xae\x42\x60\x82")

// TestCLIAcceptsLines runs each pinned Claude Code against a local
// Messages stub, inside bubblewrap with no network but loopback and a fresh
// home. It checks each line this package builds, and each start's command.
func TestCLIAcceptsLines(t *testing.T) {
	if os.Getenv("NOCLIP_CLAUDE_INSIDE") != "1" {
		sandbox(t)
		return
	}
	loopbackOnly(t)
	stub := &stub{}
	api := httptest.NewServer(stub)
	defer api.Close()
	const home, box = "/home/probe", "b-0123456789abcdef"
	folder := home + "/project"
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	const programs = "/tmp/programs"
	if err := errors.Join(os.Mkdir(programs, 0700), os.WriteFile(programs+"/noclip-msg", []byte("#!/bin/sh\necho noclip-msg took $1\n"), 0700)); err != nil {
		t.Fatal(err)
	}
	session, err := NewSession()
	if err != nil {
		t.Fatal(err)
	}
	run := func(op Operation, snap Snapshot, job string, steps func(*cli)) {
		t.Helper()
		start := Start{Operation: op, Session: session, Folder: folder, Mode: ModeNoAsk, StockText: "Stock text " + job + ".", Snapshot: snap, Programs: programs}
		cmd, err := Command(home, start)
		if err != nil {
			t.Fatal(err)
		}
		c := startCLI(t, cmd, api.URL)
		init := must(t)(InitializeLine(LineID(box, "hub", "init:"+job)))
		c.write(init)
		c.await(func(f frame) bool {
			return f.Type == "control_response" && f.Response.RequestID == init.ID && f.Response.Subtype == "success"
		})
		steps(c)
		c.close()
	}
	run(Create, SnapshotDefault, "j-1", func(c *cli) {
		p := must(t)(PromptLine(LineID(box, "device:d-1", "k-1"), []Block{{Text: "hello"}, {MediaType: "image/png", Data: pixel}}))
		c.write(p)
		c.await(lifecycle(p.ID, "completed"))
		if !stub.sawImage() {
			t.Error("the image block didn't reach the model")
		}
		// The child's actual environment, seen by its Bash tool: nothing of this test's own.
		// noclip's programs are found there, and rm is one that removes.
		env := must(t)(PromptLine(LineID(box, "device:d-1", "k-env"), []Block{{Text: "@env"}}))
		c.write(env)
		c.await(lifecycle(env.ID, "completed"))
		seen := stub.toolOutput()
		if !strings.Contains(seen, "\nnoclip-msg took this\n") || !strings.Contains(seen, "\nremoved") {
			t.Errorf("noclip-msg or rm doesn't work:\n%s", seen)
		}
		// Claude Code may put one folder of its own before PATH, with an rm that guards the home.
		seen = regexp.MustCompile(`(?m)^PATH=`+home+`/\.claude/rm-guard/[0-9a-f]{32}:`).ReplaceAllString(seen, "PATH=")
		for _, v := range append(slices.Clone(c.cmd.Env[:4]), "ANTHROPIC_BASE_URL="+api.URL) {
			if !strings.Contains(seen, v+"\n") {
				t.Errorf("the child's environment lacks %q:\n%s", v, seen)
			}
		}
		for _, v := range []string{"NOCLIP_CLAUDE_INSIDE", "TMPDIR=/tmp"} {
			if strings.Contains(seen, v) {
				t.Errorf("the child inherited %q", v)
			}
		}
		// Stop now's interrupt cancels a queued prompt; the plain one only ends the turn.
		slow := must(t)(PromptLine(LineID(box, "device:d-1", "k-2"), []Block{{Text: "@slow"}}))
		c.write(slow)
		c.await(func(f frame) bool { return f.Type == "stream_event" })
		queued := must(t)(PromptLine(LineID(box, "device:d-1", "k-3"), []Block{{Text: "queued"}}))
		c.write(queued)
		c.await(lifecycle(queued.ID, "queued"))
		stop := must(t)(InterruptLine(LineID(box, "device:d-1", "k-4"), true))
		c.write(stop)
		c.await(lifecycle(queued.ID, "cancelled"))
		c.await(func(f frame) bool { return f.Type == "result" && f.Subtype == "error_during_execution" })
		slow = must(t)(PromptLine(LineID(box, "device:d-1", "k-5"), []Block{{Text: "@slow"}}))
		c.write(slow)
		c.await(func(f frame) bool { return f.Type == "stream_event" })
		plain := must(t)(InterruptLine(LineID(box, "device:d-1", "k-6"), false))
		c.write(plain)
		c.await(func(f frame) bool { return f.Type == "control_response" && f.Response.RequestID == plain.ID })
		c.await(lifecycle(slow.ID, "cancelled"))
	})
	for _, r := range []struct {
		op   Operation
		snap Snapshot
		job  string
	}{{Resume, SnapshotDefault, "j-2"}, {Attach, SnapshotOff, "j-3"}} {
		run(r.op, r.snap, r.job, func(c *cli) {
			p := must(t)(PromptLine(LineID(box, "device:d-1", "k-"+r.job), []Block{{Text: "again"}}))
			c.write(p)
			c.await(func(f frame) bool { return f.Type == "system" && f.Subtype == "init" && f.SessionID == session })
			c.await(lifecycle(p.ID, "completed"))
		})
	}
	// The recorded system prompt keeps the first start's text; snapshots off renders this start's.
	if got := stub.stockTexts(); !slices.Equal(got, []string{"j-1", "j-1", "j-1", "j-1", "j-1", "j-1", "j-3"}) {
		t.Errorf("stock text per model request: %q", got)
	}
}

func must(t *testing.T) func(Line, error) Line {
	return func(l Line, err error) Line {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
}

func lifecycle(id, state string) func(frame) bool {
	return func(f frame) bool { return f.Type == "command_lifecycle" && f.CommandUUID == id && f.State == state }
}

type frame struct {
	Type, Subtype, State string
	SessionID            string `json:"session_id"`
	CommandUUID          string `json:"command_uuid"`
	raw                  []byte
	Response             struct {
		Subtype   string
		RequestID string `json:"request_id"`
	}
}

type cli struct {
	t      *testing.T
	cmd    *exec.Cmd
	in     io.WriteCloser
	frames chan frame // closed once the child has exited and its output is copied
	stderr strings.Builder
	stdout []byte       // every line the child wrote, read only after frames closes
	wrote  []string     // the line IDs of every input written
	saw    func([]byte) // each line, as await and close take it
}

// startCLI runs a start's command as the box process would, adding only the
// stub's address and a dummy key, and checks the child's actual environment.
func startCLI(t *testing.T, command client.Command, api string) *cli {
	t.Helper()
	env := append(slices.Clone(command.Env), "ANTHROPIC_BASE_URL="+api, "ANTHROPIC_API_KEY=noclip-test-dummy",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"HTTP_PROXY="+api, "HTTPS_PROXY="+api, "NO_PROXY=127.0.0.1,localhost")
	c := &cli{t: t, frames: make(chan frame, 1024)}
	c.cmd = exec.Command(command.Args[0], command.Args[1:]...)
	c.cmd.Env, c.cmd.Dir, c.cmd.Stderr = env, command.Dir, &c.stderr
	var err error
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		r := bufio.NewReaderSize(out, 1<<20)
		for {
			b, err := r.ReadBytes('\n')
			c.stdout = append(c.stdout, b...)
			f := frame{raw: b}
			if len(b) > 0 && json.Unmarshal(b, &f) == nil {
				c.frames <- f
			}
			if err != nil {
				break
			}
		}
		// Wait joins the copy into stderr, which is read only after frames closes.
		c.cmd.Wait()
		close(c.frames)
	}()
	return c
}

func (c *cli) write(l Line) {
	c.t.Helper()
	if _, err := c.in.Write(l.Bytes); err != nil {
		c.t.Fatal(err)
	}
	c.wrote = append(c.wrote, l.ID)
}

func (c *cli) await(match func(frame) bool) {
	c.t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.t.Fatalf("the CLI's output ended first; stderr: %s", c.stderr.String())
			}
			if c.saw != nil {
				c.saw(f.raw)
			}
			if match(f) {
				return
			}
		case <-deadline:
			c.t.Fatal("timed out waiting for a frame")
		}
	}
}

func (c *cli) close() {
	c.t.Helper()
	c.in.Close()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.decoded()
				return
			}
			if c.saw != nil {
				c.saw(f.raw)
			}
		case <-deadline:
			c.cmd.Process.Kill()
			c.t.Fatal("the CLI didn't exit after its input closed")
		}
	}
}

// decoded checks the decoder against everything the live CLI wrote: every
// input written has a receipt or a control reply naming it, no turn is left
// open, and nothing is a fault.
func (c *cli) decoded() {
	c.t.Helper()
	session := c.cmd.Args[slices.IndexFunc(c.cmd.Args, func(a string) bool { return a == "--session-id" || a == "--resume" })+1]
	o, err := Decode(Input{Session: session, Stdout: c.stdout, StdoutEOF: true})
	var st state
	if err != nil || o.Stdout != int64(len(c.stdout)) || len(o.Faults) > 0 || json.Unmarshal(o.State, &st) != nil || st.Turn != nil {
		c.t.Fatalf("decoding the CLI's output: %d of %d, %v %v %+v", o.Stdout, len(c.stdout), o.Faults, err, st.Turn)
	}
	named := map[string]bool{}
	for _, x := range o.Observations {
		if _, ok := Suspends(x); ok {
			c.t.Errorf("refused %+v", x)
		}
		if x.Kind == "receipt" || x.Kind == "control" {
			named[x.Correlation] = true
		}
	}
	for _, id := range c.wrote {
		if !named[id] {
			c.t.Errorf("no receipt or reply for input %s", id)
		}
	}
}

// stub answers the Messages API: "ok", or for "@slow" a stream that runs
// until the client goes away.
type stub struct {
	mu     sync.Mutex
	image  bool
	stocks []string
	tool   string

	results map[string]string // tool results by tool use ID, for TestCLIRefusal
	tried   map[string]bool
}

func (s *stub) sawImage() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.image }

func (s *stub) stockTexts() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.stocks) }

func (s *stub) toolOutput() string { s.mu.Lock(); defer s.mu.Unlock(); return s.tool }

func (s *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model    string
		Stream   bool
		System   json.RawMessage
		Messages []stubMessage
	}
	if r.Method != "POST" || !strings.HasPrefix(r.URL.Path, "/v1/messages") || json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&req) != nil {
		http.Error(w, "unexpected request", http.StatusNotFound)
		return
	}
	if r.URL.Path == "/v1/messages/count_tokens" {
		fmt.Fprint(w, `{"input_tokens":1000}`)
		return
	}
	last := ""
	if n := len(req.Messages); n > 0 {
		last = string(req.Messages[n-1].Content)
	}
	var result []struct {
		Type    string
		Content json.RawMessage
	}
	json.Unmarshal([]byte(last), &result)
	s.mu.Lock()
	for _, m := range req.Messages {
		s.image = s.image || strings.Contains(string(m.Content), `"type":"image"`)
	}
	for _, b := range result {
		if b.Type == "tool_result" {
			var out string
			if json.Unmarshal(b.Content, &out) != nil {
				out = string(b.Content)
			}
			s.tool = out
		}
	}
	job := "none"
	if i := strings.Index(string(req.System), "Stock text j-"); i >= 0 {
		job = strings.SplitN(string(req.System)[i+len("Stock text "):], ".", 2)[0]
	}
	s.stocks = append(s.stocks, job)
	s.mu.Unlock()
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
	if tool, mark, input := s.asks(req.Messages); tool != "" {
		if mark == "sub" {
			time.Sleep(3 * time.Second) // the main turn ends first
		}
		args, _ := json.Marshal(input)
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_" + mark, "name": tool, "input": map[string]any{}}})
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(args)}})
		event("content_block_stop", map[string]any{"index": 0})
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 1}})
		event("message_stop", map[string]any{})
		return
	}
	if strings.Contains(last, "@env") && !strings.Contains(last, "tool_result") {
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_env", "name": "Bash", "input": map[string]any{}}})
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": `{"command":"env; noclip-msg this; touch made && rm made && [ ! -e made ] && echo removed","description":"environment"}`}})
		event("content_block_stop", map[string]any{"index": 0})
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 1}})
		event("message_stop", map[string]any{})
		return
	}
	event("content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": "ok"}})
	if strings.Contains(last, "@slow") {
		for i := 0; i < 300; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(100 * time.Millisecond):
				event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": " more"}})
			}
		}
	}
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]any{})
}

type stubMessage = struct {
	Role    string
	Content json.RawMessage
}

// asks keeps each tool's result, and gives the tool call that the newest
// prompt of TestCLIRefusal makes the model try, once. The CLI merges and
// surrounds prompts with messages of its own.
func (s *stub) asks(messages []stubMessage) (tool, mark string, input map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.results == nil {
		s.results, s.tried = map[string]string{}, map[string]bool{}
	}
	for _, m := range messages {
		var blocks []struct {
			Type, Text string
			ID         string `json:"tool_use_id"`
			Content    any
		}
		if m.Role != "user" || json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				s.results[b.ID] = fmt.Sprint(b.Content)
			} else if rest, ok := strings.CutPrefix(b.Text, "@"); ok && strings.HasSuffix(rest, " now") {
				mark = strings.TrimSuffix(rest, " now")
			}
		}
	}
	command, ok := map[string]string{"rule": "touch ruled", "hook": "echo hooked", "sub": "echo hooked too",
		"rm": "rm -rf $NOCLIP_UNSET/$NOCLIP_UNSET_TOO", "background": ""}[mark]
	if !ok || s.tried[mark] {
		return "", "", nil
	}
	s.tried[mark] = true
	if command == "" {
		return "Agent", mark, map[string]any{"description": "background", "prompt": "@sub now", "subagent_type": "general-purpose",
			"run_in_background": true}
	}
	return "Bash", mark, map[string]any{"command": command, "description": mark}
}

func (s *stub) result(mark string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.results["toolu_"+mark]
}

// TestCLIRefusal has the pinned Claude Code, in the mode that doesn't ask, ask
// for each of the three causes, in the main turn and from a subagent after the
// turn's end. Each is refused with the line built from the decoder's finding,
// and the refused step's result is that text.
func TestCLIRefusal(t *testing.T) {
	if os.Getenv("NOCLIP_CLAUDE_INSIDE") != "1" {
		sandbox(t)
		return
	}
	loopbackOnly(t)
	stub := &stub{}
	api := httptest.NewServer(stub)
	defer api.Close()
	const home, box = "/home/probe", "b-0123456789abcdef"
	folder := home + "/project"
	for _, dir := range []string{folder, home + "/.claude"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	hook := `case "$(cat)" in *hooked*) echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"the hook says so"}}';; esac`
	settings, _ := json.Marshal(map[string]any{"permissions": map[string]any{"ask": []string{"Bash(touch:*)"}},
		"hooks": map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Bash",
			"hooks": []any{map[string]string{"type": "command", "command": hook}}}}}})
	if err := os.WriteFile(home+"/.claude/settings.json", settings, 0600); err != nil {
		t.Fatal(err)
	}
	session, err := NewSession()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(home, Start{Operation: Create, Session: session, Folder: folder, Mode: ModeNoAsk,
		StockText: "Stock text j-1.", Snapshot: SnapshotDefault})
	if err != nil {
		t.Fatal(err)
	}
	c := startCLI(t, cmd, api.URL)
	init := must(t)(InitializeLine(LineID(box, "hub", "init:j-1")))
	c.write(init)
	c.await(func(f frame) bool { return f.Type == "control_response" && f.Response.RequestID == init.ID })
	var refused []string
	ended := false
	c.saw = func(raw []byte) {
		var f struct {
			Type    string
			Request struct {
				ToolName string `json:"tool_name"`
			}
		}
		if json.Unmarshal(raw, &f) != nil || f.Type != "control_request" {
			return
		}
		t.Logf("asked: %s", raw)
		o, err := Decode(Input{Session: session, Stdout: raw})
		if err != nil || len(o.Observations) != 1 || o.Observations[0].Kind != "permission" {
			t.Fatalf("not a permission request: %v %+v", err, o.Observations)
		}
		var p struct {
			Reason string `json:"decision_reason"`
		}
		json.Unmarshal(o.Observations[0].Payload, &p)
		request := o.Observations[0].Question
		no := must(t)(RefuseLine(LineID(box, "hub", "refuse:"+request), request, p.Reason))
		if _, err := c.in.Write(no.Bytes); err != nil {
			t.Fatal(err)
		}
		refused = append(refused, f.Request.ToolName)
	}
	for _, mark := range []string{"@rule", "@hook", "@rm", "@background"} {
		p := must(t)(PromptLine(LineID(box, "device:d-1", mark), []Block{{Text: mark + " now"}}))
		c.write(p)
		before := len(refused)
		c.await(func(f frame) bool { return f.Type == "result" })
		if mark == "@background" {
			if ended = len(refused) == before; !ended {
				t.Error("the subagent asked before the turn ended")
			}
			c.await(func(frame) bool { return len(refused) > before })
		} else if len(refused) != before+1 {
			t.Fatalf("%s: asked %d times", mark, len(refused)-before)
		}
		tried := strings.TrimPrefix(mark, "@")
		if mark == "@background" {
			tried = "sub"
		}
		// The result reaches the model in its next request, which may follow the turn's end.
		for deadline := time.Now().Add(20 * time.Second); stub.result(tried) == "" && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
		out := stub.result(tried)
		t.Logf("%s: the step's result: %q", mark, out)
		if !strings.Contains(out, "noclip refused this") {
			t.Errorf("%s: the refused step says %q", mark, out)
		}
	}
	if _, err := os.Stat(folder + "/ruled"); err == nil {
		t.Error("the refused command ran")
	}
}

// sandbox reruns this test with each pinned CLI inside bubblewrap: a fresh home
// with the CLI at the path the launcher mounts it, and no network but loopback.
func sandbox(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("needs the pinned CLIs from Bazel runfiles")
	}
	name := t.Name()
	testherdr.EachClaude(t, func(t *testing.T, bin string) { sandboxed(t, name, bin) })
}

func sandboxed(t *testing.T, name, bin string) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts",
		"--new-session", "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/sbin", "/sbin",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--dir", "/etc", "--dir", "/run", "--dir", "/home", "--tmpfs", "/home/probe",
		"--ro-bind", bin, "/home/probe/.local/bin/claude", "--ro-bind", exe, "/opt/probe", "--chdir", "/tmp",
		"/opt/probe", "-test.run=^" + name + "$", "-test.v", "-test.timeout=150s"}
	ctx, cancel := context.WithTimeout(context.Background(), 160*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp", "NOCLIP_CLAUDE_INSIDE=1"}
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+name+" ")) {
		t.Fatalf("isolated run of %s: %v", name, err)
	}
}

// loopbackOnly fails unless the only network interface is loopback.
func loopbackOnly(t *testing.T) {
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			t.Fatalf("network interface %s is reachable; refusing to run the CLI", i.Name)
		}
	}
}
