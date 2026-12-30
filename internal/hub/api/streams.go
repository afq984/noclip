package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"log"
	"strings"
	"time"
)

func randomNonce() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic("random source unavailable")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type localReader interface {
	OpenStream(context.Context, conv.OpenRequest) (conv.OpenReply, error)
	Read(context.Context, conv.ReadRequest) (conv.Reply, error)
	FetchRequest(context.Context, conv.FetchRequest) (conv.FetchReply, error)
	Summaries(context.Context, []string) ([]conv.Summary, error)
	Watch(context.Context, string, transcript.Cursor, conv.Clock, func(any) error, ...conv.Budget) error
}

func pageFields(v any) (map[string]json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	err = json.Unmarshal(b, &fields)
	return fields, err
}

func (s *Server) transcripts(m string) (localReader, bool) {
	return s.Local, m == "local" && s.Local != nil
}

func (x *connection) conversation(t, id, m string, req map[string]json.RawMessage) {
	key := get[string](req, "key")
	if strings.HasPrefix(m, "box:") || isSteps(m, key) {
		x.boxConversation(t, id, m, req)
		return
	}
	watchKey := m + "\x00" + key
	if t == "conv.close" {
		x.mu.Lock()
		if stop := x.watches[watchKey]; stop != nil {
			stop()
			delete(x.watches, watchKey)
		}
		x.mu.Unlock()
		return
	}
	c, up := x.s.transcripts(m)
	if !up {
		x.err(id, "machine_unreachable")
		return
	}
	from := x.source(m, key) // where it is read
	ctx, cancel := context.WithTimeout(x.ctx, 10*time.Second)
	defer cancel()
	var cleared []byte
	if t == "conv.open" {
		open := conv.OpenRequest{Key: from}
		if parent, ok := req["parent"]; ok {
			open.Key = ""
			if json.Unmarshal(parent, &open.Parent) != nil {
				x.err(id, "bad_request")
				return
			}
		}
		opened, err := c.OpenStream(ctx, open)
		if err != nil {
			x.err(id, "internal")
			return
		}
		if opened.Stream != nil {
			if from == key {
				key = opened.Stream.Key
				watchKey = m + "\x00" + key
			}
			from = opened.Stream.Key
		}
		if at := x.cleared(launch.HostID, from); at != nil {
			cleared, _ = json.Marshal(at)
		}
	}
	if t == "conv.fetch" {
		limit := get[int](req, "limit")
		if limit <= 0 || limit > 18<<10 {
			limit = 18 << 10
		}
		text, err := c.FetchRequest(ctx, conv.FetchRequest{Key: from, Handle: get[string](req, "handle"), Offset: get[int](req, "offset"), Limit: limit, EnvelopeBytes: convEnvelopeBytes(id, m, key, "conv.text")})
		if err != nil {
			x.err(id, "internal")
			return
		}
		page, err := pageFields(text)
		if err != nil {
			x.err(id, "internal")
			return
		}
		x.convReply(id, m, key, "conv.text", page)
		return
	}
	budget := get[conv.Budget](req, "budget")
	if budget.Bytes <= 0 || budget.Bytes > 60<<10 {
		budget.Bytes = 60 << 10
	}
	if budget.Turns <= 0 {
		budget.Turns = 3
	}
	budget.EnvelopeBytes = convEnvelopeBytes(id, m, key, "conv.page")
	if cleared != nil {
		budget.EnvelopeBytes += len(cleared) + len(`,"cleared":`)
	}
	budget.Bytes = min(budget.Bytes, (64<<10)-budget.EnvelopeBytes)
	p := conv.ReadRequest{Key: from, Mode: "tail", Budget: budget}
	if t == "conv.before" {
		p.Mode = "before"
		if json.Unmarshal(req["before"], &p.Before) != nil {
			x.err(id, "bad_request")
			return
		}
	} else if cursor, ok := req["cursor"]; ok || t == "conv.more" {
		p.Mode = "since"
		if json.Unmarshal(cursor, &p.Cursor) != nil {
			x.err(id, "bad_request")
			return
		}
	}
	reply, err := c.Read(ctx, p)
	if err != nil {
		x.err(id, "internal")
		return
	}
	page, err := pageFields(reply)
	if err != nil {
		x.err(id, "internal")
		return
	}
	if cleared != nil {
		page["cleared"] = cleared
	}
	if x.convReply(id, m, key, "conv.page", page) && !reply.More && t != "conv.before" {
		x.watchConversation(c, m, key, from, watchKey, reply.Cursor)
	}
}

// Merging a nonempty JSON object with these fields adds len(envelope)-1 bytes.
func convEnvelopeBytes(id, m, key, t string) int {
	envelope := map[string]string{"t": t, "m": m, "key": key}
	if id != "" {
		envelope["re"] = id
	}
	b, _ := json.Marshal(envelope)
	return len(b) - 1
}

func (x *connection) convReply(id, m, key, t string, page map[string]json.RawMessage) bool {
	page["t"], _ = json.Marshal(t)
	page["m"], _ = json.Marshal(m)
	page["key"], _ = json.Marshal(key)
	if id != "" {
		page["re"], _ = json.Marshal(id)
	}
	limit := 64 << 10
	if t == "conv.text" {
		limit = 20 << 10
	}
	b, _ := json.Marshal(page)
	if len(b) > limit {
		log.Printf("conversation reply exceeds frame limit: type=%s bytes=%d limit=%d", t, len(b), limit)
		x.err(id, "too_large")
		return false
	}
	return x.out.push(page, 2)
}

// watch registers an open conversation under watchKey, closing an earlier one
// of that key and, past eight, the one opened longest ago. The caller holds
// x.mu.
func (x *connection) watch(watchKey string) context.Context {
	if stop := x.watches[watchKey]; stop != nil {
		stop()
		delete(x.watches, watchKey)
	}
	for i, k := range x.order {
		if k == watchKey {
			x.order = append(x.order[:i], x.order[i+1:]...)
			break
		}
	}
	if len(x.watches) >= 8 {
		for len(x.order) > 0 {
			old := x.order[0]
			x.order = x.order[1:]
			if stop := x.watches[old]; stop != nil {
				stop()
				delete(x.watches, old)
				break
			}
		}
	}
	ctx, cancel := context.WithCancel(x.ctx)
	x.watches[watchKey] = cancel
	x.order = append(x.order, watchKey)
	return ctx
}

// watchConversation sends what is new in the file from as the conversation key's. If they
// aren't the same, it ends once key has a file of its own, with a page of that.
func (x *connection) watchConversation(c localReader, m, key, from, watchKey string, cursor transcript.Cursor) {
	x.mu.Lock()
	ctx := x.watch(watchKey)
	x.mu.Unlock()
	go func() {
		envelope := convEnvelopeBytes("", m, key, "conv.events")
		budget := conv.Budget{Bytes: min(60<<10, (64<<10)-envelope), Turns: 3, EnvelopeBytes: envelope}
		pages := make(chan map[string]json.RawMessage, 1)
		go func() {
			defer close(pages)
			c.Watch(ctx, from, cursor, nil, func(v any) error {
				page, e := pageFields(v)
				if e != nil {
					return e
				}
				select {
				case pages <- page:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, budget)
		}()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		var own <-chan time.Time
		if from != key {
			look := time.NewTicker(2 * time.Second)
			defer look.Stop()
			own = look.C
		}
		var pending map[string]json.RawMessage
		flush := func() {
			if pending != nil {
				x.convReply("", m, key, "conv.events", pending)
				pending = nil
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				flush()
			case <-own:
				if x.readable(key) {
					flush()
					b, _ := json.Marshal(key)
					x.conversation("conv.open", "", m, map[string]json.RawMessage{"key": b})
					return
				}
			case page, ok := <-pages:
				if !ok {
					flush()
					return
				}
				if _, reset := page["reset"]; reset {
					flush()
					x.convReply("", m, key, "conv.page", page)
					continue
				}
				if pending == nil {
					pending = page
					continue
				}
				var old, newEvents []json.RawMessage
				json.Unmarshal(pending["events"], &old)
				json.Unmarshal(page["events"], &newEvents)
				events, _ := json.Marshal(append(old, newEvents...))
				candidate := map[string]json.RawMessage{}
				for k, v := range page {
					candidate[k] = v
				}
				candidate["events"] = events
				candidate["start"] = pending["start"]
				candidate["fromStart"] = pending["fromStart"]
				oldAgents := get[map[string]json.RawMessage](pending, "agents")
				newAgents := get[map[string]json.RawMessage](page, "agents")
				if len(oldAgents)+len(newAgents) > 0 {
					merged := map[string]json.RawMessage{}
					for k, v := range oldAgents {
						merged[k] = v
					}
					for k, v := range newAgents {
						merged[k] = v
					}
					candidate["agents"], _ = json.Marshal(merged)
				}
				raw, _ := json.Marshal(candidate)
				if len(raw)+envelope > 64<<10 {
					flush()
					pending = page
				} else {
					pending = candidate
				}
			}
		}
	}()
}

func (s *Server) Close() {
	s.connMu.Lock()
	s.closed = true
	for _, cancel := range s.fileSends {
		cancel()
	}
	for c, socket := range s.conns {
		socket.cancel()
		c.CloseNow()
	}
	s.connMu.Unlock()
	s.connWG.Wait()
	if s.Boxes != nil && s.Boxes.Folders != nil {
		s.Boxes.Folders.Close()
	}
}
func (s *Server) Reconnect() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	for c := range s.conns {
		go c.Close(1012, "hub signing key changed")
	}
}
