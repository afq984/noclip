package boxes

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// The picture of a step is read back from the session file, and an answer that
// shows a picture gets the one the agent read in the same turn.
func TestPictures(t *testing.T) {
	f := newPlayers(t)
	var session, folder string
	check(t, f.db.DB.QueryRow(`SELECT d.session,s.folder FROM box_drivers d JOIN box_starts s USING(box,job) WHERE d.agent=?`,
		f.boss.Agent).Scan(&session, &folder))
	// The one read is noise, so that its row is longer than a first read of it.
	picture := func(w, h int) []byte {
		var b bytes.Buffer
		im := image.NewGray(image.Rect(0, 0, w, h))
		rand.Read(im.Pix)
		check(t, png.Encode(&b, im))
		return b.Bytes()
	}
	read, now := picture(1800, 1200), picture(8, 4)
	shot, err := os.CreateTemp(folder, "shot-*.png")
	check(t, err)
	t.Cleanup(func() { os.Remove(shot.Name()) })
	_, err = shot.Write(now) // the file changed after the agent read it
	check(t, errors.Join(err, shot.Close()))
	name := filepath.Base(shot.Name())

	var lines []byte
	row := func(typ, role string, content any) {
		line, err := json.Marshal(map[string]any{"type": typ, "uuid": fmt.Sprintf("00000000-0000-4000-8000-%012d", len(lines)),
			"message": map[string]any{"id": fmt.Sprint("msg_", len(lines)), "role": role, "content": content}})
		check(t, err)
		lines = append(append(lines, line...), '\n')
	}
	block := func(v ...map[string]any) []map[string]any { return v }
	answer := block(map[string]any{"type": "text", "text": "Here: ![the header](" + name + ")"})
	row("user", "user", "show me")
	row("assistant", "assistant", block(map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Read",
		"input": map[string]any{"file_path": shot.Name()}}))
	row("user", "user", block(map[string]any{"type": "tool_result", "tool_use_id": "toolu_1",
		"content": block(map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png",
			"data": base64.StdEncoding.EncodeToString(read)}})}))
	row("assistant", "assistant", answer)
	row("user", "user", "again, without looking")
	row("assistant", "assistant", answer)
	file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, lines, 0600))

	r, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer r.Close()
	var images []transcript.Image
	var links []transcript.Link
	var entries []conv.Entry
	until(t, "the conversation", func() bool {
		entries = r.Next().Entries
		return len(entries) > 0
	})
	earlier, _, err := r.Before(t.Context(), 0)
	check(t, err)
	until(t, "the whole of it", func() bool {
		images, links = nil, nil
		for _, e := range append(earlier, entries...) {
			for _, event := range e.Events {
				if event.Result != nil {
					images = append(images, event.Result.Images...)
				}
				if event.Text != nil {
					links = append(links, event.Text.Links...)
				}
			}
		}
		return len(links) == 2
	})
	if len(images) != 1 || images[0].At == nil || images[0].Width != 1800 || images[0].Height != 1200 {
		t.Fatalf("the step's picture: %+v", images)
	}
	if l := links[0]; l.Width != 8 || l.Height != 4 || l.Seen == nil || l.Seen.Width != 1800 || *l.Seen.At != *images[0].At {
		t.Errorf("after a Read: %+v", l)
	}
	if l := links[1]; l.Width != 8 || l.Seen != nil {
		t.Errorf("in a turn without one: %+v", l)
	}

	at := *images[0].At
	data, media, err := f.m.SessionPicture(t.Context(), at)
	if err != nil || media != "image/png" || !bytes.Equal(data, read) {
		t.Fatal(media, len(data), err)
	}
	for what, change := range map[string]func(*transcript.ImageAt){
		"another call":      func(a *transcript.ImageAt) { a.Call = "toolu_2" },
		"another picture":   func(a *transcript.ImageAt) { a.N = 1 },
		"inside a row":      func(a *transcript.ImageAt) { a.Row++ },
		"the first row":     func(a *transcript.ImageAt) { a.Row = 0 },
		"past the end":      func(a *transcript.ImageAt) { a.Row = int64(len(lines)) + 10 },
		"another session":   func(a *transcript.ImageAt) { a.Session = "00000000-0000-4000-8000-000000000000" },
		"a path, not an ID": func(a *transcript.ImageAt) { a.Session = "../" + a.Session },
	} {
		other := at
		change(&other)
		if data, _, err := f.m.SessionPicture(t.Context(), other); err == nil || data != nil {
			t.Error(what, len(data), err)
		} else if what == "another call" && !errors.Is(err, claude.ErrNoPicture) {
			t.Error(err)
		}
	}
}
