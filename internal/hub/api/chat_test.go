package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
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

func TestConversationChatMetadataFitsFiftySlots(t *testing.T) {
	cards := make([]chatMeta, 50)
	for i := range cards {
		cards[i] = chatMeta{
			Msg: fmt.Sprintf("msg_%016d", i), Dir: "in", At: 1800000000000, State: "read",
			ReplyTo: "msg_abcdefghijklmnop", AutoReply: true,
			Slot:        &agentwire.LastText{Key: "claude/fixture", Event: fmt.Sprintf("%d:0", i)},
			Attachments: []attachment{{Name: "fixture.log", URL: "/v1/blob/fixture"}},
		}
	}
	page := map[string]json.RawMessage{"events": json.RawMessage(`["` + strings.Repeat("a", (60<<10)-15) + `"]`)}
	if extra := fitPageChat(page, cards); len(extra) > 0 {
		t.Fatalf("50 slots should fit with inline refs, got %d extra", len(extra))
	}
	full, _ := json.Marshal(page)
	if len(full) > 64<<10 {
		t.Fatalf("frame exceeds its limit: %d bytes", len(full))
	}
	meta := get[[]chatMeta](page, "chat")
	missing := get[[]string](page, "chatMissing")
	if len(meta) == 0 || len(missing) == 0 || len(meta)+len(missing) != len(cards) {
		t.Fatalf("%d metadata rows + %d refs, want 50 slots", len(meta), len(missing))
	}
	for i, row := range meta {
		if len(row.Attachments) != 0 || row.Msg != cards[i].Msg {
			t.Fatalf("metadata was not trimmed in order: %+v", row)
		}
	}
	for i, msg := range missing {
		if msg != cards[len(meta)+i].Msg {
			t.Fatalf("unexpected trailing reference %q", msg)
		}
	}
}
