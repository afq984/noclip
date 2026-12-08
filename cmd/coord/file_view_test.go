package main

import (
	"bytes"
	"errors"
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

type reportedFile struct {
	io.Reader
	io.ReaderAt
	info os.FileInfo
}

func (f reportedFile) Stat() (os.FileInfo, error) { return f.info, nil }

type reportedSize struct {
	os.FileInfo
	size int64
}

func (f reportedSize) Size() int64 { return f.size }

func emptyFileInfo(t *testing.T) os.FileInfo {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "sample"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestFilePreviewBoundsAndFormats(t *testing.T) {
	info := emptyFileInfo(t)
	grows := &fillingReader{}
	if result, err := filePreview(reportedFile{Reader: grows, info: info}, info, "/fixtures/growing.txt"); result.Kind != "large" || result.Data != nil || err != nil ||
		grows.count != coordapi.FilePreviewLimit+1 {
		t.Fatalf("unbounded preview: %s, %d bytes consumed, %v", result.Kind, grows.count, err)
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
		result, err := filePreview(reportedFile{Reader: strings.NewReader(sample.data), info: info}, info, sample.name)
		if err != nil || result.Kind != sample.kind || result.Media != sample.media || (result.Kind == "text" && string(result.Data) != sample.data) {
			t.Fatalf("%s: got %s, %s, %v", sample.name, result.Kind, result.Media, err)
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

func TestZeroReportedSizeDownloadsActualContentAndCapsTheRead(t *testing.T) {
	info := emptyFileInfo(t)
	data := bytes.Repeat([]byte{0x71}, 2*coordapi.FileChunkSize)
	reader := bytes.NewReader(data)
	file := reportedFile{Reader: reader, ReaderAt: reader, info: info}
	preview, err := filePreview(file, info, "sample.txt")
	if err != nil || preview.Size != int64(len(data)) {
		t.Fatalf("size-zero preview size %d, err %v", preview.Size, err)
	}
	reader.Reset(data)
	download, err := fileDownload(file, info, 0)
	if err != nil || !download.Whole || download.Size != int64(len(data)) || !bytes.Equal(download.Data, data) {
		t.Fatalf("size-zero download size %d, complete %t, err %v", download.Size, download.Whole, err)
	}
	grows := &fillingReader{}
	file.Reader = grows
	download, err = fileDownload(file, info, 0)
	if !errors.Is(err, errUnknownSizeLimit) || download.Data != nil || grows.count != coordapi.FileUnknownSizeDownloadLimit+1 {
		t.Fatalf("uncapped size-zero download consumed %d, err %v", grows.count, err)
	}
}

func TestFilePreviewUsesSizeAfterTheRead(t *testing.T) {
	info := emptyFileInfo(t)
	before := reportedSize{info, 24}
	after := reportedSize{info, 3}
	view, err := filePreview(reportedFile{Reader: strings.NewReader("old contents"), info: after}, before, "sample.txt")
	if err != nil || view.Size != 3 {
		t.Fatalf("size after the read: %d, %v", view.Size, err)
	}
}
