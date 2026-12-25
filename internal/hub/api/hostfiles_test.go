package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/fileview"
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
