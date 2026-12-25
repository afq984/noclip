package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/transcript"
	"log"
	"maps"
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

// transcripts is who reads the conversations of machine m: its coordinator, or
// for this computer without one, the hub.
func (s *Server) transcripts(m string) (hub.Coordinator, bool) {
	if c, up := s.Coords.Get(m); up {
		return c, true
	}
	return s.Local, m == "local" && s.Local != nil
}

func (x *connection) conversation(t, id, m string, req map[string]json.RawMessage) {
	if strings.HasPrefix(m, "box:") {
		x.boxConversation(t, id, m, req)
		return
	}
	key := get[string](req, "key")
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
	params := map[string]any{"key": from}
	method := "transcript.read"
	var cleared []byte
	replyType := "conv.page"
	budget := get[map[string]int](req, "budget")
	if budget == nil {
		budget = map[string]int{}
	}
	if budget["bytes"] <= 0 || budget["bytes"] > 60<<10 {
		budget["bytes"] = 60 << 10
	}
	if budget["turns"] <= 0 {
		budget["turns"] = 3
	}
	params["budget"] = budget
	if t == "conv.open" {
		open := map[string]any{"key": from}
		if parent, ok := req["parent"]; ok {
			open["parent"] = parent
			delete(open, "key")
		}
		for _, a := range x.s.State.All() {
			if a.M == m && a.Conv != nil && a.Conv.Key == key {
				open["terminal"] = a.Term
				break
			}
		}
		var opened map[string]json.RawMessage
		if e := x.call(c, "transcript.open", open, &opened); e != nil {
			x.err(id, "coordinator")
			return
		}
		if stream := get[map[string]json.RawMessage](opened, "stream"); stream != nil {
			same := from == key
			from = get[string](stream, "key")
			params["key"] = from
			if same {
				key = from
				watchKey = m + "\x00" + key
			}
		}
		if m == "local" {
			if at := x.cleared(launch.HostID, from); at != nil {
				cleared, _ = json.Marshal(at)
			}
		}
		params["mode"] = "tail"
		if cursor, ok := req["cursor"]; ok {
			params["mode"] = "since"
			params["cursor"] = cursor
		}
	} else if t == "conv.more" {
		params["mode"] = "since"
		params["cursor"] = req["cursor"]
	} else if t == "conv.before" {
		params["mode"] = "before"
		params["before"] = req["before"]
	} else {
		method = "transcript.fetch"
		replyType = "conv.text"
		params["handle"] = req["handle"]
		params["offset"] = get[int](req, "offset")
		limit := get[int](req, "limit")
		if limit <= 0 || limit > 18<<10 {
			limit = 18 << 10
		}
		params["limit"] = limit
	}
	// Measure exactly the fields convReply adds, including JSON escaping.
	envelope := convEnvelopeBytes(id, m, key, replyType)
	if cleared != nil {
		envelope += len(cleared) + len(`,"cleared":`)
	}
	if replyType == "conv.text" {
		params["envelopeBytes"] = envelope
	} else {
		if x.s.Chat != nil {
			budget["chatTimes"] = 1
			envelope += pageChatBudget + 64
		}
		budget["envelopeBytes"] = envelope
		budget["bytes"] = min(budget["bytes"], (64<<10)-envelope)
	}
	var page map[string]json.RawMessage
	if e := x.call(c, method, params, &page); e != nil {
		x.err(id, "coordinator")
		return
	}
	if cleared != nil {
		page["cleared"] = cleared
	}
	if !x.convReply(id, m, key, replyType, page) {
		return
	}
	if replyType == "conv.page" && !get[bool](page, "more") && t != "conv.before" {
		x.watchConversation(c, m, key, from, watchKey, page["cursor"])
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
	if times := get[*[2]int64](page, "chatTimes"); times != nil && times[0] != 0 {
		page["startTime"], _ = json.Marshal(times[0])
	}
	delete(page, "chatTimes")
	delete(page, "peerChat")
	delete(page, "peerChatMissing")
	limit := 64 << 10
	if t == "conv.text" {
		limit = 20 << 10
	}
	x.showFiles(page, limit)
	b, _ := json.Marshal(page)
	if len(b) > limit {
		log.Printf("conversation reply exceeds frame limit: type=%s bytes=%d limit=%d", t, len(b), limit)
		x.err(id, "too_large")
		return false
	}
	var missing []string
	if t == "conv.page" || t == "conv.events" {
		missing = x.pagePeerChat(m, key, page, min(pageChatBudget, limit-len(b)))
	}
	// Queue refs before their page so the client can persist both together.
	// Older clients ignore this frame type and apply the real cursor unchanged.
	for len(missing) > 0 {
		n := min(pageChatRefBatch, len(missing))
		refs := map[string]any{"t": "chat.peerRefs", "m": m, "key": key,
			"forCursor": get[string](page, "cursor"), "msgs": missing[:n]}
		if id != "" {
			refs["forRequest"] = id
		}
		if !x.out.push(refs, 2) {
			return false
		}
		missing = missing[n:]
	}
	return x.out.push(page, 2)
}

// showFiles puts the files and comments that a message was sent with in the place
// of what noclip wrote about them, as on the agent's own page. Where the page would get longer
// than limit, a message keeps the note.
func (x *connection) showFiles(page map[string]json.RawMessage, limit int) {
	if !bytes.Contains(page["events"], []byte(transcript.AttachedNote)) &&
		!bytes.Contains(page["events"], []byte(transcript.CommentsNote)) {
		return
	}
	events := get[[]map[string]json.RawMessage](page, "events")
	for i, e := range events {
		if get[string](e, "kind") != "user" {
			continue
		}
		words, files, comments, err := boxes.Noted(x.ctx, x.s.Store, get[string](e, "text"))
		if err != nil {
			log.Printf("the files and comments of a message aren't shown: %v", err)
		}
		if len(files) == 0 && len(comments) == 0 {
			continue
		}
		for j := range files {
			files[j].URL = x.blobURL(files[j].Blob)
		}
		was := page["events"]
		events[i] = maps.Clone(e)
		events[i]["text"], _ = json.Marshal(words)
		if len(files) > 0 {
			events[i]["files"], _ = json.Marshal(files)
		}
		if len(comments) > 0 {
			events[i]["comments"], _ = json.Marshal(comments)
		}
		page["events"], _ = json.Marshal(events)
		if b, _ := json.Marshal(page); len(b) > limit {
			events[i], page["events"] = e, was
		}
	}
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
func (x *connection) watchConversation(c hub.Coordinator, m, key, from, watchKey string, cursor json.RawMessage) {
	x.mu.Lock()
	ctx := x.watch(watchKey)
	x.mu.Unlock()
	go func() {
		envelope := convEnvelopeBytes("", m, key, "conv.events")
		if x.s.Chat != nil {
			envelope += pageChatBudget
		}
		params := map[string]any{"key": from, "cursor": cursor, "budget": map[string]int{"bytes": min(60<<10, (64<<10)-envelope), "turns": 3, "envelopeBytes": envelope}}
		stream, e := c.Watch(ctx, "transcript.watch", params)
		if e != nil {
			x.err("", "coordinator")
			return
		}
		pages := make(chan map[string]json.RawMessage, 1)
		go func() {
			defer close(pages)
			defer func() { stream.Close() }()
			local := c == x.s.Local
			for {
				raw, e := stream.Recv(ctx)
				if e != nil {
					// The link went: go on from the files, at the same place.
					if local || ctx.Err() != nil || m != "local" || x.s.Local == nil {
						return
					}
					local = true
					next, e := x.s.Local.Watch(ctx, "transcript.watch", params)
					if e != nil {
						return
					}
					stream.Close()
					stream = next
					continue
				}
				var page map[string]json.RawMessage
				if json.Unmarshal(raw, &page) != nil {
					return
				}
				// A conversation that moved on isn't followed from the files.
				if get[string](page, "type") == "moved" || get[string](page, "t") == "moved" {
					local = true
				}
				if at, ok := page["cursor"]; ok {
					params["cursor"] = at
				}
				select {
				case pages <- page:
				case <-ctx.Done():
					return
				}
			}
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
				if get[string](page, "type") == "moved" || get[string](page, "t") == "moved" {
					flush()
					to := get[string](page, "to")
					if to == "" {
						to = get[string](page, "key")
					}
					page["to"], _ = json.Marshal(to)
					delete(page, "type")
					x.convReply("", m, key, "conv.moved", page)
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

type screenViewer struct {
	x        *connection
	rate     time.Duration
	last     time.Time
	full     bool
	lastHash string
}
type screenWatch struct {
	m, t    string
	ctx     context.Context
	cancel  context.CancelFunc
	changed chan struct{}
	viewers map[string]*screenViewer
	last    *hub.Frame
}

func (x *connection) screenView(m, t string, on bool, rate string) {
	k := m + "\x00" + t
	x.mu.Lock()
	defer x.mu.Unlock()
	if stop := x.screenStops[k]; stop != nil {
		stop()
		delete(x.screenStops, k)
	}
	if !on {
		x.out.dropScreen(k)
		return
	}
	d := time.Second
	if rate == "slow" {
		d = 3 * time.Second
	}
	s := x.s
	s.screensMu.Lock()
	if s.screens == nil {
		s.screens = map[string]*screenWatch{}
	}
	w := s.screens[k]
	if w == nil {
		ctx, cancel := context.WithCancel(context.Background())
		w = &screenWatch{m: m, t: t, ctx: ctx, cancel: cancel, changed: make(chan struct{}, 1), viewers: map[string]*screenViewer{}}
		s.screens[k] = w
		go s.runScreen(w)
	}
	v := &screenViewer{x: x, rate: d, full: true}
	w.viewers[x.id] = v
	if w.last != nil {
		x.out.screen(m, t, *w.last, true, "")
		v.last = time.Now()
		v.lastHash = w.last.Hash
		v.full = false
	}
	select {
	case w.changed <- struct{}{}:
	default:
	}
	s.screensMu.Unlock()
	x.screenStops[k] = func() {
		s.screensMu.Lock()
		delete(w.viewers, x.id)
		select {
		case w.changed <- struct{}{}:
		default:
		}
		s.screensMu.Unlock()
		go func() {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-w.ctx.Done():
				return
			case <-timer.C:
			}
			s.screensMu.Lock()
			if len(w.viewers) == 0 && s.screens[k] == w {
				w.cancel()
				delete(s.screens, k)
			}
			s.screensMu.Unlock()
		}()
	}
}
func (s *Server) screenInterval(w *screenWatch) time.Duration {
	s.screensMu.Lock()
	defer s.screensMu.Unlock()
	interval := 3 * time.Second
	for _, v := range w.viewers {
		interval = min(interval, v.rate)
	}
	return interval
}
func (s *Server) runScreen(w *screenWatch) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		interval := s.screenInterval(w)
		c, up := s.Coords.Get(w.m)
		if !up {
			timer := time.NewTimer(time.Second)
			select {
			case <-w.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		ctx, cancel := context.WithCancel(w.ctx)
		stream, e := c.Watch(ctx, "screen.watch", coordapi.ScreenWatchParams{Terminal: w.t, IntervalMS: int(interval.Milliseconds())})
		if e != nil {
			cancel()
			timer := time.NewTimer(time.Second)
			select {
			case <-w.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		frames := make(chan hub.Frame, 1)
		go func() {
			defer close(frames)
			for {
				raw, e := stream.Recv(ctx)
				if e != nil {
					return
				}
				var rawFrame coordapi.CFrame
				if json.Unmarshal(raw, &rawFrame) != nil {
					return
				}
				select {
				case frames <- hub.FrameFromCoordinator(rawFrame):
				case <-ctx.Done():
					return
				}
			}
		}()
	loop:
		for {
			select {
			case <-w.ctx.Done():
				cancel()
				stream.Close()
				return
			case <-ticker.C:
				s.flushScreen(w)
			case <-w.changed:
				if s.screenInterval(w) != interval {
					break loop
				}
			case f, ok := <-frames:
				if !ok {
					break loop
				}
				f.Rev = s.stampFrame(w.m, w.t, f.Hash)
				s.screensMu.Lock()
				w.last = &f
				s.screensMu.Unlock()
				s.flushScreen(w)
			}
		}
		cancel()
		stream.Close()
	}
}
func (s *Server) flushScreen(w *screenWatch) {
	s.screensMu.Lock()
	defer s.screensMu.Unlock()
	if w.last == nil {
		return
	}
	now := time.Now()
	for _, v := range w.viewers {
		if (v.lastHash != w.last.Hash && now.Sub(v.last) >= v.rate) || v.full {
			v.x.out.screen(w.m, w.t, *w.last, v.full, "")
			v.full = false
			v.last = now
			v.lastHash = w.last.Hash
		}
	}
}
func (s *Server) stampFrame(m, t, hash string) int64 {
	s.screensMu.Lock()
	defer s.screensMu.Unlock()
	return s.stampLocked(m+"\x00"+t, hash)
}
func (s *Server) stampLocked(k, hash string) int64 {
	if s.frameRevs == nil {
		s.frameRevs = map[string]int64{}
		s.frameHashes = map[string]string{}
	}
	if s.frameRevs[k] == 0 || s.frameHashes[k] != hash {
		s.frameRevs[k]++
		s.frameHashes[k] = hash
	}
	return s.frameRevs[k]
}
func (s *Server) PublishFrame(m, t string, f hub.Frame) int64 {
	s.screensMu.Lock()
	defer s.screensMu.Unlock()
	k := m + "\x00" + t
	f.Rev = s.stampLocked(k, f.Hash)
	if w := s.screens[k]; w != nil {
		w.last = &f
		for _, v := range w.viewers {
			v.x.out.screen(m, t, f, true, "")
			v.last = time.Now()
			v.lastHash = f.Hash
			v.full = false
		}
	}
	return f.Rev
}
func (s *Server) Close() {
	s.connMu.Lock()
	s.closed = true
	for c, cancel := range s.conns {
		cancel()
		c.CloseNow()
	}
	s.connMu.Unlock()
	s.connWG.Wait()
	s.screensMu.Lock()
	for _, w := range s.screens {
		w.cancel()
	}
	s.screens = nil
	s.screensMu.Unlock()
}
func (s *Server) Reconnect() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	for c := range s.conns {
		go c.Close(1012, "hub signing key changed")
	}
}
