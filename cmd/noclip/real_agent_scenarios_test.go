package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
)

// Scripts and evidence contain only invented fixture data. Requests are retained
// so assertions inspect tool_result blocks, never a coincidental history match.
type scenarioReply struct {
	blocks []map[string]any
	slow   bool
	before func(context.Context) bool
}
type scenarioRequest struct {
	At       time.Time `json:"-"`
	Model    string    `json:"model"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	System json.RawMessage `json:"system"`
	Stream bool            `json:"stream"`
}
type scenarioStub struct {
	mu         sync.Mutex
	replies    []scenarioReply
	script     func(scenarioRequest, int) scenarioReply
	requests   []scenarioRequest
	abandoned  int
	unexpected []string
	deltas     int
	release    chan struct{}
	log        *os.File
}

func newScenarioStub(t *testing.T, replies ...scenarioReply) *scenarioStub {
	f, err := os.Create("/evidence/stub.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	s := &scenarioStub{replies: replies, release: make(chan struct{}), log: f}
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		f.Close()
		if len(s.unexpected) > 0 {
			t.Errorf("unexpected API requests: %v", s.unexpected)
		}
	})
	return s
}
func textReply(text string) scenarioReply {
	return scenarioReply{blocks: []map[string]any{{"type": "text", "text": text}}}
}
func toolBlock(id, name string, input any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}
func (s *scenarioStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := scenarioRequest{At: time.Now()}
	err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req)
	s.mu.Lock()
	if r.Method == "POST" && r.URL.Path == "/v1/messages/count_tokens" && err == nil {
		json.NewEncoder(s.log).Encode(map[string]any{"method": r.Method, "path": r.URL.Path, "messages": len(req.Messages)})
		s.mu.Unlock()
		bytes, _ := json.Marshal(req.Messages)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]int{"input_tokens": len(bytes)/4 + 1000})
		return
	}
	if r.Method != "POST" || r.URL.Path != "/v1/messages" || err != nil || req.Model != "claude-sonnet-4-6" || !req.Stream || (s.script == nil && len(s.requests) >= len(s.replies)) {
		json.NewEncoder(s.log).Encode(map[string]any{"method": r.Method, "path": r.URL.String(), "host": r.Host, "error": "unexpected request", "last": requestShape(req)})
		if r.Method != "CONNECT" || (r.Host != "downloads.claude.ai:443" && r.Host != "github.com:443") {
			s.unexpected = append(s.unexpected, r.Method+" "+r.URL.String())
		}
		s.mu.Unlock()
		http.Error(w, "unexpected scripted request", 501)
		return
	}
	n := len(s.requests)
	s.requests = append(s.requests, req)
	var reply scenarioReply
	if s.script != nil {
		reply = s.script(req, n)
	} else {
		reply = s.replies[n]
	}
	json.NewEncoder(s.log).Encode(map[string]any{"method": r.Method, "path": r.URL.Path, "model": req.Model, "stream": req.Stream, "messages": len(req.Messages), "last": requestShape(req)})
	s.mu.Unlock()
	if reply.before != nil && !reply.before(r.Context()) {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(typ string, data map[string]any) {
		data["type"] = typ
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
		w.(http.Flusher).Flush()
	}
	usage := map[string]int{"input_tokens": 20, "output_tokens": 0}
	if s.script != nil {
		usage["cache_read_input_tokens"] = 12000
		usage["cache_creation_input_tokens"] = 0
	}
	event("message_start", map[string]any{"message": map[string]any{"id": fmt.Sprintf("msg_scenario_%d", n), "type": "message", "role": "assistant", "model": req.Model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage}})
	stop := "end_turn"
	for i, b := range reply.blocks {
		if b["type"] == "tool_use" {
			stop = "tool_use"
			event("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}}})
			input, _ := json.Marshal(b["input"])
			event("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		} else {
			event("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			event("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": b["text"]}})
			if reply.slow {
				ticker := time.NewTicker(350 * time.Millisecond)
				defer ticker.Stop()
			stream:
				for {
					select {
					case <-r.Context().Done():
						s.mu.Lock()
						s.abandoned++
						json.NewEncoder(s.log).Encode(map[string]any{"stream": n, "abandoned": true, "deltas": s.deltas})
						s.mu.Unlock()
						return
					case <-s.release:
						break stream
					case <-ticker.C:
						event("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": " continuing imaginary work."}})
						s.mu.Lock()
						s.deltas++
						s.mu.Unlock()
					}
				}
			}
		}
		event("content_block_stop", map[string]any{"index": i})
	}
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 100}})
	event("message_stop", map[string]any{})
}

// Log shapes and bounded fixture tool-result excerpts, never headers or full
// request bodies (which also carry the CLI system prompt).
func requestShape(r scenarioRequest) []map[string]any {
	if len(r.Messages) == 0 {
		return nil
	}
	var blocks []map[string]json.RawMessage
	json.Unmarshal(r.Messages[len(r.Messages)-1].Content, &blocks)
	out := []map[string]any{}
	for _, b := range blocks {
		typ := value[string](b, "type")
		item := map[string]any{"type": typ, "bytes": len(b["content"])}
		if typ == "text" {
			text := value[string](b, "text")
			if len(text) > 256 {
				text = text[:256]
			}
			item["excerpt"] = text
		}
		if typ == "tool_result" {
			item["id"] = value[string](b, "tool_use_id")
			text := string(b["content"])
			if len(text) > 256 {
				text = text[:256]
			}
			item["excerpt"] = text
		}
		out = append(out, item)
	}
	return out
}
func (s *scenarioStub) results() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, r := range s.requests {
		if len(r.Messages) == 0 {
			continue
		}
		m := r.Messages[len(r.Messages)-1]
		if m.Role != "user" {
			continue
		}
		var blocks []struct {
			Type    string          `json:"type"`
			ID      string          `json:"tool_use_id"`
			Content json.RawMessage `json:"content"`
			Error   bool            `json:"is_error"`
		}
		json.Unmarshal(m.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "tool_result" && !b.Error {
				out[b.ID] = b.Content
			}
		}
	}
	return out
}
func scenarioStart(t *testing.T) bool {
	t.Helper()
	if realAgentNamespace(t, "claude") {
		return false
	}
	start := time.Now()
	t.Cleanup(func() { t.Logf("scenario runtime: %s", time.Since(start)) })
	return true
}
func realPrompt(t *testing.T, m *testherdr.Machine, text string) {
	t.Helper()
	if err := m.Client.SendText(context.Background(), m.Pane, text); err != nil {
		t.Fatal(err)
	}
	realWait(t, "prompt echo", func() bool { return strings.Contains(realScreen(m), text) })
	time.Sleep(200 * time.Millisecond)
	if err := m.Client.SendKeys(context.Background(), m.Pane, []string{"Enter"}); err != nil {
		t.Fatal(err)
	}
}
func realScreen(m *testherdr.Machine) string {
	v, _ := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
	return sgr.ReplaceAllString(v, "")
}
func awaitDialog(t *testing.T, m *testherdr.Machine, p *phone, kind string) {
	t.Helper()
	realWait(t, "real CLI dialog", func() bool {
		v := realScreen(m)
		return strings.Contains(v, "Enter to select") || strings.Contains(v, "Enter to confirm") || strings.Contains(v, "Do you want to proceed?")
	})
	// Replace the absent user-installed herdr hooks. Only
	// report blocked after observing the real dialog; parsing remains production.
	m.Report(t, "claude", "blocked")
	p.until(t, func() bool { a := p.agents["local/"+m.Terminal]; return a.Status == "blocked" && a.Ask != nil })
	a := p.agents["local/"+m.Terminal]
	if !a.Ask.Parsed || a.Ask.Kind != kind {
		t.Fatalf("expected parsed %s dialog: %s", kind, mustJSON(a))
	}
}
func answerReal(t *testing.T, m *testherdr.Machine, p *phone, option, text string) {
	t.Helper()
	a := p.agents["local/"+m.Terminal]
	payload := map[string]any{"option": option}
	if text != "" {
		payload["text"] = text
	}
	p.send(t, map[string]any{"t": "send", "rid": "real-answer", "m": "local", "term": m.Terminal, "kind": "ask", "aim": map[string]any{"dialog": a.Ask.ID, "hash": a.Ask.Hash}, "payload": payload})
	p.until(t, func() bool { return value[string](p.sends["real-answer"], "state") == "done" })
	if value[string](p.sends["real-answer"], "outcome") != "delivered" {
		t.Fatalf("Ask must deliver: %s", mustJSON(p.sends["real-answer"]))
	}
}
func TestRealAgentPermission(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	s := newScenarioStub(t, scenarioReply{blocks: []map[string]any{toolBlock("permission-1", "Bash", map[string]any{"command": "echo approved > approved.txt && cat approved.txt", "description": "Print approval sentinel"})}}, textReply("Approval finished."))
	m, _ := startRealAgent(t, s, false)
	realPrompt(t, m, "Please execute the approval fixture")
	realWait(t, "approval screen", func() bool { return strings.Contains(realScreen(m), "Do you want to proceed?") })
	m.Report(t, "claude", "blocked")
	p := startRealPhone(t, m)
	awaitDialog(t, m, p, "permission")
	answerReal(t, m, p, "1", "")
	realWait(t, "approved tool_result", func() bool { return strings.Contains(string(s.results()["permission-1"]), "approved") })
}
func questionReply() scenarioReply {
	return scenarioReply{blocks: []map[string]any{toolBlock("question-1", "AskUserQuestion", map[string]any{"questions": []any{map[string]any{"question": "Which imaginary cheese should we inspect?", "header": "Cheese", "multiSelect": false, "options": []any{map[string]string{"label": "Blue Moon", "description": "A blue fixture"}, map[string]string{"label": "Green Comet", "description": "A green fixture"}}}}})}}
}
func TestRealAgentQuestionOption(t *testing.T) { realQuestion(t, false) }
func TestRealAgentQuestionTyped(t *testing.T)  { realQuestion(t, true) }
func realQuestion(t *testing.T, typed bool) {
	if !scenarioStart(t) {
		return
	}
	s := newScenarioStub(t, questionReply(), textReply("Question answered."))
	m, _ := startRealAgent(t, s, false)
	realPrompt(t, m, "Ask the fixture question")
	realWait(t, "question screen", func() bool { return strings.Contains(realScreen(m), "Green Comet") })
	m.Report(t, "claude", "blocked")
	p := startRealPhone(t, m)
	awaitDialog(t, m, p, "question")
	option, want := "2", "Green Comet"
	text := ""
	if typed {
		want = "Purple meteor typed sentinel"
		text = want
		option = ""
		for _, o := range p.agents["local/"+m.Terminal].Ask.Options {
			if o.NeedsText {
				option = o.N
			}
		}
		if option == "" {
			t.Fatal("real question must expose typed answer")
		}
	}
	answerReal(t, m, p, option, text)
	realWait(t, "answer tool_result", func() bool { return strings.Contains(string(s.results()["question-1"]), want) })
}
func slowScenario(t *testing.T) (*testherdr.Machine, *scenarioStub, *phone) {
	t.Helper()
	r := textReply("Starting imaginary slow work.")
	r.slow = true
	s := newScenarioStub(t, r, textReply("Queued fixture received."))
	m, _ := startRealAgent(t, s, false)
	realPrompt(t, m, "Start the imaginary slow fixture")
	realWait(t, "streaming deltas", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.deltas >= 6 })
	m.Report(t, "claude", "working")
	p := startRealPhone(t, m)
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Status == "working" })
	return m, s, p
}
func TestRealAgentStop(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	m, s, p := slowScenario(t)
	a := p.agents["local/"+m.Terminal]
	p.send(t, map[string]any{"t": "send", "rid": "real-stop", "m": "local", "term": m.Terminal, "kind": "interrupt", "aim": map[string]any{"conv": a.Conv.Key}, "payload": map[string]any{"key": "Escape"}})
	p.until(t, func() bool { return value[string](p.sends["real-stop"], "state") == "done" })
	if value[string](p.sends["real-stop"], "outcome") != "delivered" {
		t.Fatalf("Stop failed: %s", mustJSON(p.sends["real-stop"]))
	}
	realWait(t, "abandoned stream", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.abandoned == 1 })
	realWait(t, "CLI interrupted", func() bool { return strings.Contains(realScreen(m), "Interrupted") })
	m.Report(t, "claude", "idle")
	p.until(t, func() bool { return p.agents["local/"+m.Terminal].Status == "idle" })
}
func phonePromptByKey(t *testing.T, p *phone, key string) string {
	t.Helper()
	delete(p.last, "conv.page")
	delete(p.last, "conv.events")
	p.send(t, map[string]any{"t": "conv.open", "m": "local", "key": key})
	last := ""
	p.until(t, func() bool {
		page := p.last["conv.page"]
		if value[string](page, "key") != key {
			return false
		}
		for _, update := range []map[string]json.RawMessage{page, p.last["conv.events"]} {
			if value[string](update, "key") != key {
				continue
			}
			for _, e := range value[[]transcript.Event](update, "events") {
				if e.User != nil && e.User.Source == "prompt" {
					last = e.ID.String()
				}
			}
		}
		return last != ""
	})
	return last
}

func TestRealAgentQueuedSend(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	m, s, p := slowScenario(t)
	a := p.agents["local/"+m.Terminal]
	last := phonePromptByKey(t, p, a.Conv.Key)
	const text = "queued real CLI sentinel"
	p.send(t, map[string]any{"t": "send", "rid": "real-queued", "m": "local", "term": m.Terminal, "kind": "text", "aim": map[string]any{"conv": a.Conv.Key, "lastPrompt": last, "dialog": nil}, "payload": map[string]any{"text": text}})
	p.until(t, func() bool { return value[string](p.sends["real-queued"], "state") == "queued" })
	s.mu.Lock()
	n := len(s.requests)
	s.mu.Unlock()
	if n != 1 {
		t.Fatal("queued send reached stub before turn end")
	}
	close(s.release)
	realWait(t, "completed real turn", func() bool {
		return strings.Contains(realScreen(m), "Starting imaginary slow work.") && !strings.Contains(realScreen(m), "esc to interrupt")
	})
	m.Report(t, "claude", "idle")
	p.until(t, func() bool { return value[string](p.sends["real-queued"], "state") == "done" })
	if value[string](p.sends["real-queued"], "outcome") != "delivered" {
		t.Fatalf("queued send: %s", mustJSON(p.sends["real-queued"]))
	}
	realWait(t, "queued next request", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.requests) >= 2 })
	realWait(t, "queued response finished", func() bool { return strings.Contains(realScreen(m), "Queued fixture received.") })
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) != 2 {
		t.Fatalf("want exactly two requests, got %d", len(s.requests))
	}
	r := s.requests[1]
	lastMessage := r.Messages[len(r.Messages)-1]
	if lastMessage.Role != "user" || strings.Count(string(lastMessage.Content), text) != 1 {
		t.Fatalf("next user prompt must contain queued text once: %s", lastMessage.Content)
	}
}

func TestRealAgentAbsorbedPrompt(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	const text = "Absorbed phone fixture prompt"
	const finished = "Finished the first fixture turn."
	const followup = "Finished the follow-up fixture turn."
	resume := textReply(finished)
	resume.slow = true
	s := newScenarioStub(t,
		scenarioReply{blocks: []map[string]any{toolBlock("absorb-bash", "Bash", map[string]any{
			"command":     "touch bash-started; for i in $(seq 1 250); do test -f release-bash && exit 0; sleep 0.1; done; exit 1",
			"description": "Wait for the mid-turn prompt",
			"timeout":     30000,
		})}},
		resume,
		textReply(followup),
	)
	m, _ := startRealAgentWith(t, s, false, "", func(_ *testherdr.Machine, settings map[string]any) {
		settings["permissions"] = map[string]any{"allow": []string{"Bash"}}
	})
	project := m.Home + "/project"
	realPrompt(t, m, "Start the gated Bash fixture")
	realWait(t, "Bash running", func() bool {
		_, err := os.Stat(project + "/bash-started")
		return err == nil
	})
	// Model an idle observation lagging behind the CLI. With a working report
	// the hub holds text sends until completion instead of typing mid-turn.
	m.Report(t, "claude", "idle")
	p := connectRealPhone(t, m, "http://127.0.0.1:4270")
	k := "local/" + m.Terminal
	p.until(t, func() bool { return p.agents[k].Conv != nil && p.agents[k].Status == "idle" })
	key := p.agents[k].Conv.Key
	last := phonePromptByKey(t, p, key)
	send := func(rid, prompt, anchor string) {
		p.send(t, map[string]any{"t": "send", "rid": rid, "m": "local", "term": m.Terminal, "kind": "text", "aim": map[string]any{"conv": key, "lastPrompt": anchor, "dialog": nil}, "payload": map[string]any{"text": prompt}})
	}
	send("real-absorbed", text, last)
	realWait(t, "Claude queued the hub prompt during Bash", func() bool {
		return strings.Contains(realScreen(m), text) && strings.Contains(realScreen(m), "queued")
	})
	write(t, project+"/release-bash", nil, 0600)
	p.until(t, func() bool { return value[string](p.sends["real-absorbed"], "state") == "done" })
	first := p.sends["real-absorbed"]
	if value[string](first, "outcome") != "delivered" {
		t.Fatalf("mid-turn send: %s", mustJSON(first))
	}
	m.Report(t, "claude", "working")
	p.until(t, func() bool { return p.agents[k].Status == "working" })
	close(s.release)
	realWait(t, "first fixture turn completed", func() bool {
		screen := realScreen(m)
		return strings.Contains(screen, finished) && !strings.Contains(screen, "esc to interrupt")
	})
	m.Report(t, "claude", "idle")
	p.until(t, func() bool { return p.agents[k].Status == "idle" })
	anchor := phonePromptByKey(t, p, key)
	if got := value[string](first, "promptId"); got != anchor {
		t.Errorf("send receipt prompt ID = %q, want %q", got, anchor)
	}
	if !value[bool](p.last["conv.page"], "fromStart") {
		t.Fatal("expected a complete fixture transcript")
	}
	count := 0
	for _, event := range value[[]transcript.Event](p.last["conv.page"], "events") {
		if event.User != nil && event.User.Source == "prompt" && event.User.Text == text {
			count++
			if event.ID.String() != anchor {
				t.Errorf("absorbed prompt %s is not the latest prompt %s", event.ID, anchor)
			}
		}
	}
	if count != 1 {
		t.Fatalf("want one absorbed prompt in the transcript, got %d", count)
	}
	paths, err := filepath.Glob(m.Home + "/.claude/projects/*/*.jsonl")
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected one isolated Claude transcript, got %d: %v", len(paths), err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	absorbed := make(map[string]bool)
	var attachment *transcript.Value
	for off := 0; len(data) > 0; {
		line, rest, ok := bytes.Cut(data, []byte{'\n'})
		if !ok {
			break
		}
		row, err := transcript.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		if row.Get("type").String() == "queue-operation" && row.Get("operation").String() == "remove" && row.Get("reason").String() == "absorbed_mid_turn" {
			absorbed[row.Get("deliveryId").String()] = true
		}
		if (transcript.EventID{Off: int64(off)}).String() == anchor && row.Get("type").String() == "attachment" && row.Get("renderedRole").String() == "system" {
			attachment = row.Get("attachment")
		}
		off += len(line) + 1
		data = rest
	}
	delivery := attachment.Get("delivery_id").String()
	if attachment.Get("type").String() != "queued_command" || attachment.Get("prompt").String() != text || delivery == "" || !absorbed[delivery] {
		t.Fatal("Claude did not record the prompt as an absorbed queued_command")
	}
	send("real-after-absorbed", "Follow-up phone fixture prompt", anchor)
	p.until(t, func() bool { return value[string](p.sends["real-after-absorbed"], "state") == "done" })
	if result := p.sends["real-after-absorbed"]; value[string](result, "outcome") != "delivered" {
		t.Fatalf("follow-up send: %s", mustJSON(result))
	}
	realWait(t, "follow-up fixture turn completed", func() bool { return strings.Contains(realScreen(m), followup) })
}

func TestRealAgentTaskNotification(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	const text = "Phone reply after the background fixture"
	const launched = "The background fixture is running."
	const notified = "The background fixture completed."
	const received = "The phone reply reached the fixture."
	s := newScenarioStub(t,
		scenarioReply{blocks: []map[string]any{toolBlock("background-1", "Bash", map[string]any{
			"command":           "for i in $(seq 1 150); do if test -f finish-background; then echo 'Background fixture output'; exit 0; fi; sleep 0.1; done; exit 1",
			"description":       "Run the background fixture",
			"run_in_background": true,
		})}},
		textReply(launched),
		textReply(notified),
		textReply(received),
	)
	m, _ := startRealAgent(t, s, false)
	realPrompt(t, m, "Start the background fixture")
	realWait(t, "background tool launch or approval", func() bool {
		screen := realScreen(m)
		return strings.Contains(screen, launched) || strings.Contains(screen, "Do you want to proceed?")
	})
	permission := strings.Contains(realScreen(m), "Do you want to proceed?")
	if permission {
		m.Report(t, "claude", "blocked")
	} else {
		m.Report(t, "claude", "idle")
	}
	p := connectRealPhone(t, m, "http://127.0.0.1:4290")
	k := "local/" + m.Terminal
	p.until(t, func() bool { return p.agents[k].Conv != nil })
	if permission {
		awaitDialog(t, m, p, "permission")
		answerReal(t, m, p, "1", "")
	}
	realWait(t, "background tool returned while running", func() bool {
		return strings.Contains(realScreen(m), launched)
	})
	key := p.agents[k].Conv.Key
	last := phonePromptByKey(t, p, key)
	paths, err := filepath.Glob(m.Home + "/.claude/projects/*/*.jsonl")
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected one Claude transcript, got %d: %v", len(paths), err)
	}
	before, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	write(t, m.Home+"/project/finish-background", nil, 0600)
	realWait(t, "Claude recorded a background-task notification", func() bool {
		b, err := os.ReadFile(paths[0])
		if err != nil || len(b) <= len(before) {
			return false
		}
		for _, line := range bytes.Split(b[len(before):], []byte{'\n'}) {
			row, err := transcript.Decode(line)
			if err == nil && row.Get("type").String() == "user" &&
				row.Get("origin", "kind").String() == "task-notification" &&
				strings.Contains(transcript.Flatten(row.Get("message", "content")), "<task-notification>") {
				return true
			}
		}
		return false
	})
	realWait(t, "notification response finished", func() bool {
		screen := realScreen(m)
		return strings.Contains(screen, notified) && !strings.Contains(screen, "esc to interrupt")
	})
	m.Report(t, "claude", "idle")
	p.until(t, func() bool { return p.agents[k].Status == "idle" })
	const rid = "real-after-task-notification"
	p.send(t, map[string]any{"t": "send", "rid": rid, "m": "local", "term": m.Terminal, "kind": "text", "aim": map[string]any{"conv": key, "lastPrompt": last, "dialog": nil}, "payload": map[string]any{"text": text}})
	p.until(t, func() bool { return value[string](p.sends[rid], "state") == "done" })
	if value[string](p.sends[rid], "outcome") != "delivered" {
		t.Fatalf("send after notification: %s", mustJSON(p.sends[rid]))
	}
	realWait(t, "phone response finished", func() bool { return strings.Contains(realScreen(m), received) })
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, r := range s.requests {
		if len(r.Messages) > 0 {
			last := r.Messages[len(r.Messages)-1]
			if last.Role == "user" {
				count += strings.Count(string(last.Content), text)
			}
		}
	}
	if count != 1 {
		t.Fatalf("stub received the phone prompt %d times, want 1", count)
	}
}

func TestRealAgentHiddenPromptAnchor(t *testing.T) {
	t.Run("accepts", func(t *testing.T) { realHiddenPromptAnchor(t, false) })
	t.Run("refusesTerminalPrompt", func(t *testing.T) { realHiddenPromptAnchor(t, true) })
}

func realHiddenPromptAnchor(t *testing.T, terminalPrompt bool) {
	t.Helper()
	if !scenarioStart(t) {
		return
	}
	const finished = "Finished the long fixture turn."
	const phoneText = "Phone reply to the long fixture turn"
	const terminalText = "Terminal reply during the long fixture turn"
	replies := []scenarioReply{
		{},
		{blocks: []map[string]any{toolBlock("anchor-bash", "Bash", map[string]any{
			"command":     "touch bash-started; for i in $(seq 1 250); do test -f release-bash && exit 0; sleep 0.1; done; exit 1",
			"description": "Wait for the phone fixture",
			"timeout":     30000,
		})}},
		textReply(finished),
	}
	if !terminalPrompt {
		replies = append(replies, textReply("The phone reply arrived."))
	}
	s := newScenarioStub(t, replies...)
	m, _ := startRealAgentWith(t, s, false, "", func(_ *testherdr.Machine, settings map[string]any) {
		settings["permissions"] = map[string]any{"allow": []string{"Bash"}}
	})
	const reads = 24
	s.replies[0] = realReadReply(t, m, reads)
	realPrompt(t, m, "Start the long fixture turn")
	realWait(t, "Bash running after the reads", func() bool {
		_, err := os.Stat(m.Home + "/project/bash-started")
		return err == nil && len(s.results()) >= reads
	})
	m.Report(t, "claude", "working")
	p := connectRealPhone(t, m, "http://127.0.0.1:4270")
	k := "local/" + m.Terminal
	p.until(t, func() bool { return p.agents[k].Conv != nil && p.agents[k].Status == "working" })
	key := p.agents[k].Conv.Key
	p.send(t, map[string]any{"t": "conv.open", "m": "local", "key": key, "budget": map[string]int{"bytes": 20 << 10}})
	p.until(t, func() bool { return p.last["conv.page"] != nil })
	page := p.last["conv.page"]
	events := value[[]transcript.Event](page, "events")
	if len(events) == 0 || value[bool](page, "fromStart") {
		t.Fatal("the phone must load a nonempty partial tail")
	}
	for _, ev := range events {
		if ev.User != nil && ev.User.Source == "prompt" {
			t.Fatal("the phone's tail must omit the turn's initial prompt")
		}
	}
	last := value[string](page, "previousPrompt")
	id, err := transcript.ParseID(last)
	if err != nil || id.Off >= value[transcript.Pos](page, "start").Off {
		t.Fatalf("expected a prompt ID before the loaded tail, got %q", last)
	}
	if terminalPrompt {
		realPrompt(t, m, terminalText)
		realWait(t, "Claude queued the terminal prompt during Bash", func() bool {
			screen := realScreen(m)
			return strings.Contains(screen, terminalText) && strings.Contains(screen, "queued")
		})
	}
	const rid = "real-hidden-anchor"
	p.send(t, map[string]any{"t": "send", "rid": rid, "m": "local", "term": m.Terminal, "kind": "text", "aim": map[string]any{"conv": key, "lastPrompt": last, "dialog": nil}, "payload": map[string]any{"text": phoneText}})
	p.until(t, func() bool { return value[string](p.sends[rid], "state") == "queued" })
	write(t, m.Home+"/project/release-bash", nil, 0600)
	realWait(t, "long fixture turn finished", func() bool {
		screen := realScreen(m)
		return strings.Contains(screen, finished) && !strings.Contains(screen, "esc to interrupt")
	})
	m.Report(t, "claude", "idle")
	p.until(t, func() bool { return value[string](p.sends[rid], "state") == "done" })
	result := p.sends[rid]
	if !terminalPrompt {
		if value[string](result, "outcome") != "delivered" {
			t.Fatalf("send from the prompt-free tail: %s", mustJSON(result))
		}
		realWait(t, "phone reply finished", func() bool { return strings.Contains(realScreen(m), "The phone reply arrived.") })
		return
	}
	if value[string](result, "reason") != "conversation_moved" {
		t.Fatalf("terminal prompt must invalidate the earlier aim: %s", mustJSON(result))
	}
	detail := value[map[string]json.RawMessage](result, "detail")
	latest := phonePromptByKey(t, p, key)
	if value[int](detail, "prompts") != 1 || value[string](detail, "latest") != latest {
		t.Fatalf("expected refusal for the single new prompt: %s", mustJSON(result))
	}
	for _, ev := range value[[]transcript.Event](p.last["conv.page"], "events") {
		if ev.ID.String() == latest && ev.User != nil && ev.User.Text == terminalText {
			return
		}
	}
	t.Fatal("refusal did not identify the terminal prompt")
}

func realReadReply(t *testing.T, m *testherdr.Machine, count int) scenarioReply {
	t.Helper()
	path := m.Home + "/project/large.txt"
	text := strings.Repeat("Imaginary transcript payload: abcdefghijklmnopqrstuvwxyz 0123456789.\n", 96)
	write(t, path, []byte(text), 0600)
	reply := scenarioReply{}
	for i := 0; i < count; i++ {
		reply.blocks = append(reply.blocks, toolBlock(fmt.Sprintf("read-%02d", i), "Read", map[string]any{"file_path": path}))
	}
	return reply
}

func TestRealAgentLongTurn(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	s := newScenarioStub(t, scenarioReply{}, textReply("All sixty reads finished."))
	m, _ := startRealAgent(t, s, false)
	s.replies[0] = realReadReply(t, m, 60)
	realPrompt(t, m, "Perform the sixty large fixture reads")
	realWait(t, "sixty real tool results", func() bool { return len(s.results()) == 60 })
	for id, result := range s.results() {
		if len(result) < 4<<10 {
			t.Fatalf("%s must have a large result, got %d bytes", id, len(result))
		}
	}
	realWait(t, "long turn finished", func() bool { return strings.Contains(realScreen(m), "All sixty reads finished.") })
	m.Report(t, "claude", "idle")
	p := startRealPhone(t, m)
	paths, err := filepath.Glob(m.Home + "/.claude/projects/*/*.jsonl")
	if err != nil || len(paths) != 1 {
		t.Fatalf("real transcript: %v %v", paths, err)
	}
	assertRealPaging(t, p, p.agents["local/"+m.Terminal].Conv.Key, paths[0], 60, 60, claude.Parse)
}

func assertRealPaging(t *testing.T, p *phone, key, path string, scriptedCalls, transcriptCalls int, parse func(*transcript.Value, transcript.Context) []transcript.Event) {
	t.Helper()
	p.send(t, map[string]any{"t": "conv.open", "m": "local", "key": key})
	p.until(t, func() bool { return p.last["conv.page"] != nil })
	calls, results := map[string]bool{}, map[string]bool{}
	seen := map[string]bool{}
	pages := 0
	var next int64 = -1
	var end int64
	for {
		page := p.last["conv.page"]
		pages++
		if len(mustJSON(page)) > 64<<10 {
			t.Fatal("oversized conversation frame")
		}
		start := value[transcript.Pos](page, "start")
		cursor := value[transcript.Cursor](page, "cursor")
		if pages == 1 {
			end = cursor.Off
		}
		if next >= 0 && cursor.Off != next {
			t.Fatalf("page gap: cursor=%d next=%d", cursor.Off, next)
		}
		for _, e := range value[[]transcript.Event](page, "events") {
			id := e.ID.String()
			if seen[id] {
				t.Fatalf("duplicate event %s", id)
			}
			seen[id] = true
			if e.Call != nil {
				calls[e.Call.CallID] = true
			}
			if e.Result != nil {
				results[e.Result.CallID] = true
			}
		}
		if value[bool](page, "fromStart") {
			break
		}
		if next >= 0 && start.Off >= next {
			t.Fatal("back paging made no progress")
		}
		next = start.Off
		delete(p.last, "conv.page")
		p.send(t, map[string]any{"t": "conv.before", "m": "local", "key": key, "before": start})
		p.until(t, func() bool { return p.last["conv.page"] != nil })
	}
	if pages < 2 || len(calls) != transcriptCalls || len(results) != transcriptCalls {
		t.Fatalf("long turn must page without gaps: pages=%d calls=%d results=%d", pages, len(calls), len(results))
	}
	for i := 0; i < scriptedCalls; i++ {
		id := fmt.Sprintf("read-%02d", i)
		if !calls[id] || !results[id] {
			t.Fatalf("missing %s", id)
		}
	}
	// Independently parse the real CLI JSONL to detect missing non-tool events
	// as well as missing tool calls/results, up to the phone's tail snapshot.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{}
	var off int64
	for _, line := range bytes.SplitAfter(raw, []byte("\n")) {
		if off >= end {
			break
		}
		v, err := transcript.Decode(bytes.TrimSpace(line))
		if err == nil {
			for _, e := range parse(v, transcript.Context{Off: off}) {
				expected[e.ID.String()] = true
			}
		}
		off += int64(len(line))
	}
	if len(expected) != len(seen) {
		t.Fatalf("event gap: raw transcript=%d phone=%d", len(expected), len(seen))
	}
	for id := range expected {
		if !seen[id] {
			t.Fatalf("phone missing raw transcript event %s", id)
		}
	}
	t.Logf("reassembled all %d transcript events over %d bounded pages", len(seen), pages)
}

func TestRealAgentQuestionLong(t *testing.T) {
	if !scenarioStart(t) {
		return
	}
	const question = "Where should the imaginary moon cheese inspection mark appear? Consider the full journey from the desktop terminal to the phone: the mark must remain visible when a reader opens an old conversation, moves between tools, or returns after an interruption. The mark lives on the hub conversation and should describe the particular inspection rather than the entire project. Please choose the place that gives a careful reader enough context to understand what was inspected, who requested the inspection, and whether the next step needs a fresh decision. This final sentence must survive every wrapped terminal row and reach the phone completely."
	const firstLabel = "Conversation header"
	const firstDescription = "Keep the mark beside the conversation title so readers can find it immediately."
	const secondLabel = "Inspection result"
	const secondDescription = "Attach the mark to the individual result so the context follows the inspected item."
	reply := scenarioReply{blocks: []map[string]any{toolBlock("question-long-1", "AskUserQuestion", map[string]any{"questions": []any{map[string]any{"question": question, "header": "Mark location", "multiSelect": false, "options": []any{map[string]string{"label": firstLabel, "description": firstDescription}, map[string]string{"label": secondLabel, "description": secondDescription}}}}})}}
	s := newScenarioStub(t, reply, textReply("Long question answered."))
	m, _ := startRealAgent(t, s, false)
	realPrompt(t, m, "Ask the complete long fixture question")
	realWait(t, "long question screen", func() bool { return strings.Contains(realScreen(m), secondLabel) })
	m.Report(t, "claude", "blocked")
	p := startRealPhone(t, m)
	awaitDialog(t, m, p, "question")
	a := p.agents["local/"+m.Terminal]
	t.Logf("long question screen rows:\n%s", realScreen(m))
	t.Logf("long question parsed dialog: %s", mustJSON(a.Ask))
	// Terminal soft wraps may introduce whitespace; every word must survive.
	if strings.Join(strings.Fields(a.Ask.Question), " ") != question {
		t.Errorf("phone must carry COMPLETE question: want %d bytes %q; got %d bytes %q", len(question), question, len(a.Ask.Question), a.Ask.Question)
	}
	for _, want := range []struct{ label, description string }{{firstLabel, firstDescription}, {secondLabel, secondDescription}} {
		found := false
		for _, o := range a.Ask.Options {
			if o.Label == want.label {
				found = true
				if o.Hint != want.description {
					t.Errorf("phone must carry complete description for %q: want %q; got %q", want.label, want.description, o.Hint)
				}
			}
		}
		if !found {
			t.Errorf("phone missing complete option label %q", want.label)
		}
	}
	if t.Failed() {
		return
	}
	answerReal(t, m, p, "2", "")
	realWait(t, "long question tool_result", func() bool { return strings.Contains(string(s.results()["question-long-1"]), secondLabel) })
}
