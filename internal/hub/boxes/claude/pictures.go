package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/transcript"
)

// The pictures of tool results stay in the session file, where Claude Code put
// them: nothing is copied. A View notes where each stands.

// headBytes is how much of a picture is decoded to tell its size, and
// seenBytes how much of the file is read for the Reads of one reading's texts,
// back from the newest. A large screenshot's row has 1.3 MB.
const (
	headBytes = 256 << 10
	seenBytes = 16 << 20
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
			if media, width, height := describe(data); media != "" {
				r.Images[n].Width, r.Images[n].Height = width, height
				r.Images[n].At = &transcript.ImageAt{Row: off, Call: r.CallID, N: n}
			}
		}
	}
}

// describe tells what picture data is, in base64, from its start. media is ""
// for what isn't one that is shown.
func describe(data string) (media string, width, height int) {
	data, _, _ = strings.Cut(data, "#") // as shorten leaves it
	head := data[:min(len(data), headBytes)]
	raw, _ := base64.StdEncoding.DecodeString(head[:len(head)&^3])
	if media, _ = blob.SniffImage(raw); media != "" {
		width, height, _ = blob.Size(raw)
	}
	return media, width, height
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

// pictureTurn lets one picture be read at a time: each can take a read and a
// parse of RowBound.
var pictureTurn = make(chan struct{}, 1)

// Picture reads a picture back from where a View said it stands. read is as for
// Window.Next. It waits its turn until ctx ends.
func Picture(ctx context.Context, read func(off, n int64) (Range, error), at transcript.ImageAt) (data []byte, media string, err error) {
	if at.Row < 0 || at.N < 0 {
		return nil, "", ErrNoPicture
	}
	select {
	case pictureTurn <- struct{}{}:
		defer func() { <-pictureTurn }()
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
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
		// Without the parsing lock, which live messages wait for: pictureTurn
		// already bounds the memory.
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

// Shown is a text that shows pictures: where its row stands in the file, and
// the paths it names.
type Shown struct {
	Row   int64
	Paths []string
}

// Seen finds for each text, and each of its paths, the picture of the last Read
// of that path in the turn that the text is in, before it. It reads the file
// once for all of them, seenBytes back from the newest: a text further back
// gets none. read is as for Window.Next.
func Seen(ctx context.Context, read func(off, n int64) (Range, error), texts []Shown) ([]map[string]transcript.Image, error) {
	found := make([]map[string]transcript.Image, len(texts))
	order := make([]int, len(texts))
	newest := int64(0)
	for i, t := range texts {
		order[i], newest = i, max(newest, t.Row)
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(texts[a].Row, texts[b].Row) })
	from := max(0, newest-seenBytes-1) // the byte before tells whether a row starts there
	if newest == 0 {
		return found, nil
	}
	r, err := read(from, newest-from)
	if err != nil {
		return found, err
	}
	data, at := r.Data, from
	if from > 0 {
		skip := bytes.IndexByte(data, '\n') + 1
		if skip == 0 {
			return found, nil
		}
		data, at = data[skip:], at+int64(skip)
	}
	turn := turn{reads: map[string]string{}, seen: map[string]transcript.Image{}}
	// give gives the texts up to the row at what the turn has by then.
	give := func(at int64) {
		for ; len(order) > 0 && texts[order[0]].Row <= at; order = order[1:] {
			t := texts[order[0]]
			for _, path := range t.Paths {
				if picture, ok := turn.seen[filepath.Clean(path)]; ok && t.Row == at {
					if found[order[0]] == nil {
						found[order[0]] = map[string]transcript.Image{}
					}
					found[order[0]][path] = picture
				}
			}
		}
	}
	for ctx.Err() == nil {
		give(at)
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			break
		}
		turn.row(data[:end], at)
		data, at = data[end+1:], at+int64(end)+1
	}
	return found, ctx.Err()
}

// turn is what Seen knows of the turn it is in: the Reads by their call, and the
// picture each path last gave.
type turn struct {
	reads map[string]string
	seen  map[string]transcript.Image
}

// row takes in the row at off. One that begins a turn forgets the turn before:
// a user's that isn't a tool's result, meta or a subagent's. So does one that
// can't be read, as it may be such a row.
func (t turn) row(line []byte, off int64) {
	line = shorten(line) // parsing a screenshot's row in full takes 50 ms
	parsing.Lock()
	defer parsing.Unlock()
	var v *transcript.Value
	if values(line) <= valueBound {
		v, _ = transcript.Decode(line)
	}
	if v == nil {
		clear(t.reads)
		clear(t.seen)
		return
	}
	blocks := v.Get("message", "content").List()
	switch v.Get("type").String() {
	case "assistant":
		for _, b := range blocks {
			if b.Get("type").String() == "tool_use" && b.Get("name").String() == "Read" {
				t.reads[b.Get("id").String()] = filepath.Clean(b.Get("input", "file_path").String())
			}
		}
	case "user":
		results := false
		for _, b := range blocks {
			if b.Get("type").String() != "tool_result" {
				continue
			}
			results = true
			call := b.Get("tool_use_id").String()
			path, read := t.reads[call]
			for _, x := range b.Get("content").List() {
				if x.Get("type").String() != "image" || !read {
					continue
				}
				if media, width, height := describe(x.Get("source", "data").String()); media != "" {
					picture := transcript.ImageBlock(x)
					if _, size, cut := strings.Cut(x.Get("source", "data").String(), "#"); cut {
						picture.Bytes, _ = strconv.Atoi(size)
					}
					picture.Width, picture.Height = width, height
					picture.At = &transcript.ImageAt{Row: off, Call: call}
					t.seen[path] = picture
				}
				break
			}
		}
		meta := v.Get("isMeta").Bool() && v.Get("promptSource").String() != "system"
		if !results && !meta && !v.Get("isSidechain").Bool() {
			clear(t.reads)
			clear(t.seen)
		}
	}
}

// shorten cuts every long run of base64 in a row to its start, followed by #
// and the number of bytes that all of it stands for. A picture's size and kind
// are in its start.
func shorten(row []byte) []byte {
	const keep = 64 << 10
	if len(row) <= keep {
		return row
	}
	base64Byte := func(c byte) bool {
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '='
	}
	out, from := make([]byte, 0, len(row)/4), 0
	for i := 0; i < len(row); {
		end := i
		for end < len(row) && base64Byte(row[end]) {
			end++
		}
		if end-i > keep {
			padding := len(row[i:end]) - len(bytes.TrimRight(row[i:end], "="))
			out = append(append(out, row[from:i+keep]...), '#')
			out = strconv.AppendInt(out, int64((end-i)/4*3-padding), 10)
			from = end
		}
		i = end + 1
	}
	return append(out, row[from:]...)
}
