package conv

import (
	"encoding/json"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/codex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mask struct{}

func (mask) Version() string        { return "mask1" }
func (mask) Redact(s string) string { return strings.ReplaceAll(s, "SECRET", "******") }
func TestFetchRedactionAndRoundtrip(tst *testing.T) {
	p := filepath.Join(tst.TempDir(), "log")
	text := strings.Repeat("α", 9000) + "SECRET"
	row, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}, map[string]any{"type": "tool_use", "id": "x", "name": "Bash", "input": map[string]any{"command": strings.Repeat("x", 199) + "SECRET"}}}}})
	os.WriteFile(p, append(row, '\n'), 0600)
	s := Service{Path: p, Key: "key", Redactor: mask{}}
	out, e := s.Tail(Budget{})
	if e != nil {
		tst.Fatal(e)
	}
	h := out.Events[0].Text.More.Handle
	var got string
	for off := 0; off < len(text); {
		part, e := s.Fetch(h, off, 1024)
		if e != nil {
			tst.Fatal(e)
		}
		got += part.Text
		off = part.Offset + len(part.Text)
	}
	if got != strings.ReplaceAll(text, "SECRET", "******") {
		tst.Fatal("fetch mismatch")
	}
	part, e := s.Fetch(h, len(text)-4, 20)
	if e != nil || part.Text != "****" {
		tst.Fatal(part, e)
	}
	if strings.Contains(out.Events[1].Call.Title, "SECRET") {
		tst.Fatal("title leaked")
	}
	foreign := t.Handle{Pos: t.Pos{KeyH: 1, Gen: out.Stream.Gen}, Field: "text"}
	if _, e = s.Fetch(foreign.String(), 0, 0); e == nil {
		tst.Fatal("foreign fetch")
	}
}
func TestResetP5(tst *testing.T) {
	for _, kind := range []string{"truncated", "rename", "rewrite", "first", "pv", "rv", "foreign"} {
		tst.Run(kind, func(tst *testing.T) {
			p := filepath.Join(tst.TempDir(), "log")
			first := "{\"type\":\"user\",\"message\":{\"content\":\"first\"}}\n"
			data := first + strings.Repeat("{\"type\":\"summary\"}\n", 20) + "{\"type\":\"user\",\"message\":{\"content\":\"last\"}}\n"
			os.WriteFile(p, []byte(data), 0600)
			s := Service{Path: p, Key: "key"}
			old, _ := s.Tail(Budget{})
			c := old.Cursor
			want := "rewritten"
			switch kind {
			case "truncated":
				os.WriteFile(p, []byte(first), 0600)
				want = "truncated"
			case "rename":
				q := p + "new"
				os.WriteFile(q, []byte(data), 0600)
				os.Rename(q, p)
			case "rewrite":
				os.WriteFile(p, []byte(strings.Replace(data, "last", "lost", 1)), 0600)
			case "first":
				os.WriteFile(p, []byte(strings.Replace(data, "first", "other", 1)), 0600)
			case "pv":
				c.PV = "old"
				want = "version"
			case "rv":
				c.RV = "old"
				want = "version"
			case "foreign":
				c.KeyH++
				want = "foreign"
			}
			out, e := s.Since(c, Budget{})
			if e != nil || out.Reset == nil || out.Reset.Reason != want {
				tst.Fatal(out.Reset, e)
			}
		})
	}
	p := filepath.Join(tst.TempDir(), "empty")
	os.WriteFile(p, nil, 0600)
	s := Service{Path: p, Key: "key"}
	old, _ := s.Tail(Budget{})
	os.WriteFile(p, []byte("{\"type\":\"user\",\"message\":{\"content\":\"new\"}}\n"), 0600)
	out, e := s.Since(old.Cursor, Budget{})
	if e != nil || out.Reset != nil || len(out.Events) != 1 {
		tst.Fatal(out, e)
	}
}

type splitMask struct{}

func (splitMask) Version() string { return "split-mask1" }
func (splitMask) Redact(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "SEC\n+RET", "***\n+***"), "SECRET", "[masked]")
}
func TestDiffRedactsBeforeSplitAndFetch(tst *testing.T) {
	p := filepath.Join(tst.TempDir(), "log")
	row := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f","status":"completed","changes":{"SECRET.go":{"type":"update","unified_diff":"@@ -0,0 +1,2 @@\n+SEC\n+RET\n"}}}}}` + "\n"
	put(tst, p, row)
	s := Service{Path: p, Key: "key", Parser: codex.Parse, PV: codex.Version, Redactor: splitMask{}}
	page, e := s.Tail(Budget{})
	if e != nil {
		tst.Fatal(e)
	}
	d := page.Events[0].Call.Diff
	if d.Files[0].Path != "[masked].go" || d.Files[0].Hunks[0].Lines[0] != "+***" || d.Files[0].Hunks[0].Lines[1] != "+***" {
		tst.Fatal(d)
	}
	h := t.Handle{Pos: t.Pos{KeyH: t.KeyHash(s.Key), Gen: page.Stream.Gen}, N: 0, Field: "diff"}
	got, e := s.Fetch(h.String(), 0, 0)
	b, _ := json.Marshal(got)
	if e != nil || strings.Contains(string(b), "SEC") || strings.Contains(string(b), "RET") {
		tst.Fatal("diff fetch leaked", e)
	}
}
func TestAllTextHandles(tst *testing.T) {
	for _, tc := range []struct{ field, row, want string }{{"text", `{"type":"user","message":{"content":"SECRET"}}`, "[masked]"}, {"command", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c","name":"Bash","input":{"command":"SECRET"}}]}}`, "[masked]"}, {"prompt", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c","name":"Agent","input":{"prompt":"SECRET"}}]}}`, "[masked]"}, {"summary", `{"type":"user","isCompactSummary":true,"message":{"content":"SECRET"}}`, "[masked]"}} {
		p := filepath.Join(tst.TempDir(), "log")
		put(tst, p, tc.row+"\n")
		s := Service{Path: p, Key: "key", Redactor: splitMask{}}
		page, _ := s.Tail(Budget{})
		h := t.Handle{Pos: t.Pos{KeyH: t.KeyHash(s.Key), Gen: page.Stream.Gen}, Field: tc.field}
		got, e := s.Fetch(h.String(), 2, 200)
		if e != nil || got.Text != tc.want[2:] || got.Total != len(tc.want) {
			tst.Fatal(tc.field, got, e)
		}
	}
}
