package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var sidesAt = time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

// sidesOwn started at second 0.
var sidesOwn = Holder{1, s1, "sdk-cli", sidesAt.UnixMilli()}

// sideRow makes a row from "id parent program second words". A "-" is no parent,
// "own" and "term" are programs. A word before a colon makes it something else
// than the user's prompt.
func sideRow(t *testing.T, short string) string {
	t.Helper()
	f := strings.SplitN(short, " ", 5)
	id, parent, by, words := f[0], f[1], map[string]string{"own": "sdk-cli", "term": Terminal}[f[2]], f[4]
	if by == "" {
		by = f[2]
	}
	after, err := time.ParseDuration(f[3] + "s")
	if err != nil {
		t.Fatal(err)
	}
	r := map[string]any{"type": "user", "uuid": id, "parentUuid": parent, "entrypoint": by, "timestamp": sidesAt.Add(after).Format(time.RFC3339Nano)}
	if parent == "-" {
		r["parentUuid"] = nil
	}
	content := any(words)
	kind, rest, _ := strings.Cut(words, ":")
	switch kind {
	case "said":
		r["type"], content = "assistant", []map[string]string{{"type": "text", "text": rest}}
	case "tool":
		r["type"], content = "assistant", []map[string]any{{"type": "tool_use", "id": "t", "name": "Bash", "input": map[string]string{"command": rest}}}
	case "result":
		content = []map[string]string{{"type": "tool_result", "tool_use_id": "t", "content": rest}}
	case "notice":
		content, r["promptSource"], r["origin"] = "<task-notification>\n<task-id>b1</task-id>\n<status>stopped</status>\n</task-notification>", "system", map[string]string{"kind": "task-notification"}
	case "none":
		r["type"], r["message"] = "assistant", map[string]any{"role": "assistant", "model": "<synthetic>", "content": []map[string]string{{"type": "text", "text": "No response requested."}}}
	case "sub":
		r["isSidechain"], content = true, rest
	case "meta":
		r["isMeta"], content = true, rest
	case "system":
		r["type"], r["subtype"] = "system", rest
	case "compacted":
		r["type"], r["subtype"], r["parentUuid"], r["logicalParentUuid"] = "system", "compact_boundary", nil, parent
	case "queued":
		r["type"], r["attachment"] = "attachment", map[string]any{"type": "queued_command", "prompt": rest, "commandMode": "prompt", "origin": map[string]string{"kind": "human"}}
	case "bare":
		delete(r, "entrypoint")
	}
	if r["message"] == nil {
		r["message"] = map[string]any{"role": r["type"], "content": content}
	}
	b, _ := json.Marshal(r)
	return string(b) + "\n"
}

const sideMeta = `{"type":"last-prompt","leafUuid":"x","sessionId":"x"}` + "\n"

func sideFile(t *testing.T, rows ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(rows, "")), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSides(t *testing.T) {
	// The agent is asked and answers, then a terminal has a turn.
	idle := []string{"o1 - own 1 Hello", "o2 o1 own 2 said:Hi", "t1 o2 term 3 And now?", "t2 t1 term 4 said:Now."}
	// A terminal comes while the agent has a tool running.
	mid := []string{"o1 - own 1 Hello", "o2 o1 own 2 tool:sleep", "t1 o2 term 3 result:interrupted", "t2 t1 term 3 none:", "t3 t2 term 4 And now?", "t4 t3 term 5 said:Now."}
	for name, tc := range map[string]struct {
		rows []string
		want string // each ID that the agent doesn't know, with a ! if it's apart
	}{
		"nothing":                 {nil, ""},
		"the agent alone":         {idle[:2], ""},
		"the terminal alone":      {idle, "t1 t2"},
		"another program":         {[]string{idle[0], idle[1], "t1 o2 claude-vscode 3 And now?"}, "t1"},
		"a second run with -p":    {[]string{idle[0], idle[1], "p1 o2 own 3 Other"}, ""},
		"before the agent wrote":  {[]string{"t1 x term 1 Hello", "t2 t1 term 2 said:Hi"}, "t1 t2"},
		"a tool runs":             {mid, "t3 t4"},
		"the tool ended":          {append(slices.Clone(mid), "o3 o2 own 6 result:done"), "t3! t4!"},
		"the agent ended first":   {[]string{mid[0], mid[1], "o3 o2 own 2 result:done", "o4 o3 own 2 said:Hi", mid[2], mid[3], mid[4], mid[5]}, "t3! t4!"},
		"the agent went on":       {append(slices.Clone(idle), "o3 o2 own 5 said:By itself"), "t1! t2!"},
		"it took that in":         {append(slices.Clone(idle), "o3 t2 own 5 Hello again"), ""},
		"it took a part in":       {append(slices.Clone(idle), "o3 t1 own 5 Hello again"), "t2!"},
		"a second terminal":       {append(slices.Clone(idle), "o3 o2 own 5 said:By itself", "u1 o3 term 6 Again"), "t1! t2! u1"},
		"a second one, taken in":  {append(slices.Clone(idle), "o3 o2 own 5 said:By itself", "u1 o3 term 6 Again", "o4 u1 own 7 Hello"), "t1! t2!"},
		"the terminal compacted":  {append(slices.Clone(idle), "t3 t2 term 5 compacted:", "t4 t3 term 6 More"), "t1 t2 t4"},
		"the agent compacted":     {append(slices.Clone(idle[:2]), "o3 o2 own 3 compacted:", "t1 o3 term 4 More"), "t1"},
		"words during its answer": {append(slices.Clone(idle), "t3 t2 term 5 queued:More"), "t1 t2 t3"},
		"rows with no program":    {append(slices.Clone(idle[:2]), "b1 o2 x 3 bare:"), ""},
		// What isn't words.
		"only the notice of opening": {[]string{idle[0], idle[1], "t1 o2 term 3 notice:"}, ""},
		"only slash commands": {[]string{idle[0], idle[1], "t1 o2 term 3 <command-name>/cost</command-name>\n<command-message>cost</command-message>\n<command-args></command-args>",
			"t2 t1 term 3 <local-command-stdout>1</local-command-stdout>", "t3 t2 term 3 meta:Usage", "t4 t3 term 3 system:turn_duration"}, ""},
		"only a tool's result": {[]string{idle[0], idle[1], mid[2], mid[3]}, ""},
		"a subagent's":         {[]string{idle[0], idle[1], "t1 o2 term 3 sub:Look"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var lines []string
			for _, r := range tc.rows {
				lines = append(lines, sideRow(t, r), sideMeta)
			}
			read := func(s *Sides, path string) (got string) {
				t.Helper()
				if err := s.Read(path); err != nil {
					t.Fatal(err)
				}
				for _, w := range s.Unknown() {
					got += " " + w.ID
					if w.Apart {
						got += "!"
					}
				}
				return strings.TrimSpace(got)
			}
			// At once, and as the file grows.
			if got := read(&Sides{Own: sidesOwn, From: -1}, sideFile(t, lines...)); got != tc.want {
				t.Errorf("doesn't know %q, want %q", got, tc.want)
			}
			grows, path := &Sides{Own: sidesOwn, From: -1}, sideFile(t)
			got := read(grows, path)
			for i := range lines {
				b := strings.Join(lines[:i+1], "")
				if err := os.WriteFile(path, []byte(b[:len(b)-3]), 0600); err != nil { // a row that isn't finished
					t.Fatal(err)
				}
				read(grows, path)
				if err := os.WriteFile(path, []byte(b), 0600); err != nil {
					t.Fatal(err)
				}
				got = read(grows, path)
			}
			if got != tc.want {
				t.Errorf("as the file grew it doesn't know %q, want %q", got, tc.want)
			}
		})
	}
	if err := (&Sides{Own: sidesOwn, From: -1}).Read(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("no file is no error")
	}
	s := &Sides{From: -1}
	if err := s.Read(sideFile(t, sideRow(t, idle[2]))); err != nil || s.Unknown() != nil {
		t.Error("it tells without the agent's own entry")
	}
}

// Only what was written since the agent started is read, and older words from
// where the hub says. A file made anew is read again.
func TestSidesBegin(t *testing.T) {
	var old []string
	for i := range 3000 {
		old = append(old, sideRow(t, fmt.Sprintf("a%d a%d term -%d %s", i, i-1, 5000-i, strings.Repeat("long ", 20))))
	}
	now := []string{sideRow(t, "o1 a2999 own 1 Hello"), sideRow(t, "o2 o1 own 2 said:Hi"), sideRow(t, "t1 a2999 term 3 And now?")}
	path := sideFile(t, append(slices.Clone(old), now...)...)
	s := &Sides{Own: sidesOwn, From: -1}
	if err := s.Read(path); err != nil {
		t.Fatal(err)
	}
	if got := s.Unknown(); len(got) != 1 || got[0].ID != "t1" || !got[0].Apart || s.Wrote != sidesAt.UnixMilli()+2000 || !s.Knows("a2999") {
		t.Errorf("%+v, wrote %d", got, s.Wrote)
	}
	if len(s.rows) > 400 {
		t.Errorf("it read %d rows", len(s.rows))
	}
	var from int
	for _, r := range old[:1000] {
		from += len(r)
	}
	s = &Sides{Own: sidesOwn, From: int64(from)}
	if err := s.Read(path); err != nil {
		t.Fatal(err)
	}
	if !s.Knows("a1000") || s.Knows("a999") {
		t.Error("it didn't begin where it was told")
	}
	if err := os.WriteFile(path, []byte(sideRow(t, "o1 - own 1 Hello")+sideRow(t, "t9 o1 term 3 Now?")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(path); err != nil {
		t.Fatal(err)
	}
	if got := s.Unknown(); len(got) != 1 || got[0].ID != "t9" || got[0].Apart {
		t.Errorf("of the new file %+v", got)
	}
}

func TestReadWords(t *testing.T) {
	lines := []string{sideRow(t, "o1 - own 1 Hello"), sideRow(t, "o2 o1 own 2 tool:sleep"), sideRow(t, "t1 o2 term 3 And\nnow?"),
		sideRow(t, "t2 t1 term 4 tool:ls"), sideRow(t, "t3 t2 term 4 result:files"), sideRow(t, "o3 o2 own 4 result:done"), sideRow(t, "t4 t3 term 5 said:Now."), sideRow(t, "t5 t4 term 6 Later")}
	path := sideFile(t, lines...)
	from := int64(len(lines[0]) + len(lines[1]))
	got, err := ReadWords(path, "sdk-cli", from, "t4")
	if want := []Words{{false, "And\nnow?"}, {true, "Now."}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := ReadWords(path, "sdk-cli", from, "t9"); err == nil {
		t.Errorf("a row that isn't there gives %+v", got)
	}
}
