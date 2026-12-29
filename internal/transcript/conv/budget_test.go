package conv

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/testtranscript"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wireSize(t *testing.T, v any, typ string, limit int) {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	var page map[string]json.RawMessage
	if e = json.Unmarshal(b, &page); e != nil {
		t.Fatal(e)
	}
	for k, v := range map[string]string{"t": typ, "m": "machine-<>&", "key": "claude/00000000-0000-0000-0000-000000000000", "re": "0123456789abcdef"} {
		page[k], _ = json.Marshal(v)
	}
	b, e = json.Marshal(page)
	if e != nil || len(b) > limit {
		t.Fatalf("%s frame: %d > %d (%v)", typ, len(b), limit, e)
	}
}

func TestHardPageBudgets(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "synthetic.jsonl")
			if e := os.WriteFile(path, testtranscript.LongTurn(agent), 0600); e != nil {
				t.Fatal(e)
			}
			s := Service{Path: path, Key: agent + "/00000000-0000-0000-0000-000000000000", Parser: claude.Parse, PV: claude.Version}
			if agent == "codex" {
				s.Parser = codex.Parse
				s.PV = codex.Version
			}
			agents := map[string]AgentInfo{}
			for i := 0; i < 3000; i++ {
				agents[fmt.Sprintf("call-%03d", i)] = AgentInfo{AgentID: fmt.Sprintf("a%06x", i), Type: "synthetic", Desc: strings.Repeat("synthetic subagent <>&", 100)}
			}
			s.AgentMap = func() map[string]AgentInfo { return agents }
			// Independently enumerate every row, then apply the documented canonical
			// preview policy. Compare complete event bodies, not only IDs/counts.
			r, e := jsonl.Open(path)
			if e != nil {
				t.Fatal(e)
			}
			defer r.Close()
			want := []transcript.Event{}
			pathological := false
			for off := int64(0); off < r.End; {
				row, ok, e := r.Next(off)
				if e != nil || !ok {
					t.Fatal(e)
				}
				normal := s.row(row)
				transcript.Trim(normal, s.Key, r.Gen)
				if replyBytes(normal) > 64<<10 {
					pathological = true
				}
				events, e := s.pageRow(r, row, agents)
				if e != nil {
					t.Fatal(e)
				}
				for _, ev := range events {
					if ev.Notice != nil && ev.Notice.Code == "row-overflow" {
						t.Fatal("body previews should fit without replacing events")
					}
				}
				want = append(want, events...)
				off = row.Next
			}
			if !pathological {
				t.Fatal("fixture did not exceed frame with ordinary clipping")
			}
			parsed := []transcript.Event{}
			if e := s.Scan(context.Background(), func(ev transcript.Event) bool { parsed = append(parsed, ev); return true }); e != nil {
				t.Fatal(e)
			}
			if len(parsed) != len(want) {
				t.Fatal("preview lost events")
			}
			for i, ev := range parsed {
				if ev.ID != want[i].ID || ev.Kind != want[i].Kind {
					t.Fatal("preview changed event sequence")
				}
			}
			page, e := s.Tail(Budget{})
			if e != nil {
				t.Fatal(e)
			}
			if page.FromStart || page.Start.Off == 0 {
				t.Fatal("long turn should start mid-turn")
			}
			backwards := []transcript.Event{}
			for n := 0; ; n++ {
				if n > 1000 {
					t.Fatal("backward paging stuck")
				}
				wireSize(t, page, "conv.page", 64<<10)
				backwards = append(page.Events, backwards...)
				if page.FromStart {
					if page.Start.Off != 0 {
						t.Fatal("wrong start")
					}
					break
				}
				before := page.Start
				page, e = s.Before(before, Budget{})
				if e != nil {
					t.Fatal(e)
				}
				if page.Start.Off >= before.Off || page.Cursor.Off != before.Off {
					t.Fatal("backward progress/cursor")
				}
			}
			same(t, backwards, want)
			c := transcript.Cursor{KeyH: transcript.KeyHash(s.Key), PV: s.PV}
			forwards := []transcript.Event{}
			for n := 0; ; n++ {
				if n > 1000 {
					t.Fatal("forward paging stuck")
				}
				page, e = s.Since(c, Budget{})
				if e != nil || page.Reset != nil {
					t.Fatal(e, page.Reset)
				}
				wireSize(t, page, "conv.events", 64<<10)
				if page.Cursor.Off <= c.Off || page.Start.Off != c.Off || page.FromStart != (c.Off == 0) {
					t.Fatal("forward progress/start")
				}
				forwards = append(forwards, page.Events...)
				c = page.Cursor
				if !page.More {
					break
				}
			}
			same(t, forwards, want)
			// Resets include their reason in the budget too.
			c.PV = "old"
			page, e = s.Since(c, Budget{})
			if e != nil || page.Reset == nil {
				t.Fatal(e)
			}
			wireSize(t, page, "conv.page", 64<<10)
			// Every displaced body remains fetchable with escaping charged to conv.text.
			for _, ev := range want {
				if ev.Text == nil || ev.Text.More == nil {
					continue
				}
				h := ev.Text.More.Handle
				var got string
				for off := 0; ; {
					f, e := s.Fetch(h, off, 20<<10)
					if e != nil {
						t.Fatal(e)
					}
					wireSize(t, f, "conv.text", 20<<10)
					if f.Offset != off || len(f.Text) == 0 {
						t.Fatal("fetch stuck")
					}
					got += f.Text
					off += len(f.Text)
					if off == f.Total {
						break
					}
				}
				var original string
				for _, x := range parsed {
					if x.ID == ev.ID {
						original = x.Text.Text
						break
					}
				}
				if got != original {
					t.Fatal("fetch lost text")
				}
			}
		})
	}
}

// A plan that takes much room on the wire is cut further, and not hidden whole.
func TestPlanPreview(t *testing.T) {
	long := strings.Repeat("<", 16<<10)
	for field, e := range map[string]transcript.Event{
		"proposal": {Kind: "call", Call: &transcript.ToolCall{Proposal: transcript.NewProposal(long)}},
		"approved": {Kind: "result", Result: &transcript.ToolResult{Approved: transcript.NewProposal(long)}},
		"said":     {Kind: "result", Result: &transcript.ToolResult{Said: &transcript.Clip{Text: long}}},
	} {
		events := []transcript.Event{e}
		if !shrink(events, transcript.Handles("key", "0123456789abcdef"), func() int { return replyBytes(events) }) {
			t.Errorf("%s: %d bytes", field, replyBytes(events))
		}
		if handles := cuts(t, events[0]); len(handles) != 1 || !strings.HasSuffix(handles[0], "/"+field) {
			t.Errorf("%s: cut as %q", field, handles)
		}
	}
}

func TestStructuralRowOverflowRemainsFetchable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "row.jsonl")
	content := []any{}
	for i := 0; i < 2000; i++ {
		content = append(content, map[string]string{"type": "text", "text": "small"})
	}
	row, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": content}})
	if e := os.WriteFile(p, append(row, '\n'), 0600); e != nil {
		t.Fatal(e)
	}
	s := Service{Path: p, Key: "fixture"}
	page, e := s.Tail(Budget{})
	if e != nil {
		t.Fatal(e)
	}
	wireSize(t, page, "conv.page", 64<<10)
	if len(page.Events) != 1 || page.Events[0].Notice == nil || page.Events[0].Notice.More == nil {
		t.Fatal("missing row handle")
	}
	var got string
	for off := 0; ; {
		f, e := s.Fetch(page.Events[0].Notice.More.Handle, off, 20<<10)
		if e != nil {
			t.Fatal(e)
		}
		wireSize(t, f, "conv.text", 20<<10)
		if len(f.Text) == 0 {
			t.Fatal("stuck")
		}
		got += f.Text
		off += len(f.Text)
		if off == f.Total {
			break
		}
	}
	if got != string(row) {
		t.Fatal("row fetch mismatch")
	}
}

func TestLargeDiffFetchBudget(t *testing.T) {
	p := filepath.Join(t.TempDir(), "diff.jsonl")
	row := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"f","status":"completed","changes":{"synthetic.go":{"type":"update","unified_diff":"@@ -0,0 +1,1 @@\n+` + strings.Repeat("<&>", 20000) + `\n"}}}}}`
	if e := os.WriteFile(p, []byte(row+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := Service{Path: p, Key: "fixture", Parser: codex.Parse, PV: codex.Version}
	page, e := s.Tail(Budget{})
	if e != nil {
		t.Fatal(e)
	}
	h := page.Events[0].Call.Diff.Files[0].More.Handle
	var text string
	for off := 0; ; {
		f, e := s.Fetch(h, off, 20<<10)
		if e != nil {
			t.Fatal(e)
		}
		wireSize(t, f, "conv.text", 20<<10)
		if f.Diff != nil || len(f.Text) == 0 {
			t.Fatal("expected paginated diff text")
		}
		text += f.Text
		off += len(f.Text)
		if off == f.Total {
			break
		}
	}
	var d transcript.Diff
	if e := json.Unmarshal([]byte(text), &d); e != nil || len(d.Files) != 1 || d.Files[0].Hunks[0].Lines[0] != "+"+strings.Repeat("<&>", 20000) {
		t.Fatal("diff lost content", e)
	}
}

// Links whose JSON is large go before any of the text they belong to.
func TestLargeLinks(t *testing.T) {
	text := strings.Repeat("words ", 2000)
	path := filepath.Join(t.TempDir(), "s.jsonl")
	row := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, links := range []int{1, 100} {
		r := Resolver{Decorate: func(context.Context, Located) (func([]transcript.Event) []transcript.Event, func()) {
			return func(events []transcript.Event) []transcript.Event {
				for range links {
					target := strings.Repeat("&", 100)
					events[0].Text.Links = append(events[0].Text.Links, transcript.Link{Target: target, Path: "/" + target})
				}
				return events
			}, func() {}
		}}
		page, err := r.Service(Located{Key: "plain/x", Path: path}).Tail(Budget{})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) != 1 || page.Events[0].Text == nil {
			t.Fatalf("%d links: %+v", links, page.Events)
		}
		got := page.Events[0].Text
		want := links
		if links > 1 {
			want = 0
		}
		if got.Text != text || len(got.Links) != want {
			t.Error(links, "links: of the text", len(got.Text), "of", len(text), "links left", len(got.Links))
		}
	}
}
