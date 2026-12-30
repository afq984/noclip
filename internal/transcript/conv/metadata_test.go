package conv

import (
	"context"
	"github.com/afq984/noclip/internal/transcript"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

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

func TestSummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	data := `{"type":"user","timestamp":"2026-11-07T00:00:00Z","message":{"content":"password=abcdefghijk"}}` + "\n" + `{"type":"user","timestamp":"2026-11-07T00:00:01Z","message":{"content":"second"}}` + "\n"
	os.WriteFile(path, []byte(data), 0600)
	s := Service{Path: path, Key: "claude/" + sid}
	out, e := s.Summary(context.Background())
	if e != nil || out.Prompts != 2 || out.FirstPrompt != "password=abcdefghijk" || out.LastTS != 1794009601000 {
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
}
