package history

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

// A past conversation's texts, and a subagent's, list their files from the
// folder that their own file started in.
func TestListFiles(t *testing.T) {
	home := t.TempDir()
	write(t, claudeFile(home, sid), said, more, `{"type":"assistant","cwd":"/home/u/web/deeper","message":{"content":[{"type":"text","text":"Then"}]}}`)
	write(t, filepath.Join(home, ".claude/projects/-home-u-web", sid, "subagents", "agent-a1234567.jsonl"),
		`{"type":"user","cwd":"/home/u/tree","isSidechain":true,"message":{"content":"Look"}}`,
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"Seen"}]}}`)
	c := New(home)
	var folders []string
	c.ListFiles(func(folder, user string, texts []*transcript.Text) {
		if user != home {
			t.Error(user)
		}
		folders = append(folders, folder)
		for _, text := range texts {
			text.Links = []transcript.Link{{Target: "a.go", Path: folder + "/a.go"}}
		}
	})
	for k, want := range map[string]string{key: "/home/u/web", key + "/a1234567": "/home/u/tree"} {
		folders = nil
		var page struct{ Events []transcript.Event }
		if err := c.Call(t.Context(), "transcript.read", map[string]any{"key": k, "mode": "tail"}, &page); err != nil {
			t.Fatal(err)
		}
		listed := 0
		for _, e := range page.Events {
			if e.Text != nil && len(e.Text.Links) == 1 && e.Text.Links[0].Path == want+"/a.go" {
				listed++
			}
		}
		if listed == 0 || slices.ContainsFunc(folders, func(f string) bool { return f != want }) {
			raw, _ := json.Marshal(page.Events)
			t.Error(k, folders, string(raw))
		}
	}
}
