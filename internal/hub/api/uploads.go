package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/uploads"
)

func (x *connection) uploadRequest(t, id string, req map[string]json.RawMessage) {
	c := x.s.Uploads
	if c == nil {
		x.err(id, "not_supported")
		return
	}
	ctx := x.ctx
	var err error
	switch t {
	case "blob.begin":
		var data struct {
			Name, Media, SHA256 string
			Bytes               *int64
		}
		if err = decodeRequest(req, &data); err != nil {
			break
		}
		if data.Bytes == nil {
			err = agentwire.Refuse("bad_request")
			break
		}
		var u uploads.Upload
		u, err = c.BeginBlob(ctx, x.device, agentwire.BlobPut{Name: data.Name, Bytes: *data.Bytes, SHA256: data.SHA256}, data.Media)
		if err == nil {
			x.reply(id, map[string]any{"t": "blob.ready", "blob": u.File.Blob, "put": x.uploadURL(u)}, 0)
		}
	case "blob.query":
		ids := get[[]string](req, "blobs")
		if len(ids) == 0 || len(ids) > blobsAsked {
			err = agentwire.Refuse("bad_request")
			break
		}
		var states []blobState
		if states, err = x.blobStates(ctx, c, ids); err == nil {
			x.reply(id, map[string]any{"t": "blob.states", "blobs": states}, 0)
		}
	}
	if err != nil {
		var refusal *agentwire.Refusal
		if errors.As(err, &refusal) {
			x.err(id, refusal.Code)
		} else {
			x.err(id, "internal")
		}
	}
}

// blobURL is where this device reads a blob. It is one and the same for 12
// hours, and good for 12 to 24, so that a browser keeps what it read.
func (x *connection) blobURL(id string) string {
	expires := time.Now().Truncate(12 * time.Hour).Add(24 * time.Hour)
	return "/v1/blob/" + id + "?t=" + x.s.blobToken("blob", id, x.device, expires, "")
}

const blobsAsked = 20 // by one blob.query

type blobState struct {
	Blob   string `json:"blob"`
	State  string `json:"state"` // ready, pending or gone
	Name   string `json:"name,omitempty"`
	Media  string `json:"media,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	URL    string `json:"url,omitempty"`
}

func (x *connection) blobStates(ctx context.Context, c *uploads.Store, ids []string) ([]blobState, error) {
	out := make([]blobState, len(ids))
	for i, id := range ids {
		out[i] = blobState{Blob: id, State: "gone"}
		u, ok, err := c.State(ctx, x.device, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		f := u.File
		out[i] = blobState{Blob: id, State: u.State, Name: agentwire.FilenameDisplay(f.Name), Media: f.Media,
			Bytes: f.Bytes, Width: f.Width, Height: f.Height}
		if u.State == "ready" {
			out[i].URL = x.blobURL(id)
		}
	}
	return out, nil
}

func (x *connection) uploadURL(u uploads.Upload) string {
	binding := uploadBinding(u)
	token := x.s.blobToken("upload", u.File.Blob, x.device, time.Now().Add(10*time.Minute), binding) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(binding))
	return "/v1/blob/" + u.File.Blob + "?u=" + token
}

func uploadBinding(u uploads.Upload) string {
	return "\x00" + u.File.SHA256 + "\x00" + strconv.FormatInt(u.File.Bytes, 10)
}

func (s *Server) blobToken(purpose, id, device string, expires time.Time, binding string) string {
	key, _ := base64.RawURLEncoding.DecodeString(s.Auth.Info().HMACKey)
	exp := strconv.FormatInt(expires.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	fmt.Fprint(mac, purpose, "\x00", id, "\x00", device, "\x00", exp, binding)
	return device + "." + exp + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

func (s *Server) validBlobToken(ctx context.Context, token, purpose, id, binding string, maxAge time.Duration) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "dev_") {
		return "", false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	now := time.Now()
	until := time.Unix(exp, 0)
	if err != nil || !until.After(now) || until.After(now.Add(maxAge)) ||
		!hmac.Equal([]byte(token), []byte(s.blobToken(purpose, id, parts[0], until, binding))) {
		return "", false
	}
	var valid bool
	err = s.Store.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM devices WHERE id=? AND revoked_at IS NULL)`, parts[0]).Scan(&valid)
	return parts[0], err == nil && valid
}

func (s *Server) serveBlob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/blob/")
	if s.Uploads == nil || !uploads.ValidBlob(id) {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPut:
		s.putBlob(w, r, id)
	case http.MethodGet:
		s.getBlob(w, r, id)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) putBlob(w http.ResponseWriter, r *http.Request, id string) {
	fail := func(status int, code string) { writeJSON(w, status, map[string]string{"code": code}) }
	c := s.Uploads
	u, err := c.Blob(r.Context(), id)
	if err != nil {
		fail(403, "forbidden")
		return
	}
	token := r.URL.Query().Get("u")
	split := strings.LastIndexByte(token, '.')
	if split < 0 {
		fail(403, "forbidden")
		return
	}
	binding, err := base64.RawURLEncoding.DecodeString(token[split+1:])
	if err != nil {
		fail(403, "forbidden")
		return
	}
	device, ok := s.validBlobToken(r.Context(), token[:split], "upload", id, string(binding), 10*time.Minute)
	if !ok || u.Upl != device {
		fail(403, "forbidden")
		return
	}
	if u.State != "pending" {
		fail(409, "conflict")
		return
	}
	if uploadBinding(u) != string(binding) {
		fail(403, "forbidden")
		return
	}
	if r.ContentLength != u.File.Bytes {
		fail(400, "bad_attachment")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, u.File.Bytes))
	if err != nil {
		fail(400, "bad_attachment")
		return
	}
	file, err := c.FinishBlob(r.Context(), u, data)
	if err != nil {
		var e *agentwire.Refusal
		if !errors.As(err, &e) {
			fail(507, "storage_full")
			return
		}
		status := map[string]int{"bad_attachment": 400, "forbidden": 403, "conflict": 409, "too_large": 413, "bad_type": 415, "storage_full": 507}[e.Code]
		if status == 0 {
			status = 400
		}
		fail(status, e.Code)
		return
	}
	writeJSON(w, 201, struct {
		Blob   string `json:"blob"`
		Media  string `json:"media"`
		Bytes  int64  `json:"bytes"`
		SHA    string `json:"sha256"`
		Width  int    `json:"width,omitempty"`
		Height int    `json:"height,omitempty"`
		Frames int    `json:"frames,omitempty"`
	}{file.Blob, file.Media, file.Bytes, file.SHA256, file.Width, file.Height, file.Frames})
}

func (s *Server) getBlob(w http.ResponseWriter, r *http.Request, id string) {
	c := s.Uploads
	ctx := r.Context()
	if _, ok := s.validBlobToken(ctx, r.URL.Query().Get("t"), "blob", id, "", 24*time.Hour); !ok {
		w.WriteHeader(403)
		return
	}
	u, err := c.Blob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && u.State == "pending" {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		w.WriteHeader(500)
		return
	}
	if u.State == "deleted" {
		w.WriteHeader(410)
		return
	}
	file, err := c.OpenBlob(id)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer file.Close()
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, max-age=31536000, immutable") // an ID's bytes never change
	h.Set("Content-Type", u.File.Media)
	h.Set("Content-Disposition", "inline")
	if u.File.Media == "text/plain" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("Content-Disposition", attachmentDisposition(u.File.Name))
	}
	h.Set("Content-Length", strconv.FormatInt(u.File.Bytes, 10))
	_, _ = io.Copy(w, file)
}

func attachmentDisposition(name string) string {
	name = agentwire.FilenameDisplay(name)
	fallback := strings.Map(func(r rune) rune {
		if r > 127 {
			return '_'
		}
		return r
	}, name)
	base := mime.FormatMediaType("attachment", map[string]string{"filename": fallback})
	return base + "; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
}
