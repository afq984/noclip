package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/coder/websocket"
)

func TestPairedFileOpenAndDeviceBoundChunkedDownload(t *testing.T) {
	f := newAPI(t)
	const target = "/fixtures/archive.bin"
	const image = "/fixtures/picture.png"
	const missing = "/fixtures/gone"
	const virtual = "/fixtures/virtual.txt"
	const oversizedVirtual = "/fixtures/oversized-virtual.txt"
	const stalled = "/fixtures/stalled.txt"
	const stalledReason = "Still waiting for an earlier read of this file. Try again later."
	const shortVirtual = "/fixtures/short-virtual.txt"
	const shortTail = "/fixtures/short-tail.txt"
	files := map[string][]byte{
		target:       bytes.Repeat([]byte{0, 255, 55, 192}, 3*coordapi.FileChunkSize/4+7),
		image:        []byte("\x89PNG\r\n\x1a\n"),
		virtual:      bytes.Repeat([]byte("sample"), coordapi.FileChunkSize),
		shortVirtual: []byte("sample"),
		shortTail:    bytes.Repeat([]byte("x"), coordapi.FileChunkSize+6),
	}
	var mu sync.Mutex
	var offsets []int64
	readFile := func(_ context.Context, path string, offset *int64) coordapi.FileContents {
		if path == stalled {
			return coordapi.FileContents{Error: "read_pending", Reason: stalledReason}
		}
		if path == oversizedVirtual {
			if offset == nil {
				return coordapi.FileContents{Kind: "unknown_large"}
			}
			return coordapi.FileContents{Error: "too_large", Reason: "unknown size exceeds the download limit"}
		}
		data, exists := files[path]
		if !exists {
			return coordapi.FileContents{Error: "gone"}
		}
		out := coordapi.FileContents{Size: int64(len(data)), Kind: "binary", Modified: 100}
		if path == image {
			out.Kind, out.Media = "image", "image/png"
		}
		if offset != nil {
			offset := *offset
			if path == target {
				mu.Lock()
				offsets = append(offsets, offset)
				mu.Unlock()
			}
			out.Revision = &coordapi.FileRevision{Device: 1, Inode: 2}
			if path == virtual {
				if offset != 0 {
					t.Error("unexpected second chunk")
					return coordapi.FileContents{Error: "unreadable"}
				}
				out.Whole, out.Data = true, data
			} else {
				out.Data = data[offset:min(int64(len(data)), offset+coordapi.FileChunkSize)]
			}
			switch path {
			case shortVirtual:
				out.Size = 4096
				out.EOF = true
			case shortTail:
				out.Size = 2 * coordapi.FileChunkSize
				out.EOF = int64(len(data)) == offset+int64(len(out.Data))
			}
		}
		return out
	}
	f.s.Boxes = &Boxes{Files: readFile}

	c := connect(t, f, websocket.CompressionDisabled)
	open := func(id, path string) (coordapi.FileContents, string) {
		send(t, c, map[string]any{"t": "file.open", "id": id, "m": "local", "path": path})
		reply := until(t, c, "file.content")
		download := get[string](reply, "download")
		ttl := get[int64](reply, "downloadTTL")
		file, life := get[coordapi.FileContents](reply, "file"), fileTicketLife
		if file.Kind == "image" {
			life = pictureFileLife
		}
		if download != "" && (ttl <= 0 || ttl > life.Milliseconds()) {
			t.Fatalf("unexpected initial download TTL %d", ttl)
		}
		return file, download
	}
	meta, download := open("open", target)
	if meta.Kind != "binary" || meta.Size != int64(len(files[target])) || download == "" || len(meta.Data) != 0 {
		t.Fatalf("unexpected metadata: %+v, %q", meta, download)
	}
	if meta, download := open("missing", missing); meta.Error != "gone" || download != "" {
		t.Fatal(meta, download)
	}
	if meta, download := open("stalled-open", stalled); meta.Error != "read_pending" || meta.Reason != stalledReason || download != "" {
		t.Fatalf("stalled open: %+v, download %q", meta, download)
	}
	f.s.Boxes.Files = nil
	if meta, download := open("offline", target); meta.Error != "offline" || download != "" {
		t.Fatal(meta, download)
	}
	f.s.Boxes.Files = readFile

	request := func(path, dest string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "https://hub.test"+path, nil)
		req.Header.Set("Sec-Fetch-Dest", dest)
		rec := httptest.NewRecorder()
		f.s.ServeHTTP(rec, req)
		return rec
	}
	untrusted, _ := url.Parse(download)
	query := untrusted.Query()
	query.Set("path", image)
	untrusted.RawQuery = query.Encode()
	if got := request(untrusted.String(), ""); got.Code != http.StatusForbidden {
		t.Fatalf("modified path got %d", got.Code)
	}
	resp := request(download, "")
	if resp.Code != 200 || !bytes.Equal(resp.Body.Bytes(), files[target]) || resp.Header().Get("Cache-Control") != "no-store" ||
		resp.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("download got %d, %d bytes, %v", resp.Code, resp.Body.Len(), resp.Header())
	}
	mu.Lock()
	wantOffsets := []int64{0, coordapi.FileChunkSize, 2 * coordapi.FileChunkSize, 3 * coordapi.FileChunkSize}
	if len(offsets) != len(wantOffsets) {
		t.Fatalf("chunk offsets: %v", offsets)
	}
	for i, want := range wantOffsets {
		if offsets[i] != want {
			t.Fatalf("chunk offsets: %v", offsets)
		}
	}
	mu.Unlock()
	meta, imgLink := open("image", image)
	if meta.Kind != "image" || imgLink == "" {
		t.Fatal(meta, imgLink)
	}
	inline := request(imgLink, "image")
	if inline.Code != 200 || inline.Header().Get("Content-Type") != "image/png" ||
		inline.Header().Get("Content-Disposition") != "" || !bytes.Equal(inline.Body.Bytes(), files[image]) {
		t.Fatalf("image response: %d, %v", inline.Code, inline.Header())
	}
	downloaded := request(imgLink, "")
	if downloaded.Code != 200 || downloaded.Header().Get("Content-Disposition") == "" {
		t.Fatalf("image download: %d, %v", downloaded.Code, downloaded.Header())
	}
	ticket := func(id, path string) string {
		send(t, c, map[string]any{"t": "file.ticket", "id": id, "m": "local", "path": path})
		reply := until(t, c, "file.ticket")
		ttl := get[int64](reply, "downloadTTL")
		if ttl < (fileTicketLife-time.Second).Milliseconds() || ttl > fileTicketLife.Milliseconds() {
			t.Fatalf("unexpected renewed download TTL %d", ttl)
		}
		return get[string](reply, "download")
	}
	pending := request(ticket("stalled", stalled), "")
	if pending.Code != http.StatusServiceUnavailable || strings.TrimSpace(pending.Body.String()) != stalledReason {
		t.Fatalf("stalled download: status %d, body %q", pending.Code, pending.Body.String())
	}
	whole := request(ticket("virtual", virtual), "")
	if whole.Code != 200 || !bytes.Equal(whole.Body.Bytes(), files[virtual]) {
		t.Fatalf("size-zero download: status %d, bytes %d", whole.Code, whole.Body.Len())
	}
	for i, path := range []string{shortVirtual, shortTail} {
		short := request(ticket("short"+strconv.Itoa(i), path), "")
		if short.Code != 200 || !bytes.Equal(short.Body.Bytes(), files[path]) {
			t.Fatalf("short download %s: status %d, bytes %d", path, short.Code, short.Body.Len())
		}
		wantLength := ""
		if path == shortVirtual {
			wantLength = strconv.Itoa(len(files[path]))
		}
		if length := short.Header().Get("Content-Length"); length != wantLength {
			t.Fatalf("short download %s has Content-Length %q, want %q", path, length, wantLength)
		}
	}
	if meta, link := open("oversize-open", oversizedVirtual); meta.Kind != "unknown_large" || meta.Size != 0 || link != "" {
		t.Fatalf("oversize unknown preview: %+v, download %q", meta, link)
	}
	oversize := request(ticket("oversized", oversizedVirtual), "")
	if oversize.Code != http.StatusRequestEntityTooLarge || !strings.Contains(oversize.Body.String(), "download limit") {
		t.Fatalf("size-zero cap: status %d, body %q", oversize.Code, oversize.Body.String())
	}
	if err := f.s.Auth.Revoke(t.Context(), f.device.ID); err != nil {
		t.Fatal(err)
	}
	if got := request(download, ""); got.Code != http.StatusForbidden {
		t.Fatalf("revoked device got %d", got.Code)
	}
}
