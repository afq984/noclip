package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/fileview"
	"github.com/afq984/noclip/internal/transcript"
)

// The hub reads the host's files itself, while host agents are on.
func TestHostFiles(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}}
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	picture := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2<<20)...)
	check(t, os.WriteFile(at("a.go"), []byte("package a\n"), 0600))
	check(t, os.WriteFile(at("big.png"), picture, 0600))
	check(t, os.WriteFile(at("huge.png"), append(picture, make([]byte, hostImage)...), 0600))
	check(t, os.WriteFile(at("secret"), []byte("x"), 0000))
	check(t, os.Mkdir(at("folder"), 0700))
	c, _ := connectWelcome(t, f)
	asked := 0
	open := func(name string) string {
		t.Helper()
		asked++
		send(t, c, map[string]any{"t": "file.open", "id": name + "-" + strconv.Itoa(asked), "m": "box:host", "path": at(name)})
		return string(raw(read(t, c)))
	}
	for name, want := range map[string]string{
		"a.go":     `"data":"cGFja2FnZSBhCg=="`,
		"big.png":  `"kind":"image"`,
		"huge.png": `"kind":"large"`,
		"secret":   `"error":"denied"`,
		"folder":   `"error":"folder"`,
		"nothing":  `"error":"gone"`,
	} {
		if name == "secret" && os.Geteuid() == 0 {
			continue
		}
		if got := open(name); !strings.Contains(got, want) {
			t.Error(name, got[:min(len(got), 300)], "want", want)
		}
	}
	send(t, c, map[string]any{"t": "file.ticket", "id": "t", "m": "box:host", "path": at("big.png")})
	var url string
	if reply := read(t, c); true {
		url = strings.Trim(string(reply["download"]), `"`)
	}
	url = strings.ReplaceAll(url, `\u0026`, "&")
	r := httptest.NewRequest(http.MethodGet, "https://hub.test"+url, nil)
	r.Header.Set("Sec-Fetch-Dest", "image")
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	body, _ := io.ReadAll(w.Body)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !bytes.Equal(body, picture) {
		t.Error("download", w.Code, w.Header(), len(body))
	}
	// No other box's address is let through.
	send(t, c, map[string]any{"t": "file.open", "id": "other", "m": "box:b-1", "path": at("a.go")})
	if got := string(raw(read(t, c))); !strings.Contains(got, `"code":"not_supported"`) {
		t.Error("another box", got)
	}
	f.s.Boxes.Files = nil
	if got := open("a.go"); !strings.Contains(got, `"error":"offline"`) {
		t.Error("with host agents off", got)
	}
}

// A file that is slow to read holds up nothing else of its connection.
func TestSlowFileDoesNotHoldTheConnection(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}}
	path := filepath.Join(t.TempDir(), "a.go")
	check(t, os.WriteFile(path, []byte("package a\n"), 0600))
	// The connection's read waits its turn behind this one.
	entered, release := make(chan struct{}), make(chan struct{})
	go f.s.Boxes.Files.Read(context.Background(), path, func(context.Context) (coordapi.FileContents, error) {
		close(entered)
		<-release
		return coordapi.FileContents{}, nil
	})
	<-entered
	c, _ := connectWelcome(t, f)
	for i := range 9 {
		send(t, c, map[string]any{"t": "file.open", "id": "open" + strconv.Itoa(i), "m": "box:host", "path": path})
	}
	if got := string(raw(read(t, c))); !strings.Contains(got, `"error":"busy"`) || !strings.Contains(got, `"re":"open8"`) {
		t.Fatal("the ninth at once", got)
	}
	send(t, c, map[string]any{"t": "ping", "id": "ping"})
	if got := string(raw(read(t, c))); !strings.Contains(got, `"t":"pong"`) {
		t.Fatal(got)
	}
	close(release)
	for range 8 {
		if got := string(raw(read(t, c))); !strings.Contains(got, `"t":"file.content"`) {
			t.Fatal(got)
		}
	}
	// Each gave its place back.
	for i := range 9 {
		send(t, c, map[string]any{"t": "file.open", "id": "after" + strconv.Itoa(i), "m": "box:host", "path": path})
		if got := string(raw(read(t, c))); !strings.Contains(got, `"data"`) {
			t.Fatal(i, got)
		}
	}
}

// This computer's files are the hub's to read while no coordinator is linked
// for it and host agents are on: its past and subagent conversations name them.
func TestLocalFiles(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}}
	path := filepath.Join(t.TempDir(), "big.png")
	picture := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2<<20)...)
	check(t, os.WriteFile(path, picture, 0600))
	f.fake.SetUp(false) // no coordinator
	c, _ := connectWelcome(t, f)
	open := func(id string) map[string]json.RawMessage {
		send(t, c, map[string]any{"t": "file.open", "id": id, "m": "local", "path": path})
		return read(t, c)
	}
	reply := open("on")
	url := get[string](reply, "download")
	if !strings.Contains(string(raw(reply)), `"kind":"image"`) || url == "" {
		t.Fatal(string(raw(reply)))
	}
	r := httptest.NewRequest(http.MethodGet, "https://hub.test"+url, nil)
	r.Header.Set("Sec-Fetch-Dest", "image")
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Body.Len() != len(picture) {
		t.Error("download", w.Code, w.Header(), w.Body.Len())
	}
	f.s.Boxes.Files = nil
	if got := string(raw(open("off"))); !strings.Contains(got, `"error":"offline"`) {
		t.Error("with host agents off", got)
	}
}

// To an app that says it fetches, a long text comes over HTTP, compressed, and
// not in one message that holds up all the others.
func TestLongTextOverHTTP(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}}
	dir := t.TempDir()
	long, short := filepath.Join(dir, "long.txt"), filepath.Join(dir, "short.txt")
	text := []byte(strings.Repeat("a line of it\n", 80_000))
	check(t, os.WriteFile(long, text, 0600))
	check(t, os.WriteFile(short, []byte("short\n"), 0600))
	c, _ := connectWelcome(t, f)
	c.SetReadLimit(2 << 20)
	asked := 0
	open := func(path string, fetch bool) (map[string]json.RawMessage, coordapi.FileContents) {
		asked++
		send(t, c, map[string]any{"t": "file.open", "id": strconv.Itoa(asked), "m": "box:host", "path": path, "fetch": fetch})
		reply := read(t, c)
		return reply, get[coordapi.FileContents](reply, "file")
	}
	if reply, file := open(long, false); !bytes.Equal(file.Data, text) || get[string](reply, "content") != "" {
		t.Fatal("an app that doesn't say", len(file.Data))
	}
	if reply, file := open(short, true); string(file.Data) != "short\n" || get[string](reply, "content") != "" {
		t.Fatal("a short text", string(raw(reply)))
	}
	reply, file := open(long, true)
	url := get[string](reply, "content")
	if file.Kind != "text" || file.Size != int64(len(text)) || file.Data != nil || url == "" || len(raw(reply)) > 2<<10 {
		t.Fatal(file.Kind, file.Size, len(file.Data), url)
	}
	get := func(url, encoding string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://hub.test"+url, nil)
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	w := get(url, "gzip, br")
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() > len(text)/10 {
		t.Fatal(w.Code, w.Header(), w.Body.Len())
	}
	z, err := gzip.NewReader(w.Body)
	check(t, err)
	if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, text) {
		t.Error(len(got), err)
	}
	if w := get(url, ""); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), text) || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Error("as it is", w.Code, w.Header())
	}
	// One that is cut short is aborted, so that it doesn't pass for the whole.
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Error("cut short", got)
			}
		}()
		r := httptest.NewRequest(http.MethodGet, "https://hub.test"+url, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		f.s.ServeHTTP(&broken{httptest.NewRecorder()}, r)
	}()
	// No more than file.content would hold, however the file has grown.
	check(t, os.WriteFile(long, bytes.Repeat(text, 2), 0600))
	if w := get(url, ""); w.Code != 413 {
		t.Error("grown", w.Code, w.Body.Len())
	}
	check(t, os.Remove(long))
	if w := get(url, ""); w.Code != 404 {
		t.Error("gone", w.Code)
	}
}

// An unchanged picture has the same address, which the browser may keep, and
// which serves no other version.
func TestPictureFileAddress(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}}
	path := filepath.Join(t.TempDir(), "a.png")
	picture := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 40<<10)...)
	check(t, os.WriteFile(path, picture, 0600))
	c, _ := connectWelcome(t, f)
	asked := 0
	open := func() string {
		asked++
		send(t, c, map[string]any{"t": "file.open", "id": strconv.Itoa(asked), "m": "box:host", "path": path, "fetch": true})
		reply := read(t, c)
		if file := get[coordapi.FileContents](reply, "file"); file.Data != nil || get[string](reply, "content") != "" {
			t.Fatal("a picture's bytes in a message", len(file.Data))
		}
		return get[string](reply, "download")
	}
	first := open()
	time.Sleep(1100 * time.Millisecond) // an expiry counts seconds
	if again := open(); again != first {
		t.Error("another address", first, again)
	}
	get := func(url, dest string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://hub.test"+url, nil)
		r.Header.Set("Sec-Fetch-Dest", dest)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	if w := get(first, "image"); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Cache-Control"), "private, max-age=") {
		t.Error(w.Code, w.Header())
	}
	if w := get(first, "document"); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Error("a download", w.Code, w.Header())
	}
	// The address without the version isn't signed for.
	if w := get(regexp.MustCompile(`&v=[0-9.]+`).ReplaceAllString(first, ""), "image"); w.Code != 403 {
		t.Error("without its version", w.Code)
	}
	if w := get(first+"&view=1", "image"); w.Code != 400 {
		t.Error("viewed", w.Code)
	}
	check(t, os.WriteFile(path, append(picture, 0), 0600))
	if w := get(first, "image"); w.Code != 409 {
		t.Error("after a change", w.Code)
	}
	if open() == first {
		t.Error("the same address for a changed file")
	}
	// A copy that keeps the time and the size, of a picture small and large.
	for _, size := range []int{40 << 10, 2 << 20} {
		check(t, os.WriteFile(path, append(picture[:8:8], make([]byte, size)...), 0600))
		old := open()
		info, err := os.Stat(path)
		check(t, err)
		time.Sleep(50 * time.Millisecond) // the change time is coarse
		check(t, os.WriteFile(path, append(picture[:8:8], bytes.Repeat([]byte{1}, size)...), 0600))
		check(t, os.Chtimes(path, time.Time{}, info.ModTime()))
		if w := get(old, "image"); w.Code != 409 {
			t.Error(size, "a copy with the old time", w.Code)
		}
		if again := open(); again == old {
			t.Error(size, "the same address for a copy")
		} else if w := get(again, "image"); w.Code != 200 {
			t.Error(size, "the copy", w.Code)
		}
	}
}

// A coordinator that tells no revision with a picture, as an older one, gets an
// address by time and size, and that address is served.
func TestPictureAddressWithoutRevision(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}}
	path := filepath.Join(t.TempDir(), "a.png")
	check(t, os.WriteFile(path, []byte("\x89PNG\r\n\x1a\n"), 0600))
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "file.open", "id": "f", "m": "box:host", "path": path})
	first, err := url.Parse(get[string](read(t, c), "download"))
	check(t, err)
	device, _, _ := strings.Cut(first.Query().Get("t"), ".")
	info, err := os.Stat(path)
	check(t, err)
	old := fileVersion(coordapi.FileContents{Modified: info.ModTime().UnixMilli(), Size: info.Size()})
	address, _ := (&connection{s: f.s, device: device}).pictureFileTicket(fileTarget{"box:host", path}, old)
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://hub.test"+address, nil))
	if w.Code != 200 {
		t.Error(w.Code, address)
	}
}

// A step picture's address lasts from 30 to 60 days.
func TestStepPictureAddressLife(t *testing.T) {
	f := newAPI(t)
	address := (&connection{s: f.s, device: "dev_x"}).pictureURL(transcript.ImageAt{Session: "s"})
	parsed, err := url.Parse(address)
	check(t, err)
	parts := strings.Split(parsed.Query().Get("t"), ".")
	expires, err := strconv.ParseInt(parts[1], 10, 64)
	check(t, err)
	if days := time.Until(time.Unix(expires, 0)).Hours() / 24; days < 29 || days > 60 {
		t.Error("days", days, address)
	}
}

// broken is a response whose connection went.
type broken struct{ *httptest.ResponseRecorder }

func (*broken) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
