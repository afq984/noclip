package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
