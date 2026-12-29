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
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/uploads"
)

func (x *connection) chatRequest(t, id, m, term string, req map[string]json.RawMessage) bool {
	switch t {
	case "chat.set", "chat.send", "chat.answer", "chat.cancel", "chat.delete", "chat.seen", "chat.get", "chat.history", "blob.begin", "blob.query":
	default:
		return false
	}
	if x.s.Chat == nil {
		x.err(id, "chat_unavailable")
		return true
	}
	s := x.s.Chat
	c := s.Chat()
	ctx := x.ctx
	a, _, _ := x.s.State.Get(m, term)
	if a.Term == "" {
		a.M, a.Term = m, term
	}
	ref := hub.AgentRef{M: m, Term: term}
	msg := get[string](req, "msg")
	cid := get[string](req, "cid")
	var err error
	switch t {
	case "chat.set":
		var on *bool
		if json.Unmarshal(req["on"], &on) != nil || on == nil || m == "" || term == "" {
			err = agentwire.Refuse("bad_request")
			break
		}

		err = s.SetChat(ctx, a, x.device, *on)
		if err == nil {
			x.reply(id, map[string]any{"t": "ok"}, 0)
		}
	case "chat.send":
		var data agentwire.Send
		if err = decodeChat(req, &data); err != nil {
			break
		}
		// Construct the allowed device request explicitly. Socket-only fields
		// are never forwarded through this entry point.
		var result channel.Message
		result, err = s.SendOwner(ctx, a, x.device, agentwire.Send{CID: cid, Body: data.Body, Attachments: data.Attachments, ReplyTo: data.ReplyTo})
		if err == nil {
			x.reply(id, x.chatFrame(result), 0)
		}
	case "chat.answer":
		var data struct {
			Picks []int
			Text  string
		}
		if err = decodeChat(req, &data); err != nil {
			break
		}
		var result channel.Message
		result, err = s.AnswerOwner(ctx, x.device, cid, agentwire.ChatAnswer{To: msg, Picks: data.Picks, Text: data.Text})
		if err == nil {
			x.reply(id, x.chatFrame(result), 0)
		}
	case "chat.cancel":
		var result channel.Message
		result, err = c.Cancel(ctx, msg)
		if err == nil {
			x.reply(id, x.chatFrame(result), 0)
		}
	case "chat.delete":
		var deleted []channel.Deleted
		deleted, err = c.Delete(ctx, msg, get[string](req, "thread"))
		if err == nil {
			s.Signal()
			x.reply(id, map[string]any{"t": "ok", "deleted": len(deleted)}, 0)
			for _, d := range deleted {
				split := strings.LastIndexByte(d.Peer, '/')
				if split <= 0 || split == len(d.Peer)-1 {
					continue
				}
				machine, terminal := d.Peer[:split], d.Peer[split+1:]
				if coord, ok := x.s.Coords.Get(machine); ok {
					call, done := context.WithTimeout(ctx, time.Second)
					_ = coord.Call(call, "files.delete", map[string]string{"term": terminal, "msg": d.Msg}, nil)
					done()
				}
			}
		}
	case "chat.seen":
		err = c.Seen(ctx, ref, get[string](req, "upTo"))
	case "chat.get":
		ids := get[[]string](req, "msgs")
		if len(ids) > pageChatRefBatch || ids == nil {
			err = agentwire.Refuse("bad_request")
			break
		}
		if raw, ok := req["peer"]; ok {
			var scope struct{ M, Key string }
			if json.Unmarshal(raw, &scope) != nil || scope.M == "" || scope.Key == "" {
				err = agentwire.Refuse("bad_request")
				break
			}
			var facts []channel.PeerMessage
			facts, err = x.peerChat(scope.M, scope.Key, ids)
			if err == nil {
				records, missing := fitPeerChat(facts, 60<<10)
				x.reply(id, map[string]any{"t": "chat.page", "msgs": []any{},
					"peerChat": records, "more": len(missing) != 0}, 3)
			}
			break
		}
		var rows []channel.Message
		rows, err = c.Get(ctx, ids)
		if err == nil {
			x.chatPage(id, rows, false, false, 0)
		}
	case "chat.history":
		var rows []channel.Message
		var more, bounded bool
		before, limit := get[string](req, "before"), get[int](req, "limit")
		skipTails := get[[]string](req, "skipTails")
		switch window := get[*channel.HistoryWindow](req, "window"); {
		case get[bool](req, "tail"):
			rows, more, err = c.HistoryTail(ctx, ref, get[string](req, "conv"), before, limit)
		case window != nil:
			rows, more, bounded, err = c.WindowHistory(ctx, ref, *window, before, limit, skipTails)
		default:
			rows, more, err = c.HistoryPage(ctx, ref, get[*string](req, "conv"), before, limit, skipTails)
		}
		if err == nil {
			x.chatPage(id, rows, more, bounded, 3)
		}
	case "blob.begin":
		var data struct {
			Name, Media, SHA256 string
			Bytes               *int64
		}
		if err = decodeChat(req, &data); err != nil {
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
	if err != nil && id != "" {
		var unavailable channel.Unavailable
		var refusal *agentwire.Refusal
		switch {
		case errors.As(err, &unavailable):
			x.reply(id, map[string]any{"t": "err", "code": "chat_unavailable", "detail": map[string]string{"reason": unavailable.Reason}}, 0)
		case errors.As(err, &refusal):
			x.err(id, refusal.Code)
		default:
			x.err(id, "internal")
		}
	}
	return true
}

const pageChatBudget = 4 << 10
const pageChatRefBatch = 50

func (x *connection) peerChat(machine, key string, ids []string) ([]channel.PeerMessage, error) {
	if x.s.Chat == nil || len(ids) == 0 || machine == "" || key == "" {
		return nil, nil
	}
	facts, err := x.s.Chat.Chat().PeerMessages(x.ctx, machine, key, ids)
	if err != nil || len(facts) == 0 {
		return facts, err
	}
	labels := channel.Labels(machine, x.s.State.All())
	for i := range facts {
		p := &facts[i]
		p.To = agentwire.CleanLabel(labels[p.Recipient])
		if p.To == "" {
			p.To = agentwire.Clip(strings.TrimPrefix(p.Recipient, "agent:"+machine+"/"), 32)
		}
	}
	return facts, nil
}

func (x *connection) pagePeerChat(machine, key string, page map[string]json.RawMessage, budget int) []string {
	if x.s.Chat == nil {
		return nil
	}
	events := get[[]struct {
		Channel *struct {
			Msgs []struct {
				Msg   string
				Owner bool
			}
		}
	}](page, "events")
	var ids []string
	for _, ev := range events {
		if ev.Channel == nil {
			continue
		}
		for _, m := range ev.Channel.Msgs {
			if !m.Owner {
				ids = append(ids, m.Msg)
			}
		}
	}
	facts, err := x.peerChat(machine, key, ids)
	if err != nil {
		return nil
	}
	records, missing := fitPeerChat(facts, budget)
	if len(records) > 0 {
		page["peerChat"], _ = json.Marshal(records)
	}
	return missing
}

func fitPeerChat(facts []channel.PeerMessage, budget int) (map[string]json.RawMessage, []string) {
	records := map[string]json.RawMessage{}
	var missing []string
	size := len(`,"peerChat":{}`)
	for _, fact := range facts {
		row, _ := json.Marshal(fact)
		key, _ := json.Marshal(fact.Msg)
		// Count both the field name and the enclosing JSON syntax.
		n := len(key) + len(row) + 1
		if len(records) != 0 {
			n++
		}
		if size+n > budget {
			missing = append(missing, fact.Msg)
			continue
		}
		records[fact.Msg] = row
		size += n
	}
	return records, missing
}

func decodeChat(req map[string]json.RawMessage, v any) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return agentwire.Refuse("bad_request")
	}
	return nil
}

type attachment struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Media  string `json:"media"`
	Kind   string `json:"kind"`
	Bytes  int64  `json:"bytes"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Frames int    `json:"frames,omitempty"`
	URL    string `json:"url"`
}

type chatMessage struct {
	channel.Message
	Attachments []attachment `json:"attachments"`
}

func (x *connection) attachments(files []agentwire.File) []attachment {
	result := make([]attachment, 0, len(files))
	for _, f := range files {
		kind := "text"
		if strings.HasPrefix(f.Media, "image/") {
			kind = "image"
		}
		result = append(result, attachment{f.Blob, agentwire.FilenameDisplay(f.Name), f.Media, kind, f.Bytes, f.Width, f.Height, f.Frames, x.blobURL(f.Blob)})
	}
	return result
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

func (x *connection) blobStates(ctx context.Context, c *channel.Channel, ids []string) ([]blobState, error) {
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

func (x *connection) chatFrame(m channel.Message) map[string]any {
	return map[string]any{"t": "chat.msg", "version": m.Version, "msg": chatMessage{m, x.attachments(m.Attachments)}}
}

func (x *connection) chatPage(id string, rows []channel.Message, more, bounded bool, priority int) {
	msgs := make([]chatMessage, 0, len(rows))
	size := 2 // JSON array brackets
	for _, m := range rows {
		row := chatMessage{m, x.attachments(m.Attachments)}
		raw, _ := json.Marshal(row)
		// Reserve space for the envelope. Advance using the last transmitted row.
		if len(msgs) > 0 && size+1+len(raw) >= 60<<10 {
			more, bounded = true, false
			break
		}
		size += 1 + len(raw)
		msgs = append(msgs, row)
	}
	x.reply(id, map[string]any{"t": "chat.page", "msgs": msgs, "more": more, "bounded": bounded}, priority)
}

func (x *connection) resumeChat(req map[string]json.RawMessage) {
	if x.s.Chat == nil {
		return
	}
	p := get[struct{ Since *int64 }](req, "chat")
	x.chatPaused = false
	sent := x.chatVersion
	x.chatVersion = 0
	current, err := x.s.Chat.Chat().Version(x.ctx)
	if err != nil {
		return
	}
	x.chatVersion = current
	if p.Since != nil && *p.Since >= 0 && *p.Since <= current {
		x.chatVersion = *p.Since
	}
	if x.resumed {
		x.chatVersion = sent // a later resume neither moves the hub's place nor skips to the end
	}
	x.out.push(map[string]any{"t": "chat.ready", "since": x.chatVersion}, 0)
}

func (x *connection) catchupChat() {
	if x.s.Chat == nil || x.chatPaused {
		return
	}
	c := x.s.Chat.Chat()
	rows, more, err := c.Since(x.ctx, x.chatVersion)
	if err != nil {
		return
	}
	for _, m := range rows {
		x.out.push(x.chatFrame(m), 0)
		x.chatVersion = m.Version
	}
	if more {
		x.chatPaused = true
		x.out.push(map[string]any{"t": "chat.more", "since": x.chatVersion}, 0)
	}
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
	if s.Chat == nil || !uploads.ValidBlob(id) {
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
	c := s.Chat.Chat()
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
	c := s.Chat.Chat()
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

func (s *Server) RefreshChat(ctx context.Context) {
	if s.Chat == nil {
		return
	}
	for _, a := range s.State.All() {
		if a.Stale || !s.State.Ready(a.M) {
			continue
		}
		view, n, q, line, err := s.Chat.AgentChat(ctx, a)
		if err == nil {
			s.State.SetChat(a.M, a.Term, view, n, q, line)
		}
	}
}
