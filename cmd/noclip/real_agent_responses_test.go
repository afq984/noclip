package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type responsesItem struct {
	Type    string `json:"type"`
	Role    string `json:"role"`
	CallID  string `json:"call_id"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Output json.RawMessage `json:"output"`
	Tools  []responsesTool `json:"tools"`
}

type responsesTool struct {
	Type  string          `json:"type"`
	Name  string          `json:"name"`
	Tools []responsesTool `json:"tools"`
}

type responsesRequest struct {
	At             time.Time         `json:"-"`
	Model          string            `json:"model"`
	Stream         bool              `json:"stream"`
	Input          []responsesItem   `json:"input"`
	Tools          []responsesTool   `json:"tools"`
	ClientMetadata map[string]string `json:"client_metadata"`
	Text           struct {
		Format struct {
			Type   string `json:"type"`
			Schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schema"`
		} `json:"format"`
	} `json:"text"`
}

type responsesReply struct {
	text   string
	items  []map[string]any
	slow   bool
	before func(context.Context) bool
}

func responsesFunction(name, id string, args any) map[string]any {
	return map[string]any{"type": "function_call", "id": "fc_" + id, "name": name, "call_id": id, "arguments": mustJSON(args)}
}

func responsesCustomTool(name, id, input string) map[string]any {
	return map[string]any{"type": "custom_tool_call", "id": "ctc_" + id, "name": name, "call_id": id, "input": input}
}

type responsesStub struct {
	mu         sync.Mutex
	replies    []responsesReply
	requests   []responsesRequest
	unexpected []string
	deltas     int
	abandoned  int
	titles     int
	release    chan struct{}
	log        *os.File
}

func newResponsesStub(t *testing.T, replies ...responsesReply) *responsesStub {
	t.Helper()
	f, err := os.Create("/evidence/stub.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	s := &responsesStub{replies: replies, release: make(chan struct{}), log: f}
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		f.Close()
		if len(s.unexpected) != 0 {
			t.Errorf("unexpected Responses requests: %v", s.unexpected)
		}
	})
	return s
}

func (s *responsesStub) snapshot() []responsesRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]responsesRequest(nil), s.requests...)
}

func (r responsesRequest) promptCount(text string) int {
	n := 0
	for _, item := range r.Input {
		if item.Type == "message" && item.Role == "user" {
			for _, part := range item.Content {
				if part.Type == "input_text" && part.Text == text {
					n++
				}
			}
		}
	}
	return n
}

func (r responsesRequest) results() map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, item := range r.Input {
		switch item.Type {
		case "function_call_output", "custom_tool_call_output":
			out[item.CallID] = item.Output
		}
	}
	return out
}

func (r responsesRequest) threadTitle() bool {
	format := r.Text.Format
	if format.Type != "json_schema" || len(format.Schema.Properties) != 1 || format.Schema.Properties["title"] == nil {
		return false
	}
	for _, item := range r.Input {
		if item.Type == "message" && item.Role == "user" {
			for _, part := range item.Content {
				if strings.HasPrefix(part.Text, "Generate a concise, single-line task title ") {
					return true
				}
			}
		}
	}
	return false
}

func (s *responsesStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method == "CONNECT" {
		path = r.Host
	}
	entry := map[string]any{"method": r.Method, "path": path}
	req := responsesRequest{At: time.Now()}
	var err error
	if r.Method == "POST" && path == "/v1/responses" {
		err = json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req)
		input := make(map[string]int)
		tools := append([]responsesTool{}, req.Tools...)
		var userTextBytes []int
		for _, item := range req.Input {
			kind := item.Type
			if kind == "message" {
				kind += "/" + item.Role
			}
			input[kind]++
			tools = append(tools, item.Tools...)
			if item.Role == "user" {
				for _, content := range item.Content {
					userTextBytes = append(userTextBytes, len(content.Text))
				}
			}
		}
		names := make([]string, 0, len(tools))
		for _, tool := range tools {
			name := tool.Name
			if name == "" {
				name = tool.Type
			}
			names = append(names, name)
			for _, nested := range tool.Tools {
				names = append(names, name+"/"+nested.Name)
			}
		}
		entry["stream"], entry["model"], entry["input"], entry["tools"] = req.Stream, req.Model, input, names
		entry["userTextBytes"] = userTextBytes
		var meta struct {
			Kind string `json:"request_kind"`
		}
		json.Unmarshal([]byte(req.ClientMetadata["x-codex-turn-metadata"]), &meta)
		entry["kind"] = meta.Kind
	}
	s.mu.Lock()
	var reply responsesReply
	id := ""
	if r.Method == "POST" && path == "/v1/responses" && err == nil && req.Stream {
		n := len(s.requests)
		switch {
		case req.threadTitle():
			// The TUI starts a separate ephemeral turn for a structured title.
			// Keep it from consuming a script step in the conversation under test.
			entry["kind"] = "thread_title"
			id = fmt.Sprintf("fixture_title_%d", s.titles)
			s.titles++
			reply = responsesReply{text: `{"title":"Run isolated Codex fixture"}`}
		case n < len(s.replies):
			id = fmt.Sprintf("fixture_turn_%d", n)
			s.requests = append(s.requests, req)
			reply = s.replies[n]
		}
	}
	if id == "" {
		entry["rejected"] = true
		// CONNECT requests can only reach this rejecting proxy on loopback.
		if r.Method != "CONNECT" {
			s.unexpected = append(s.unexpected, r.Method+" "+path)
		}
		json.NewEncoder(s.log).Encode(entry)
		s.mu.Unlock()
		http.Error(w, "unexpected scripted request", http.StatusNotImplemented)
		return
	}
	json.NewEncoder(s.log).Encode(entry)
	s.mu.Unlock()

	if reply.before != nil && !reply.before(r.Context()) {
		http.Error(w, "fixture gate canceled", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	sequence := 0
	event := func(typ string, data map[string]any) {
		data["type"] = typ
		data["sequence_number"] = sequence
		sequence++
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, mustJSON(data))
		w.(http.Flusher).Flush()
	}
	responseID := "resp_" + id
	event("response.created", map[string]any{"response": map[string]any{"id": responseID, "status": "in_progress"}})
	if reply.text != "" {
		itemID := "msg_" + id
		item := map[string]any{"id": itemID, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}
		event("response.output_item.added", map[string]any{"output_index": 0, "item": item})
		delta := func(text string) {
			event("response.output_text.delta", map[string]any{"output_index": 0, "content_index": 0, "item_id": itemID, "delta": text})
		}
		text := reply.text
		if reply.slow {
			chars := []rune(text)
			prefix := min(6, len(chars))
			if !s.streamPrefix(r.Context(), chars[:prefix], delta) {
				s.mu.Lock()
				s.abandoned++
				json.NewEncoder(s.log).Encode(map[string]any{"response": responseID, "abandoned": true})
				s.mu.Unlock()
				return
			}
			text = string(chars[prefix:])
		}
		delta(text)
		item["status"] = "completed"
		item["content"] = []any{map[string]any{"type": "output_text", "text": reply.text, "annotations": []any{}}}
		event("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	}
	for i, item := range reply.items {
		event("response.output_item.done", map[string]any{"output_index": i, "item": item})
	}
	event("response.completed", map[string]any{"response": map[string]any{
		"id": responseID, "status": "completed", "end_turn": len(reply.items) == 0,
		"usage": map[string]int{"input_tokens": 20, "output_tokens": 12, "total_tokens": 32},
	}})
}

func (s *responsesStub) streamPrefix(ctx context.Context, prefix []rune, delta func(string)) bool {
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	for _, c := range prefix {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			delta(string(c))
			s.mu.Lock()
			s.deltas++
			s.mu.Unlock()
		}
	}
	select {
	case <-ctx.Done():
		return false
	case <-s.release:
		return true
	}
}

func codexScenario(t *testing.T) bool {
	t.Helper()
	if realAgentNamespace(t, "codex") {
		return false
	}
	start := time.Now()
	t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
	return true
}

// codexProject points an isolated Codex home at the local Responses stub.
func codexProject(t *testing.T, s http.Handler, root string, env []string) (string, []string) {
	t.Helper()
	api := httptest.NewServer(s)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	project := filepath.Join(root, "project")
	write(t, filepath.Join(project, "README.txt"), []byte("An imaginary project for the isolated Codex fixture.\n"), 0600)
	home := filepath.Join(root, ".codex")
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
	cliEnv := append(append([]string{}, env...), "CODEX_HOME="+home, "NOCLIP_REALAGENT_DUMMY_KEY=realagent-dummy",
		"HTTP_PROXY="+api.URL, "HTTPS_PROXY="+api.URL, "ALL_PROXY="+api.URL, "NO_PROXY=127.0.0.1,localhost")
	bin := os.Getenv("NOCLIP_CODEX_BIN")
	version := exec.Command(bin, "--version")
	version.Env = cliEnv
	if out, err := version.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "codex-cli 0.177.3" {
		t.Fatalf("CLI pin: %q %v", out, err)
	}
	t.Cleanup(func() {
		for _, name := range []string{"log/codex-tui.log", "app-server-daemon/daemon.stderr.log"} {
			if data, err := os.ReadFile(filepath.Join(home, name)); err == nil {
				write(t, filepath.Join("/evidence", filepath.Base(name)), data, 0600)
			}
		}
	})
	return project, cliEnv
}
