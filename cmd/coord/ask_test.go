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
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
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
	size := [2]int{24, 80}
	clear := holdScreenSample{clear: true, size: size}
	menu := holdScreenSample{dialog: visible, size: size}
	sample := clear
	w := &claudeHoldScreen{
		open: agentwire.AskOpen{Tool: agentwire.Tool{Kind: "edit"}, Targets: []string{"/project/file.txt"}},
		read: func(context.Context) holdScreenSample { return sample },
	}
	check := func(want holdScreenState) {
		t.Helper()
		if got := w.observe(t.Context()); got != want {
			t.Fatalf("screen state %d, want %d", got, want)
		}
	}
	check(holdScreenUnknown)
	sample = menu
	check(holdScreenVisible)
	sample = clear
	check(holdScreenDismissing)
	sample = menu
	check(holdScreenVisible)
	sample = clear
	check(holdScreenDismissing)
	w.missingSince = time.Now().Add(-holdScreenDebounce)
	sample = holdScreenSample{}
	check(holdScreenUnknown)
	sample = clear
	check(holdScreenDismissing)
	w.missingSince = time.Now().Add(-holdScreenDebounce)
	check(holdScreenAnswered)
	if err := w.checkDecision(t.Context()); !errors.Is(err, agentsock.ErrApprovalAnswered) {
		t.Fatalf("terminal dismissal must block a phone decision: %v", err)
	}
}

func TestClaudeHeldScreenUnknownAllowsPhone(t *testing.T) {
	for _, slow := range []bool{false, true} {
		w := &claudeHoldScreen{read: func(ctx context.Context) holdScreenSample {
			if slow {
				<-ctx.Done()
			}
			return holdScreenSample{}
		}}
		start := time.Now()
		if err := w.checkDecision(t.Context()); err != nil {
			t.Fatalf("unreadable screen refused the phone decision: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*holdScreenReadTimeout {
			t.Fatalf("unknown screen used %v of the frame budget", elapsed)
		}
	}
}

func TestClaudeHeldScreenDifferentDialogIsNotDismissal(t *testing.T) {
	size := [2]int{24, 80}
	w := &claudeHoldScreen{
		matchedSize: size, lastClear: time.Now(), missingSince: time.Now().Add(-holdScreenDebounce),
		read: func(context.Context) holdScreenSample {
			return holdScreenSample{dialog: &coordapi.Dialog{Parsed: true, Kind: "question"}, size: size}
		},
	}
	if got := w.observe(t.Context()); got == holdScreenAnswered {
		t.Fatal("a different dialog was treated as a terminal answer")
	}
}

func TestClaudeHeldScreenRejectsPartialRedrawAndResize(t *testing.T) {
	// Claude 2.1.332 showed this composer while the PermissionRequest hook
	// remained open after terminal Yes.
	const rule = "───────────────────────────────────────────────"
	composer := "✢ Mulling… (running PermissionRequest hook)\n\n" + rule + "\n❯ \n" +
		rule + "\n  ⏸ manual mode on · esc to interrupt · ← for agents"
	// Simulate a redraw that has restored the composer but still contains
	// the old dialog's clipped body. Neither screen contains a parsable menu.
	for _, tc := range []struct {
		name, text string
		wantClear  bool
	}{
		{"composer", composer, true},
		{"partial redraw", strings.Replace(composer, "\n\n", "\n╌╌╌╌╌\n", 1), false},
		{"subview", strings.Replace(composer, "← for agents", "ctrl+o to close transcript", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := screen.Convert("t", tc.text, profile.For("claude"), false)
			sample := classifyHoldScreen(view)
			if !view.Analysis.Input.Found || sample.dialog != nil || sample.clear != tc.wantClear {
				t.Fatalf("classified %s as %+v (input=%v)", tc.name, sample, view.Analysis.Input.Found)
			}
			size := sample.size
			if tc.name == "composer" {
				// A real composer at a different viewport size is not a
				// continuation of the sample from the original geometry.
				size[0]++
			}
			w := &claudeHoldScreen{matchedSize: size, lastClear: time.Now(), missingSince: time.Now().Add(-holdScreenDebounce),
				read: func(context.Context) holdScreenSample { return sample }}
			if got := w.observe(t.Context()); got != holdScreenUnknown {
				t.Fatalf("%s produced terminal evidence: %d", tc.name, got)
			}
		})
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

func TestClaudeAskResultsKeepTokenShapedAnswers(t *testing.T) {
	token := "sk-" + strings.Repeat("a", 40)
	data := fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c","content":"answered"}]},"toolUseResult":{"answers":{"Key?":%q}}}`, token)
	results := claudeAskResults(jsonl.Row{Data: []byte(data)}, "s")
	if len(results) != 1 || results[0].CallID != "c" || results[0].Answers["Key?"] != token {
		t.Fatalf("results: %+v", results)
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
