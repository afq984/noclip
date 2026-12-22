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
	if _, err := w.checkDecision(t.Context()); !errors.Is(err, agentsock.ErrApprovalAnswered) {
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
		if shown, err := w.checkDecision(t.Context()); shown || err != nil {
			t.Fatalf("unreadable screen refused the phone decision: %v", err)
		}
		if elapsed := time.Since(start); elapsed > holdScreenDecisionLimit+holdScreenReadTimeout {
			t.Fatalf("unknown screen used %v of the frame budget", elapsed)
		}
	}
}

// A command approved at the terminal can start while a failed read, or a newer
// read by the watcher, hides the cleared screen from the last check.
func TestClaudeHeldScreenLooksAgainAfterInconclusiveRead(t *testing.T) {
	size := [2]int{24, 80}
	clear := holdScreenSample{clear: true, size: size}
	for _, first := range []string{"failed", "overtaken"} {
		t.Run(first, func(t *testing.T) {
			reads := 0
			w := &claudeHoldScreen{matchedSize: size}
			w.read = func(context.Context) holdScreenSample {
				reads++
				if reads == 1 && first == "failed" {
					return holdScreenSample{}
				} else if reads == 1 {
					w.mu.Lock()
					w.sampled = time.Now()
					w.mu.Unlock()
				}
				return clear
			}
			if _, err := w.checkDecision(t.Context()); !errors.Is(err, agentsock.ErrApprovalAnswered) {
				t.Fatalf("a phone answer passed after %d reads: %v", reads, err)
			}
		})
	}
}

func TestClaudeHeldScreenAfterDecision(t *testing.T) {
	size := [2]int{24, 80}
	sample := holdScreenSample{size: size, dialog: &coordapi.Dialog{Parsed: true, Kind: "permission",
		ApprovalMatch: &coordapi.ApprovalMatch{Family: "file", Lines: []string{"file.txt"}}}}
	w := &claudeHoldScreen{
		open: agentwire.AskOpen{Tool: agentwire.Tool{Kind: "edit"}, Targets: []string{"/project/file.txt"}},
		read: func(context.Context) holdScreenSample { return sample },
	}
	if shown, err := w.checkDecision(t.Context()); !shown || err != nil {
		t.Fatalf("an open dialog: shown=%v %v", shown, err)
	}
	// The phone's own decision clears the dialog too.
	sample = holdScreenSample{clear: true, size: size}
	for range 2 {
		if got := w.observe(t.Context()); got != holdScreenUnknown {
			t.Fatalf("the phone's decision looked like a terminal answer: %d", got)
		}
		w.lastClear, w.missingSince = time.Now(), time.Now().Add(-holdScreenDebounce)
	}
}

// Claude shows a subagent's dialog only after its hooks end, so there is nothing
// to wait for unless the dialog has been seen.
func TestClaudeHeldScreenOfASubagent(t *testing.T) {
	size := [2]int{24, 80}
	sample := holdScreenSample{clear: true, size: size}
	w := &claudeHoldScreen{hidden: true,
		open: agentwire.AskOpen{Tool: agentwire.Tool{Kind: "edit"}, Targets: []string{"/project/file.txt"}},
		read: func(context.Context) holdScreenSample { return sample },
	}
	start := time.Now()
	if shown, err := w.checkDecision(t.Context()); !shown || err != nil || time.Since(start) > holdScreenDecisionLimit/2 {
		t.Fatalf("a hidden dialog: shown=%v %v after %v", shown, err, time.Since(start))
	}
	w.decided = false
	sample.dialog = &coordapi.Dialog{Parsed: true, Kind: "permission",
		ApprovalMatch: &coordapi.ApprovalMatch{Family: "file", Lines: []string{"file.txt"}}}
	if got := w.observe(t.Context()); got != holdScreenVisible {
		t.Fatalf("screen state %d", got)
	}
	sample.dialog = nil
	if _, err := w.checkDecision(t.Context()); !errors.Is(err, agentsock.ErrApprovalAnswered) {
		t.Fatalf("an answer at the terminal went unnoticed: %v", err)
	}
}

// The rows are cut from a transcript that Claude 2.1.332 wrote.
func TestClaudeAskWatcherReadsASubagentsTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-ad04de8419e987d17.jsonl")
	appendAskRows(t, path,
		`{"isSidechain":true,"agentId":"ad04de8419e987d17","message":{"content":[{"id":"toolu_sub","input":{"command":"touch approval.started"},"name":"Bash","type":"tool_use"}],"role":"assistant"},"type":"assistant"}`,
		`{"isSidechain":true,"agentId":"ad04de8419e987d17","type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"Denied by the owner from noclip.","is_error":true,"tool_use_id":"toolu_sub"}]},"toolUseResult":"Error: Denied by the owner from noclip.","toolDenialKind":"permission-rule","permissionDecision":{"decision":"reject","source":"hook","reasonType":"hook","reasonCode":"hook:PermissionRequest"}}`)
	request := agentwire.AskRequest{SessionID: "s", AgentID: "ad04de8419e987d17", ToolName: "Bash"}
	request.InputSHA = agentwire.AskHash("Bash", json.RawMessage(`{"command":"touch approval.started"}`))
	scan := func() *agentwire.AskResult {
		w := claudeAskWatcher{early: map[string]int64{}}
		return w.scan(t.Context(), conv.Service{Path: path}, request)
	}
	if got := scan(); got == nil || got.CallID != "toolu_sub" || got.Source != "hook" || got.SessionID != "s" {
		t.Fatalf("the subagent's result: %+v", got)
	}
	request.AgentID = ""
	if got := scan(); got != nil {
		t.Fatalf("a subagent's row settled the main agent's question: %+v", got)
	}
}

// The rows are cut from transcripts that Claude 2.1.332 wrote.
func TestClaudeAskResultNamesWhoAnswered(t *testing.T) {
	const row = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"x","tool_use_id":"call"}]}%s}`
	for fields, want := range map[string]string{
		`,"toolUseResult":"Error: Denied by the owner from noclip.","toolDenialKind":"permission-rule","permissionDecision":{"decision":"reject","source":"hook","reasonType":"hook","reasonCode":"hook:PermissionRequest"}`: "hook",
		`,"toolUseResult":{"stdout":"finished"},"permissionDecision":{"decision":"accept","source":"user_temporary","grantScope":"once","reasonCode":"unknown"}`:                                                             "user_temporary",
		`,"toolUseResult":"User rejected tool use","toolDenialKind":"user-rejected"`:                                                                                                                                         "", // Esc while it ran.
		`,"toolUseResult":"User rejected tool use","toolDenialKind":"user-rejected","toolDenialBeforeRun":true`:                                                                                                              "user",
		`,"toolUseResult":"Error: Denied by the owner from noclip.","toolDenialKind":"permission-rule"`:                                                                                                                      "",
	} {
		got := claudeAskResults(jsonl.Row{Data: []byte(fmt.Sprintf(row, fields))}, agentwire.AskRequest{SessionID: "s"})
		if len(got) != 1 || got[0].CallID != "call" || got[0].Source != want {
			t.Errorf("%s\n got %+v, want source %q", fields, got, want)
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
	results := claudeAskResults(jsonl.Row{Data: []byte(data)}, agentwire.AskRequest{SessionID: "s"})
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
