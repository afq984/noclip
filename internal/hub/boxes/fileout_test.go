package boxes

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/coordapi"
)

type memoryFile struct {
	data    []byte
	unknown bool
	calls   int
	change  func(*wire.FileChunk, int)
}

func (f *memoryFile) read(_ context.Context, path string, offset int64, count int) (*wire.FileChunk, string) {
	f.calls++
	if f.calls > 150 {
		panic("unbounded read")
	}
	end := min(int64(len(f.data)), offset+int64(count))
	c := &wire.FileChunk{Size: int64(len(f.data)), Offset: offset, Data: bytes.Clone(f.data[offset:end]), EOF: end == int64(len(f.data)), Inode: 1, Device: 2, ModifiedNS: 2345678}
	if f.unknown {
		c.Size = 0
		c.EOF = len(c.Data) < count
	}
	if f.change != nil {
		f.change(c, f.calls)
	}
	return c, ""
}

func (f *memoryFile) get(t *testing.T, q FileRequest) FileResult {
	s := fileSession{read: f.read, instance: "not/in/address"}
	return s.fetch(t.Context(), t.Context(), q)
}

func TestFileOutBounds(t *testing.T) {
	const max = coordapi.FilePreviewLimit
	for _, n := range []int{0, 1, wire.MaxFileChunk, max - 1, max, max + 1} {
		for _, unknown := range []bool{false, true} {
			f := memoryFile{data: bytes.Repeat([]byte{'x'}, n), unknown: unknown}
			got := f.get(t, FileRequest{}).File
			if n <= max {
				if got.Kind != "text" || !bytes.Equal(got.Data, f.data) || got.Size != int64(n) || got.Modified != 2 {
					t.Fatal(n, unknown, got.Kind, got.Size)
				}
			} else if unknown && got.Kind != "unknown_large" || !unknown && got.Kind != "large" || got.Data != nil {
				t.Fatal(n, unknown, got.Kind)
			}
			d := f.get(t, FileRequest{Download: true})
			if n > max && unknown {
				if d.File.Error != "too_large" || d.File.Data != nil {
					t.Fatal("unbounded download")
				}
				continue
			}
			body := d.File.Data
			for len(body) < n {
				part, code := d.Next()
				if code != "" {
					t.Fatal(code)
				}
				body = append(body, part...)
			}
			if !bytes.Equal(body, f.data) {
				t.Fatal(n, unknown, len(body))
			}
		}
	}
	for path, body := range map[string]string{"/a": "a\x00b", "/b": "\xff", "/c": "<svg/>", "/d.svg": "text", "/f": "GIF89a"} {
		got := (&memoryFile{data: []byte(body)}).get(t, FileRequest{Path: path})
		if got.File.Kind != "binary" || got.File.Media != "" {
			t.Error(path, got)
		}
	}
}

func TestFileOutEndless(t *testing.T) {
	for _, download := range []bool{false, true} {
		f := memoryFile{data: make([]byte, 2<<20), unknown: true}
		got := f.get(t, FileRequest{Download: download})
		if f.calls != 11 || download && got.File.Error != "too_large" || !download && got.File.Kind != "unknown_large" {
			t.Fatal(f.calls, got.File.Error, got.File.Kind)
		}
	}
	f := memoryFile{data: make([]byte, wire.MaxFileChunk), change: func(c *wire.FileChunk, _ int) { c.Size = math.MaxInt64; c.EOF = false }}
	if got := f.get(t, FileRequest{}); got.File.Kind != "large" || f.calls != 1 {
		t.Fatal(got.File.Kind, f.calls)
	}
}

func TestFileOutRevisions(t *testing.T) {
	for name, change := range map[string]func(*wire.FileChunk){
		"device":  func(c *wire.FileChunk) { c.Device++ },
		"inode":   func(c *wire.FileChunk) { c.Inode++ },
		"rewrite": func(c *wire.FileChunk) { c.ModifiedNS++ },
		"ctime":   func(c *wire.FileChunk) { c.ChangedNS++ },
		"shorter": func(c *wire.FileChunk) { c.Size-- },
	} {
		f := memoryFile{data: make([]byte, wire.MaxFileChunk+1), change: func(c *wire.FileChunk, n int) {
			if n == 2 {
				change(c)
			}
		}}
		if got := f.get(t, FileRequest{}); got.File.Error != "changed" {
			t.Error(name, got.File.Error)
		}
		f.calls = 0
		d := f.get(t, FileRequest{Download: true})
		if data, code := d.Next(); code != "changed" || data != nil {
			t.Error(name, code)
		}
	}
}

func TestFileOutGrowingLog(t *testing.T) {
	data := bytes.Repeat([]byte("x"), wire.MaxFileChunk+20)
	f := memoryFile{data: data, change: func(c *wire.FileChunk, n int) {
		c.Size += int64(n - 1)
		c.ModifiedNS += int64(n)
		c.Grew = n >= 3
		c.EOF = false
	}}
	got := f.get(t, FileRequest{})
	if f.calls != 4 || !bytes.Equal(got.File.Data, data) || got.File.Size != int64(len(data)) {
		t.Fatal(f.calls, got.File.Kind, got.File.Error)
	}
	if strings.Contains(got.Version, "not/in/address") {
		t.Fatal(got.Version)
	}
	f.calls = 0
	d := f.get(t, FileRequest{Download: true})
	if _, code := d.Next(); code != "changed" {
		t.Fatal("download followed growth")
	}
	f.change = nil
	f.data = append(data, 'y')
	view := FileRequest{Version: got.Version}
	if again := f.get(t, view); !bytes.Equal(again.File.Data, data) {
		t.Fatal(again.File.Error)
	}
	f.data[5] = 'z'
	if again := f.get(t, view); again.File.Error != "changed" {
		t.Fatal("changed prefix")
	}
}

func TestFileOutPicture(t *testing.T) {
	for _, tt := range []struct {
		size, width, height int
		image               bool
	}{
		{pictureLimit, 10000, 5000, true}, {pictureLimit + 1, 1, 1, false}, {100, 10001, 5000, false}, {100, 0, 1, false}, {100, 30000, 30000, false},
	} {
		data := make([]byte, tt.size)
		copy(data, "GIF89a")
		binary.LittleEndian.PutUint16(data[6:], uint16(tt.width))
		binary.LittleEndian.PutUint16(data[8:], uint16(tt.height))
		f := memoryFile{data: data}
		got := f.get(t, FileRequest{})
		if (got.File.Kind == "image") != tt.image || got.File.Data != nil || f.calls > 3 {
			t.Fatal(tt, got.File.Kind, f.calls)
		}
		d := f.get(t, FileRequest{Download: true, Version: got.Version})
		if (d.File.Media == "image/gif") != tt.image || d.File.Error != "" {
			t.Fatal(tt, d.File.Error, d.File.Media)
		}
		if tt.image {
			data[8]++
			if got := f.get(t, FileRequest{Download: true, Version: got.Version}); got.File.Error != "changed" {
				t.Fatal("changed header", got.File.Error)
			}
		}
	}
}
