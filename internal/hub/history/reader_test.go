package history

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

const (
	sid  = "11111111-1111-4111-8111-111111111111"
	key  = "claude/" + sid
	said = `{"type":"user","cwd":"/home/u/web","message":{"content":"Fix the login page"}}`
	more = `{"type":"assistant","message":{"content":[{"type":"text","text":"Done"}]}}`
)

func write(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func claudeFile(home, id string) string {
	return filepath.Join(home, ".claude/projects/-home-u-web", id+".jsonl")
}

func follow(t *testing.T, c *Computer, key string, cursor transcript.Cursor) func() conv.Reply {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	pages := make(chan conv.Reply)
	go func() {
		defer close(pages)
		c.Watch(ctx, key, cursor, nil, func(v any) error {
			select {
			case pages <- v.(conv.Reply):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	return func() conv.Reply {
		t.Helper()
		select {
		case page, ok := <-pages:
			if !ok {
				t.Fatal("watch ended")
			}
			return page
		case <-time.After(10 * time.Second):
			t.Fatal("no page")
			return conv.Reply{}
		}
	}
}
func TestReadLocal(t *testing.T) {
	home, ctx := t.TempDir(), t.Context()
	write(t, claudeFile(home, sid), said, more)
	c := New(home)
	opened, err := c.OpenStream(ctx, conv.OpenRequest{Key: key})
	if err != nil {
		t.Fatal(err)
	}
	if opened.Stream == nil || opened.Stream.Key != key || opened.Liveness.State != "none" || opened.Liveness.Reason != "unwatched" {
		t.Fatalf("%+v", opened)
	}
	page, err := c.Read(ctx, conv.ReadRequest{Key: key, Mode: "tail"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 2 {
		t.Fatal(len(page.Events))
	}
	sum, err := c.Summaries(ctx, []string{key})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum) != 1 || sum[0].FirstPrompt != "Fix the login page" {
		t.Fatalf("%+v", sum)
	}
	// It follows the file as it grows.
	next := follow(t, c, key, page.Cursor)
	next()
	write(t, claudeFile(home, sid), more)
	if got := next(); len(got.Events) != 1 {
		t.Fatal(len(got.Events))
	}
}

// A subagent's own conversation is there before its file is, and after it's gone, and says what
// it was started as.
func TestSubagent(t *testing.T) {
	home, ctx := t.TempDir(), t.Context()
	c := New(home)
	write(t, claudeFile(home, sid), said)
	folder := filepath.Join(filepath.Dir(claudeFile(home, sid)), sid, "subagents")
	file, aside := filepath.Join(folder, "agent-a1234567.jsonl"), key+"/a1234567"
	tail := func() conv.Reply {
		t.Helper()
		if _, err := c.OpenStream(ctx, conv.OpenRequest{Key: aside}); err != nil {
			t.Fatal(err)
		}
		p, err := c.Read(ctx, conv.ReadRequest{Key: aside, Mode: "tail"})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := tail()
	if first.Subagent != nil || first.Stream.Gen != "" || len(first.Events) != 0 {
		t.Fatalf("with no file: %+v", first)
	}
	write(t, filepath.Join(folder, "agent-a1234567.meta.json"), `{"agentType":"Explore","description":"Check the links","toolUseId":"call"}`)
	p := tail()
	if p.Subagent == nil || p.Subagent.Type != "Explore" || p.Subagent.Desc != "Check the links" || p.Subagent.Nested || p.Stream.Gen != "" {
		t.Fatalf("before its file: %+v", p)
	}
	read := follow(t, c, aside, first.Cursor)
	aSide := func(line string) string { return strings.Replace(line, "{", `{"isSidechain":true,`, 1) }
	write(t, file, aSide(said), aSide(more))
	for seen := 0; seen < 2; {
		next := read()
		if seen += len(next.Events); len(next.Events) > 0 && (next.Subagent == nil || next.Subagent.Desc != "Check the links") {
			t.Fatalf("a page opened before that was known never says it: %+v", next)
		}
	}
	// A long one comes page by page, to its task.
	for range 300 {
		write(t, file, aSide(strings.Replace(more, "Done", strings.Repeat("word ", 200), 1)))
	}
	p = tail()
	if p.Subagent == nil || p.FromStart || len(p.Events) == 0 {
		t.Fatalf("a long one: %+v", p)
	}
	for n := len(p.Events); !p.FromStart || n != 302; n += len(p.Events) {
		start := p.Start
		var err error
		p, err = c.Read(ctx, conv.ReadRequest{Key: aside, Mode: "before", Before: &start})
		if err != nil || len(p.Events) == 0 {
			t.Fatal("no earlier page:", n, err)
		}
	}
	write(t, filepath.Join(folder, "agent-a7654321.meta.json"), `{"agentType":"Explore","toolUseId":"inner","parentAgentId":"a1234567"}`)
	aside = key + "/a7654321"
	if p := tail(); p.Subagent == nil || !p.Subagent.Nested {
		t.Fatalf("a subagent's subagent: %+v", p)
	}
}

// What comes from the app is a key, and a key names no file outside the folders.
func TestOnlyKeysInTheHarnessFolders(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "secret.jsonl"), said)
	link := claudeFile(home, sid)
	write(t, claudeFile(home, "22222222-2222-4222-8222-222222222222"), said)
	if err := os.Symlink(filepath.Join(outside, "secret.jsonl"), link); err != nil {
		t.Fatal(err)
	}
	c := New(home)
	for _, k := range []string{key, "claude/../x", "/etc/passwd", "claude/" + sid + "/..", ""} {
		page, _ := c.Read(t.Context(), conv.ReadRequest{Key: k, Mode: "tail"})
		if len(page.Events) != 0 {
			t.Error(k, "was read")
		}
	}
	write(t, filepath.Join(outside, "secret.json"), `{"agentType":"secret"}`)
	aside := filepath.Join(home, ".claude/projects/-home-u-web/22222222-2222-4222-8222-222222222222/subagents")
	write(t, filepath.Join(aside, "agent-a1234567.jsonl"), said)
	if err := os.Symlink(filepath.Join(outside, "secret.json"), filepath.Join(aside, "agent-a1234567.meta.json")); err != nil {
		t.Fatal(err)
	}
	if page, err := c.Read(t.Context(), conv.ReadRequest{Key: "claude/22222222-2222-4222-8222-222222222222/a1234567", Mode: "tail"}); err != nil || len(page.Events) != 1 || page.Subagent != nil {
		t.Error("what lies beside a subagent's file was followed outside:", err, len(page.Events), page.Subagent)
	}
}
