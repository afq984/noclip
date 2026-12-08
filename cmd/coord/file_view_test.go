package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/coordapi"
)

type fillingReader struct{ count int }

func (r *fillingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	r.count += len(p)
	return len(p), nil
}

func TestFilePreviewBoundsAndFormats(t *testing.T) {
	grows := &fillingReader{}
	if kind, _, data, err := filePreview(grows, "/fixtures/growing.txt"); kind != "large" || data != nil || err != nil ||
		grows.count != coordapi.FilePreviewLimit+1 {
		t.Fatalf("unbounded preview: %s, %d bytes consumed, %v", kind, grows.count, err)
	}
	for _, sample := range []struct {
		name  string
		data  string
		kind  string
		media string
	}{
		{"unicode.txt", "résumé\n", "text", ""},
		{"control.txt", "some\x01text", "text", ""},
		{"zero.txt", "zero\x00", "binary", ""},
		{"invalid.txt", "\xff", "binary", ""},
		{"picture.data", "\x89PNG\r\n\x1a\n", "image", "image/png"},
		{"picture.data", "\xff\xd8\xff", "image", "image/jpeg"},
		{"picture.data", "GIF89a", "image", "image/gif"},
		{"picture.data", "RIFF....WEBP", "image", "image/webp"},
		{"picture.svg", "<?xml version='1.0'?><svg/>", "binary", ""},
		{"picture.data", "<!-- graphical sample --><svg/>", "binary", ""},
	} {
		kind, media, data, err := filePreview(strings.NewReader(sample.data), sample.name)
		if err != nil || kind != sample.kind || media != sample.media || (kind == "text" && string(data) != sample.data) {
			t.Fatalf("%s: got %s, %s, %v", sample.name, kind, media, err)
		}
	}
}

func TestCurrentFileAndBoundedDownloadChunk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.txt")
	input := bytes.Repeat([]byte("sample\n"), coordapi.FileChunkSize)
	if err := os.WriteFile(path, input, 0600); err != nil {
		t.Fatal(err)
	}
	first := readFile(coordapi.FileRead{Path: path})
	if first.Kind != "text" || first.Size != int64(len(input)) || !bytes.Equal(first.Data, input) || first.Modified == 0 {
		t.Fatalf("invalid preview: %s, %d, %d", first.Kind, first.Size, first.Modified)
	}
	offset := int64(1024)
	chunk := readFile(coordapi.FileRead{Path: path, Offset: &offset})
	if chunk.Error != "" || chunk.Revision == nil || !bytes.Equal(chunk.Data, input[offset:offset+coordapi.FileChunkSize]) {
		t.Fatalf("invalid chunk: %s, %d bytes", chunk.Reason, len(chunk.Data))
	}
	newText := strings.NewReader("updated")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(file, newText); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	second := readFile(coordapi.FileRead{Path: path})
	if string(second.Data) != "updated" {
		t.Fatalf("preview kept old bytes: %q", second.Data)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := readFile(coordapi.FileRead{Path: path}); got.Error != "gone" {
		t.Fatalf("removed file: %+v", got)
	}
}
