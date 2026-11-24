package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
)

const (
	v15PostTool = "PostToolUse"
	v15Submit   = "UserPromptSubmit"
	v15Prompt   = "Run the hook context fixture"
	v15Done     = "Hook context fixture finished."
)

func v15Notice(event string, size int) string {
	head := "[noclip] " + event + " fixture notice."
	if size == 0 {
		return head
	}
	tail := " END-" + event
	return head + strings.Repeat("x", size-len(head)-len(tail)) + tail
}

type v15HookRecord struct {
	Event      string        `json:"event"`
	Command    string        `json:"command,omitempty"`
	Transcript string        `json:"transcript,omitempty"`
	Notice     int           `json:"notice_bytes,omitempty"`
	Child      string        `json:"child,omitempty"`
	Wall       time.Duration `json:"wall_ns,omitempty"`
	Error      string        `json:"error,omitempty"`
	Output     string        `json:"child_output,omitempty"`
}

func init() {
	if len(os.Args) >= 3 && os.Args[0] == "/opt/probe" && os.Args[1] == "v15-context" {
		os.Exit(v15ContextHook(os.Args[2:]))
	}
}

func v15ContextHook(args []string) int {
	if len(args) != 4 {
		return 1
	}
	log, agent, launcher := args[0], args[2], args[3]
	size, err := strconv.Atoi(args[1])
	if err != nil {
		return 1
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 1
	}
	var input struct {
		Event      string `json:"hook_event_name"`
		Transcript string `json:"transcript_path"`
		ToolInput  struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal(data, &input); err != nil {
		return 1
	}
	record := v15HookRecord{Event: input.Event, Command: input.ToolInput.Command, Transcript: input.Transcript}
	if size < 0 && input.Event == v15PostTool {
		call, err := strconv.Atoi(strings.TrimPrefix(record.Command, "printf timing-"))
		if err != nil {
			record.Error = err.Error()
		} else {
			record.Child = "/bin/true"
			var cmd *exec.Cmd
			if call%2 == 0 {
				record.Child = "launcher"
				cmd = exec.Command(launcher, "hook", agent, v15PostTool)
			} else {
				cmd = exec.Command(record.Child)
			}
			cmd.Stdin = bytes.NewReader(data)
			start := time.Now()
			output, err := cmd.CombinedOutput()
			record.Wall, record.Output = time.Since(start), string(output)
			if err != nil {
				record.Error = err.Error()
			}
		}
	}
	var notice string
	if input.Event == v15Submit || input.Event == v15PostTool && record.Command == "printf middle" {
		notice = v15Notice(input.Event, size)
		record.Notice = len(notice)
	}
	v2Append(log, record)
	if notice != "" {
		fmt.Println(mustJSON(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": input.Event, "additionalContext": notice,
		}}))
	}
	return 0
}

type v15Match struct {
	Event    string `json:"event"`
	Path     string `json:"path"`
	Role     string `json:"role,omitempty"`
	Kind     string `json:"type,omitempty"`
	Bytes    int    `json:"string_bytes"`
	RunBytes int    `json:"filler_bytes,omitempty"`
	Exact    bool   `json:"contains_entire_notice"`
	Tail     bool   `json:"contains_tail,omitempty"`
	Prefix   string `json:"prefix"`
	Suffix   string `json:"suffix,omitempty"`
}

func v15Matches(data []byte, size int) []v15Match {
	var root any
	if json.Unmarshal(data, &root) != nil {
		return nil
	}
	var matches []v15Match
	var visit func(any, string, string, string)
	visit = func(node any, path, role, kind string) {
		switch value := node.(type) {
		case map[string]any:
			if r, ok := value["role"].(string); ok {
				role = r
			}
			if k, ok := value["type"].(string); ok {
				kind = k
			}
			keys := make([]string, 0, len(value))
			for key := range value {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				visit(value[key], path+"."+key, role, kind)
			}
		case []any:
			for i, child := range value {
				visit(child, fmt.Sprintf("%s[%d]", path, i), role, kind)
			}
		case string:
			for _, event := range []string{v15PostTool, v15Submit} {
				head := v15Notice(event, 0)
				i := strings.Index(value, head)
				if i < 0 {
					continue
				}
				match := v15Match{Event: event, Path: path, Role: role, Kind: kind, Bytes: len(value)}
				if size == 0 {
					match.Exact = true
				} else {
					rest := value[i+len(head):]
					match.RunBytes = len(rest) - len(strings.TrimLeft(rest, "x"))
					match.Tail = strings.Contains(rest, " END-"+event)
					match.Exact = match.Tail && match.RunBytes == size-len(head)-len(" END-"+event)
				}
				if len(value) <= 500 {
					match.Prefix = value
				} else {
					match.Prefix = value[max(i-100, 0):min(i+120, len(value))]
					match.Suffix = value[len(value)-120:]
				}
				matches = append(matches, match)
			}
		}
	}
	visit(root, "$", "", "")
	return matches
}

func v15ObserveAPI(next http.Handler, size int, path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && (r.URL.Path == "/v1/messages" || r.URL.Path == "/v1/responses") {
			data, err := io.ReadAll(io.LimitReader(r.Body, (8<<20)+1))
			if err != nil || len(data) > 8<<20 {
				http.Error(w, "fixture request exceeds read limit", http.StatusBadRequest)
				return
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(data))
			var body map[string]json.RawMessage
			_ = json.Unmarshal(data, &body)
			var count int
			for _, key := range []string{"messages", "input"} {
				if raw := body[key]; raw != nil {
					var items []json.RawMessage
					_ = json.Unmarshal(raw, &items)
					count = len(items)
				}
			}
			v2Append(path, map[string]any{
				"at": time.Now(), "endpoint": r.URL.Path, "items": count, "matches": v15Matches(data, size),
			})
		}
		next.ServeHTTP(w, r)
	})
}

func v15Transcript(t *testing.T, path, home, agent string, size int) {
	t.Helper()
	if path == "" {
		t.Fatal("hooks did not report a transcript path")
	}
	parse := claude.Parse
	if agent == "codex" {
		parse = codex.Parse
	}
	for i, row := range v2Lines(path) {
		matches := v15Matches(row, size)
		if len(matches) == 0 {
			continue
		}
		decoded, err := transcript.Decode(row)
		if err != nil {
			t.Fatal(err)
		}
		var events []string
		for _, event := range parse(decoded, transcript.Context{}) {
			kind := string(event.Kind)
			if event.User != nil {
				kind += "/" + event.User.Source
			}
			if event.Notice != nil {
				kind += "/" + event.Notice.Code
			}
			events = append(events, kind)
		}
		result := map[string]any{"line": i + 1, "type": decoded.Get("type").String(), "matches": matches, "parser": events}
		if size == 0 && len(row) <= 8192 {
			result["record"] = row
		}
		t.Logf("transcript: %s", mustJSON(result))
		v2Append(v2Evidence(t, "context-transcript.jsonl"), result)
	}
	v15Spills(t, home, path, size)
	v15Spills(t, "/tmp/hook_outputs", path, size)
}

func v15Spills(t *testing.T, root, transcriptPath string, size int) {
	t.Helper()
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return
	}
	err := filepath.WalkDir(root, func(candidate string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() || candidate == transcriptPath {
			return err
		}
		info, err := entry.Info()
		if err != nil || info.Size() > 8<<20 {
			return err
		}
		data, err := os.ReadFile(candidate)
		if err != nil {
			return err
		}
		for _, event := range []string{v15PostTool, v15Submit} {
			if bytes.Contains(data, []byte(v15Notice(event, 0))) {
				full := bytes.Equal(data, []byte(v15Notice(event, size)))
				t.Logf("notice also found in %s (%d file bytes, exact=%t, event=%s)", candidate, len(data), full, event)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func v15Launcher(t *testing.T, m *testherdr.Machine) string {
	t.Helper()
	cmd := exec.Command("/opt/noclip", "integrations", "install", "--claude")
	cmd.Env = append(append([]string{}, m.Env...), "CLAUDE_CONFIG_DIR="+m.Home+"/launcher-fixture", "PATH=/opt:/usr/bin:/bin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install isolated launcher: %s: %v", out, err)
	}
	return filepath.Join(m.Home, "data_home/noclip/agent-bin/noclip")
}

func v15HookCommand(t *testing.T, m *testherdr.Machine, log, agent string, size int) string {
	launcher := "unused"
	if size < 0 {
		launcher = v15Launcher(t, m)
	}
	return fmt.Sprintf("/opt/probe v15-context %s %d %s %s", log, size, agent, launcher)
}

func TestRealClaudeHookContext(t *testing.T) {
	v15HookContext(t, "claude")
	t.Run("terminal-question", func(t *testing.T) {
		if !scenarioStart(t) {
			return
		}
		const id = "toolu_terminal_question"
		stub := newScenarioStub(t, v2ClaudeTool(id, "AskUserQuestion", v2Question(false, false)), textReply(v15Done))
		m, log := v2StartClaude(t, stub, []string{"PreToolUse", v15PostTool}, 5, "")
		realPrompt(t, m, "Ask a question at the terminal")
		realWait(t, "question dialog", func() bool { return strings.Contains(realScreen(m), "Which fixture color?") })
		v2Screen(t, m, "question")
		v2AnswerClaudeQuestion(t, m, "single")
		realWait(t, "answered question", func() bool { return strings.Contains(realScreen(m), v15Done) })
		for _, call := range v2Calls(log, "") {
			t.Logf("terminal question %s: %s", call.event(), call.Input)
		}
		t.Logf("terminal question tool_result: %s", v2ClaudeOutput(stub, id))
	})
}

func TestRealCodexHookContext(t *testing.T) {
	v15HookContext(t, "codex")
}

func v15HookContext(t *testing.T, agent string) {
	t.Helper()
	for _, size := range []int{0, 2048, 2049, 8192, 9999, 10000, 10001, 10240, 10241, 16 << 10, 64 << 10, 256 << 10, 1 << 20, 2 << 20, -1} {
		name := fmt.Sprintf("bytes-%d", size)
		switch size {
		case 0:
			name = "short"
		case -1:
			name = "timing"
		}
		t.Run(name, func(t *testing.T) {
			if realAgentNamespace(t, agent) {
				return
			}
			v15ContextScenario(t, agent, size)
		})
	}
}

func v15ContextScenario(t *testing.T, agent string, size int) {
	t.Helper()
	commands := []string{"printf before", "printf middle", "printf after"}
	events := []string{v15Submit, v15PostTool}
	if size < 0 {
		events = []string{v15PostTool}
		commands = nil
		for i := range 24 {
			commands = append(commands, fmt.Sprintf("printf timing-%02d", i))
		}
	}
	log := v2Evidence(t, "context-hooks.jsonl")
	api := v2Evidence(t, "context-api.jsonl")
	var m *testherdr.Machine
	switch agent {
	case "claude":
		var replies []scenarioReply
		for i, command := range commands {
			replies = append(replies, bashReply(fmt.Sprintf("toolu_context_%02d", i), command))
		}
		stub := newScenarioStub(t, append(replies, textReply(v15Done))...)
		m, _ = startRealAgentWith(t, v15ObserveAPI(stub, size, api), false, "--allowedTools Bash", func(m *testherdr.Machine, settings map[string]any) {
			hooks := map[string]any{}
			command := v15HookCommand(t, m, log, agent, size)
			for _, event := range events {
				hooks[event] = []any{map[string]any{"hooks": []any{map[string]any{
					"type": "command", "command": command, "timeout": 10,
				}}}}
			}
			settings["hooks"] = hooks
		})
	case "codex":
		var replies []responsesReply
		for i, command := range commands {
			replies = append(replies, v2CodexExec(fmt.Sprintf("context-%02d", i), command, false))
		}
		stub := newResponsesStub(t, append(replies, responsesReply{text: v15Done})...)
		c := v2NewCodex(t, v15ObserveAPI(stub, size, api), nil, 0)
		c.hookCommand = v15HookCommand(t, c.Machine, log, agent, size)
		c.writeHooks(t, events, 10, "")
		v2AppendConfig(t, c.home+"/config.toml", "[features]\nhooks = true\n"+c.trustRecords(events, 10))
		c.launch(t, c.Machine, "--no-daemon -s workspace-write -a never")
		m = c.Machine
	}
	realPrompt(t, m, v15Prompt)
	if !realAwait(40*time.Second, func() bool { return strings.Contains(realScreen(m), v15Done) }) {
		t.Fatalf("fixture turn did not complete:\n%s", v2Screen(t, m, "context-incomplete"))
	}
	v2Screen(t, m, "context-final")

	var path string
	counts := map[string]int{}
	timings := map[string][]time.Duration{}
	for _, line := range v2Lines(log) {
		var record v15HookRecord
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		counts[record.Event]++
		path = record.Transcript
		if record.Child != "" {
			timings[record.Child] = append(timings[record.Child], record.Wall)
		}
		if record.Error != "" || record.Output != "" {
			t.Errorf("timing child failed: %s", line)
		}
	}
	t.Logf("hook counts = %s", mustJSON(counts))
	if size < 0 {
		for _, name := range []string{"/bin/true", "launcher"} {
			samples := timings[name]
			if len(samples) != len(commands)/2 {
				t.Fatalf("%s timing samples = %d, want %d", name, len(samples), len(commands)/2)
			}
			t.Logf("%s wall samples = %v", name, samples)
		}
		return
	}
	if counts[v15PostTool] != len(commands) || counts[v15Submit] != 1 {
		t.Fatalf("expected one prompt and %d tool hooks, got %v", len(commands), counts)
	}
	for i, line := range v2Lines(api) {
		t.Logf("model request %d: %s", i+1, line)
	}
	v15Transcript(t, path, m.Home, agent, size)
}
