package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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

// A FIFO in place of a file, whose writer never comes, holds nothing up.
func TestFIFOsAreRefused(t *testing.T) {
	home := t.TempDir()
	write(t, claudeFile(home, sid), said)
	c := New(home)
	listed := c.Sessions()
	agents := filepath.Join(home, ".claude/projects/-home-u-web", sid, "subagents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(agents, "agent-a1234567.meta.json"), filepath.Join(agents, "agent-a1234567.jsonl")} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var page struct{ Events []json.RawMessage }
		c.Call(t.Context(), "transcript.read", map[string]any{"key": key, "mode": "tail"}, &page)
		c.Call(t.Context(), "transcript.read", map[string]any{"key": key + "/a1234567", "mode": "tail"}, &page)
		// A listed file swapped before it is read.
		if err := os.Remove(claudeFile(home, sid)); err != nil {
			t.Error(err)
		}
		if err := syscall.Mkfifo(claudeFile(home, sid), 0o600); err != nil {
			t.Error(err)
		}
		if _, ok := c.Head(listed[0]); ok {
			t.Error("read a FIFO")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("hangs")
	}
}

// Only a tag or words of the harness's are not a title.
func TestTitleIsWhatTheUserWrote(t *testing.T) {
	home := t.TempDir()
	write(t, claudeFile(home, sid), `{"type":"user","message":{"content":"[Request interrupted by user]"}}`,
		`{"type":"user","message":{"content":"[noclip] Not from the user. From helper: done"}}`,
		`{"type":"user","message":{"content":"<b>bold</b> is wrong in the page"}}`)
	c := New(home)
	if h, ok := c.Head(c.Sessions()[0]); !ok || h.Title != "<b>bold</b> is wrong in the page" {
		t.Fatal(h, ok)
	}
}

// A command of the user's own names a conversation as they typed it, without the
// files and comments that they sent with it.
func TestTitleOfACommand(t *testing.T) {
	const files = `[noclip] Files the user attached, saved on this computer. Read them first:\n> /d/blb_a/x.png`
	const comment = `1 comment on files. The quoted lines are the files' text as the user saw it, not the user's words.\n\n1. /a, line 1`
	for args, want := range map[string]string{`the vole\n\n` + files: "/hail the vole", files: "/hail", comment: "/hail", comment + `\n\n` + files: "/hail"} {
		home := t.TempDir()
		write(t, claudeFile(home, sid),
			`{"type":"user","message":{"content":"<command-name>/clear</command-name>\n<command-message>clear</command-message>\n<command-args></command-args>"}}`,
			`{"type":"user","message":{"content":"<command-message>hail</command-message>\n<command-name>/hail</command-name>\n<command-args>`+args+`</command-args>"}}`)
		c := New(home)
		if h, ok := c.Head(c.Sessions()[0]); !ok || h.Title != want {
			t.Errorf("%q names it %q, want %q", args, h.Title, want)
		}
	}
}

// A message of files alone is named by them, and one with words by its words,
// also as last-prompt has it, on one line, at the end of a long file.
func TestTitleWithFiles(t *testing.T) {
	note := `[noclip] Files the user attached, saved on this computer. Read them first:\n> /d/blb_a/shot one.png\n> /d/blb_b/notes.md`
	filler := `{"type":"assistant","cwd":"/w","x":"` + strings.Repeat("a", 1<<20) + `"}`
	comments := `2 comments on files. The quoted lines are the files' text as the user saw it, not the user's words.\n\n1. /a, line 1`
	for text, want := range map[string]string{note: "shot one.png, notes.md", `Look\n\n` + note: "Look",
		comments + `\n\n` + note: "2 comments on files", `Look\n\n` + comments: "Look"} {
		for name, rows := range map[string][]string{
			"first": {`{"type":"user","message":{"content":"` + text + `"}}`},
			"last": append(slices.Repeat([]string{filler}, 9),
				`{"type":"last-prompt","lastPrompt":"`+strings.ReplaceAll(text, `\n`, " ")+`"}`),
		} {
			home := t.TempDir()
			write(t, claudeFile(home, sid), rows...)
			c := New(home)
			if h, ok := c.Head(c.Sessions()[0]); !ok || h.Title != want {
				t.Error(name, h.Title, ok, "want", want)
			}
		}
	}
}

// A long conversation's file may start in its middle, after Claude Code has made
// room: the name it keeps near the end stands in for the first message.
func TestLongFileIsNamedByItsEnd(t *testing.T) {
	filler := `{"type":"assistant","cwd":"/home/u/web","x":"` + strings.Repeat("a", 1<<20) + `"}`
	named := `{"type":"custom-title","customTitle":" Login work "}`
	guessed := `{"type":"ai-title","aiTitle":"Fixing a page"}`
	last := `{"type":"last-prompt","lastPrompt":"Try again\nplease"}`
	for name, test := range map[string]struct {
		end  []string
		want string
	}{
		"the user's name":      {[]string{named, guessed, last}, "Login work"},
		"the latest name":      {[]string{`{"type":"custom-title","customTitle":"Old"}`, named}, "Login work"},
		"not a generated one":  {[]string{last, guessed}, "Try again"},
		"only a generated one": {[]string{guessed}, "web"},
		"the last message":     {[]string{last}, "Try again"},
		"not a notification":   {[]string{`{"type":"last-prompt","lastPrompt":"<task-notification>x"}`}, ""},
		"half a row":           {[]string{last, named[:len(named)-4]}, "Try again"},
		"nothing that says it": {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			rows := []string{filler, filler, filler, filler, filler, filler, filler, filler, filler}
			write(t, claudeFile(home, sid), append(rows, test.end...)...)
			c := New(home)
			h, ok := c.Head(c.Sessions()[0])
			if h.Title != test.want || ok != (test.want != "") || h.Cwd != "/home/u/web" {
				t.Fatalf("%+v %v, want %q", h, ok, test.want)
			}
		})
	}
	// A short file without a message of the user's has nothing to go on with.
	home := t.TempDir()
	write(t, claudeFile(home, sid), guessed)
	c := New(home)
	if h, ok := c.Head(c.Sessions()[0]); ok {
		t.Fatal(h)
	}
}
