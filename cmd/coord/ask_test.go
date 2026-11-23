package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/transcript/conv"
)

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
