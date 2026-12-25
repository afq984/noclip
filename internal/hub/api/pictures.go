package api

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/afq984/noclip/internal/transcript"
)

// The pictures of a host agent's tool results, which the hub serves from the
// session file they are in.

func pictureBinding(at transcript.ImageAt) string {
	return url.Values{"s": {at.Session}, "o": {strconv.FormatInt(at.Row, 10)}, "c": {at.Call}, "n": {strconv.Itoa(at.N)}}.Encode()
}

// pictureURL stays the same for 12 hours and is valid 12 to 24, as a blob's.
func (x *connection) pictureURL(at transcript.ImageAt) string {
	expires, binding := time.Now().Truncate(12*time.Hour).Add(24*time.Hour), pictureBinding(at)
	return "/v1/picture?" + binding + "&t=" + x.s.blobToken("picture", binding, x.device, expires, "")
}

func (v *boxView) linkPictures(event transcript.Event) {
	if r := event.Result; r != nil {
		for i := range r.Images {
			if at := r.Images[i].At; at != nil && at.Session != "" {
				r.Images[i].URL = v.x.pictureURL(*at)
			}
		}
	}
	if event.Text != nil {
		for i := range event.Text.Links {
			if seen := event.Text.Links[i].Seen; seen != nil && seen.At != nil {
				picture := *seen
				picture.URL = v.x.pictureURL(*seen.At)
				event.Text.Links[i].Seen = &picture
			}
		}
	}
}

func (s *Server) servePicture(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	row, errRow := strconv.ParseInt(q.Get("o"), 10, 64)
	n, errN := strconv.Atoi(q.Get("n"))
	at := transcript.ImageAt{Session: q.Get("s"), Row: row, Call: q.Get("c"), N: n}
	if errRow != nil || errN != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, ok := s.validBlobToken(r.Context(), q.Get("t"), "picture", pictureBinding(at), "", 24*time.Hour); !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if s.Boxes == nil || s.Boxes.Picture == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	data, media, err := s.Boxes.Picture(r.Context(), at)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", media)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Write(data)
}
