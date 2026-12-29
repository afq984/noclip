package api

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/uploads"
)

func TestBlobCapabilityOriginReplayAndRevocation(t *testing.T) {
	f := newAPI(t)
	ctx := t.Context()
	c, err := uploads.New(ctx, f.s.Store, blob.DefaultLimits(), nil)
	if err != nil {
		t.Fatal(err)
	}
	f.s.Uploads = c
	f.s.TailscaleLogins = []string{"owner@example.invalid"}
	connectRequest := func(method, path, origin, login string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://hub.test"+path, bytes.NewReader(data))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if login != "" {
			r.Header.Set("Tailscale-User-Login", login)
		}
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	const owner = "owner@example.invalid"
	contents := []byte("fixture attachment")
	u, err := c.BeginBlob(ctx, f.device.ID, agentwire.BlobPut{Name: "résumé + invoice\u202egnp.sh", Bytes: int64(len(contents)), SHA256: fmt.Sprintf("%x", sha256.Sum256(contents))}, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	x := &connection{s: f.s, device: f.device.ID}
	path := x.uploadURL(u)
	for _, tc := range []struct {
		test, origin, login string
		status              int
	}{
		{"foreign origin", "https://elsewhere.test", owner, http.StatusForbidden},
		{"missing origin", "", owner, http.StatusForbidden},
		{"foreign login", "https://hub.test", "another@example.invalid", http.StatusForbidden},
		{"ready", "https://hub.test", owner, http.StatusCreated},
		{"replayed", "https://hub.test", owner, http.StatusConflict},
	} {
		t.Run(tc.test, func(t *testing.T) {
			if r := connectRequest(http.MethodPut, path, tc.origin, tc.login, contents); r.Code != tc.status {
				t.Fatalf("upload status=%d want %d", r.Code, tc.status)
			}
		})
	}
	url := x.blobURL(u.File.Blob)
	// The same device is told the same URL again, so that its browser's copy serves:
	// it runs out at a whole 12 hours, not a day after it was made.
	exp, err := strconv.ParseInt(strings.Split(url, ".")[1], 10, 64)
	if err != nil || exp%(12*60*60) != 0 {
		t.Fatal("the URL's expiry moves with the clock", url, err)
	}
	states, err := x.blobStates(ctx, c, []string{u.File.Blob, "blb_aaaaaaaaaaaaaaaa"})
	if err != nil || states[0].State != "ready" || states[0].URL != url || states[0].Bytes != int64(len(contents)) ||
		states[1] != (blobState{Blob: "blb_aaaaaaaaaaaaaaaa", State: "gone"}) {
		t.Fatalf("%+v %v, want %s", states, err, url)
	}
	get := func() *httptest.ResponseRecorder { return connectRequest(http.MethodGet, url, "", owner, nil) }
	r := get()
	if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), contents) {
		t.Fatalf("download status=%d", r.Code)
	}
	headers := r.Result().Header
	if headers.Get("Content-Security-Policy") != "default-src 'none'; img-src 'self'; sandbox" ||
		headers.Get("X-Content-Type-Options") != "nosniff" ||
		headers.Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		headers.Get("Referrer-Policy") != "no-referrer" ||
		headers.Get("Cache-Control") != "private, max-age=31536000, immutable" ||
		!strings.Contains(headers.Get("Content-Disposition"), "filename*=UTF-8''r%C3%A9sum%C3%A9%20%2B%20invoice%5Cu202egnp.sh") {
		t.Fatal("download headers do not match attachment policy")
	}
	if got := connectRequest(http.MethodGet, url, "https://other.test", owner, nil); got.Code != 403 {
		t.Fatal("foreign Origin loaded the blob")
	}
	if err := f.s.Auth.Revoke(ctx, f.device.ID); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.Code != 403 {
		t.Fatal("revoked token downloaded the blob")
	}
}

func TestBeginUpload(t *testing.T) {
	f := newAPI(t)
	files, err := uploads.New(t.Context(), f.s.Store, blob.DefaultLimits(), nil)
	check(t, err)
	f.s.Uploads = files
	ws, _ := connectWelcome(t, f)
	send(t, ws, map[string]any{"t": "blob.begin", "id": "begin", "name": "notes.txt", "media": "text/plain", "bytes": 1, "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("a")))})
	reply := read(t, ws)
	if get[string](reply, "t") != "blob.ready" || !uploads.ValidBlob(get[string](reply, "blob")) || get[string](reply, "put") == "" {
		t.Fatal(string(raw(reply)))
	}
}

// An open page asks what became of its files, and gets new addresses for them.
func TestBlobQuery(t *testing.T) {
	f := newAPI(t)
	c, err := uploads.New(t.Context(), f.s.Store, blob.DefaultLimits(), nil)
	check(t, err)
	f.s.Uploads = c
	ws, _ := connectWelcome(t, f)
	send(t, ws, map[string]any{"t": "blob.query", "id": "q", "blobs": []string{"blb_aaaaaaaaaaaaaaaa"}})
	if got := string(raw(read(t, ws))); !strings.Contains(got, `"t":"blob.states"`) || !strings.Contains(got, `"state":"gone"`) {
		t.Fatal(got)
	}
	send(t, ws, map[string]any{"t": "blob.query", "id": "r", "blobs": make([]string, blobsAsked+1)})
	if got := string(raw(read(t, ws))); !strings.Contains(got, `"code":"bad_request"`) {
		t.Fatal(got)
	}
}
