package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

func (s *server) findAskCall(ctx context.Context, who agentwire.Attribution, req agentwire.AskRequest, open agentwire.AskOpen) agentsock.AskObservation {
	resolve := func() conv.Service {
		r := s.transcriptResolver()
		home, proc := r.Home, r.Proc
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if proc == "" {
			proc = "/proc"
		}
		key := who.Kind + "/" + req.SessionID
		var path string
		if who.Kind == "codex" {
			var live string
			path, live = codex.FD(home, proc, who.AgentPID)
			if live != key && !strings.HasPrefix(live, key+"_") {
				return conv.Service{}
			}
			key = live
		} else {
			session, err := claude.PIDSession(home, proc, who.AgentPID)
			if err != nil || session.SessionID != req.SessionID {
				return conv.Service{}
			}
			path, _ = claude.Find(home, req.SessionID)
			if req.AgentID != "" {
				path, _ = claude.FindAgent(home, req.SessionID, req.AgentID)
			}
		}
		return r.Service(conv.Located{Key: key, Path: path})
	}
	svc := resolve()
	find := func(ctx context.Context) string {
		if svc.Path == "" || ctx.Err() != nil {
			return ""
		}
		var raw struct {
			Command string
		}
		_ = json.Unmarshal(req.Raw, &raw)
		var call string
		_ = svc.Scan(ctx, func(e transcript.Event) bool {
			if e.Call != nil {
				switch req.ToolName {
				case "Bash":
					if e.Call.Name == "exec_command" && e.Call.Command != nil && e.Call.Command.Text == raw.Command {
						call = e.Call.CallID
					}
				case "apply_patch":
					patch := raw.Command
					if e.Call.Name == "apply_patch" && e.Call.Path != "" && strings.Contains(patch, " File: "+e.Call.Path+"\n") {
						call = e.Call.CallID
					}
				}
			}
			if e.Result != nil && e.Result.CallID == call {
				call = ""
			}
			return true
		})
		return call
	}
	lookup, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	var call string
	var boundary int64
	if who.Kind == "claude" {
		call, boundary = claudeAskCall(lookup, svc.Path, req)
	} else {
		call = find(lookup)
	}
	if who.Kind != "claude" || !watchClaudeAsk(req.ToolName) {
		return agentsock.AskObservation{CallID: call}
	}
	var screen *claudeHoldScreen
	observation := agentsock.AskObservation{CallID: call}
	if open.Tool.Kind != "question" {
		screen = s.claudeHoldScreen(ctx, who, open)
		screen.hidden = req.AgentID != ""
		observation.CheckDecision = screen.checkDecision
	}
	// Claude may flush the tool-use row after PermissionRequest. The watcher
	// advances from the opening boundary and recognizes both calls and results.
	observation.Watch = func(wait context.Context) *agentwire.AskResult {
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		watcher := claudeAskWatcher{call: call, offset: boundary, boundary: boundary, early: map[string]int64{}}
		for {
			if svc.Path == "" {
				svc = resolve()
			}
			if result := watcher.scan(wait, svc, req); result != nil {
				return result
			}
			if screen != nil && ctx.Err() == nil && screen.observe(wait) == holdScreenAnswered {
				return &agentwire.AskResult{SessionID: req.SessionID, CallID: watcher.call, Terminal: true}
			}
			select {
			case <-wait.Done():
				return nil
			case <-ticker.C:
			}
		}
	}
	return observation
}

func watchClaudeAsk(tool string) bool {
	switch tool {
	case "Bash", "Edit", "Write", "WebFetch", "AskUserQuestion":
		return true
	default:
		return strings.HasPrefix(tool, "mcp__")
	}
}

const askTranscriptTail = 2 << 20

type claudeAskWatcher struct {
	call     string
	offset   int64
	boundary int64
	info     os.FileInfo
	gen      string
	early    map[string]int64
}

func (w *claudeAskWatcher) scan(ctx context.Context, svc conv.Service, request agentwire.AskRequest) *agentwire.AskResult {
	if svc.Path == "" || ctx.Err() != nil {
		return nil
	}
	info, err := os.Stat(svc.Path)
	if err != nil || jsonl.SameSnapshot(w.info, info) {
		return nil
	}
	r, err := jsonl.Open(svc.Path)
	if err != nil {
		return nil
	}
	defer r.Close()
	fromTail := w.offset < 0 || w.offset > r.End || w.info != nil && (!os.SameFile(w.info, r.Info) || w.gen != r.Gen)
	if fromTail {
		w.offset = max(0, r.End-askTranscriptTail)
		w.boundary = -1
		w.call = ""
		clear(w.early)
	}
	w.gen = r.Gen
	for w.offset < r.End && ctx.Err() == nil {
		row, ok, err := r.Next(w.offset)
		if err != nil {
			break
		}
		if !ok {
			w.offset = r.End
			break
		}
		w.offset = row.Next
		for _, block := range claudeAskBlocks(row, request.AgentID) {
			if (w.call == "" || fromTail) && block.matches(request) {
				w.call = block.ID
			}
			if block.Type != "tool_result" || block.ResultID == "" || len(block.ResultID) > 256 ||
				!fromTail && w.call != "" && block.ResultID != w.call {
				continue
			}
			if len(w.early) >= 64 {
				clear(w.early)
			}
			w.early[block.ResultID] = row.Off
		}
	}
	if w.offset >= r.End {
		w.info = r.Info
	}
	if w.call == "" && w.boundary >= 0 {
		// If the opening lookup ran out of time, the call can precede
		// the forward cursor. Results after that boundary are still live.
		w.call = claudeAskOnReader(ctx, r, request, w.boundary)
	}
	if offset, ok := w.early[w.call]; ok {
		if row, ok, err := r.Next(offset); err == nil && ok && row.Off == offset {
			for _, result := range claudeAskResults(row, request) {
				if result.CallID == w.call && (request.ToolName != "AskUserQuestion" || len(result.Answers) != 0) {
					return &result
				}
			}
		}
	}
	return nil
}

type claudeAskBlock struct {
	Type     string
	ID       string
	Name     string
	Input    json.RawMessage
	ResultID string `json:"tool_use_id"`
}

func (b claudeAskBlock) matches(request agentwire.AskRequest) bool {
	if b.Type != "tool_use" || b.ID == "" || b.Name != request.ToolName {
		return false
	}
	if agentwire.AskHash(b.Name, b.Input) == request.InputSHA {
		return true
	}
	if (b.Name == "Edit" || b.Name == "Write") && filepath.IsAbs(request.Cwd) {
		var input map[string]json.RawMessage
		var path string
		if json.Unmarshal(b.Input, &input) != nil || json.Unmarshal(input["file_path"], &path) != nil || path == "" {
			return false
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(request.Cwd, path)
		}
		input["file_path"], _ = json.Marshal(filepath.Clean(path))
		raw, err := json.Marshal(input)
		return err == nil && agentwire.AskHash(b.Name, raw) == request.InputSHA
	}
	// Claude can persist the tool-use row with the updatedInput from a
	// PermissionRequest decision. The answers are output from this episode.
	var input map[string]json.RawMessage
	if b.Name != "AskUserQuestion" || json.Unmarshal(b.Input, &input) != nil || input["answers"] == nil {
		return false
	}
	delete(input, "answers")
	raw, err := json.Marshal(input)
	return err == nil && agentwire.AskHash(b.Name, raw) == request.InputSHA
}

func claudeAskBlocks(row jsonl.Row, agent string) []claudeAskBlock {
	var envelope struct {
		Type      string
		Sidechain bool `json:"isSidechain"`
		Message   struct{ Content []claudeAskBlock }
	}
	if row.TooLarge || json.Unmarshal(row.Data, &envelope) != nil || envelope.Sidechain != (agent != "") {
		return nil
	}
	// Request logs can echo tool blocks. Only transcript messages carry
	// evidence, and only they can advance the receipt lookup.
	if envelope.Type != "assistant" && envelope.Type != "user" {
		return nil
	}
	return envelope.Message.Content
}

func claudeAskResults(row jsonl.Row, request agentwire.AskRequest) []agentwire.AskResult {
	v, err := transcript.Decode(row.Data)
	if err != nil {
		return nil
	}
	var by struct {
		PermissionDecision  struct{ Source string }
		ToolDenialKind      string
		ToolDenialBeforeRun bool // Otherwise the tool was stopped while it ran.
	}
	_ = json.Unmarshal(row.Data, &by)
	source := by.PermissionDecision.Source
	if source == "" && by.ToolDenialKind == "user-rejected" && by.ToolDenialBeforeRun {
		source = "user"
	}
	var results []agentwire.AskResult
	for _, event := range claude.Parse(v, transcript.Context{Off: row.Off, Subagent: request.AgentID != ""}) {
		if event.Result == nil {
			continue
		}
		result := agentwire.AskResult{SessionID: request.SessionID, CallID: event.Result.CallID, Answers: map[string]string{}, Source: source}
		for _, answer := range event.Result.Answers {
			result.Answers[answer.Question] = answer.Answer
		}
		results = append(results, result)
	}
	return results
}

func claudeAskCall(ctx context.Context, path string, request agentwire.AskRequest) (string, int64) {
	r, err := jsonl.Open(path)
	if err != nil {
		return "", -1
	}
	defer r.Close()
	return claudeAskOnReader(ctx, r, request, r.End), r.End
}

func claudeAskOnReader(ctx context.Context, r *jsonl.Reader, request agentwire.AskRequest, boundary int64) string {
	finished := make(map[string]bool)
	for offset := r.End; offset > 0 && r.End-offset < askTranscriptTail && ctx.Err() == nil; {
		row, ok, err := r.Prev(offset)
		if err != nil || !ok {
			break
		}
		offset = row.Off
		for _, block := range claudeAskBlocks(row, request.AgentID) {
			if block.matches(request) && !finished[block.ID] {
				return block.ID
			}
			if block.Type == "tool_result" && block.ResultID != "" && row.Off < boundary {
				finished[block.ResultID] = true
			}
		}
	}
	return ""
}
