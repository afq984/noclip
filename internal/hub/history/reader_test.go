package history

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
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

func TestReadWithoutHerdr(t *testing.T) {
	home, ctx := t.TempDir(), t.Context()
	write(t, claudeFile(home, sid), said, more)
	c := New(home)
	var opened struct {
		Stream   *struct{ Key string }
		Liveness struct{ State, Reason string }
	}
	if err := c.Call(ctx, "transcript.open", map[string]any{"key": key}, &opened); err != nil {
		t.Fatal(err)
	}
	if opened.Stream == nil || opened.Stream.Key != key || opened.Liveness.State != "none" || opened.Liveness.Reason != "unwatched" {
		t.Fatalf("%+v", opened)
	}
	var page struct {
		Events []json.RawMessage
		Cursor json.RawMessage
	}
	if err := c.Call(ctx, "transcript.read", map[string]any{"key": key, "mode": "tail"}, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 2 {
		t.Fatal(len(page.Events))
	}
	var sum coordapi.SummariesResult
	if err := c.Call(ctx, "transcript.summaries", coordapi.SummariesParams{Keys: []string{key}}, &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Items) != 1 || sum.Items[0].FirstPrompt != "Fix the login page" {
		t.Fatalf("%+v", sum)
	}
	// It follows the file as it grows.
	w, err := c.Watch(ctx, "transcript.watch", map[string]any{"key": key, "cursor": page.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	next := func() (p struct{ Events []json.RawMessage }) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		b, err := w.Recv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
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
	file, aside := filepath.Join(folder, "agent-a1234567.jsonl"), map[string]any{"key": key + "/a1234567", "mode": "tail"}
	type page struct {
		Stream   struct{ Gen string }
		Events   []json.RawMessage
		Subagent *struct {
			Type, Desc string
			Nested     bool
		}
		Cursor         json.RawMessage
		Start          string
		FromStart      bool
		PreviousPrompt string
	}
	tail := func() (p page) {
		t.Helper()
		if err := c.Call(ctx, "transcript.open", map[string]any{"key": aside["key"]}, &struct{}{}); err != nil {
			t.Fatal(err)
		}
		if err := c.Call(ctx, "transcript.read", aside, &p); err != nil {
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
	w, err := c.Watch(ctx, "transcript.watch", map[string]any{"key": aside["key"], "cursor": first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	aSide := func(line string) string { return strings.Replace(line, "{", `{"isSidechain":true,`, 1) }
	write(t, file, aSide(said), aSide(more))
	for seen := 0; seen < 2; {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		b, err := w.Recv(ctx)
		cancel()
		var next page
		if err != nil || json.Unmarshal(b, &next) != nil {
			t.Fatal("what it wrote didn't come:", err)
		}
		if seen += len(next.Events); len(next.Events) > 0 && (next.Subagent == nil || next.Subagent.Desc != "Check the links") {
			t.Fatalf("a page opened before that was known never says it: %s", b)
		}
	}
	// A long one comes page by page, to its task.
	for range 300 {
		write(t, file, aSide(strings.Replace(more, "Done", strings.Repeat("word ", 200), 1)))
	}
	p = tail()
	if p.Subagent == nil || p.FromStart || len(p.Events) == 0 || p.PreviousPrompt != "" { // finding that reads all of it
		t.Fatalf("a long one: %+v", p)
	}
	for n := len(p.Events); !p.FromStart || n != 302; n += len(p.Events) {
		start := p.Start
		p = page{}
		if err := c.Call(ctx, "transcript.read", map[string]any{"key": aside["key"], "mode": "before", "before": start}, &p); err != nil || len(p.Events) == 0 {
			t.Fatal("no earlier page:", n, err)
		}
	}
	write(t, filepath.Join(folder, "agent-a7654321.meta.json"), `{"agentType":"Explore","toolUseId":"inner","parentAgentId":"a1234567"}`)
	aside["key"] = key + "/a7654321"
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
		var page struct{ Events []json.RawMessage }
		c.Call(t.Context(), "transcript.read", map[string]any{"key": k, "mode": "tail"}, &page)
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
	var page struct {
		Events   []json.RawMessage
		Subagent json.RawMessage
	}
	if err := c.Call(t.Context(), "transcript.read", map[string]any{"key": "claude/22222222-2222-4222-8222-222222222222/a1234567", "mode": "tail"}, &page); err != nil || len(page.Events) != 1 || page.Subagent != nil {
		t.Error("what lies beside a subagent's file was followed outside:", err, len(page.Events), string(page.Subagent))
	}
	if err := c.Call(t.Context(), "herdr.call", map[string]any{}, nil); err == nil {
		t.Error("answered herdr")
	}
}
