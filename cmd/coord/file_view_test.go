package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	io.Seeker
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
	if result, err := filePreview(t.Context(), reportedFile{Reader: grows, info: info}, info, "/fixtures/growing.txt"); result.Kind != "unknown_large" || result.Size != 0 || result.Data != nil || err != nil ||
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
		result, err := filePreview(t.Context(), reportedFile{Reader: strings.NewReader(sample.data), info: info}, info, sample.name)
		if err != nil || result.Kind != sample.kind || result.Media != sample.media || (result.Kind == "text" && string(result.Data) != sample.data) {
			t.Fatalf("%s: got %s, %s, %v", sample.name, result.Kind, result.Media, err)
		}
	}
}

func TestCurrentFileAndBoundedDownloadChunk(t *testing.T) {
	var pool fileReadPool
	readFile := func(request coordapi.FileRead) coordapi.FileContents {
		return pool.read(t.Context(), func(ctx context.Context) (coordapi.FileContents, error) {
			return openFile(ctx, request)
		})
	}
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
	file := reportedFile{Reader: reader, Seeker: reader, info: info}
	preview, err := filePreview(t.Context(), file, info, "sample.txt")
	if err != nil || preview.Size != int64(len(data)) {
		t.Fatalf("size-zero preview size %d, err %v", preview.Size, err)
	}
	reader.Reset(data)
	download, err := fileDownload(t.Context(), file, info, 0)
	if err != nil || !download.Whole || download.Size != int64(len(data)) || !bytes.Equal(download.Data, data) {
		t.Fatalf("size-zero download size %d, complete %t, err %v", download.Size, download.Whole, err)
	}
	grows := &fillingReader{}
	file.Reader = grows
	download, err = fileDownload(t.Context(), file, info, 0)
	if !errors.Is(err, errUnknownSizeLimit) || download.Data != nil || grows.count != coordapi.FileUnknownSizeDownloadLimit+1 {
		t.Fatalf("uncapped size-zero download consumed %d, err %v", grows.count, err)
	}
}

func TestFilePreviewUsesSizeAfterTheRead(t *testing.T) {
	info := emptyFileInfo(t)
	before := reportedSize{info, 24}
	after := reportedSize{info, 3}
	view, err := filePreview(t.Context(), reportedFile{Reader: strings.NewReader("old contents"), info: after}, before, "sample.txt")
	if err != nil || view.Size != 3 {
		t.Fatalf("size after the read: %d, %v", view.Size, err)
	}
}

type stalledRead struct {
	calls   *atomic.Int32
	entered chan<- struct{}
	release <-chan struct{}
}

func (r stalledRead) Read(p []byte) (int, error) {
	r.calls.Add(1)
	r.entered <- struct{}{}
	<-r.release
	p[0] = 'x'
	return 1, nil
}

func TestStalledFileReadsKeepTheirSlotsAndStopAfterCancellation(t *testing.T) {
	var pool fileReadPool
	info := emptyFileInfo(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var calls atomic.Int32
	reader := stalledRead{calls: &calls, entered: entered, release: release}
	open := func(ctx context.Context) (coordapi.FileContents, error) {
		return filePreview(ctx, reportedFile{Reader: reader, info: info}, info, "sample.txt")
	}
	finished := make(chan coordapi.FileContents, 4)
	for range 4 {
		go func() { finished <- pool.read(ctx, open) }()
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("four reads did not start")
		}
	}
	cancel()
	excess := make(chan coordapi.FileContents, 1)
	go func() { excess <- pool.read(t.Context(), open) }()
	select {
	case got := <-excess:
		if got.Error != "busy" {
			t.Fatalf("excess read: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("excess read waited for a slot")
	}
	unblock()
	for range 4 {
		select {
		case got := <-finished:
			if got.Error != "unreadable" || got.Reason != context.Canceled.Error() {
				t.Fatalf("canceled read: %+v", got)
			}
		case <-time.After(time.Second):
			t.Fatal("canceled read did not stop")
		}
	}
	if n := calls.Load(); n != 4 {
		t.Fatalf("made %d read calls after starting four", n)
	}
	got := pool.read(t.Context(), func(ctx context.Context) (coordapi.FileContents, error) {
		return filePreview(ctx, reportedFile{Reader: strings.NewReader("sample"), info: info}, info, "sample.txt")
	})
	if got.Error != "" || string(got.Data) != "sample" {
		t.Fatalf("slot not released: %+v", got)
	}
}

func TestDownloadChunkMarksVerifiedShortEOF(t *testing.T) {
	info := reportedSize{emptyFileInfo(t), 4096}
	reader := strings.NewReader("sample")
	file := reportedFile{Reader: reader, Seeker: reader, info: info}
	got, err := fileDownload(t.Context(), file, info, 0)
	if err != nil || got.Revision == nil || !got.EOF || got.Size != 4096 || string(got.Data) != "sample" {
		t.Fatalf("short chunk: %+v, %v", got, err)
	}
	file.info = reportedSize{info.FileInfo, 25}
	reader.Reset("changed")
	if got, err := fileDownload(t.Context(), file, info, 0); err == nil || got.Revision != nil {
		t.Fatalf("accepted short read after stat changed: %+v", got)
	}
}
