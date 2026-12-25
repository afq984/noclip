package claude

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/transcript"
)

// The pictures of tool results stay in the session file, where Claude Code put
// them: nothing is copied. A View notes where each stands.

// headBytes is how much of a picture is decoded to tell its size, and
// seenBytes how far before a text a Read of its picture is looked for. A large
// screenshot's row has 1.3 MB.
const (
	headBytes = 256 << 10
	seenBytes = 8 << 20
)

// filed notes where the texts and pictures of a row at off stand.
func filed(events []transcript.Event, row *transcript.Value, off int64) {
	for _, e := range events {
		if e.Text != nil {
			e.Text.Row = off + 1
		}
		r := e.Result
		if r == nil || len(r.Images) == 0 {
			continue
		}
		for n, data := range pictures(row, r.CallID) {
			if n >= len(r.Images) {
				break
			}
			head := data[:min(len(data), headBytes)]
			raw, _ := base64.StdEncoding.DecodeString(head[:len(head)&^3])
			if media, _ := blob.SniffImage(raw); media == "" {
				continue
			}
			r.Images[n].Width, r.Images[n].Height, _ = blob.Size(raw)
			r.Images[n].At = &transcript.ImageAt{Row: off, Call: r.CallID, N: n}
		}
	}
}

// pictures is the data of the pictures in a row's result of call, in order.
func pictures(row *transcript.Value, call string) (data []string) {
	for _, b := range row.Get("message", "content").List() {
		if b.Get("type").String() == "tool_result" && b.Get("tool_use_id").String() == call {
			for _, x := range b.Get("content").List() {
				if x.Get("type").String() == "image" {
					data = append(data, x.Get("source", "data").String())
				}
			}
		}
	}
	return data
}

// ErrNoPicture reports that the file has no such picture at that place.
var ErrNoPicture = errors.New("claude: no such picture")

// Picture reads a picture back from where a View said it stands. read is as for
// Window.Next.
func Picture(read func(off, n int64) (Range, error), at transcript.ImageAt) (data []byte, media string, err error) {
	if at.Row < 0 || at.N < 0 {
		return nil, "", ErrNoPicture
	}
	from := max(0, at.Row-1) // the byte before tells that a row starts there
	for _, n := range []int64{usualWindow * 2, RowBound + 1} {
		r, err := read(from, n)
		if err != nil {
			return nil, "", err
		}
		rest := r.Data
		if at.Row > 0 {
			if len(rest) == 0 || rest[0] != '\n' {
				return nil, "", ErrNoPicture
			}
			rest = rest[1:]
		}
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			continue
		}
		parsing.Lock()
		defer parsing.Unlock()
		if values(rest[:end]) > valueBound {
			return nil, "", ErrNoPicture
		}
		row, err := transcript.Decode(rest[:end])
		if err != nil {
			return nil, "", ErrNoPicture
		}
		if found := pictures(row, at.Call); at.N < len(found) {
			if data, err = base64.StdEncoding.DecodeString(found[at.N]); err == nil {
				if media, _ = blob.SniffImage(data); media != "" {
					return data, media, nil
				}
			}
		}
		return nil, "", ErrNoPicture
	}
	return nil, "", ErrNoPicture
}

// Seen finds, for each of paths, the picture of the last Read of it in the turn
// that the row at before is in, before that row. read is as for Window.Next.
func Seen(ctx context.Context, read func(off, n int64) (Range, error), before int64, paths []string) (map[string]transcript.Image, error) {
	off := max(0, before-seenBytes)
	r, err := read(off, before-off)
	if err != nil || len(r.Data) == 0 {
		return nil, err
	}
	w, err := parseWindow(ctx, r.Data, off, off > 0)
	if err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, p := range paths {
		wanted[filepath.Clean(p)] = true
	}
	found, results := map[string]transcript.Image{}, map[string]transcript.Image{}
	for i := len(w.Rows) - 1; i >= 0 && len(wanted) > 0; i-- {
		events := w.Rows[i].Events
		for j := len(events) - 1; j >= 0; j-- {
			switch e := events[j]; {
			case e.User != nil && e.User.Source == "prompt":
				return found, nil
			case e.Result != nil && len(e.Result.Images) > 0 && e.Result.Images[0].At != nil:
				results[e.Result.CallID] = e.Result.Images[0]
			case e.Call != nil && strings.EqualFold(e.Call.Name, "Read"):
				picture, ok := results[e.Call.CallID]
				if path := filepath.Clean(e.Call.Path); ok && wanted[path] {
					found[path] = picture
					delete(wanted, path)
				}
			}
		}
	}
	return found, nil
}
