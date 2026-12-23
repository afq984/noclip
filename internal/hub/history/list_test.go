package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const codexID = "33333333-3333-4333-8333-333333333333"

func codexFile(home, id string) string {
	return filepath.Join(home, ".codex/sessions/2026/12/24/rollout-2026-12-24T10-00-00-"+id+".jsonl")
}

func codexUser(text string) string {
	return `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}`
}

func TestSessionsAreThoseAPersonKnows(t *testing.T) {
	home := t.TempDir()
	id := func(n string) string { return n + "1111111-1111-4111-8111-111111111111" }
	// A command, its output and a reminder come before what the user wrote.
	write(t, claudeFile(home, id("1")),
		`{"type":"user","isMeta":true,"message":{"content":"Caveat: the messages below"}}`,
		`{"type":"user","message":{"content":"<command-name>/clear</command-name>"}}`,
		`{"type":"user","message":{"content":"<local-command-stdout>ok</local-command-stdout>"}}`,
		`{"type":"user","message":{"content":"<system-reminder>be good</system-reminder>"}}`,
		said)
	write(t, claudeFile(home, id("2")), `{"type":"user","message":{"content":"<command-name>/clear</command-name>"}}`)
	// Subagents' files.
	write(t, filepath.Join(home, ".claude/projects/-home-u-web", id("1"), "subagents", "agent-a1234567.jsonl"), said)
	write(t, filepath.Join(home, ".claude/projects/-home-u-web", "agent-a1234567.jsonl"), said)
	write(t, codexFile(home, codexID),
		`{"type":"session_meta","payload":{"cwd":"/home/u/api"}}`,
		codexUser("<environment_context>x</environment_context>"), codexUser("# AGENTS.md instructions for /home/u/api"), codexUser("Add a test"))
	write(t, codexFile(home, "44444444-4444-4444-8444-444444444444"),
		`{"type":"session_meta","payload":{"source":{"subagent":{}}}}`, codexUser("Do a part"))
	// Half a row, a file that can't be read, and one that leaves the folder.
	if err := os.WriteFile(claudeFile(home, id("5")), []byte(said[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, claudeFile(home, id("6")), said)
	if err := os.Chmod(claudeFile(home, id("6")), 0); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "x.jsonl")
	write(t, outside, said)
	if err := os.Symlink(outside, claudeFile(home, id("7"))); err != nil {
		t.Fatal(err)
	}
	c := New(home)
	got := map[string]string{}
	for _, s := range c.Sessions() {
		if h, ok := c.Head(s); ok {
			got[s.Key] = h.Title + "|" + h.Cwd
		}
	}
	want := map[string]string{"claude/" + id("1"): "Fix the login page|/home/u/web", "codex/" + codexID: "Add a test|/home/u/api"}
	if os.Getuid() == 0 {
		delete(got, "claude/"+id("6"))
	}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s is %q, want %q", k, got[k], v)
		}
	}
}

// Only the start of a file is read, and a title found stays.
func TestHeadIsBounded(t *testing.T) {
	home := t.TempDir()
	path := claudeFile(home, sid)
	write(t, path, `{"type":"assistant","x":"`+strings.Repeat("a", headBytes)+`"}`, said)
	c := New(home)
	if _, ok := c.Head(c.Sessions()[0]); ok {
		t.Fatal("read past the start")
	}
	// A first message with a picture is within it, and growth changes nothing.
	other := claudeFile(home, "22222222-2222-4222-8222-222222222222")
	write(t, other, said)
	if err := os.Chtimes(other, time.Now().Add(time.Hour), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if h, ok := c.Head(c.Sessions()[0]); !ok || h.Title != "Fix the login page" {
			t.Fatal(h, ok)
		}
		write(t, other, strings.Replace(said, "login", "other", 1))
	}
}
