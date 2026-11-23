package api

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/channel"
)

func TestBlobCapabilityOriginReplayAndRevocation(t *testing.T) {
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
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
	u, err := c.BeginBlob(ctx, f.device.ID, agentwire.BlobPut{Name: "résumé + note.txt", Bytes: int64(len(contents)), SHA256: fmt.Sprintf("%x", sha256.Sum256(contents))}, "text/plain")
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
	url := x.attachments([]agentwire.File{{Blob: u.File.Blob, Media: "text/plain"}})[0].URL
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
		headers.Get("Cache-Control") != "private, max-age=3600" ||
		!strings.Contains(headers.Get("Content-Disposition"), "filename*=UTF-8''r%C3%A9sum%C3%A9%20%2B%20note.txt") {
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
