package boxes

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func shownLinks(links []transcript.Link) (out []string) {
	for _, l := range links {
		out = append(out, fmt.Sprintf("%s -> %s %d:%d-%d %s", l.Target, l.Path, l.Line, l.Column, l.EndLine, l.Heading))
	}
	return out
}

func TestLinksOfAText(t *testing.T) {
	there := map[string]bool{"/w/src/main.go": true, "/w/a b.txt": true, "/h/notes.md": true, "/etc/hosts": true, "/w/100%.txt": true}
	text := "See [the code](src/main.go:42) and [gone](<no such.go>), [web](https://example.com/x), [part](doc.md#Setup).\n\n" +
		"`src/main.go` at `src/main.go:7:3` or `src/main.go:10-20`, `~/notes.md`, `/etc/hosts`, `a b.txt`, `100%.txt`.\n\n" +
		"Not `localhost:8080`, `made/up.go`, `src/main.go:9-2`, ` src/main.go `, `go test ./...` or \\`src/main.go.\n\n" +
		"```\n`src/main.go:99` [no](x.go)\n```\n"
	got := strings.Join(shownLinks(linksOf(text, "/w", "/h", func(path string) bool { return there[path] })), "\n")
	want := strings.Join([]string{
		"src/main.go:42 -> /w/src/main.go 42:0-0 ",
		"no such.go -> /w/no such.go 0:0-0 ",
		"doc.md#Setup -> /w/doc.md 0:0-0 Setup",
		"src/main.go -> /w/src/main.go 0:0-0 ",
		"src/main.go:7:3 -> /w/src/main.go 7:3-0 ",
		"src/main.go:10-20 -> /w/src/main.go 10:0-20 ",
		"~/notes.md -> /h/notes.md 0:0-0 ",
		"/etc/hosts -> /etc/hosts 0:0-0 ",
		"a b.txt -> /w/a b.txt 0:0-0 ",
		"100%.txt -> /w/100%.txt 0:0-0 ",
	}, "\n")
	if got != want {
		t.Errorf("got:\n%s", got)
	}
	// So many names don't fill a page.
	many := strings.Repeat("x", 400)
	text = ""
	for i := range 200 {
		text += fmt.Sprintf("[a](%s%d)\n", many, i)
	}
	size := 0
	for _, l := range linksOf(text+"\n", "/w", "/h", nil) {
		size += len(l.Target) + len(l.Path)
	}
	if size == 0 || size > linkBytes {
		t.Error("bytes of links", size)
	}
}

// A host agent's finished texts list their files, from its folder.
func TestListFiles(t *testing.T) {
	f := newPlayers(t)
	var folder string
	check(t, f.db.DB.QueryRow(`SELECT s.folder FROM box_drivers d JOIN box_starts s USING(box,job) WHERE d.agent=?`, f.boss.Agent).Scan(&folder))
	file, err := os.CreateTemp(folder, "linked-*.go")
	check(t, err)
	file.Close()
	t.Cleanup(func() { os.Remove(file.Name()) })
	name := filepath.Base(file.Name())
	boxed := f.owner(t, f.made, "boxed") // in the same folder
	agent := map[string]string{launch.HostID: f.boss.Agent, f.made: boxed.Agent}
	read := func(box string, writing bool) *transcript.Text {
		text := &transcript.Text{Clip: transcript.Clip{Text: "In `" + name + ":3`, not `no-" + name + "`."}}
		f.m.mark(viewKey{box, agent[box]}, []conv.Entry{{Writing: writing, Events: []transcript.Event{{Kind: "text", Text: text}}}}, map[string]promptRecord{})
		return text
	}
	if got := read(launch.HostID, false).Links; len(got) != 1 || got[0].Path != folder+"/"+name || got[0].Line != 3 {
		t.Errorf("%+v", got)
	}
	if got := read(launch.HostID, true).Links; got != nil {
		t.Errorf("a text that is being written: %+v", got)
	}
	if got := read(f.made, false).Links; got != nil {
		t.Errorf("a box's text: %+v", got)
	}

	// With every place taken by looks that hang, a reading goes on without them.
	for range checksAtOnce {
		f.m.checks <- struct{}{}
	}
	began := time.Now()
	is := f.m.fileCheck()
	if is(file.Name()) || is(file.Name()) || time.Since(began) > 10*checkTime {
		t.Error("a look without a place", time.Since(began))
	}
	for range checksAtOnce {
		<-f.m.checks
	}
	if !f.m.fileCheck()(file.Name()) || f.m.fileCheck()(folder) {
		t.Error("a file is one, a folder isn't")
	}
}

// A text far back in the session file has its links too, in a page and by itself.
func TestListFilesFurtherBack(t *testing.T) {
	f := newPlayers(t)
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", f.boss.Agent).Scan(&session))
	lines := `{"type":"assistant","uuid":"00000000-0000-4000-8000-000000000001","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"See [it](a.go)."}]}}` + "\n" +
		`{"type":"mode","pad":"` + strings.Repeat("x", 2<<20) + "\"}\n" +
		`{"type":"user","uuid":"00000000-0000-4000-8000-000000000002","message":{"role":"user","content":"last"}}` + "\n"
	file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, []byte(lines), 0600))

	r, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer r.Close()
	until(t, "the conversation", func() bool { return len(r.Next().Entries) > 0 })
	page, _, err := r.Before(t.Context(), 0)
	check(t, err)
	i := slices.IndexFunc(page, func(e conv.Entry) bool { return e.Events[0].Text != nil })
	if i < 0 || len(page[i].Events[0].Text.Links) != 1 {
		t.Fatalf("no links in %+v", page)
	}
	one, err := r.Entry(t.Context(), page[i].ID)
	check(t, err)
	if len(one.Events[0].Text.Links) != 1 {
		t.Error("fetched", one.Events[0].Text.Links)
	}
}
