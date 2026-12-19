package conv

import (
	"encoding/json"
	"fmt"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Token-shaped text is shown as it is. Each test below passes synthetic secrets
// through one stage of the pipeline and expects the original bytes back.
const mask = "•"

func TestTokenShapedTextClipsUnchanged(tst *testing.T) {
	token := "sk-" + strings.Repeat("Z", 40)
	cases := []struct {
		name    string
		cut     int
		makeRow func(string) any
	}{
		{"user-head", 4096, func(s string) any {
			return map[string]any{"type": "user", "message": map[string]any{"content": s + strings.Repeat("x", 17000)}}
		}},
		{"assistant-head", 16384, func(s string) any { return assistantBlock("text", "text", s+strings.Repeat("x", 17000)) }},
		{"thinking", 280, func(s string) any { return assistantBlock("thinking", "thinking", s+strings.Repeat("x", 400)) }},
		{"command", 2048, func(s string) any { return toolRow("Bash", map[string]any{"command": s + strings.Repeat("x", 3000)}) }},
		{"prompt", 280, func(s string) any { return toolRow("Agent", map[string]any{"prompt": s + strings.Repeat("x", 400)}) }},
		{"summary", 280, func(s string) any {
			return map[string]any{"type": "user", "isCompactSummary": true, "message": map[string]any{"content": s + strings.Repeat("x", 400)}}
		}},
		{"result-head", 2048, func(s string) any { return resultRow(s + strings.Repeat("x", 5000)) }},
	}
	s := Service{Key: "boundary-test"}
	// The token crosses each cut at every internal character.
	for _, tc := range cases {
		tst.Run(tc.name, func(tst *testing.T) {
			data, e := json.Marshal(tc.makeRow(token))
			if e != nil {
				tst.Fatal(e)
			}
			if wire, _ := json.Marshal(s.row(jsonl.Row{Data: data})); !strings.Contains(string(wire), token) {
				tst.Fatal("short text changed", string(wire))
			}
			for delta := 1; delta < len(token); delta++ {
				prefix := strings.Repeat("x", tc.cut-delta-1) + " "
				text := prefix + token + " 中文🙂"
				data, e := json.Marshal(tc.makeRow(text))
				if e != nil {
					tst.Fatal(e)
				}
				events := s.row(jsonl.Row{Data: data})
				if len(events) == 0 {
					tst.Fatal("no events")
				}
				t.Trim(events, s.Key, "0123456789abcdef")
				wire, e := json.Marshal(events)
				if e != nil {
					tst.Fatal(e)
				}
				if strings.Contains(string(wire), mask) || !utf8.Valid(wire) {
					tst.Fatalf("mask or invalid UTF-8 at offset %d", delta)
				}
				// Everything before the cut is ASCII, so the clip is exactly the
				// first cut bytes, ending inside the token.
				if got, ok := clipped(events); !ok || got != text[:tc.cut] {
					tst.Fatalf("clip at offset %d: %q", delta, got)
				}
			}
		})
	}
}

// clipped returns the first clipped text field among events.
func clipped(events []t.Event) (string, bool) {
	for _, e := range events {
		switch {
		case e.User != nil:
			return e.User.Text, true
		case e.Text != nil:
			return e.Text.Text, true
		case e.Thinking != nil:
			return e.Thinking.Text, true
		case e.Call != nil && e.Call.Command != nil:
			return e.Call.Command.Text, true
		case e.Call != nil && e.Call.Agent != nil && e.Call.Agent.Prompt != nil:
			return e.Call.Agent.Prompt.Text, true
		case e.Notice != nil:
			return e.Notice.Text, true
		case e.Result != nil:
			return e.Result.Text, true
		}
	}
	return "", false
}

func assistantBlock(typ, key, s string) any {
	return map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": typ, key: s}}}}
}
func toolRow(name string, input any) any {
	return map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": "c", "name": name, "input": input}}}}
}
func resultRow(s string) any {
	return map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "c", "content": s}}}}
}

func TestTokenShapedTextFetchEveryOffset(tst *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		tst.Run(agent, func(tst *testing.T) {
			p := filepath.Join(tst.TempDir(), "log")
			token := "sk-" + strings.Repeat("Z", 40)
			text := strings.Repeat("α", 8300) + token + " 中文🙂"
			var row any = assistantBlock("text", "text", text)
			s := Service{Path: p, Key: "fetch-boundary"}
			if agent == "codex" {
				row = map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}}
				s.Parser = codex.Parse
				s.PV = codex.Version
			}
			data, e := json.Marshal(row)
			if e != nil {
				tst.Fatal(e)
			}
			if e = os.WriteFile(p, append(data, '\n'), 0600); e != nil {
				tst.Fatal(e)
			}
			page, e := s.Tail(Budget{})
			if e != nil {
				tst.Fatal(e)
			}
			if len(page.Events) != 1 || page.Events[0].Text.More == nil || page.Events[0].Text.More.Bytes != len(text) {
				tst.Fatal("clip should measure the original text", page.Events)
			}
			handle := page.Events[0].Text.More.Handle
			// Every byte offset and small byte limit through the token and the
			// multi-byte runes after it slices the original text.
			start := len(strings.Repeat("α", 8300))
			for off := start - 3; off <= len(text); off++ {
				for limit := 1; limit <= 9; limit++ {
					got, e := s.Fetch(handle, off, limit)
					aligned := off
					for aligned < len(text) && !utf8.RuneStart(text[aligned]) {
						aligned++
					}
					part := t.Head(text[aligned:], limit)
					if part == "" && aligned < len(text) {
						if e == nil {
							tst.Fatal("expected rune-size error")
						}
						continue
					}
					if e != nil || got.Text != part || got.Offset != aligned || got.Total != len(text) || !utf8.ValidString(got.Text) {
						tst.Fatalf("fetch offset=%d limit=%d: %v", off, limit, e)
					}
				}
			}
		})
	}
}

func TestTokenShapedTextInJSONArgumentsAndDiffs(tst *testing.T) {
	arg, _ := json.Marshal(map[string]string{"command": "echo password=ZZZZZZZZZZZZ"})
	row, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c", "arguments": string(arg)}})
	s := Service{Parser: codex.Parse}
	events := s.row(jsonl.Row{Data: row})
	if len(events) != 1 || events[0].Call == nil || events[0].Call.Command == nil || events[0].Call.Command.Text != "echo password=ZZZZZZZZZZZZ" {
		tst.Fatal("JSON arguments changed", events)
	}
	diff := "@@ -0,0 +1,4 @@\n+-----BEGIN PRIVATE KEY-----\n+ZZZZZZZZ\n+ZZZZZZZZ\n+-----END PRIVATE KEY-----\n"
	row = []byte(fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f","status":"completed","changes":{"a.go":{"type":"update","unified_diff":%q}}}}}`, diff))
	events = s.row(jsonl.Row{Data: row})
	wire, _ := json.Marshal(events)
	if len(events) != 2 || strings.Count(string(wire), "ZZZZZZZZ") != 2 || strings.Contains(string(wire), mask) {
		tst.Fatal("diff changed", string(wire))
	}
}

func TestTokenShapedTextTailEveryOffset(tst *testing.T) {
	token := "sk-" + strings.Repeat("Z", 40)
	s := Service{Key: "tail-boundary"}
	for suffix := 2048 - len(token); suffix <= 2048; suffix++ {
		text := strings.Repeat("x", 5000) + " " + token + " " + strings.Repeat("x", suffix)
		data, e := json.Marshal(resultRow(text))
		if e != nil {
			tst.Fatal(e)
		}
		events := s.row(jsonl.Row{Data: data})
		t.Trim(events, s.Key, "0123456789abcdef")
		if len(events) != 1 || events[0].Result.More == nil {
			tst.Fatal("result tail missing")
		}
		tail := events[0].Result.More.Tail
		if tail != text[len(text)-2048:] {
			tst.Fatalf("tail differs from the original at suffix %d", suffix)
		}
	}
}

func TestTokenShapedTextAcrossANSIStripping(tst *testing.T) {
	token := "sk-" + strings.Repeat("Z", 40)
	data, e := json.Marshal(resultRow("\x1b[31m" + token[:12] + "\x1b[0m" + token[12:]))
	if e != nil {
		tst.Fatal(e)
	}
	events := (Service{}).row(jsonl.Row{Data: data})
	if len(events) != 1 || events[0].Result == nil || events[0].Result.Text != token {
		tst.Fatal("token changed by ANSI stripping", events)
	}
}
