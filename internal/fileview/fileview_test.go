package fileview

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
	var pool Pool
	readFile := func(request coordapi.FileRead) coordapi.FileContents {
		return pool.Read(t.Context(), request.Path, func(ctx context.Context) (coordapi.FileContents, error) {
			return Open(ctx, request, 0)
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

func TestStalledFileReadRejectsRetriesAndLeavesOtherSlotsFree(t *testing.T) {
	var pool Pool
	info := emptyFileInfo(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{}, maxFileReads)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var calls atomic.Int32
	reader := stalledRead{calls: &calls, entered: entered, release: release}
	open := func(ctx context.Context) (coordapi.FileContents, error) {
		return filePreview(ctx, reportedFile{Reader: reader, info: info}, info, "sample.txt")
	}
	const path = "/fixtures/stalled.txt"
	stalled := make(chan coordapi.FileContents, 1)
	go func() { stalled <- pool.Read(ctx, path, open) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("the first read did not start")
	}
	cancel()

	receive := func(ch <-chan coordapi.FileContents) coordapi.FileContents {
		t.Helper()
		select {
		case got := <-ch:
			return got
		case <-time.After(time.Second):
			t.Fatal("file read waited for a slot")
			return coordapi.FileContents{}
		}
	}
	for range 3 {
		retry := make(chan coordapi.FileContents, 1)
		go func() { // one that gives up its turn soon
			soon, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
			defer cancel()
			retry <- pool.Read(soon, path, open)
		}()
		if got := receive(retry); got.Error != "read_pending" || got.Reason != "Still waiting for an earlier read of this file. Try again later." {
			t.Fatalf("retry: %+v", got)
		}
	}

	healthyEntered := make(chan struct{}, maxFileReads)
	healthyRelease := make(chan struct{})
	var healthyOnce sync.Once
	releaseHealthy := func() { healthyOnce.Do(func() { close(healthyRelease) }) }
	defer releaseHealthy()
	preview := func(ctx context.Context) (coordapi.FileContents, error) {
		return filePreview(ctx, reportedFile{Reader: strings.NewReader("sample"), info: info}, info, "sample.txt")
	}
	healthyOpen := func(ctx context.Context) (coordapi.FileContents, error) {
		healthyEntered <- struct{}{}
		<-healthyRelease
		return preview(ctx)
	}
	healthy := make(chan coordapi.FileContents, 3)
	for _, path := range []string{"/fixtures/one.txt", "/fixtures/two.txt", "/fixtures/three.txt"} {
		go func() { healthy <- pool.Read(t.Context(), path, healthyOpen) }()
	}
	for range 3 {
		select {
		case <-healthyEntered:
		case <-time.After(time.Second):
			t.Fatal("three other paths did not get slots while the first read was blocked")
		}
	}
	excess := make(chan coordapi.FileContents, 1)
	full, giveUp := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer giveUp()
	go func() { excess <- pool.Read(full, "/fixtures/four.txt", healthyOpen) }()
	if got := receive(excess); got.Error != "busy" {
		t.Fatalf("fifth concurrent read: %+v", got)
	}
	releaseHealthy()
	for range 3 {
		if got := receive(healthy); got.Error != "" || string(got.Data) != "sample" {
			t.Fatalf("healthy read: %+v", got)
		}
	}

	unblock()
	if got := receive(stalled); got.Error != "unreadable" || got.Reason != context.Canceled.Error() {
		t.Fatalf("canceled read: %+v", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("made %d reads of the stalled path", n)
	}
	if got := pool.Read(t.Context(), path, preview); got.Error != "" || string(got.Data) != "sample" {
		t.Fatalf("stalled path wasn't released: %+v", got)
	}
}

func TestFilePreviewReportsActualSizeOnShortEOF(t *testing.T) {
	info := reportedSize{emptyFileInfo(t), 4096}
	file := reportedFile{Reader: strings.NewReader("sample"), info: info}
	got, err := filePreview(t.Context(), file, info, "/fixtures/short.txt")
	if err != nil || got.Size != 6 || string(got.Data) != "sample" {
		t.Fatalf("short preview: %+v, %v", got, err)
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

// A picture above the preview limit is one up to the size that the caller gives.
func TestLargePicture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.png")
	data := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, coordapi.FilePreviewLimit)...)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for limit, want := range map[int64]string{0: "large", int64(len(data)): "image", int64(len(data)) - 1: "large"} {
		got, err := Open(t.Context(), coordapi.FileRead{Path: path}, limit)
		if err != nil || got.Kind != want || got.Data != nil {
			t.Error(limit, got.Kind, err, "want", want)
		}
	}
}

// Two downloads of one file ask for its pieces at the same time: the second
// waits for the first, and both get theirs.
func TestSecondReadWaitsItsTurn(t *testing.T) {
	var pool Pool
	entered, release := make(chan struct{}), make(chan struct{})
	got := make(chan coordapi.FileContents, 2)
	go func() {
		got <- pool.Read(t.Context(), "/a", func(context.Context) (coordapi.FileContents, error) {
			close(entered)
			<-release
			return coordapi.FileContents{Data: []byte("one")}, nil
		})
	}()
	<-entered
	go func() {
		got <- pool.Read(t.Context(), "/a", func(context.Context) (coordapi.FileContents, error) {
			return coordapi.FileContents{Data: []byte("two")}, nil
		})
	}()
	select {
	case early := <-got:
		t.Fatalf("didn't wait: %+v", early)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for range 2 {
		select {
		case read := <-got:
			if read.Error != "" || read.Data == nil {
				t.Errorf("%+v", read)
			}
		case <-time.After(time.Second):
			t.Fatal("never read")
		}
	}
}

// A fifth file waits for a slot, and gets one.
func TestFifthReadWaitsForASlot(t *testing.T) {
	var pool Pool
	entered, release := make(chan struct{}), make(chan struct{})
	got := make(chan coordapi.FileContents)
	read := func(path string, hold bool) {
		got <- pool.Read(t.Context(), path, func(context.Context) (coordapi.FileContents, error) {
			if hold {
				entered <- struct{}{}
				<-release
			}
			return coordapi.FileContents{Data: []byte(path)}, nil
		})
	}
	for _, path := range []string{"/a", "/b", "/c", "/d"} {
		go read(path, true)
		<-entered
	}
	go read("/e", false)
	select {
	case early := <-got:
		t.Fatalf("didn't wait: %+v", early)
	case <-time.After(50 * time.Millisecond):
	}
	release <- struct{}{}
	for range 2 {
		select {
		case read := <-got:
			if read.Error != "" {
				t.Errorf("%+v", read)
			}
		case <-time.After(time.Second):
			t.Fatal("never read")
		}
	}
	close(release)
	for range 3 {
		<-got
	}
}
