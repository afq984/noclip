package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/fileview"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
)

func TestBoxFileRoute(t *testing.T) {
	f := newAPI(t)
	var calls, coords atomic.Int32
	f.fake.Handler = func(context.Context, string, any, any) error { coords.Add(1); return nil }
	b := hub.Box{Box: "b", Label: "work", Phase: "running"}
	f.s.State.Box(b)
	text := bytes.Repeat([]byte("<html>"), 9000)
	v := "i." + strings.Repeat("a", 64) + "." + strings.Repeat("b", 64)
	var replaced atomic.Bool
	f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, id string, q boxes.FileRequest) boxes.FileResult {
		calls.Add(1)
		if id != "b" {
			t.Errorf("routed to %s", id)
		}
		if q.Version != "" && replaced.Load() {
			return boxes.FileResult{File: coordapi.FileContents{Error: "changed"}}
		}
		out := boxes.FileResult{Close: func() {}}
		switch q.Path {
		case "/x":
			out.Version = "t.54000.hash.time"
			if q.Version != "" && q.Version != out.Version {
				t.Error(q.Version)
			}
			out.File = coordapi.FileContents{Kind: "text", Data: text, Size: int64(len(text))}
		case "/pic":
			out.Version = v
			out.File = coordapi.FileContents{Kind: "image", Media: "image/png", Size: 2}
			if q.Picture {
				if q.Version != v {
					t.Error("missing picture version", q)
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 30*time.Second {
					t.Error("picture has no overall deadline")
				}
				out.File.Data = []byte("a")
				out.Next = func() ([]byte, string) {
					if d, _ := ctx.Deadline(); d != deadline {
						t.Error("a drip reset the deadline")
					}
					return []byte("b"), ""
				}
			}
		default:
			out.File.Error = "gone"
		}
		return out
	}}
	c, welcome := connectWelcome(t, f)
	if !strings.Contains(string(welcome["boxes"]), `"filesOut":true`) {
		t.Fatal(string(raw(welcome)))
	}
	send(t, c, map[string]any{"t": "file.open", "id": "open", "m": "box:b", "path": "/x", "fetch": true})
	reply := read(t, c)
	download, view := get[string](reply, "download"), get[string](reply, "content")
	if get[coordapi.FileContents](reply, "file").Data != nil || view == "" || download == "" {
		t.Fatal(string(raw(reply)))
	}
	request := func(path, dest string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://hub.test"+path, nil)
		r.Header.Set("Sec-Fetch-Dest", dest)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	w := request(view, "")
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), text) || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal(w.Code, w.Header())
	}
	if w := request(download, ""); w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), "Box work") || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal(w.Code, w.Header())
	}
	if w := request(download, "image"); w.Code != 415 {
		t.Fatal(w.Code)
	}
	send(t, c, map[string]any{"t": "file.open", "id": "pic", "m": "box:b", "path": "/pic"})
	pic := get[string](read(t, c), "download")
	if w := request(pic, "image"); w.Code != 200 || w.Body.String() != "ab" || w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatal(w.Code, w.Header())
	}
	send(t, c, map[string]any{"t": "file.ticket", "id": "renew", "m": "box:b", "path": "/pic", "v": v})
	u, _ := url.Parse(get[string](read(t, c), "download"))
	if u.Query().Get("v") != v {
		t.Error("renewed another version")
	}
	before := calls.Load()
	for _, bad := range []string{strings.Replace(view, "box%3Ab", "box%3Aa", 1), strings.Replace(view, "%2Fx", "%2Fy", 1), view + "bad", download + "&view=1", pic + "&view=1", strings.Replace(pic, v, "i."+strings.Repeat("d", 64)+"."+strings.Repeat("a", 64), 1)} {
		if w := request(bad, ""); w.Code != 400 && w.Code != 403 {
			t.Error(w.Code, bad)
		}
	}
	send(t, c, map[string]any{"t": "file.open", "id": "unknown", "m": "box:missing", "path": "/x"})
	if got := get[string](read(t, c), "code"); got != "not_supported" {
		t.Error(got)
	}
	unknown, _ := (&connection{s: f.s, device: f.device.ID}).fileDownloadTicket(fileTarget{"box:missing", "/x"})
	if w := request(unknown, ""); w.Code != 503 {
		t.Fatal(w.Code)
	}
	b.Phase = "stopped"
	f.s.State.Box(b)
	if w := request(download, ""); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if calls.Load() != before || coords.Load() != 0 {
		t.Fatal(calls.Load(), before, coords.Load())
	}
	b.Phase = "running"
	f.s.State.Box(b)
	replaced.Store(true)
	for _, address := range []string{view, pic} {
		if w := request(address, ""); w.Code != 409 {
			t.Fatal(w.Code)
		}
	}
	check(t, f.s.Auth.Revoke(t.Context(), f.device.ID))
	if w := request(pic, "image"); w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestBoxFileDownloadBusy(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b", Phase: "running"})
	for code, want := range map[string]string{
		"box_downloading": "Another file from this box is being downloaded. Try again when it's done.",
		"downloads_full":  "Three files are being downloaded. Try again when one is done.",
	} {
		f.s.Boxes = &Boxes{FileOut: func(context.Context, string, boxes.FileRequest) boxes.FileResult {
			return boxes.FileResult{File: coordapi.FileContents{Error: code}}
		}}
		w := httptest.NewRecorder()
		f.s.serveBoxFile(w, httptest.NewRequest("GET", "/", nil), fileTarget{"box:b", "/x"}, "", false)
		if w.Code != http.StatusServiceUnavailable || w.Body.String() != want+"\n" {
			t.Errorf("%s: HTTP %d, %q", code, w.Code, w.Body.String())
		}
	}
}

func TestBoxFileAbort(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b", Phase: "running"})
	closed := false
	f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, id string, q boxes.FileRequest) boxes.FileResult {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > time.Hour {
			t.Fatal("no download deadline")
		}
		return boxes.FileResult{File: coordapi.FileContents{Data: []byte("a"), Size: 2}, Close: func() { closed = true }, Next: func() ([]byte, string) { return nil, "changed" }}
	}}
	w := httptest.NewRecorder()
	defer func() {
		if p := recover(); p != http.ErrAbortHandler || w.Body.String() != "a" || !closed {
			t.Fatal(p, w.Body.String(), closed)
		}
	}()
	f.s.serveBoxFile(w, httptest.NewRequest("GET", "/", nil), fileTarget{"box:b", "/x"}, "", false)
}

type slowFileWriter struct {
	*httptest.ResponseRecorder
	until time.Time
	check func(int, time.Time)
}

func (w *slowFileWriter) SetWriteDeadline(d time.Time) error {
	w.until = d
	return nil
}

func (w *slowFileWriter) Write(p []byte) (int, error) {
	w.check(len(p), w.until)
	time.Sleep(20 * time.Second)
	return w.ResponseRecorder.Write(p)
}

func TestBoxFileSlowPictures(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b", Phase: "running"})
	synctest.Test(t, func(t *testing.T) {
		body := bytes.Repeat([]byte("abc"), coordapi.FileChunkSize)
		var held atomic.Int32
		f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, id string, q boxes.FileRequest) boxes.FileResult {
			if !q.Picture || q.Download {
				t.Error("display took the download place")
			}
			if held.Add(1) > 2 {
				held.Add(-1)
				return boxes.FileResult{File: coordapi.FileContents{Error: "busy"}}
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 30*time.Second {
				t.Error("missing picture read deadline")
			}
			return boxes.FileResult{
				File: coordapi.FileContents{Media: "image/png", Size: int64(len(body)), Data: body[:2*coordapi.FileChunkSize]},
				Next: func() ([]byte, string) {
					time.Sleep(4 * time.Second)
					if ctx.Err() != nil {
						t.Error("picture read canceled early")
					}
					return body[2*coordapi.FileChunkSize:], ""
				},
				Close: func() { held.Add(-1) },
			}
		}}
		done := make(chan struct{}, 3)
		for _, path := range []string{"/a", "/b", "/c"} {
			go func() {
				r := httptest.NewRequest("GET", "/", nil)
				r.Header.Set("Sec-Fetch-Dest", "image")
				w := &slowFileWriter{ResponseRecorder: httptest.NewRecorder(), check: func(n int, until time.Time) {
					if n > coordapi.FileChunkSize || time.Until(until) != 30*time.Second {
						t.Errorf("write of %d bytes with %v left", n, time.Until(until))
					}
				}}
				f.s.serveBoxFile(w, r, fileTarget{"box:b", path}, "", false)
				if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), body) || !w.until.IsZero() {
					t.Errorf("%s: HTTP %d, %d bytes, deadline %v", path, w.Code, w.Body.Len(), w.until)
				}
				done <- struct{}{}
			}()
			// Each browser has just started its first write when the next asks.
			time.Sleep(5 * time.Second)
			if held.Load() != 0 {
				t.Error("browser holds a box transfer")
			}
		}
		for range 3 {
			<-done
		}
	})
}

func TestBoxFilePictureDownload(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b", Phase: "running"})
	v := "i." + strings.Repeat("a", 64) + "." + strings.Repeat("b", 64)
	f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, _ string, q boxes.FileRequest) boxes.FileResult {
		d, ok := ctx.Deadline()
		if !q.Download || q.Version != v || !ok || time.Until(d) < 59*time.Minute || time.Until(d) > time.Hour {
			t.Error("versioned download missing its hour", q, d)
		}
		return boxes.FileResult{File: coordapi.FileContents{Media: "image/png", Size: 1, Data: []byte("x")}, Close: func() {}}
	}}
	w := httptest.NewRecorder()
	f.s.serveBoxFile(w, httptest.NewRequest("GET", "/", nil), fileTarget{"box:b", "/pic"}, v, false)
	if w.Code != 200 || w.Body.String() != "x" || w.Header().Get("Content-Disposition") == "" {
		t.Fatal(w.Code, w.Header())
	}
}

func TestBoxFilePictureFailure(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b", Phase: "running"})
	synctest.Test(t, func(t *testing.T) {
		for _, want := range []int{http.StatusServiceUnavailable, http.StatusConflict} {
			closed := false
			f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, _ string, _ boxes.FileRequest) boxes.FileResult {
				return boxes.FileResult{
					File:  coordapi.FileContents{Media: "image/png", Size: 9, Data: []byte("a")},
					Close: func() { closed = true },
					Next: func() ([]byte, string) {
						if want == http.StatusConflict {
							return nil, "changed"
						}
						time.Sleep(4 * time.Second)
						return []byte("b"), ""
					},
				}
			}}
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Sec-Fetch-Dest", "image")
			f.s.serveBoxFile(w, r, fileTarget{"box:b", "/pic"}, "", false)
			if w.Code != want || w.Body.Len() != 0 || !closed {
				t.Fatalf("wanted %d before the first byte, got %d, %d bytes, closed %t", want, w.Code, w.Body.Len(), closed)
			}
		}
	})
}

func TestBoxFileSamePath(t *testing.T) {
	f := newAPI(t)
	path := t.TempDir() + "/notes.md"
	check(t, os.WriteFile(path, []byte("host"), 0600))
	for _, id := range []string{"first", "second"} {
		f.s.State.Box(hub.Box{Box: id, Label: id, Phase: "running"})
	}
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}, FileOut: func(_ context.Context, id string, q boxes.FileRequest) boxes.FileResult {
		if q.Path != path {
			t.Error(q.Path)
		}
		return boxes.FileResult{File: coordapi.FileContents{Kind: "text", Size: int64(len(id)), Data: []byte(id)}, Close: func() {}}
	}}
	c, _ := connectWelcome(t, f)
	for _, id := range []string{"first", "host", "second"} {
		send(t, c, map[string]any{"t": "file.open", "id": id, "m": "box:" + id, "path": path})
		if file := get[coordapi.FileContents](read(t, c), "file"); string(file.Data) != id {
			t.Fatal(id, file)
		}
	}
}

type stalledBrowser struct {
	*httptest.ResponseRecorder
	ctx     context.Context
	writing bool
}

func (w *stalledBrowser) Write([]byte) (int, error) {
	w.writing = true
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

func TestBoxFileBufferedLimits(t *testing.T) {
	f := newAPI(t)
	for _, id := range []string{"a", "b", "c"} {
		f.s.State.Box(hub.Box{Box: id, Phase: "running"})
	}
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, id string, q boxes.FileRequest) boxes.FileResult {
			reads++
			file := coordapi.FileContents{Size: 1, Data: []byte("x")}
			if q.Picture {
				file.Media = "image/png"
			}
			return boxes.FileResult{File: file, Close: func() {}}
		}}
		serve := func(ctx context.Context, w http.ResponseWriter, id, kind string) {
			r := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
			if kind == "picture" {
				r.Header.Set("Sec-Fetch-Dest", "image")
			}
			f.s.serveBoxFile(w, r, fileTarget{"box:" + id, "/x"}, "", kind == "text")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		hold := func(id, kind string) context.CancelFunc {
			t.Helper()
			browser, leave := context.WithCancel(ctx)
			w := &stalledBrowser{ResponseRecorder: httptest.NewRecorder(), ctx: browser}
			go func() {
				defer func() {
					if p := recover(); p != http.ErrAbortHandler {
						t.Errorf("disconnected browser: %v", p)
					}
				}()
				serve(browser, w, id, kind)
			}()
			synctest.Wait()
			if !w.writing || w.Code != 200 {
				t.Fatalf("%s %s didn't start sending: HTTP %d", id, kind, w.Code)
			}
			return leave
		}
		busy := func(id, kind string) {
			t.Helper()
			before, start := reads, time.Now()
			w := httptest.NewRecorder()
			serve(ctx, w, id, kind)
			if w.Code != 503 || !strings.Contains(w.Body.String(), "Too many files") || time.Since(start) != 3*time.Second || reads != before {
				t.Errorf("%s %s: HTTP %d after %v, extra reads %d", id, kind, w.Code, time.Since(start), reads-before)
			}
		}
		leave := hold("a", "picture")
		for range 3 {
			hold("a", "picture")
		}
		busy("a", "picture")
		for range 4 {
			hold("b", "picture")
		}
		// A third box has no buffered files of its own.
		busy("c", "picture")
		busy("c", "text")
		w := httptest.NewRecorder()
		serve(ctx, w, "a", "download")
		if w.Code != 200 || w.Body.String() != "x" {
			t.Fatal("buffered pictures blocked a download")
		}
		// A waiting picture can use the place immediately on disconnect.
		time.AfterFunc(time.Second, leave)
		start := time.Now()
		w = httptest.NewRecorder()
		serve(ctx, w, "c", "picture")
		if w.Code != 200 || w.Body.String() != "x" || time.Since(start) != time.Second {
			t.Fatalf("after disconnect: HTTP %d after %v", w.Code, time.Since(start))
		}
		hold("c", "text")
		busy("a", "picture")
	})
}

func TestBoxFileSlowText(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b", Phase: "running"})
	synctest.Test(t, func(t *testing.T) {
		body := bytes.Repeat([]byte("line"), coordapi.FilePreviewLimit/4)
		for _, encoding := range []string{"identity", "gzip"} {
			closed := false
			f.s.Boxes = &Boxes{FileOut: func(ctx context.Context, id string, q boxes.FileRequest) boxes.FileResult {
				d, ok := ctx.Deadline()
				if !ok || time.Until(d) != 30*time.Second || q.Picture || q.Download {
					t.Fatalf("missing text read deadline: %v, %+v", d, q)
				}
				time.Sleep(4 * time.Second)
				return boxes.FileResult{
					File:  coordapi.FileContents{Kind: "text", Size: int64(len(body)), Data: body},
					Close: func() { closed = true },
				}
			}}
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Accept-Encoding", encoding)
			w := &slowFileWriter{ResponseRecorder: httptest.NewRecorder(), check: func(n int, until time.Time) {
				if !closed || n > coordapi.FileChunkSize || time.Until(until) != 30*time.Second {
					t.Fatalf("%s: write of %d bytes with %v left, closed %t", encoding, n, time.Until(until), closed)
				}
			}}
			start := time.Now()
			f.s.serveBoxFile(w, r, fileTarget{"box:b", "/log"}, "t.version", true)
			got := w.Body.Bytes()
			if encoding == "gzip" {
				z, err := gzip.NewReader(w.Body)
				check(t, err)
				got, err = io.ReadAll(z)
				check(t, err)
				check(t, z.Close())
			}
			if !bytes.Equal(got, body) || !w.until.IsZero() || time.Since(start) <= 30*time.Second {
				t.Fatalf("%s: got %d bytes in %v, deadline %v", encoding, len(got), time.Since(start), w.until)
			}
		}
	})
}
