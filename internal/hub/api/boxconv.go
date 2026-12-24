package api

// The conversation of an agent in a box, live (api.md §2.9, "Conversations").
// Unlike a terminal agent's, it is what the hub itself makes of the agent's
// output and session file: nothing here goes to a coordinator, and no agent
// messages are read out of a transcript, which the box writes.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Conversation is boxes.Reader. One goroutine uses it. None of its methods
// waits for a box; those that give entries read the hub's records.
type Conversation interface {
	News() <-chan struct{}
	Next() conv.Update
	Before(id int64) (entries []conv.Entry, fromStart, ok bool)
	Entry(id int64) (conv.Entry, bool)
	Close()
}

// boxPace is the least time between two updates of a conversation. One that is
// slow to make, as with very many small parts, rests boxRest times as long as
// it took, so that no conversation keeps a processor busy.
const (
	boxPace = 100 * time.Millisecond
	boxRest = 4
)

// boxFrames is the most frames that one update is sent in, about 1 MiB. The
// connection closes above 4 MiB queued, terminals and list included.
const boxFrames = 16

// boxConversation is one that this connection has, or had, open. Its goroutine
// is the only sender of its pages, updates and texts.
type boxConversation struct {
	ctx  context.Context // ended by a close, a newer open or the connection
	asks chan boxAsk     // conv.before and conv.fetch
	done chan struct{}   // closed when the goroutine has sent its last
}

type boxAsk struct {
	t, id string
	req   map[string]json.RawMessage
}

type boxPage struct {
	T   string `json:"t"`
	Re  string `json:"re,omitempty"`
	M   string `json:"m"`
	Key string `json:"key"`
	conv.Reply
}

// boxConversation serves a conv message whose m is a box's address. It runs on
// the connection's read loop, and never waits.
func (x *connection) boxConversation(t, id, m string, req map[string]json.RawMessage) {
	key := get[string](req, "key")
	watchKey := m + "\x00" + key
	switch {
	case t == "conv.close":
		x.mu.Lock()
		if stop := x.watches[watchKey]; stop != nil {
			stop()
			delete(x.watches, watchKey)
		}
		x.mu.Unlock()
	case x.s.Boxes == nil:
		x.err(id, "bad_request")
	case x.s.Boxes.Off != "":
		x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": "failed"}), 0)
	case x.s.Boxes.Converse == nil || t == "conv.more" || req["parent"] != nil:
		x.err(id, "not_supported")
	case t == "conv.open":
		x.openBox(id, m, key, watchKey)
	default: // conv.before and conv.fetch
		x.mu.Lock()
		defer x.mu.Unlock()
		c := x.boxConvs[watchKey]
		if c == nil || c.ctx.Err() != nil {
			x.err(id, "not_found")
			return
		}
		select {
		case c.asks <- boxAsk{t, id, req}:
		default:
			x.err(id, "rate_limited")
		}
	}
}

func (x *connection) openBox(id, m, key, watchKey string) {
	// The hub's own list says which box and agent an address and a key are.
	agents := x.s.State.All()
	i := slices.IndexFunc(agents, func(a hub.Agent) bool {
		return a.M == m && a.Box != nil && a.Conv != nil && a.Conv.Key == key
	})
	if i < 0 {
		x.err(id, "not_found")
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	ctx := x.watch(watchKey)
	// Those that are closing, this key's earlier one and the oldest past eight
	// among them, finish first: an old page must not follow the new one, and
	// their readers must be free again.
	var before []<-chan struct{}
	for _, old := range x.boxConvs {
		if old.ctx.Err() != nil {
			before = append(before, old.done)
		}
	}
	c := &boxConversation{ctx: ctx, asks: make(chan boxAsk, 4), done: make(chan struct{})}
	if x.boxConvs == nil {
		x.boxConvs = map[string]*boxConversation{}
	}
	x.boxConvs[watchKey] = c
	go x.serveBox(c, watchKey, before, &boxView{x: x, id: id, m: m, ref: *agents[i].Box,
		pages: conv.Pages{Key: key}})
}

// boxView is what one conversation's goroutine knows of it.
type boxView struct {
	x     *connection
	id, m string // id is conv.open's, until something has answered it
	ref   hub.BoxRef
	pages conv.Pages
	r     Conversation
	paged bool       // the app has a page
	state conv.State // the last update's
}

func (x *connection) serveBox(c *boxConversation, watchKey string, before []<-chan struct{}, v *boxView) {
	defer func() {
		x.mu.Lock()
		if x.boxConvs[watchKey] == c {
			delete(x.boxConvs, watchKey)
			if stop := x.watches[watchKey]; stop != nil {
				stop()
				delete(x.watches, watchKey)
			}
		}
		x.mu.Unlock()
		// Nobody adds to asks once the entry is gone or ctx has ended.
		for len(c.asks) > 0 {
			x.fail((<-c.asks).id, "not_found")
		}
		close(c.done)
	}()
	for _, done := range before {
		<-done // it ends soon: its context has
	}
	if c.ctx.Err() != nil {
		x.fail(v.id, "not_found")
		return
	}
	r, err := x.s.Boxes.Converse(v.ref.Box, v.ref.Agent)
	if err != nil {
		code := "not_found"
		if errors.Is(err, boxes.ErrTooManyOpen) {
			code = "queue_full"
		} else {
			log.Printf("box %s: agent %s: conversation: %v", v.ref.Box, v.ref.Agent, err)
		}
		x.fail(v.id, code)
		return
	}
	v.r = r
	defer func() { v.r.Close() }()
	var (
		news    bool
		written chan error       // set while an update is on its way to the socket
		pause   <-chan time.Time // set while the pace holds the next one back
	)
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-v.r.News():
			news = true
		case a := <-c.asks:
			v.answer(a)
		case <-pause:
			pause = nil
		case err := <-written:
			if err != nil {
				return
			}
			written = nil
		}
		if news && pause == nil && written == nil && c.ctx.Err() == nil {
			news = false
			start := time.Now()
			var whole bool
			if written, whole = v.update(); !whole {
				// Too much to queue. A new reader starts with one page of the
				// end, which is also what a slow phone needs.
				v.r.Close()
				r, err := x.s.Boxes.Converse(v.ref.Box, v.ref.Agent)
				if err != nil {
					log.Printf("box %s: agent %s: conversation: %v", v.ref.Box, v.ref.Agent, err)
					return
				}
				v.r = r
			}
			pause = time.After(max(boxPace, boxRest*time.Since(start)))
		}
	}
}

// fail and send queue a conversation's messages with one priority, so that they
// arrive in the order they were made.
func (x *connection) fail(id, code string) {
	x.reply(id, map[string]string{"t": "err", "code": code, "msg": code}, 2)
}

// update sends what is new. It returns a channel that says when the last of it
// was written, or nil if there was nothing to send. It isn't ok, and sends
// nothing, if that would be more than boxFrames.
func (v *boxView) update() (written chan error, ok bool) {
	u := v.r.Next()
	switch u.State {
	case conv.Reading:
		return nil, true
	case conv.Away, conv.Unread:
		if !v.paged && v.id != "" {
			v.refuse(u.State)
		}
		return nil, true
	}
	v.state = u.State
	v.linkFiles(u.Entries)
	reason := "replaced"
	if !v.paged { // every conv.open replaces the app's page
		u.Whole, reason = true, "opened"
	}
	replies := v.pages.Take(u, liveness(u.State), reason, v.envelope("conv.events"))
	if len(replies) > boxFrames {
		return nil, false
	}
	for i, reply := range replies {
		// Re is set unless conv.open has had its answer.
		p := boxPage{T: "conv.events", Re: v.id, M: v.m, Key: v.pages.Key, Reply: reply}
		if reply.Reset != nil {
			p.T = "conv.page"
		}
		v.id, v.paged = "", true
		if i == len(replies)-1 {
			written = make(chan error, 1)
		}
		if !v.x.out.pushTracked(p, 2, written) {
			return nil, true // the connection is closing
		}
	}
	return written, true
}

// refuse answers conv.open where there is nothing to show yet. The conversation
// stays open, and its page follows.
func (v *boxView) refuse(state conv.State) {
	reply := boxError("box_failed", "box_failed", map[string]string{"box": v.ref.Box, "reason": "unread"})
	if state == conv.Away {
		b, _ := v.x.s.State.ListedBox(v.ref.Box)
		status := boxState(b)
		if status == "running" { // and yet it can't be read
			status = "recovering"
		}
		reply = boxError("box_unavailable", "box_unavailable", map[string]string{"reason": status})
	}
	v.x.reply(v.id, reply, 2)
	v.id = ""
}

// liveness is what the reader's state says of the page. The agent's own state
// is in the list only: a page could tell it late.
func liveness(state conv.State) conv.Liveness {
	out := conv.Liveness{State: "live"}
	switch state {
	case conv.Empty:
		out.State = "none"
	case conv.Limited:
		out.Reason = "limited"
	}
	return out
}

// linkFiles gives each attached file of the entries an address that this
// connection's device can read it from. The entries are copies, and so are
// their files.
func (v *boxView) linkFiles(entries []conv.Entry) {
	for _, e := range entries {
		for _, event := range e.Events {
			if event.User == nil {
				continue
			}
			for i := range event.User.Files {
				event.User.Files[i].URL = v.x.blobURL(event.User.Files[i].Blob)
			}
		}
	}
}

func (v *boxView) envelope(t string) int { return convEnvelopeBytes(v.id, v.m, v.pages.Key, t) }

// answer serves conv.before and conv.fetch, for the page the app has.
func (v *boxView) answer(a boxAsk) {
	if !v.paged {
		v.x.fail(a.id, "not_found")
		return
	}
	switch a.t {
	case "conv.before":
		entries, fromStart, ok := v.r.Before(v.pages.First())
		if !ok {
			break
		}
		v.linkFiles(entries)
		reply, err := v.pages.Earlier(get[string](a.req, "before"), entries, fromStart, liveness(v.state),
			convEnvelopeBytes(a.id, v.m, v.pages.Key, "conv.page"))
		if err != nil {
			break
		}
		v.x.out.push(boxPage{"conv.page", a.id, v.m, v.pages.Key, reply}, 2)
		return
	case "conv.fetch":
		handle := get[string](a.req, "handle")
		id, err := v.pages.Handle(handle)
		if err != nil {
			break
		}
		e, ok := v.r.Entry(id)
		if !ok {
			break
		}
		v.linkFiles([]conv.Entry{e})
		limit := get[int](a.req, "limit")
		if limit <= 0 || limit > 18<<10 {
			limit = 18 << 10
		}
		text, err := v.pages.Text(handle, e, get[int](a.req, "offset"), limit,
			convEnvelopeBytes(a.id, v.m, v.pages.Key, "conv.text"))
		if err != nil {
			break
		}
		// FetchReply encodes itself, so the address can't be embedded around it.
		var out map[string]json.RawMessage
		b, err := json.Marshal(text)
		if err != nil || json.Unmarshal(b, &out) != nil {
			break
		}
		out["t"], _ = json.Marshal("conv.text")
		out["m"], _ = json.Marshal(v.m)
		out["key"], _ = json.Marshal(v.pages.Key)
		v.x.reply(a.id, out, 2)
		return
	}
	v.x.fail(a.id, "not_found")
}
