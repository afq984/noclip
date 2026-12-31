package boxes

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// A new host agent's first message takes files as a box.send does. A start that
// is refused saves and sends nothing, and a repeat gives the same agent.
func TestStartWithFiles(t *testing.T) {
	f := newPlayers(t)
	copies := t.TempDir()
	limits := blob.DefaultLimits()
	limits.PerMessage = 2
	f.m.TakeFiles(Attachments{f.db.BlobDir(), copies, limits})
	id := f.upload(t, "dev_phone", "notes.md", "first")
	q := AgentStart{Device: "dev_phone", Key: "files", Box: launch.HostID, Harness: "claude",
		Message: StartMessage{RID: randomRID(), Blocks: string(blocksOf(id))}}
	if !q.Message.Valid(10) {
		t.Fatal("files alone are no message")
	}
	for _, bad := range []string{`[]`, `{}`, `null`, `[{"blob":"x"}]`} {
		if (StartMessage{RID: q.Message.RID, Text: "a", Blocks: bad}).Valid(10) {
			t.Error("valid with blocks", bad)
		}
	}
	saved := func() [3]int {
		var attached int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM blobs WHERE attached=1").Scan(&attached))
		return [3]int{count(t, f.db, "box_starts"), count(t, f.db, "send_files"), attached}
	}
	before := saved()

	refused := func(change func(*AgentStart), want error) {
		t.Helper()
		bad := q
		change(&bad)
		if _, err := f.m.StartAgent(t.Context(), f.s, bad); !errors.Is(err, want) {
			t.Error(err, "not", want)
		}
		if got := saved(); got != before {
			t.Error("a refused start saved", got, before)
		}
	}
	refused(func(q *AgentStart) { q.Box = f.made; q.Message.Blocks = string(blocksOf(id, id, id)) }, Refusal("too_large"))
	gone := f.upload(t, "dev_other", "x.md", "x")
	refused(func(q *AgentStart) { q.Message.Blocks = string(blocksOf(id, gone)) }, Refusal("file_gone"))
	refused(func(q *AgentStart) { q.Message.Blocks = string(blocksOf(id, id, id)) }, Refusal("too_large"))

	made, err := f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	got := f.heard(t, made, attachedNote)
	if want := attachedNote + "\n> " + filepath.Join(copies, id, "notes.md"); got != want {
		t.Errorf("the agent got %q, want %q", got, want)
	}
	if data, err := os.ReadFile(filepath.Join(copies, id, "notes.md")); err != nil || string(data) != "first" {
		t.Error(string(data), err)
	}
	after := saved()
	if after != [3]int{before[0] + 1, 1, 1} {
		t.Error("saved", after, before)
	}
	shown := f.shown(t, made)
	f.m.markAgents(viewKey{box: launch.HostID, agent: made.Agent}, []conv.Entry{{Events: []transcript.Event{{Kind: "user", User: shown[0]}}}}, map[string]promptRecord{})
	if u := shown[0]; u.Text != "" || u.From != nil || len(u.Files) != 1 || u.Files[0].Name != "notes.md" {
		t.Errorf("the message shows as %+v", u)
	}

	// Also once the upload is gone, the same key gives the same agent.
	check(t, os.Remove(filepath.Join(f.db.BlobDir(), id)))
	again, err := f.m.StartAgent(t.Context(), f.s, q)
	if err != nil || again != made || saved() != after {
		t.Error("a repeat", again, err, saved())
	}
	other := q
	other.Message.Blocks = string(blocksOf(f.upload(t, "dev_phone", "b.md", "b")))
	if _, err := f.m.StartAgent(t.Context(), f.s, other); !errors.Is(err, ErrKeyReused) {
		t.Error("other files under the key", err)
	}
	// The message is the one a box.send of the rid would be.
	until(t, "the same message sent", func() bool {
		s, err := f.m.Send(t.Context(), Send{Device: "dev_phone", RID: q.Message.RID, Box: launch.HostID, Agent: made.Agent,
			Kind: "text", Run: made.Run, Blocks: blocksOf(id)}, 1<<10, 8)
		if code, again := SendCode(err); err != nil && !again {
			t.Fatal(code, err)
		} else if err == nil && s.Reason != "" {
			t.Fatal(s)
		}
		return err == nil
	})
	if saved() != after {
		t.Error("sent twice", saved())
	}
}

// Where the agent's program fails, the saved start's message is discarded with
// its files, and a new start takes the same upload, copied afresh.
func TestStartWithFilesFails(t *testing.T) {
	f := newPlayers(t)
	copies := t.TempDir()
	f.m.TakeFiles(Attachments{f.db.BlobDir(), copies, blob.DefaultLimits()})
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	good, err := os.ReadFile(cli)
	check(t, err)
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexit 3\n"), 0700))
	id := f.upload(t, "dev_phone", "notes.md", "first")
	q := AgentStart{Device: "dev_phone", Key: "fails", Box: launch.HostID, Harness: "claude",
		Message: StartMessage{RID: randomRID(), Text: "look", Blocks: string(blocksOf(id))}}
	made, err := f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	until(t, "the message discarded", func() bool {
		s, ok, err := ReadSend(t.Context(), f.db, q.Device, q.Message.RID)
		return err == nil && ok && s.State == "done" && s.Reason == "agent_gone"
	})
	if again, err := f.m.StartAgent(t.Context(), f.s, q); err != nil || again != made {
		t.Error("a repeat", again, err)
	}

	copied := filepath.Join(copies, id, "notes.md")
	check(t, os.WriteFile(copied, []byte("changed"), 0600))
	check(t, os.WriteFile(cli, good, 0700))
	q.Key, q.Message.RID = "anew", randomRID()
	made, err = f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	f.heard(t, made, attachedNote)
	if data, err := os.ReadFile(copied); err != nil || string(data) != "first" {
		t.Error(string(data), err)
	}
}
