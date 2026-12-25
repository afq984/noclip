package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/fileview"
	"github.com/afq984/noclip/internal/transcript"
)

// A picture's address serves that picture, to the device it was made for.
func TestSessionPictures(t *testing.T) {
	f := newAPI(t)
	want := transcript.ImageAt{Session: "s", Row: 7, Call: "toolu_1", N: 1}
	f.s.Boxes = &Boxes{Files: &fileview.Pool{}, Picture: func(_ context.Context, at transcript.ImageAt) ([]byte, string, error) {
		if at != want {
			return nil, "", errors.New("no such picture")
		}
		return []byte("pixels"), "image/png", nil
	}}
	x := &connection{s: f.s, device: f.device.ID}
	at := want
	// What the app gets for a host agent's entries.
	filed := []transcript.Event{
		{Result: &transcript.ToolResult{Images: []transcript.Image{{At: &at}, {}}}},
		{Text: &transcript.Text{Links: []transcript.Link{{Seen: &transcript.Image{At: &at}}, {}}}},
	}
	events := transcript.Copy(filed)
	v := &boxView{x: x, m: hostMachine}
	for _, event := range events {
		v.linkPictures(event)
	}
	url := events[0].Result.Images[0].URL
	if url == "" || events[0].Result.Images[1].URL != "" || events[1].Text.Links[0].Seen.URL != url {
		t.Fatalf("%q %+v", url, events)
	}
	if filed[0].Result.Images[0].URL != "" || filed[1].Text.Links[0].Seen.URL != "" {
		t.Error("the address is in what the view keeps")
	}
	get := func(url string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://hub.test"+url, nil))
		return w
	}
	if w := get(url); w.Code != 200 || w.Body.String() != "pixels" || w.Header().Get("Content-Type") != "image/png" ||
		!strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Error(w.Code, w.Header(), w.Body)
	}
	for what, other := range map[string]string{
		"another row":    strings.Replace(url, "o=7", "o=8", 1),
		"another call":   strings.Replace(url, "toolu_1", "toolu_2", 1),
		"no token":       url[:strings.Index(url, "&t=")],
		"another device": url[:strings.Index(url, "&t=")] + "&t=dev_other" + url[strings.Index(url, "&t=")+3:],
	} {
		if w := get(other); w.Code != 403 {
			t.Error(what, w.Code)
		}
	}
	want.N = 0
	if w := get(url); w.Code != 404 {
		t.Error("gone from the file", w.Code)
	}
	f.s.Boxes.Picture = nil
	if w := get(url); w.Code != 404 {
		t.Error("with host agents off", w.Code)
	}
}
