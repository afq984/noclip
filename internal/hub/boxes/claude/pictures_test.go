package claude

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript"
)

type obj = map[string]any

func pictureData(t *testing.T, width int) string {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, 20))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func sessionRow(t *testing.T, typ string, content any, more obj) string {
	row := obj{"type": typ, "message": obj{"role": typ, "content": content}}
	for k, v := range more {
		row[k] = v
	}
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func readOf(t *testing.T, call, path string) string {
	return sessionRow(t, "assistant", []any{obj{"type": "tool_use", "id": call, "name": "Read", "input": obj{"file_path": path}}}, nil)
}

func shownTo(t *testing.T, call string, width int) string {
	return sessionRow(t, "user", []any{obj{"type": "tool_result", "tool_use_id": call, "content": []any{
		obj{"type": "image", "source": obj{"type": "base64", "media_type": "image/png", "data": pictureData(t, width)}}}}}, nil)
}

func fileOf(file string) func(off, n int64) (Range, error) {
	return func(off, n int64) (Range, error) {
		off = min(off, int64(len(file)))
		return Range{ID: "f", Size: int64(len(file)), Data: []byte(file[off:min(int64(len(file)), off+n)])}, nil
	}
}

// A text gets the picture of a Read in its own turn only, however the next one
// begins. Each text of a reading gets its own.
func TestSeenInItsTurn(t *testing.T) {
	first := sessionRow(t, "user", "show", nil) + readOf(t, "toolu_1", "/w/shot.png") + shownTo(t, "toolu_1", 30)
	for what, c := range map[string]struct {
		between string
		width   int
	}{
		"nothing":           {"", 30},
		"a meta row":        {sessionRow(t, "user", "resized", obj{"isMeta": true}), 30},
		"a later Read":      {readOf(t, "toolu_2", "/w/shot.png") + shownTo(t, "toolu_2", 50), 50},
		"another tool":      {sessionRow(t, "assistant", []any{obj{"type": "tool_use", "id": "toolu_2", "name": "Shot", "input": obj{"file_path": "/w/shot.png"}}}, nil) + shownTo(t, "toolu_2", 90), 30},
		"a prompt":          {sessionRow(t, "user", "again", nil), 0},
		"a command":         {sessionRow(t, "user", "<command-name>/again</command-name>", nil), 0},
		"a background job":  {sessionRow(t, "user", "<task-notification><task-id>a1234567</task-id></task-notification>", obj{"origin": obj{"kind": "task-notification"}}), 0},
		"another origin":    {sessionRow(t, "user", "hello", obj{"origin": obj{"kind": "channel"}}), 0},
		"a picture alone":   {sessionRow(t, "user", []any{obj{"type": "image"}}, nil), 0},
		"the hub's own row": {sessionRow(t, "user", "go on", obj{"isMeta": true, "promptSource": "system"}), 0},
		"a row unread":      {"{\n", 0},
	} {
		early := first + sessionRow(t, "assistant", "here", nil)
		file := early + c.between
		late := int64(len(file))
		file += sessionRow(t, "assistant", "now", nil)
		reads := 0
		got, err := Seen(t.Context(), func(off, n int64) (Range, error) {
			reads++
			return fileOf(file)(off, n)
		}, []Shown{
			{Row: late, Paths: []string{"/w/shot.png"}}, {Row: int64(len(first)), Paths: []string{"/w/shot.png"}}})
		if err != nil || len(got) != 2 || reads != 1 {
			t.Fatal(what, got, err, reads)
		}
		if got[0]["/w/shot.png"].Width != c.width || got[1]["/w/shot.png"].Width != 30 {
			t.Error(what, "late", got[0]["/w/shot.png"].Width, "early", got[1]["/w/shot.png"].Width)
		}
	}
}

// A picture is read from a row that begins where it's said to, one at a time.
func TestPictureReads(t *testing.T) {
	row := shownTo(t, "toolu_1", 30)
	at := transcript.ImageAt{Row: 4, Call: "toolu_1"}
	if _, _, err := Picture(t.Context(), fileOf("pad\n"+row), at); err != nil {
		t.Fatal(err)
	}
	if data, _, err := Picture(t.Context(), fileOf("pad "+row), at); !errors.Is(err, ErrNoPicture) {
		t.Error("inside a row", len(data), err)
	}

	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error)
	go func() {
		_, _, err := Picture(t.Context(), func(off, n int64) (Range, error) {
			close(entered)
			<-release
			return fileOf("pad\n"+row)(off, n)
		}, at)
		done <- err
	}()
	<-entered
	soon, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	read := false
	_, _, err := Picture(soon, func(off, n int64) (Range, error) {
		read = true
		return fileOf("pad\n"+row)(off, n)
	}, at)
	if read || !errors.Is(err, context.DeadlineExceeded) {
		t.Error("beside another", read, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// What Seen says of a large picture is what its whole row says.
func TestSeenLargePicture(t *testing.T) {
	im := image.NewGray(image.Rect(0, 0, 640, 480))
	if _, err := rand.Read(im.Pix); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	result := sessionRow(t, "user", []any{obj{"type": "tool_result", "tool_use_id": "toolu_1", "content": []any{obj{"type": "image",
		"source": obj{"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(b.Bytes())}}}}}, nil)
	before := readOf(t, "toolu_1", "/w/shot.png") + result
	if len(shorten([]byte(result))) >= len(result) {
		t.Fatal("not shortened")
	}
	got, err := Seen(t.Context(), fileOf(before+"{}\n"), []Shown{{Row: int64(len(before)), Paths: []string{"/w/shot.png"}}})
	if err != nil {
		t.Fatal(err)
	}
	if p := got[0]["/w/shot.png"]; p.Width != 640 || p.Height != 480 || p.Bytes != b.Len() || p.Media != "image/png" {
		t.Errorf("%+v, of %d bytes", p, b.Len())
	}
}
