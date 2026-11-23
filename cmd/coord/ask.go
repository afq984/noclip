package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/redact"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

func (s *server) findAskCall(ctx context.Context, who agentwire.Attribution, req agentwire.AskRequest) (string, func(context.Context) *agentwire.AskResult) {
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
					if e.Call.Name == "exec_command" && e.Call.Command != nil && e.Call.Command.Text == redact.Text(raw.Command) {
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
		call, boundary = claudeAskCall(lookup, svc.Path, req, -1)
	} else {
		call = find(lookup)
	}
	if who.Kind != "claude" || req.ToolName != "Bash" && req.ToolName != "AskUserQuestion" {
		return call, nil
	}
	// The initial transcript row is optional. Claude may flush it just after
	// invoking PermissionRequest, so retry lookup while the hook is held.
	return call, func(wait context.Context) *agentwire.AskResult {
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		var follower conv.Follower
		for {
			if svc.Path == "" {
				svc = resolve()
			}
			if call == "" {
				var end int64
				call, end = claudeAskCall(wait, svc.Path, req, boundary)
				if boundary < 0 {
					boundary = end
				}
			}
			var result *agentwire.AskResult
			if call != "" {
				_ = follower.Scan(wait, svc, func() {}, func(e transcript.Event) {
					if e.Result != nil && e.Result.CallID == call {
						result = &agentwire.AskResult{SessionID: req.SessionID, CallID: call, Answers: map[string]string{}}
						for _, answer := range e.Result.Answers {
							result.Answers[answer.Question] = answer.Answer
						}
					}
				})
			}
			if result != nil {
				return result
			}
			select {
			case <-wait.Done():
				return nil
			case <-ticker.C:
			}
		}
	}
}

func claudeAskCall(ctx context.Context, path string, request agentwire.AskRequest, boundary int64) (string, int64) {
	r, err := jsonl.Open(path)
	if err != nil {
		return "", -1
	}
	defer r.Close()
	if boundary < 0 {
		boundary = r.End
	}
	r.Max = 256 << 10
	const search = 2 << 20
	finished := make(map[string]bool)
	for offset := r.End; offset > 0 && r.End-offset < search && ctx.Err() == nil; {
		row, ok, err := r.Prev(offset)
		if err != nil || !ok {
			break
		}
		offset = row.Off
		var envelope struct {
			Message struct {
				Content []struct {
					Type     string
					ID       string
					Name     string
					Input    json.RawMessage
					ResultID string `json:"tool_use_id"`
				}
			}
		}
		if row.TooLarge || json.Unmarshal(row.Data, &envelope) != nil {
			continue
		}
		for _, block := range envelope.Message.Content {
			if block.Type == "tool_use" && !finished[block.ID] && block.Name == request.ToolName && agentwire.AskHash(block.Name, block.Input) == request.InputSHA {
				return block.ID, r.End
			}
			// On retry a result appended after PermissionRequest belongs to
			// the episode that opened this watcher.
			if block.Type == "tool_result" && block.ResultID != "" && row.Off < boundary {
				finished[block.ResultID] = true
			}
		}
	}
	return "", r.End
}
