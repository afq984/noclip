package boxes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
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

	var sentFiles int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM blobs WHERE id IN (?,?) AND attached=1", a, b).Scan(&sentFiles))
	if sentFiles != 2 {
		t.Error("sent files aren't kept", sentFiles)
	}

	// The agent may change its copy. A repeat leaves it, is answered as before
	// also where no copy can be written, and also once the upload is gone.
	check(t, os.WriteFile(one, []byte("changed"), 0600))
	if data, err := os.ReadFile(filepath.Join(f.db.BlobDir(), a)); err != nil || string(data) != "first" {
		t.Error("the blob is the copy", string(data), err)
	}
	if s := say(q); s.Reason != "" {
		t.Error("a repeat", s)
	}
	if data, err := os.ReadFile(one); err != nil || string(data) != "changed" {
		t.Error("a repeat wrote over the agent's copy", string(data), err)
	}
	check(t, os.Remove(one))
	check(t, os.Mkdir(one, 0700))
	if s := say(q); s.Reason != "" {
		t.Error("a repeat", s)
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
	known := map[string]promptRecord{}
	f.m.markAgents(viewKey{box: launch.HostID, agent: who.Agent}, entries, known)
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
	// Each reader's files are its own: the hub writes an address into them that
	// is one device's, so neither another reader nor what a reader has read
	// from the records may hold the same ones.
	phone, desk := map[string]promptRecord{}, map[string]promptRecord{}
	var three []*transcript.UserMsg
	for i, records := range []map[string]promptRecord{phone, desk, phone} {
		u := f.shown(t, who)[1]
		if i == 2 { // the phone's reader goes by what it read before
			_, err = f.db.DB.Exec("ALTER TABLE send_files RENAME TO send_files_away")
			check(t, err)
		}
		f.m.markAgents(viewKey{box: launch.HostID, agent: who.Agent}, []conv.Entry{{Events: []transcript.Event{{Kind: "user", User: u}}}}, records)
		three = append(three, u)
	}
	if len(three[2].Files) != 2 || three[2].Text != "look at this" || three[2].From != nil {
		t.Fatalf("with the records unread: %q %v %v", three[2].Text, three[2].Files, three[2].From)
	}
	three[0].Files[0].URL = "the phone's"
	if three[1].Files[0].URL != "" || three[2].Files[0].URL != "" || phone[three[0].Sends[0]].files[0].URL != "" {
		t.Error("one reader's address shows elsewhere")
	}

	// The files still can't be read: what was known of them stays.
	again := f.shown(t, who)
	f.m.markAgents(viewKey{box: launch.HostID, agent: who.Agent}, []conv.Entry{{Events: []transcript.Event{{Kind: "user", User: again[1]}}}}, known)
	if again[1].Text != "look at this" || len(again[1].Files) != 2 || again[1].From != nil {
		t.Errorf("with the records unread: %q %v %v", again[1].Text, again[1].Files, again[1].From)
	}
	_, err = f.db.DB.Exec("ALTER TABLE send_files_away RENAME TO send_files")
	check(t, err)

	// A file's name can be the note's first line.
	named := "see\n\n" + attachedNote + "\n> /c/blb_a/" + attachedNote
	if got := withoutNote(named); got != "see" {
		t.Errorf("cut at a file's name: %q", got)
	}

	RemoveAttached(copies, []string{big, "..", ""})
	if _, err := os.Stat(filepath.Join(copies, big)); err == nil {
		t.Error("the copy of a swept upload is left")
	}
	if _, err := os.Stat(two); err != nil {
		t.Error("a sent copy is gone", err)
	}
}

// A message far back in the session file has its files too, in a page and by
// itself.
func TestFilesFurtherBack(t *testing.T) {
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	until(t, "a message saved", func() bool {
		_, err := f.m.Send(t.Context(), Send{Device: "dev_phone", RID: randomRID(), Box: launch.HostID, Agent: f.boss.Agent, Kind: "text",
			Run: f.boss.Run, Text: "look at this", Blocks: blocksOf(f.upload(t, "dev_phone", "notes.md", "x"))}, 1<<10, 8)
		return err == nil
	})
	f.heard(t, f.boss, attachedNote)
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", f.boss.Agent).Scan(&session))
	lines, err := os.ReadFile(filepath.Join(f.said, "heard-"+session))
	check(t, err)
	lines = append(lines, `{"type":"mode","pad":"`+strings.Repeat("x", 2<<20)+"\"}\n"...)
	lines = append(lines, `{"type":"user","uuid":"00000000-0000-4000-8000-000000000001","message":{"role":"user","content":"last"}}`+"\n"...)
	file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, lines, 0600))

	r, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer r.Close()
	until(t, "the conversation", func() bool { return len(r.Next().Entries) > 0 })
	page, _, err := r.Before(t.Context(), 0)
	check(t, err)
	i := slices.IndexFunc(page, func(e conv.Entry) bool { return len(e.Events[0].User.Files) > 0 })
	if i < 0 {
		t.Fatalf("no files in %+v", page)
	}
	one, err := r.Entry(t.Context(), page[i].ID)
	check(t, err)
	for _, e := range []conv.Entry{page[i], one} {
		if u := e.Events[0].User; u.Text != "look at this" || len(u.Files) != 1 || u.Files[0].Name != "notes.md" {
			t.Errorf("%q %+v", u.Text, u.Files)
		}
	}
}

// A stored upload that lost its end makes no copy for an agent.
func TestCopyShortUpload(t *testing.T) {
	f := newPlayers(t)
	copies := t.TempDir()
	a := Attachments{f.db.BlobDir(), copies, blob.DefaultLimits()}
	id := f.upload(t, "dev_phone", "a.png", "whole")
	check(t, os.Truncate(filepath.Join(a.Blobs, id), 3))
	if err := copyFile(filepath.Join(a.Blobs, id), filepath.Join(copies, id, "a.png"), 5); err == nil {
		t.Error("a short copy was taken")
	}
	if left, err := os.ReadDir(filepath.Join(copies, id)); err != nil || len(left) != 0 {
		t.Error(left, err)
	}
}

// A hub that takes no files will refuse a message with them.
func TestSendFilesNotTaken(t *testing.T) {
	f := newPlayers(t)
	id := f.upload(t, "dev_phone", "a.png", "x")
	refused := func(box string, who StartedAgent) {
		t.Helper()
		q := Send{Device: "dev_phone", RID: randomRID(), Box: box, Agent: who.Agent, Kind: "text", Run: who.Run, Text: "see", Blocks: blocksOf(id)}
		until(t, "a refusal", func() bool {
			s, err := f.m.Send(t.Context(), q, 1<<10, 8)
			if err == nil && s.Reason != "not_supported" {
				t.Fatal(box, s)
			}
			return err == nil
		})
	}
	refused(launch.HostID, f.boss)
	refused(f.made, f.owner(t, f.made, "boxed"))
}

// Run the real socket and box program, with a stand-in for the harness. Its
// home here is a test folder, separate from the hub's copies.
func TestFilesIntoBox(t *testing.T) {
	f := newPlayers(t)
	ctx := t.Context()
	files := Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()}
	f.m.TakeFiles(files)
	f.settle(t, f.made)
	f.mu.Lock()
	b := f.last[f.made]
	f.mu.Unlock()
	if !b.FilesIn {
		t.Fatal(b)
	}
	const device = "dev_phone"
	one := f.upload(t, device, "first.log", "first")
	two := f.upload(t, device, "photo.png", "second")
	path := func(id, name string) string { return filepath.Join(f.s.Home, ".noclip-attached", id, name) }
	// Simulate losing the hub between publishing the copy and recording the start.
	if _, reason, err := files.give(ctx, f.opened(t, f.made), []transcript.File{{Blob: one, Name: "first.log", Bytes: 5}}); err != nil || reason != "" {
		t.Fatal(reason, err)
	}
	check(t, os.WriteFile(path(one, "first.log"), []byte("edits"), 0600))
	restart := func() {
		f.hub(t)
		f.m.TakeFiles(files)
		f.opened(t, f.made)
	}
	restart()
	q := AgentStart{Device: device, Key: "with-files", Box: f.made, Harness: "claude", Folder: "/tmp",
		Message: StartMessage{RID: randomRID(), Blocks: string(blocksOf(one))}}
	made, err := f.m.StartAgent(ctx, f.s, q)
	check(t, err)
	if got := f.heard(t, made, one); got != attachedNote+"\n> "+path(one, "first.log") {
		t.Fatal(got)
	}
	again, err := os.ReadFile(path(one, "first.log"))
	if err != nil || string(again) != "first" {
		t.Fatal(string(again), err)
	}
	f.up(t, f.made, made.Agent)
	s := Send{Box: f.made, Device: device, Agent: made.Agent, Run: made.Run, RID: randomRID(), Kind: "text", Blocks: blocksOf(two)}
	send := func(q Send, reason string) {
		t.Helper()
		until(t, "save send", func() bool {
			state, err := f.m.Send(ctx, q, 1024, 8)
			if _, retry := SendCode(err); err != nil && retry {
				return false
			}
			check(t, err)
			if state.Reason != reason {
				t.Fatal(state)
			}
			return true
		})
	}
	bad := s
	bad.RID = randomRID()
	bad.Blocks = blocksOf(two, f.upload(t, "another", "private.txt", "no"))
	send(bad, "file_gone")
	if _, err := os.Stat(path(two, "photo.png")); !os.IsNotExist(err) {
		t.Fatal("copied before checking all uploads", err)
	}
	bad.RID = randomRID()
	gone := f.upload(t, device, "removed.txt", "gone")
	check(t, os.Remove(filepath.Join(f.db.BlobDir(), gone)))
	bad.Blocks = blocksOf(gone)
	send(bad, "file_gone")
	bad.RID = randomRID()
	bad.Blocks = blocksOf(two)
	check(t, os.Symlink(t.TempDir(), filepath.Dir(path(two, "photo.png"))))
	send(bad, "copy_failed")
	check(t, os.Remove(filepath.Dir(path(two, "photo.png"))))
	send(bad, "copy_failed")
	send(s, "")
	restart()
	if got := f.heard(t, made, two); got != attachedNote+"\n> "+path(two, "photo.png") {
		t.Fatal(got)
	}
	check(t, os.WriteFile(path(two, "photo.png"), []byte("changed"), 0600))
	send(s, "")
	if a, err := f.m.StartAgent(ctx, f.s, q); err != nil || a != made {
		t.Fatal(a, err)
	}
	for name, want := range map[string]string{path(two, "photo.png"): "changed", filepath.Join(files.Blobs, two): "second"} {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Error(name, string(data), err)
		}
	}
	if n := len(f.shown(t, made)); n != 2 || count(t, f.db, "send_files") != 2 {
		t.Fatal("messages", n)
	}
	if copies, err := os.ReadDir(files.Copies); err != nil || len(copies) != 0 {
		t.Fatal(copies, err)
	}
	s.RID = randomRID()
	send(s, "")
	if data, err := os.ReadFile(path(two, "photo.png")); err != nil || string(data) != "second" {
		t.Fatal(string(data), err)
	}
}

func TestPruneOwnedUploads(t *testing.T) {
	f := newPlayers(t)
	ctx := t.Context()
	id := f.upload(t, "dev_phone", "one.txt", "one")
	f.exec(t, "UPDATE blobs SET attached=1 WHERE id=?", id)
	checkFile := func() {
		t.Helper()
		var state string
		check(t, f.db.DB.QueryRow("SELECT state FROM blobs WHERE id=?", id).Scan(&state))
		data, err := os.ReadFile(filepath.Join(f.db.BlobDir(), id))
		if state != "ready" || string(data) != "one" || err != nil {
			t.Fatal(id, state, string(data), err)
		}
	}
	// A start only finishes interrupted unlinks.
	check(t, PruneUploads(ctx, f.db))
	checkFile()
	// The box can go, but another owner still needs the same bytes.
	f.exec(t, "CREATE TABLE other_files(blob TEXT NOT NULL REFERENCES blobs(id))")
	f.exec(t, "INSERT INTO other_files VALUES(?)", id)
	f.exec(t, "INSERT INTO send_files VALUES(?,'dev_phone',?,0,?,'n','m',3,0,0)", f.made, id, id)
	check(t, f.pruneUploads(ctx, f.made))
	checkFile()
	// A different refusal to delete must abort the transaction before any unlink.
	f.exec(t, "DELETE FROM other_files")
	f.exec(t, "CREATE TRIGGER refuse BEFORE DELETE ON blobs BEGIN SELECT RAISE(ABORT, 'refused'); END")
	if err := f.pruneUploads(ctx, f.made); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("expected delete failure, got %v", err)
	}
	checkFile()
}

func TestDeleteBoxUploads(t *testing.T) {
	f := newPlayers(t)
	ctx := t.Context()
	only, shared, draft := f.upload(t, "dev_phone", "one.txt", "1"), f.upload(t, "dev_phone", "two.txt", "2"), f.upload(t, "dev_phone", "three.txt", "3")
	for _, b := range []string{f.made, "other"} {
		for _, id := range []string{only, shared} {
			if b == "other" && id == only {
				continue
			}
			f.exec(t, "INSERT INTO send_files VALUES(?,'dev_phone',?,0,?,'n','m',1,0,0)", b, id, id)
			f.exec(t, "UPDATE blobs SET attached=1 WHERE id=?", id)
		}
	}
	check(t, f.pruneUploads(ctx, f.made))
	verify := func(id string, want bool) {
		t.Helper()
		var present bool
		check(t, f.db.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM blobs WHERE id=?)", id).Scan(&present))
		_, err := os.Stat(filepath.Join(f.db.BlobDir(), id))
		if present != want || want && err != nil || !want && !os.IsNotExist(err) {
			t.Fatal(id, present, err)
		}
	}
	verify(only, false)
	verify(shared, true)
	verify(draft, true)
	// A kill after marking leaves both the file and the box's record.
	f.exec(t, "DELETE FROM send_files WHERE box=?", f.made)
	f.exec(t, "UPDATE blobs SET state='deleted' WHERE id=?", shared)
	check(t, PruneUploads(ctx, f.db))
	verify(shared, false)
	verify(draft, true)
}

// Stop must interrupt even a box that doesn't read its socket. While the
// copy waits, there is no durable send and other store calls still work.
func TestStopWhileGivingFiles(t *testing.T) {
	f := newPlayers(t)
	ctx := t.Context()
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	a := f.owner(t, f.made, "boxed")
	id := f.upload(t, "dev_phone", "test.log", "test")
	q := Send{Box: f.made, Device: "dev_phone", Agent: a.Agent, Run: a.Run, RID: randomRID(), Kind: "text", Blocks: blocksOf(id)}
	f.mu.Lock()
	box := f.units[f.made].Process
	f.mu.Unlock()
	check(t, box.Signal(syscall.SIGSTOP))
	defer box.Signal(syscall.SIGCONT)
	done := make(chan error, 1)
	go func() { _, err := f.m.Send(ctx, q, 1024, 8); done <- err }()
	until(t, "a copy waiting", func() bool {
		slots := &f.m.uploads
		slots.pool.mu.Lock()
		defer slots.pool.mu.Unlock()
		return slices.ContainsFunc(slots.used[:], func(s fileSlot) bool { return s.box == q.Box })
	})
	unsaved := func() {
		if _, ok, err := ReadSend(ctx, f.db, q.Device, q.RID); err != nil || ok {
			t.Fatal(ok, err)
		}
	}
	unsaved()
	start := time.Now()
	check(t, f.m.SetRunning(ctx, q.Box, f.s, false))
	if err := <-done; err == nil || time.Since(start) > 5*time.Second {
		t.Fatal("stop didn't interrupt copy", err)
	}
	unsaved()
}

// A short input is a successful head, but not a successful publication.
// Check the temporary name is gone and the old copy survives.
func TestPublishFile(t *testing.T) {
	home := t.TempDir()
	const name = "it's $(echo wrong) *.txt"
	dir := filepath.Join(home, attachedDir, "id")
	for _, data := range []string{"first", "cut"} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", publishFile, "copy", attachedDir, "id", name, "5")
		cmd.Dir = home
		cmd.Stdin = strings.NewReader(data)
		out, err := cmd.Output()
		if data == "first" {
			if err != nil || string(out) != "ok\n" {
				t.Fatal(string(out), err)
			}
		} else if err == nil || string(out) != "short attachment\n" {
			t.Fatal(string(out), err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != name {
			t.Fatal(entries, err)
		}
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != "first" {
			t.Fatal(string(got), err)
		}
	}
}

// Hold the first read open until the call is cancelled. A slow disk can
// delay that copy but must never start the next one after cancellation.
func TestHostCopyCancelled(t *testing.T) {
	a := Attachments{t.TempDir(), t.TempDir(), blob.DefaultLimits()}
	r := &router{local: localRecords{id: launch.HostID}}
	files := []transcript.File{{Blob: "one", Name: "a", Bytes: 1}, {Blob: "two", Name: "b", Bytes: 1}}
	pipe := filepath.Join(a.Blobs, "one")
	check(t, syscall.Mkfifo(pipe, 0600))
	check(t, os.WriteFile(filepath.Join(a.Blobs, "two"), []byte("b"), 0600))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, _, err := a.give(ctx, r, files); done <- err }()
	w, err := os.OpenFile(pipe, os.O_WRONLY, 0)
	check(t, err)
	cancel()
	_, err = w.WriteString("a")
	check(t, err)
	check(t, w.Close())
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.path(files[1])); !os.IsNotExist(err) {
		t.Fatal("second copy started", err)
	}
}

func TestBoxCopyDeadline(t *testing.T) {
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	a := f.owner(t, f.made, "boxed")
	id := f.upload(t, "dev_phone", "test.log", "test")
	q := Send{Box: f.made, Device: "dev_phone", Agent: a.Agent, Run: a.Run, RID: randomRID(), Kind: "text", Blocks: blocksOf(id)}
	f.mu.Lock()
	box := f.units[f.made].Process
	f.mu.Unlock()
	check(t, box.Signal(syscall.SIGSTOP))
	defer box.Signal(syscall.SIGCONT)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	state, err := f.m.Send(ctx, q, 1024, 8)
	if err != nil || state.Reason != "copy_timeout" || state.Outcome != "refused" {
		t.Fatal(state, err)
	}
	check(t, box.Signal(syscall.SIGCONT))
	again, err := f.m.Send(t.Context(), q, 1024, 8)
	if err != nil || again.Reason != state.Reason || count(t, f.db, "send_files") != 0 {
		t.Fatal(again, err)
	}
}

func TestFilesWithoutAttach(t *testing.T) {
	r := &router{local: localRecords{id: "b-old"}, client: client.New("", "")}
	files := []transcript.File{{Blob: "one", Name: "a", Bytes: 1}}
	if copies, reason, err := (Attachments{}).give(t.Context(), r, files); copies != nil || err != nil || reason != "old_box" {
		t.Fatal(copies, reason, err)
	}
}

// dash does not run an EXIT trap on an unhandled TERM. Hold head in
// the middle of a copy and interrupt the shell before it can publish.
func TestPublishFileTerm(t *testing.T) {
	home := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", publishFile, "copy", attachedDir, "blb_aaaaaaaaaaaaaaaa", "a", "5")
	cmd.Dir = home
	in, err := cmd.StdinPipe()
	check(t, err)
	defer in.Close()
	check(t, cmd.Start())
	dir := filepath.Join(home, attachedDir, "blb_aaaaaaaaaaaaaaaa")
	until(t, "temporary file", func() bool {
		files, err := os.ReadDir(dir)
		return err == nil && len(files) == 1
	})
	publishAnother(t, home)
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("active temporary file removed", files, err)
	}
	check(t, cmd.Process.Signal(syscall.SIGTERM))
	check(t, in.Close())
	if err := cmd.Wait(); err == nil {
		t.Error("success on TERM")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func publishAnother(t *testing.T, home string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", publishFile, "copy", attachedDir, "blb_bbbbbbbbbbbbbbbb", "next", "1")
	cmd.Dir = home
	cmd.Stdin = strings.NewReader("x")
	if out, err := cmd.Output(); err != nil || string(out) != "ok\n" {
		t.Fatal(string(out), err)
	}
}

func TestPublishFileLeftover(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, attachedDir)
	dir := filepath.Join(root, "blb_aaaaaaaaaaaaaaaa")
	check(t, os.MkdirAll(dir, 0700))
	outside := t.TempDir()
	check(t, os.Symlink(outside, filepath.Join(root, "blb_cccccccccccccccc")))
	stale := filepath.Join(dir, ".part-leftover")
	keep := []string{filepath.Join(dir, "notes.md"), filepath.Join(outside, ".part-other")}
	for _, p := range append(keep, stale) {
		check(t, os.WriteFile(p, []byte("x"), 0600))
	}
	publishAnother(t, home)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("leftover", err)
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBoxCopyBusy(t *testing.T) {
	r := &router{ctx: t.Context(), local: localRecords{id: "b-busy"}}
	reason, err := copyFailure(t.Context(), r, nil, &client.ReplyError{Op: "attach", Message: wire.AttachBusy})
	if code, retry := SendCode(err); reason != "" || !retry || code != "box_unavailable" {
		t.Fatal(reason, err, code, retry)
	}
}
