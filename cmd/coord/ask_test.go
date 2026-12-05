package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func TestClaudeFileApprovalMatchesResolvedPath(t *testing.T) {
	for _, tool := range []string{"Edit", "Write"} {
		t.Run(tool, func(t *testing.T) {
			request := agentwire.AskRequest{ToolName: tool, SessionID: "s", Cwd: "/project"}
			request.InputSHA = agentwire.AskHash(tool, json.RawMessage(`{"file_path":"/project/dir/file.txt","content":"same"}`))
			path := filepath.Join(t.TempDir(), "session.jsonl")
			appendAskRows(t, path, fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"relative","name":%q,"input":{"file_path":"dir/file.txt","content":"same"}}]}}`, tool))
			if got, _ := claudeAskCall(t.Context(), path, request); got != "relative" {
				t.Fatalf("relative transcript path did not match hook input: %q", got)
			}
			for _, input := range []json.RawMessage{
				json.RawMessage(`{"file_path":"/project/dir/file.txt","content":"same"}`),
				json.RawMessage(`{"file_path":"./dir/file.txt","content":"same"}`),
			} {
				if block := (claudeAskBlock{Type: "tool_use", Name: tool, ID: "id", Input: input}); !block.matches(request) {
					t.Fatalf("same file and content did not match: %s", input)
				}
			}
			for _, input := range []json.RawMessage{
				json.RawMessage(`{"file_path":"../other/dir/file.txt","content":"same"}`),
				json.RawMessage(`{"file_path":"dir/file.txt","content":"different"}`),
			} {
				if block := (claudeAskBlock{Type: "tool_use", Name: tool, ID: "id", Input: input}); block.matches(request) {
					t.Fatalf("different file or content matched: %s", input)
				}
			}
		})
	}
}

func TestClaudeHeldScreenRequiresDebouncedDismissal(t *testing.T) {
	visible := &coordapi.Dialog{Parsed: true, Kind: "permission",
		ApprovalMatch: &coordapi.ApprovalMatch{Family: "file", Lines: []string{"file.txt"}}}
	var dialog *coordapi.Dialog
	readable := true
	w := &claudeHoldScreen{
		open: agentwire.AskOpen{Tool: agentwire.Tool{Kind: "edit"}, Targets: []string{"/project/file.txt"}},
		read: func(context.Context) (*coordapi.Dialog, bool) { return dialog, readable },
	}
	check := func(want holdScreenState) {
		t.Helper()
		if got := w.observe(t.Context()); got != want {
			t.Fatalf("screen state %d, want %d", got, want)
		}
	}
	check(holdScreenUnknown)
	dialog = visible
	check(holdScreenVisible)
	dialog = nil
	check(holdScreenUnknown)
	dialog = visible
	check(holdScreenVisible)
	dialog = nil
	check(holdScreenUnknown)
	w.missingSince = time.Now().Add(-holdScreenDebounce)
	readable = false
	check(holdScreenUnknown)
	readable = true
	check(holdScreenUnknown)
	w.missingSince = time.Now().Add(-holdScreenDebounce)
	check(holdScreenAnswered)
	if err := w.checkDecision(t.Context()); !errors.Is(err, agentsock.ErrApprovalAnswered) {
		t.Fatalf("terminal dismissal must block a phone decision: %v", err)
	}
}

func appendAskRows(t *testing.T, path string, rows ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(strings.Join(rows, "\n") + "\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
}

func TestClaudeAskWatcher(t *testing.T) {
	input := json.RawMessage(`{"questions":[{"question":"Choose a color"}]}`)
	request := agentwire.AskRequest{ToolName: "AskUserQuestion", SessionID: "s", InputSHA: agentwire.AskHash("AskUserQuestion", input)}
	callRow := func(id string) string {
		return fmt.Sprintf(`{"type":"assistant","padding":%q,"message":{"content":[{"type":"tool_use","id":%q,"name":"AskUserQuestion","input":%s}]}}`, strings.Repeat("x", 300<<10), id, input)
	}
	resultRow := func(id, answer string) string {
		return fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":"answered"}]},"toolUseResult":{"answers":{"Choose a color":%q}}}`, id, answer)
	}
	for _, mode := range []string{"opening-boundary", "late-path", "result-before-call", "updated-input", "retry-opening-lookup"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			ctx := t.Context()
			svc := conv.Service{Path: path}
			if mode != "late-path" {
				appendAskRows(t, path, callRow("old"), resultRow("old", "Red"))
				if mode == "opening-boundary" || mode == "retry-opening-lookup" {
					appendAskRows(t, path, callRow("new"))
				}
			}
			call, offset := claudeAskCall(ctx, path, request)
			wantCall := ""
			if mode == "opening-boundary" || mode == "retry-opening-lookup" {
				wantCall = "new"
			}
			if call != wantCall {
				t.Fatalf("initial call=%s want=%s", call, wantCall)
			}
			if mode == "retry-opening-lookup" {
				call = ""
			}
			w := claudeAskWatcher{call: call, offset: offset, boundary: offset, early: map[string]int64{}}
			if mode == "late-path" {
				appendAskRows(t, path, callRow("old"), resultRow("old", "Red"), callRow("new"))
			}
			if mode == "updated-input" {
				updated := strings.Replace(callRow("new"), string(input), `{"questions":[{"question":"Choose a color"}],"answers":{"Choose a color":"Green"}}`, 1)
				appendAskRows(t, path, updated)
			}
			resultMessage := resultRow("new", "Green")
			echo := strings.Replace(resultMessage, `"type":"user"`, `"type":"api-request-blob"`, 1)
			appendAskRows(t, path, resultMessage, echo)
			result := w.scan(ctx, svc, request)
			if mode == "result-before-call" {
				if result != nil {
					t.Fatalf("unexpected result: %+v", result)
				}
				appendAskRows(t, path, callRow("new"))
				result = w.scan(ctx, svc, request)
			}
			if result == nil || result.CallID != "new" || result.Answers["Choose a color"] != "Green" {
				t.Fatalf("result: %+v", result)
			}
		})
	}
}
