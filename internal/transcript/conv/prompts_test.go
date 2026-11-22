package conv

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/redact"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPromptShasSkipsOversizedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	large := oversizedPromptRow()
	put(t, path, firstPromptRow+large+lastPromptRow)
	s := Service{Path: path, maxRow: 64}
	want := []coordapi.PromptSha{
		{ID: "0:0", Sha: coordapi.TextSha("first")},
		{ID: (transcript.EventID{Off: int64(len(firstPromptRow) + len(large))}).String(), Sha: coordapi.TextSha("last")},
	}
	got, err := s.PromptShas(context.Background(), nil)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v: %v", got, want, err)
	}
	got, err = s.PromptShas(context.Background(), &want[0].ID)
	if err != nil || !slices.Equal(got, want[1:]) {
		t.Fatalf("after first prompt: got %v, want %v: %v", got, want[1:], err)
	}
	missing := (transcript.EventID{Off: int64(len(firstPromptRow))}).String()
	if _, err := s.PromptShas(context.Background(), &missing); err == nil {
		t.Fatal("oversized row accepted as prompt anchor")
	}
}

func TestPromptShasIncludesAbsorbedHumanPrompts(t *testing.T) {
	s := Service{Path: "../testdata/collie/claude/absorbed.jsonl", Key: "claude/" + sid}
	got, err := s.PromptShas(context.Background(), nil)
	want := []string{"absorbed", "legacy human", "legacy text", "absorbed mid-turn"}
	if err != nil || len(got) != len(want) {
		t.Fatalf("got %v, want %d prompt hashes: %v", got, len(want), err)
	}
	for i, text := range want {
		if got[i].Sha != coordapi.TextSha(text) {
			t.Errorf("prompt %d: got %s, want hash of %q", i, got[i].Sha, text)
		}
	}
	after := got[len(got)-1].ID
	next, err := s.PromptShas(context.Background(), &after)
	if err != nil || len(next) != 0 {
		t.Fatalf("after absorbed prompt: got %v, want no further prompts: %v", next, err)
	}
}

func TestMetadataScanSkipsOversizedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	put(t, path, firstPromptRow+oversizedPromptRow()+lastPromptRow)
	s := Service{Path: path, maxRow: 64}
	var got []string
	err := s.Scan(context.Background(), func(ev transcript.Event) bool {
		if ev.User == nil {
			t.Fatalf("unexpected event: %+v", ev)
		}
		got = append(got, ev.User.Text)
		return true
	})
	if want := []string{"first", "last"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v: %v", got, want, err)
	}
}

func TestPromptShasBeforeRedactionAndClipping(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			text := "  café\n  second line\t秘密 sk-abcdefghijklmnopqrstuvwxyz"
			key := agent + "/" + sid
			path := filepath.Join(t.TempDir(), "prompts.jsonl")
			raw := text
			if agent == "claude" {
				raw = "<pasted_content id=\"abc\">\n" + text + "\n</pasted_content>"
			}
			var rows []byte
			for _, txt := range []string{"first", raw, "other"} {
				var row any
				if agent == "claude" {
					row = map[string]any{"type": "user", "message": map[string]any{"content": txt}}
				} else {
					row = map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": txt}}}}
				}
				b, _ := json.Marshal(row)
				rows = append(rows, append(b, '\n')...)
			}
			if e := os.WriteFile(path, rows, 0600); e != nil {
				t.Fatal(e)
			}
			svc := Service{Key: key, Path: path, Redactor: redact.Rules{}, Parser: claude.Parse}
			if agent == "codex" {
				svc.Parser = codex.Parse
			}
			ps, e := svc.PromptShas(context.Background(), nil)
			if e != nil || len(ps) != 3 || ps[1].Sha != coordapi.TextSha(text) {
				t.Fatal(ps, e)
			}
			expected := []string{coordapi.TextSha("first"), coordapi.TextSha(text), coordapi.TextSha("other")}
			for i, v := range ps {
				if v.Sha != expected[i] {
					t.Fatal(v)
				}
			}
			after := ps[0].ID
			next, e := svc.PromptShas(context.Background(), &after)
			if e != nil || len(next) != 2 || next[0] != ps[1] {
				t.Fatal(next, e)
			}
			missing := "1:0"
			if _, e = svc.PromptShas(context.Background(), &missing); e == nil {
				t.Fatal("foreign prompt anchor accepted")
			}
		})
	}
}

func TestSummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	data := `{"type":"user","timestamp":"2026-11-07T00:00:00Z","message":{"content":"password=abcdefghijk"}}` + "\n" + `{"type":"user","timestamp":"2026-11-07T00:00:01Z","message":{"content":"second"}}` + "\n"
	os.WriteFile(path, []byte(data), 0600)
	s := Service{Path: path, Key: "claude/" + sid, Redactor: redact.Rules{}}
	out, e := s.Summary(context.Background())
	if e != nil || out.Prompts != 2 || out.FirstPrompt == "password=abcdefghijk" || out.LastTS != 1794009601000 {
		t.Fatal(out, e)
	}
}

func TestClaudeSummaryUsesHumanPrompts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	put(t, path, `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":[{"type":"text","text":"<task-notification><summary>before</summary></task-notification>"}]}}`+"\n"+
		`{"type":"user","origin":{"kind":"human"},"message":{"content":"human first"}}`+"\n"+
		`{"type":"user","message":{"content":"legacy last"}}`+"\n"+
		`{"type":"user","origin":{"kind":"scheduled"},"message":{"content":"after"}}`+"\n")
	s := Service{Path: path, Key: "claude/" + sid}
	cache := SummaryCache{}
	summary, err := cache.Summary(context.Background(), s)
	if err != nil || summary.FirstPrompt != "human first" || summary.Prompts != 2 {
		t.Fatalf("summary = %+v, %v", summary, err)
	}
	prompts, err := s.PromptShas(context.Background(), nil)
	if err != nil || len(prompts) != 2 || prompts[1].Sha != coordapi.TextSha("legacy last") {
		t.Fatalf("prompt hashes = %+v, %v", prompts, err)
	}
}
