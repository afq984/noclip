package boxes

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// upload is a finished upload of device's, as the hub's blob store keeps it.
func (f *players) upload(t *testing.T, device, name, data string) string {
	t.Helper()
	f.keys++
	id := fmt.Sprintf("blb_%016d", f.keys)
	id = strings.NewReplacer("0", "a", "1", "b", "8", "c", "9", "d").Replace(id)
	check(t, os.MkdirAll(f.db.BlobDir(), 0700))
	check(t, os.WriteFile(filepath.Join(f.db.BlobDir(), id), []byte(data), 0600))
	_, err := f.db.DB.Exec(`INSERT INTO blobs(id,state,uploader,name,media,kind,bytes,sha256,width,height,created_at)
		VALUES(?,'ready',?,?,'image/png','image',?,x'',3,4,0)`, id, device, name, len(data))
	check(t, err)
	return id
}

func blocksOf(ids ...string) json.RawMessage {
	list := []map[string]string{}
	for _, id := range ids {
		list = append(list, map[string]string{"blob": id})
	}
	b, _ := json.Marshal(list)
	return b
}

// shown is the user's messages in what an agent's stand-in heard, as a
// conversation reads them.
func (f *players) shown(t *testing.T, who StartedAgent) (said []*transcript.UserMsg) {
	t.Helper()
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", who.Agent).Scan(&session))
	heard, err := os.ReadFile(filepath.Join(f.said, "heard-"+session))
	check(t, err)
	view, end := claude.NewView(), int64(0)
	for line := range strings.Lines(string(heard)) {
		end += int64(len(line))
		view.Live(nil, claude.Live{End: end, Type: "user", Frame: []byte(line)})
	}
	for _, row := range view.Items() {
		for _, e := range row.Events {
			if e.User != nil {
				said = append(said, e.User)
			}
		}
	}
	return said
}

// A message with files reaches a host agent as one text: the user's words, and
// noclip's note with the path of a copy of each file.
func TestSendFiles(t *testing.T) {
	f := newPlayers(t)
	copies := t.TempDir()
	limits := blob.DefaultLimits()
	limits.PerMessage, limits.Message = 2, 20
	f.m.TakeFiles(Attachments{f.db.BlobDir(), copies, limits})
	who := f.boss
	send := func(words string, payload json.RawMessage) Send {
		return Send{Device: "dev_phone", RID: randomRID(), Box: launch.HostID, Agent: who.Agent, Kind: "text", Run: who.Run, Text: words, Blocks: payload}
	}
	say := func(q Send) SendState {
		t.Helper()
		var s SendState
		until(t, "a message saved", func() bool {
			var err error
			s, err = f.m.Send(t.Context(), q, 1<<10, 8)
			if code, again := SendCode(err); err != nil && !again {
				t.Fatal(code, err)
			}
			return err == nil
		})
		return s
	}

	say(send("look at this", nil))
	plain := f.heard(t, who, "look at this")
	a, b := f.upload(t, "dev_phone", "a\nb\u202e/ c.png", "first"), f.upload(t, "dev_phone", "notes.md", "second")
	q := send("look at this", blocksOf(a, b))
	if s := say(q); s.Reason != "" {
		t.Fatal(s)
	}
	one, two := filepath.Join(copies, a, "ab c.png"), filepath.Join(copies, b, "notes.md")
	got := f.heard(t, who, attachedNote)
	if want := "look at this\n\n" + attachedNote + "\n> " + one + "\n> " + two; got != want {
		t.Fatalf("the agent got %q, want %q", got, want)
	}
	for path, want := range map[string]string{one: "first", two: "second"} {
		data, err := os.ReadFile(path)
		info, _ := os.Stat(path)
		if err != nil || string(data) != want || info.Mode().Perm() != 0600 {
			t.Error(path, string(data), err)
		}
	}
	if n := count(t, f.db, "send_files"); n != 2 {
		t.Error("files recorded", n)
	}

	// The same words without and with files are two messages, also as Claude
	// Code's output is read.
	var said []string
	for _, u := range f.shown(t, who) {
		said = append(said, u.Text)
	}
	if !slices.Equal(said, []string{plain, got}) {
		t.Errorf("the conversation shows %q", said)
	}

	// The agent may change its copy, and a repeat is answered as before, also
	// once the upload is gone.
	check(t, os.WriteFile(one, []byte("changed"), 0600))
	if data, err := os.ReadFile(filepath.Join(f.db.BlobDir(), a)); err != nil || string(data) != "first" {
		t.Error("the blob is the copy", string(data), err)
	}
	_, err := f.db.DB.Exec("DELETE FROM blobs WHERE id=?", a)
	check(t, err)
	if s := say(q); s.Reason != "" || count(t, f.db, "send_files") != 2 {
		t.Error("a repeat", s)
	}

	alone := f.upload(t, "dev_phone", "alone.png", "x")
	say(send("", blocksOf(alone)))
	if got := f.heard(t, who, "alone.png"); got != attachedNote+"\n> "+filepath.Join(copies, alone, "alone.png") {
		t.Errorf("without words the agent got %q", got)
	}

	// The conversation shows the user's words, and the files in the note's
	// place. The note's tag doesn't make the message an agent's.
	quoted := f.upload(t, "dev_phone", "log.txt", "x")
	say(send("what is\n[noclip] Not this?", blocksOf(quoted)))
	f.heard(t, who, "log.txt")
	shown := f.shown(t, who)
	// One more, as Claude Code joins two that waited: each keeps its files.
	joined := &transcript.UserMsg{Source: "prompt", Sends: []string{shown[1].Sends[0], shown[0].Sends[0]},
		Parts: []transcript.Part{{Text: shown[1].Text}, {Text: shown[0].Text}}}
	entries := []conv.Entry{}
	for _, u := range append(shown, joined) {
		entries = append(entries, conv.Entry{Events: []transcript.Event{{Kind: "user", User: u}}})
	}
	f.m.markAgents(viewKey{launch.HostID, who.Agent}, entries, map[string]promptRecord{})
	var marked []string
	for _, e := range entries {
		for _, event := range e.Events {
			u, names := event.User, []string{}
			for _, file := range u.Files {
				names = append(names, file.Name)
			}
			marked = append(marked, fmt.Sprintf("%q %v %v", u.Text, names, u.From != nil))
		}
	}
	if want := []string{
		`"look at this" [] false`,
		`"look at this" [ab c.png notes.md] false`,
		`"" [alone.png] false`,
		`"what is\n[noclip] Not this?" [log.txt] false`,
		`"look at this" [ab c.png notes.md] false`,
		`"look at this" [] false`,
	}; !slices.Equal(marked, want) {
		t.Errorf("marked:\n%s", strings.Join(marked, "\n"))
	}
	if got := entries[1].Events[0].User.Files[0]; got != (transcript.File{Blob: a, Name: "ab c.png", Media: "image/png", Bytes: 5, Width: 3, Height: 4}) {
		t.Errorf("%+v", got)
	}

	theirs := f.upload(t, "dev_other", "theirs.png", "x")
	big := f.upload(t, "dev_phone", "big.png", strings.Repeat("x", 21))
	for _, c := range []struct {
		ids    []string
		reason string
	}{
		{[]string{a}, "file_gone"},
		{[]string{theirs}, "file_gone"},
		{[]string{"blb_zzzzzzzzzzzzzzzz"}, "file_gone"},
		{[]string{big}, "too_large"},
		{[]string{b, b, b}, "too_large"},
	} {
		if s := say(send("no", blocksOf(c.ids...))); s.Reason != c.reason {
			t.Error(c.ids, s.Reason, "want", c.reason)
		}
	}
	var sent int
	check(t, f.db.DB.QueryRow("SELECT attached FROM blobs WHERE id=?", big).Scan(&sent))
	if _, err := os.Stat(filepath.Join(copies, theirs)); err == nil || sent != 0 {
		t.Error("a refused message took a file", sent, err)
	}
	for _, bad := range []string{`[]`, `[{"blob":"../x"}]`, `{"blob":"` + b + `"}`} {
		if _, err := f.m.Send(t.Context(), send("no", json.RawMessage(bad)), 1<<10, 8); err != sendError("bad_request") {
			t.Error(bad, err)
		}
	}
	RemoveAttached(copies, []string{big, "..", ""})
	if _, err := os.Stat(filepath.Join(copies, big)); err == nil {
		t.Error("the copy of a swept upload is left")
	}
	if _, err := os.Stat(two); err != nil {
		t.Error("a sent copy is gone", err)
	}
}

// A hub that takes no files, and a box, refuse a message with them.
func TestSendFilesNotTaken(t *testing.T) {
	f := newPlayers(t)
	id := f.upload(t, "dev_phone", "a.png", "x")
	q := Send{Device: "dev_phone", RID: randomRID(), Box: launch.HostID, Agent: f.boss.Agent, Kind: "text", Run: f.boss.Run, Text: "see", Blocks: blocksOf(id)}
	until(t, "a refusal", func() bool {
		s, err := f.m.Send(t.Context(), q, 1<<10, 8)
		if err == nil && s.Reason != "not_supported" {
			t.Fatal(s)
		}
		return err == nil
	})
}
