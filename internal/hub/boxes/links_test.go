package boxes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/history"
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
	got := strings.Join(shownLinks(linksOf(text, "/w", "/h", func(path string) bool { return there[path] }, false)), "\n")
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
	for _, l := range linksOf(text+"\n", "/w", "/h", nil, false) {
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

}

// The time for looking is one for a whole page, however many rows its texts
// are in, and ends with the request.
func TestListFilesOfAPage(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	home := t.TempDir()
	var rows strings.Builder
	rows.WriteString(`{"type":"user","cwd":"/w","message":{"content":"look"}}` + "\n")
	for i := range 100 {
		fmt.Fprintf(&rows, `{"type":"assistant","cwd":"/w","message":{"id":"m%d","content":[{"type":"text","text":"See `+"`"+`a%d.go`+"`"+` and `+"`"+`b%d.go`+"`"+`"}]}}`+"\n", i, i, i)
	}
	path := filepath.Join(home, ".claude/projects/-w", sid+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	check(t, os.WriteFile(path, []byte(rows.String()), 0600))
	m := &Manager{ctx: t.Context(), store: newFixture(t).db}
	var looked atomic.Int32
	var during atomic.Pointer[context.CancelFunc] // what a look does, if anything
	m.looks.stat = func(string) (os.FileInfo, error) {
		looked.Add(1)
		if do := during.Load(); do != nil {
			(*do)()
		}
		time.Sleep(30 * time.Millisecond)
		return nil, os.ErrNotExist
	}
	c := history.New(home)
	c.Mark(m.MarkFile)
	read := func(ctx context.Context) time.Duration {
		began := time.Now()
		var page struct{ Events []transcript.Event }
		check(t, c.Call(ctx, "transcript.read", map[string]any{"key": "claude/" + sid, "mode": "tail"}, &page))
		if len(page.Events) < 100 {
			t.Fatal("events", len(page.Events))
		}
		return time.Since(began)
	}
	// The looks are counted: the time says as much of the computer. One time for
	// the page is some 16 of them, and one for each row would be all 200.
	if took, n := read(t.Context()), looked.Load(); took < checkTime || n > 100 {
		t.Errorf("a page took %v for %d looks", took, n)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	looked.Store(0)
	during.Store(&cancel) // the request ends during the first look
	read(ctx)
	if n := looked.Load(); n != 1 {
		t.Error("a page whose request ended looked", n, "times")
	}
}

// A look on a mount that is gone never ends. It keeps one place, however often
// its path is read, and with all places so taken a reading doesn't wait.
func TestLooksThatHang(t *testing.T) {
	hang := make(chan struct{})
	m := &Manager{}
	m.looks.stat = func(path string) (os.FileInfo, error) {
		if strings.HasPrefix(path, "/dead/") {
			<-hang
		}
		return os.Stat(path)
	}
	good := filepath.Join(t.TempDir(), "good.go")
	check(t, os.WriteFile(good, nil, 0600))
	places := func() int {
		m.looks.mu.Lock()
		defer m.looks.mu.Unlock()
		return len(m.looks.under)
	}
	read := func(paths ...string) (found int, took time.Duration) {
		began := time.Now()
		is, done := m.fileCheck(t.Context())
		defer done()
		for _, path := range paths {
			if is(path).regular {
				found++
			}
		}
		return found, time.Since(began)
	}
	if found, _ := read(good, filepath.Dir(good)); found != 1 {
		t.Fatal("a file is one, a folder isn't", found)
	}
	read("/dead/0") // waits its time out
	// A reading that waits for a late look takes checkTime, each time. A busy
	// computer slows some readings, and not all eight.
	quickest := time.Hour
	for range 8 {
		_, took := read("/dead/0")
		quickest = min(quickest, took)
	}
	if quickest > checkTime/2 {
		t.Error("waited for a look that is late", quickest)
	}
	if found, _ := read(good); places() != 1 || found != 1 {
		t.Error("one dead path: places", places(), "found", found)
	}
	dead := []string{"/dead/1", "/dead/2", "/dead/3", "/dead/4", "/dead/5"}
	// One time for a reading is one more look that hangs, and so one more place.
	for i := range checksAtOnce - 1 {
		read(dead...)
		if n := places(); n > i+2 {
			t.Error("one reading took more than one place:", n)
		}
	}
	quickest = time.Hour
	for range 8 {
		found, took := read(append(dead, good)...)
		if quickest = min(quickest, took); found != 0 {
			t.Error("with all places hanging: found", found)
		}
	}
	if quickest > checkTime/2 {
		t.Error("with all places hanging, a reading waited", quickest)
	}
	if places() != checksAtOnce {
		t.Error("places", places())
	}
	close(hang)
	until(t, "the places back", func() bool { return places() == 0 })
	if found, _ := read(good); found != 1 {
		t.Error("afterwards", found)
	}
}

// A text far back in the session file has its links too, in a page and by itself.
func TestListFilesFurtherBack(t *testing.T) {
	f := newPlayers(t)
	checkLinksBack(t, f, launch.HostID, f.boss.Agent)
}
func TestBoxLinksFurtherBack(t *testing.T) {
	f := newPlayers(t)
	checkLinksBack(t, f, f.made, f.owner(t, f.made, "boxed").Agent)
}
func checkLinksBack(t *testing.T, f *players, id, agent string) {
	links := func(text *transcript.Text) []transcript.Link {
		if id == launch.HostID {
			return text.Links
		}
		if text.Links != nil {
			t.Fatal("exposed box links to old tabs")
		}
		return text.BoxLinks
	}
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", agent).Scan(&session))
	lines := `{"type":"assistant","uuid":"00000000-0000-4000-8000-000000000001","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"See [it](a.go)."}]}}` + "\n" +
		`{"type":"mode","pad":"` + strings.Repeat("x", 2<<20) + "\"}\n" +
		`{"type":"user","uuid":"00000000-0000-4000-8000-000000000002","message":{"role":"user","content":"last"}}` + "\n"
	file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, []byte(lines), 0600))

	r, err := f.m.Converse(id, agent)
	check(t, err)
	defer r.Close()
	until(t, "the conversation", func() bool { return len(r.Next().Entries) > 0 })
	page, _, err := r.Before(t.Context(), 0)
	check(t, err)
	i := slices.IndexFunc(page, func(e conv.Entry) bool { return e.Events[0].Text != nil })
	if i < 0 || len(links(page[i].Events[0].Text)) != 1 {
		t.Fatalf("no links in %+v", page)
	}
	one, err := r.Entry(t.Context(), page[i].ID)
	check(t, err)
	if len(links(one.Events[0].Text)) != 1 {
		t.Error("fetched", one.Events[0].Text.Links)
	}
}

func TestBoxLinks(t *testing.T) {
	f := newPlayers(t)
	agent := f.owner(t, f.made, "reader")
	f.m.looks.stat = func(path string) (os.FileInfo, error) { t.Error("Host stat", path); return nil, os.ErrNotExist }
	file := t.TempDir() + "/a.gif"
	check(t, os.WriteFile(file, []byte("GIF89a\x03\x00\x02\x00\x00\x00\x00"), 0600))
	name := strings.TrimPrefix(file, "/tmp/")
	text := &transcript.Text{Clip: transcript.Clip{Text: "[link](link/../a%2520#L3-L8) [H](~/a#Heading) [home](~) [local](file:///tmp/x:9) [bad](file://other/hi) [query](a?bad) [bad](%00) [bad](a:0)\n\n`" + name + ":3-8` `missing.go`\n\n![picture](" + name + ")"}, Row: 1}
	k := viewKey{f.made, agent.Agent}
	entry := conv.Entry{Events: []transcript.Event{{Kind: "text", Text: text}}}
	entry.Writing = true
	f.m.listFiles(k, []conv.Entry{entry})
	if len(text.BoxLinks) > 0 {
		t.Fatal("links in unfinished text")
	}
	entry.Writing = false
	f.m.listFiles(k, []conv.Entry{entry})
	if len(text.BoxLinks) != 6 {
		t.Fatal(shownLinks(text.BoxLinks))
	}
	a := text.BoxLinks
	if a[0].Path != "/tmp/link/../a%20" || a[0].Line != 3 || a[0].EndLine != 8 || a[1].Path != f.s.Home+"/a" || a[1].Heading != "Heading" || a[2].Path != f.s.Home || a[3].Path != "/tmp/x" || a[3].Line != 9 || a[4].Width != 3 || a[4].Height != 2 || a[4].Seen != nil || a[5].EndLine != 8 {
		t.Fatal(a)
	}
	raw, err := json.Marshal(text)
	check(t, err)
	var old struct{ Links []transcript.Link }
	check(t, json.Unmarshal(raw, &old))
	if len(old.Links) != 0 {
		t.Fatal("old app would ask Host", old)
	}
}

func TestBoxLinksNoReader(t *testing.T) {
	m := &Manager{}
	checkPath, done := m.boxFileCheck(t.Context(), "b")
	defer done()
	text := &transcript.Text{Clip: transcript.Clip{Text: "[docs](a.go) `a.go:42`\n\n![x](b.png)"}}
	linkTexts(t.Context(), checkPath, "/w", "/home", []*transcript.Text{text}, true)
	if len(text.BoxLinks) != 2 || text.Links != nil {
		t.Fatal(text)
	}
}
