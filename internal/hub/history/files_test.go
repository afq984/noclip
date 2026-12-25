package history

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

// What marks a page is told the user's home, the folder that the page's own file
// started in, and whether it's a subagent's. The page has the events as it gives
// them back.
func TestMark(t *testing.T) {
	home := t.TempDir()
	write(t, claudeFile(home, sid), said, more, `{"type":"assistant","cwd":"/home/u/web/deeper","message":{"content":[{"type":"text","text":"Then"}]}}`)
	write(t, filepath.Join(home, ".claude/projects/-home-u-web", sid, "subagents", "agent-a1234567.jsonl"),
		`{"type":"user","cwd":"/home/u/tree","isSidechain":true,"message":{"content":"Look"}}`,
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"Seen"}]}}`)
	c := New(home)
	var folders []string
	pages, ended := 0, 0
	c.Mark(func(_ context.Context, f File) (func([]transcript.Event) []transcript.Event, func()) {
		pages++
		return func(events []transcript.Event) []transcript.Event {
			if f.Home != home {
				t.Error(f.Home)
			}
			folder := f.Folder()
			if f.Subagent {
				folder += " of a subagent"
			}
			folders = append(folders, folder)
			return append(events, transcript.Event{Kind: "text", Text: &transcript.Text{Clip: transcript.Clip{Text: folder}}})
		}, func() { ended++ }
	})
	for k, want := range map[string]string{key: "/home/u/web", key + "/a1234567": "/home/u/tree of a subagent"} {
		folders = nil
		var page struct{ Events []transcript.Event }
		if err := c.Call(t.Context(), "transcript.read", map[string]any{"key": k, "mode": "tail"}, &page); err != nil {
			t.Fatal(err)
		}
		added := 0
		for _, e := range page.Events {
			if e.Text != nil && e.Text.Text == want {
				added++
			}
		}
		if added == 0 || added != len(folders) || slices.ContainsFunc(folders, func(f string) bool { return f != want }) {
			raw, _ := json.Marshal(page.Events)
			t.Error(k, folders, string(raw))
		}
	}
	if pages != 2 || ended != 2 {
		t.Error("asked and ended once for a page", pages, ended)
	}
}

// A file whose first headBytes say no folder is read once for it: a file that is
// still short is looked at again.
func TestNoFolderIsRemembered(t *testing.T) {
	home := t.TempDir()
	short, long := filepath.Join(home, "short"), filepath.Join(home, "long")
	write(t, short, more)
	row := `{"type":"x","pad":"` + strings.Repeat("y", 1<<20) + `"}`
	write(t, long, row, row, row, row, row)
	c := New(home)
	for _, path := range []string{short, long} {
		if got := c.startFolder(path); got != "" {
			t.Error(path, got)
		}
	}
	write(t, short, said)
	if err := os.WriteFile(long, []byte(said+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.startFolder(short); got != "/home/u/web" {
		t.Error("a short file that now says its folder:", got)
	}
	if got := c.startFolder(long); got != "" {
		t.Error("a long file was read again:", got)
	}
}
