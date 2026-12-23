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
	if err := c.Call(t.Context(), "herdr.call", map[string]any{}, nil); err == nil {
		t.Error("answered herdr")
	}
}
