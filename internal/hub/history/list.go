package history

// The list of this computer's conversations. A list costs a look at the name and
// time of every file, and a reading of the start of those that are shown.

import (
	"bufio"
	"bytes"
	"cmp"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// Session is a conversation's file, not yet read.
type Session struct {
	Key, Kind string
	At        int64 // when the file was last written
	path      string
	root      string
	size      int64
}

// Head is what the start of a conversation's file says of it.
type Head struct {
	Title, Cwd string // Title is the first thing the user wrote, or a long file's name; "" for none yet
	side       bool   // a subagent's
}

const (
	// headBytes is how far into a file its title is looked for, and headRow the
	// longest row read: a first message may carry a picture.
	headBytes = 4 << 20
	headRow   = 2 << 20
	// headsKept bounds the memory of what has been read.
	headsKept = 2048
)

type headEntry struct {
	head Head
	size int64
}

// notTheUsers matches what a program put under the user's name: a tag of the
// harnesses', Claude Code's words for an Interrupt, or Codex's heading over a
// project's instructions.
var notTheUsers = regexp.MustCompile(`^(<(command-name|command-message|command-args|local-command-stdout|local-command-stderr|local-command-caveat|` +
	`system-reminder|task-notification|environment_context|user_instructions|permissions instructions|bash-input|bash-stdout|bash-stderr|` +
	`ide_opened_file|ide_selection|hook_prompt|turn_aborted|subagent_notification|user_shell_command)[ >/]` +
	`|\[Request interrupted by user|\[noclip\] Not from the user|# AGENTS\.md instructions)`)

var commented = regexp.MustCompile(`(?:^|\n\n|  )([0-9]+ comments? on files)\. ` + regexp.QuoteMeta(transcript.CommentsNote))

// titleOf is what a title takes from a message: its words, the files' names for
// one of files alone, or nothing for what a program wrote. Claude Code's
// last-prompt has a message on one line, so noclip's note starts after two
// spaces there, not on a line of its own.
func titleOf(text string) string {
	if notTheUsers.MatchString(text) {
		return ""
	}
	// Comments on files stand under the words, over the files' note.
	if at := commented.FindStringSubmatchIndex(text); at != nil {
		if words := strings.TrimSpace(text[:at[0]]); words != "" {
			return words
		}
		return text[at[2]:at[3]]
	}
	i := strings.LastIndex(text, transcript.AttachedNote)
	if i < 0 || i > 0 && !strings.HasSuffix(text[:i], "\n\n") && !strings.HasSuffix(text[:i], "  ") {
		return text
	}
	if words := strings.TrimSpace(text[:i]); words != "" {
		return words
	}
	// Each path follows "> ". A long message can be cut in one.
	var names []string
	for _, path := range strings.Split(text[i:], "> /")[1:] {
		path = strings.TrimSpace(path)
		if strings.HasPrefix(filepath.Base(filepath.Dir(path)), "blb_") {
			names = append(names, filepath.Base(path))
		}
	}
	return strings.Join(names, ", ")
}

// Sessions is every conversation of the user's own, the latest written first. A
// subagent's file of Claude Code's lies deeper or has another kind of name, and
// isn't listed. A folder that can't be read is left out.
func (c *Computer) Sessions() []Session {
	newest := map[string]Session{}
	add := func(id string, s Session, d os.DirEntry) {
		if !d.Type().IsRegular() {
			return
		}
		info, err := d.Info()
		if err != nil {
			return
		}
		s.At, s.size = info.ModTime().UnixMilli(), info.Size()
		if old, ok := newest[id]; !ok || old.At < s.At {
			newest[id] = s
		}
	}
	root := filepath.Join(c.resolver.Home, ".claude", "projects")
	projects, _ := os.ReadDir(root)
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(root, p.Name()))
		for _, f := range files {
			if id, ok := strings.CutSuffix(f.Name(), ".jsonl"); ok && transcript.ValidSession(id) {
				add("claude/"+id, Session{Key: "claude/" + id, Kind: "claude", path: filepath.Join(root, p.Name(), f.Name()), root: root}, f)
			}
		}
	}
	root = filepath.Join(c.resolver.Home, ".codex", "sessions")
	var days func(dir string, depth int)
	days = func(dir string, depth int) {
		entries, _ := os.ReadDir(dir)
		for _, d := range entries {
			path := filepath.Join(dir, d.Name())
			if depth < 3 {
				if _, err := strconv.Atoi(d.Name()); err == nil && d.IsDir() {
					days(path, depth+1)
				}
			} else if id := codex.RolloutID(d.Name()); id != "" {
				// A rewound session has a file for each stretch: the latest stands for it.
				session, _, _ := strings.Cut(id, "_")
				add("codex/"+session, Session{Key: "codex/" + id, Kind: "codex", path: path, root: root}, d)
			}
		}
	}
	days(root, 0)
	root = filepath.Join(c.resolver.Home, agy.Folder)
	files, _ := os.ReadDir(root)
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".db")
		if !ok || !f.Type().IsRegular() {
			continue
		}
		if file, err := (agy.Stored{Home: c.resolver.Home, Session: id}).File(); err == nil {
			newest["agy/"+id] = Session{Key: "agy/" + id, Kind: "agy", At: file.At.UnixMilli(), size: file.Size, path: filepath.Join(root, f.Name()), root: root}
		}
	}
	out := make([]Session, 0, len(newest))
	for _, s := range newest {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Session) int { return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(a.Key, b.Key)) })
	return out
}

// Head reads the start of a session's file. ok is false for one that shouldn't
// be listed: it can't be read, the user has written nothing in it, or it is a
// subagent's.
func (c *Computer) Head(s Session) (Head, bool) {
	c.mu.Lock()
	e, known := c.heads[s.path]
	c.mu.Unlock()
	// A title, once there, stays as the file grows.
	if !known || s.size < e.size || e.head.Title == "" && s.size != e.size {
		read := readHead
		if s.Kind == "agy" {
			read = c.stepsHead
		}
		head, err := read(s)
		if err != nil {
			return Head{}, false
		}
		e = headEntry{head, s.size}
		c.mu.Lock()
		if c.heads == nil {
			c.heads = map[string]headEntry{}
		}
		if len(c.heads) >= headsKept {
			for k := range c.heads {
				delete(c.heads, k)
				break
			}
		}
		c.heads[s.path] = e
		c.mu.Unlock()
	}
	return e.head, e.head.Title != "" && !e.head.side
}

func readHead(s Session) (Head, error) {
	var out Head
	path, err := jsonl.Contained(s.root, s.path)
	if err != nil {
		return out, err
	}
	f, err := jsonl.OpenRegular(path)
	if err != nil {
		return out, err
	}
	defer f.Close()
	parse := claude.Parse
	if s.Kind == "codex" {
		parse = codex.Parse
	}
	r := bufio.NewReaderSize(io.LimitReader(f, headBytes), 64<<10)
	for {
		// A row with no newline is still being written, or goes past the limit.
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			if s.Kind == "claude" && s.size > headBytes {
				out.Title, err = endTitle(f, s.size, out.Cwd)
				return out, err
			}
			return out, nil
		} else if err != nil {
			return out, err
		}
		if len(line) > headRow {
			continue
		}
		v, err := transcript.Decode(bytes.TrimSpace(line))
		if err != nil {
			continue
		}
		meta := v.Get("payload")
		if v.Get("type").String() == "session_meta" && (meta.Get("source", "subagent") != nil || meta.Get("thread_source").String() == "subagent") {
			out.side = true
			return out, nil
		}
		if out.Cwd == "" {
			out.Cwd = cmp.Or(v.Get("cwd").String(), meta.Get("cwd").String())
		}
		for _, ev := range parse(v, transcript.Context{}) {
			if ev.User == nil || ev.User.Source != "prompt" {
				continue
			}
			text := titleOf(strings.TrimSpace(ev.User.Text))
			if text == "" {
				continue
			}
			out.Title = transcript.Chars(transcript.FirstLine(text), 160)
			return out, nil
		}
	}
}

// endTitle names a long Claude Code conversation whose start has no message of
// the user's, as when the file was begun anew in the middle of it. Claude Code
// writes these rows again and again as the file grows, so that the end has them.
// The name the user gave counts, else what they last wrote. A title that Claude
// Code generated (ai-title) doesn't: with only that, the folder names it.
func endTitle(f io.ReaderAt, size int64, folder string) (string, error) {
	end, err := io.ReadAll(io.NewSectionReader(f, size-headBytes, headBytes))
	if err != nil {
		return "", err
	}
	var named, last string
	var titled bool
	for line := range bytes.Lines(end) {
		// Only these rows are worth decoding; the first line may be half a row.
		if !bytes.HasPrefix(line, []byte(`{"type":"`)) || len(line) > headRow {
			continue
		}
		var at *string
		var field string
		switch kind, _, _ := bytes.Cut(line[len(`{"type":"`):], []byte{'"'}); string(kind) {
		case "custom-title":
			at, field = &named, "customTitle"
		case "ai-title":
			titled = true
			continue
		case "last-prompt":
			at, field = &last, "lastPrompt"
		default:
			continue
		}
		v, err := transcript.Decode(bytes.TrimSpace(line))
		if err != nil {
			continue
		}
		if text := titleOf(strings.TrimSpace(v.Get(field).String())); text != "" {
			*at = text
		}
	}
	name := cmp.Or(named, last)
	if name == "" && titled && folder != "" {
		name = filepath.Base(folder)
	}
	return transcript.Chars(transcript.FirstLine(name), 160), nil
}
