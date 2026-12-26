package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// A page read from a session's file says who wrote each message, and has the
// user's files and comments beside their words, as the agent's own page. A long
// text fetched from it is the one that the page began.
func TestPastPages(t *testing.T) {
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	id := f.upload(t, "dev_phone", "notes.md", "x")
	comments := []transcript.Comment{{Path: "/src/serve.go", Line: 42, Lines: []string{"x"}, SeenAt: 1, Text: "why"}}
	send := func(q Send, file string) {
		t.Helper()
		q.Device, q.RID, q.Box, q.Agent, q.Kind, q.Run = "dev_phone", randomRID(), launch.HostID, f.boss.Agent, "text", f.boss.Run
		until(t, "a message saved", func() bool {
			s, err := f.m.Send(t.Context(), q, 1<<10, 8)
			return err == nil && s.Reason == ""
		})
		f.heard(t, f.boss, file)
	}
	send(Send{Text: "look", Blocks: blocksOf(id), Comments: asJSON(comments)}, "notes.md")
	task := strings.TrimSpace(strings.Repeat("<&<&<& task>\n", 1200))
	helper := f.start(t, "helper", task)
	f.heard(t, f.boss, "ended its turn: "+helper.Agent)

	session := func(agent string) (id string) {
		check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", agent).Scan(&id))
		return id
	}
	heard := func(agent string) []string {
		b, err := os.ReadFile(filepath.Join(f.said, "heard-"+session(agent)))
		check(t, err)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	write := func(name string, rows ...string) {
		path := filepath.Join(f.s.Home, ".claude/projects/-tmp", name+".jsonl")
		check(t, os.MkdirAll(filepath.Dir(path), 0700))
		check(t, os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0600))
	}
	computer := history.New(f.s.Home)
	computer.Mark(f.m.MarkFile)
	ctx := WithBlobURLs(t.Context(), func(blob string) string { return "/phone/" + blob })
	read := func(name string) (page conv.Reply) {
		t.Helper()
		check(t, computer.Call(ctx, "transcript.read", map[string]any{"key": "claude/" + name, "mode": "tail", "budget": conv.Budget{Turns: 9}}, &page))
		return page
	}
	said := func(name string) (out []string) {
		t.Helper()
		for _, e := range read(name).Events {
			who := "user"
			if from := e.User.From; from != nil {
				who = strings.Join([]string{from.Agent, from.Name, from.Event}, "/")
			}
			line := fmt.Sprintf("%v %s: %.12q", e.ID, who, e.User.Text)
			for _, file := range e.User.Files {
				line += " " + file.Name + " at " + file.URL
			}
			for _, c := range e.User.Comments {
				line += " " + c.Path + " " + c.Text
			}
			out = append(out, line)
		}
		return out
	}
	is := func(name string, want ...string) {
		t.Helper()
		if got := said(name); !slices.Equal(got, want) {
			t.Errorf("%s shows\n%q, want\n%q", name, got, want)
		}
	}

	// The user's message and noclip's notice, alone and as Claude Code joins two.
	type line struct {
		Type    string   `json:"type"`
		UUID    string   `json:"uuid"`
		Merged  []string `json:"mergedSendUuids"`
		Message struct {
			Role    string              `json:"role"`
			Content []map[string]string `json:"content"`
		} `json:"message"`
	}
	rows := heard(f.boss.Agent)
	if len(rows) != 2 {
		t.Fatalf("%q", rows)
	}
	var first, joined line
	check(t, json.Unmarshal([]byte(rows[0]), &first))
	check(t, json.Unmarshal([]byte(rows[1]), &joined))
	first.Message.Content[0]["text"] += "\n"
	joined.Merged, joined.Message.Content = []string{first.UUID}, append(first.Message.Content, joined.Message.Content...)
	both, err := json.Marshal(joined)
	check(t, err)
	write(session(f.boss.Agent), append(rows, string(both))...)
	sent, notice := `user: "look" notes.md at /phone/`+id+" /src/serve.go why", helper.Agent+`/helper/ended: "ok"`
	at, last := len(rows[0])+1, len(rows[0])+len(rows[1])+2
	is(session(f.boss.Agent), "0:0 "+sent, fmt.Sprintf("%d:0 ", at)+notice,
		fmt.Sprintf("%d:0 ", last)+sent, fmt.Sprintf("%d:1 ", last)+notice)

	// A command of the user's own, which Claude Code doesn't file as they typed it.
	command := f.upload(t, "dev_phone", "log.txt", "x")
	send(Send{Text: "/hail  all", Blocks: blocksOf(command)}, "log.txt")
	rows = heard(f.boss.Agent)
	var typed line
	check(t, json.Unmarshal([]byte(rows[len(rows)-1]), &typed))
	_, args, _ := strings.Cut(typed.Message.Content[0]["text"], "  ")
	tags, err := json.Marshal(map[string]any{"type": "user", "uuid": typed.UUID, "message": map[string]string{"role": "user", "content": "<command-message>hail</command-message>\n<command-name>/hail</command-name>\n<command-args>" + args + "</command-args>"}})
	check(t, err)
	write(session(f.boss.Agent), string(tags))
	is(session(f.boss.Agent), `0:0 user: "/hail all" log.txt at /phone/`+command)

	// Another agent's, whose JSON is too long for a page.
	write(session(helper.Agent), heard(helper.Agent)...)
	is(session(helper.Agent), "0:0 "+f.boss.Agent+`/boss/: "<&<&<& task>"`)
	long := read(session(helper.Agent)).Events[0].User
	if long.More == nil {
		t.Fatal("the text isn't cut")
	}
	text := ""
	for text != task {
		var part struct{ Text string }
		check(t, computer.Call(ctx, "transcript.fetch", map[string]any{"key": "claude/" + session(helper.Agent), "handle": long.More.Handle, "offset": len(text)}, &part))
		if part.Text == "" || !strings.HasPrefix(task, text+part.Text) {
			t.Fatalf("after %d bytes comes %.60q", len(text), part.Text)
		}
		text += part.Text
	}

	// Where the records have nothing, noclip's line is enough. A subagent hears
	// only from its agent, which can quote that line.
	const unknown = "22222222-2222-4222-8222-222222222222"
	quoting := []string{`{"type":"user","message":{"role":"user","content":"plain"}}`, `{"type":"user","message":{"role":"user","content":"[noclip] Not from"}}`}
	write(unknown, quoting...)
	is(unknown, `0:0 user: "plain"`, fmt.Sprintf(`%d:0 //: "[noclip] Not"`, len(quoting[0])+1))
	write(unknown+"/subagents/agent-a1234567", quoting[1])
	is(unknown+"/a1234567", `0:0 user: "[noclip] Not"`)
}

// A page waits for the records once, not for each of its rows, and no longer
// than its request does. Its messages then don't show as the user's.
func TestPastPageWithRecordsBusy(t *testing.T) {
	f := newPlayers(t)
	const name = "22222222-2222-4222-8222-222222222222"
	rows := []string{}
	for i := range 20 {
		rows = append(rows, fmt.Sprintf(`{"type":"user","uuid":"44444444-4444-4444-8444-%012d","message":{"role":"user","content":"hello"}}`, i))
	}
	path := filepath.Join(f.s.Home, ".claude/projects/-tmp", name+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	check(t, os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0600))
	computer := history.New(f.s.Home)
	computer.Mark(f.m.MarkFile)

	busy, free, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- f.db.Tx(context.Background(), func(*sql.Conn) error { close(busy); <-free; return nil })
	}()
	<-busy
	type result struct {
		page conv.Reply
		err  error
	}
	read := func(ctx context.Context) chan result {
		c := make(chan result, 1)
		go func() {
			var r result
			r.err = computer.Call(ctx, "transcript.read", map[string]any{"key": "claude/" + name, "mode": "tail", "budget": conv.Budget{Turns: 50}}, &r.page)
			c <- r
		}()
		return c
	}
	// The records stay busy until both have read. The request that ends is the
	// later of the two to start and the first to be done. The other waits for
	// the records once: once for each row would be far over a minute.
	once := read(t.Context())
	time.Sleep(100 * time.Millisecond)
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	within := read(short)
	release := sync.OnceFunc(func() { close(free) })
	defer release()
	get := func(what string, c chan result) result {
		select {
		case r := <-c:
			return r
		case <-time.After(time.Minute):
			t.Fatal("no page for " + what)
			return result{}
		}
	}
	first := get("a request of 0.2 s", within)
	if len(once) > 0 {
		t.Error("a request of 0.2 s waited as long as one without an end")
	}
	for _, c := range []struct {
		what string
		page result
	}{{"a request of 0.2 s", first}, {"a request without an end", get("a request without an end", once)}} {
		r := c.page
		check(t, r.err)
		if len(r.page.Events) != len(rows) {
			t.Errorf("%s: %d messages", c.what, len(r.page.Events))
		}
		for _, e := range r.page.Events {
			if e.User.From == nil {
				t.Errorf("%s shows %v as the user's", c.what, e.ID)
			}
		}
	}
	release()
	check(t, <-ended)
}
