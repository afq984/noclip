package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/changes"
)

// reviews says the hub offers presented changes, in every box.
func (s *Server) reviews() bool { return s.Boxes != nil && s.Boxes.Attach != nil }

func (x *connection) changeRequest(id, op string, req map[string]json.RawMessage) {
	box := get[string](req, "box")
	if !x.s.reviews() {
		x.err(id, "not_supported")
		return
	}
	if !x.limit(true) {
		x.err(id, "rate_limited")
		return
	}
	select {
	case x.opens <- struct{}{}:
	default:
		x.err(id, "busy")
		return
	}
	go func() {
		defer func() { <-x.opens }()
		db := x.s.Store
		fail := func(err error) {
			if errors.Is(err, sql.ErrNoRows) {
				x.err(id, "not_found")
			} else {
				x.err(id, "busy")
			}
		}
		if op == "change.list" {
			agent := get[string](req, "agent")
			if agent == "" || len(agent) > 64 {
				x.err(id, "bad_request")
				return
			}
			listed, err := changes.Listed(x.ctx, db, box, agent)
			if err != nil {
				fail(err)
				return
			}
			x.reply(id, struct {
				T string `json:"t"`
				changes.List
			}{"change.listed", listed}, 0)
			return
		}
		change := get[string](req, "change")
		n, ok := changes.Number(change)
		if !ok {
			x.err(id, "bad_request")
			return
		}
		if op == "change.delete" {
			if err := changes.Delete(x.ctx, db, box, n); err != nil {
				fail(err)
				return
			}
			// Other tabs, even on the same device, have their own open views.
			x.s.connMu.Lock()
			for c, socket := range x.s.conns {
				if c != x.c && socket.reviews != nil {
					socket.reviews.push(map[string]string{"t": "change.deleted", "box": box, "change": change}, 0)
				}
			}
			x.s.connMu.Unlock()
			x.reply(id, map[string]string{"t": "ok"}, 0)
			return
		}
		rev := get[int](req, "revision")
		if rev < 1 {
			x.err(id, "bad_request")
			return
		}
		latest, err := changes.Latest(x.ctx, db, box, n, rev)
		if err != nil {
			fail(err)
			return
		}
		expires := time.Now().Add(fileTicketLife)
		ticket := func(part string) string {
			q := url.Values{"box": {box}, "change": {change}, "revision": {strconv.Itoa(rev)}, "part": {part}}
			q.Set("t", x.s.blobToken("change", q.Encode(), x.device, expires, ""))
			return "/v1/change?" + q.Encode()
		}
		x.reply(id, map[string]any{"t": "change.content", "latest": latest, "content": ticket("content"), "comments": ticket("comments")}, 0)
	}()
}

var reviewReads = make(chan struct{}, 4)

func (s *Server) serveChange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(405)
		return
	}
	q := r.URL.Query()
	box, part := q.Get("box"), q.Get("part")
	if !s.reviews() {
		w.WriteHeader(404)
		return
	}
	ctx := r.Context()
	token := q.Get("t")
	q.Del("t")
	if _, ok := s.validBlobToken(ctx, token, "change", q.Encode(), "", fileTicketLife); !ok {
		w.WriteHeader(403)
		return
	}
	select {
	case reviewReads <- struct{}{}:
		defer func() { <-reviewReads }()
	default:
		w.WriteHeader(503)
		return
	}
	n, _ := changes.Number(q.Get("change"))
	rev, _ := strconv.Atoi(q.Get("revision"))
	var data any
	var err error
	if part == "content" {
		data, err = changes.Read(ctx, s.Store, box, n, rev)
	} else {
		data, err = boxes.ChangeComments(ctx, s.Store, box, n, rev)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		w.WriteHeader(404)
	case errors.Is(err, changes.ErrUnreadable):
		w.WriteHeader(422)
	case err != nil:
		w.WriteHeader(503)
	default:
		writeJSON(w, 200, data)
	}
}
