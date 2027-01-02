package api

// The conversation of an agent in a box, live (api.md §2.9, "Conversations"), and an old one of
// this computer's that is read in the same way (isSteps).
// The hub reads the agent's output and session file.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Conversation is boxes.Reader. One goroutine uses it. Those of its methods that
// give entries read the hub's records, and those that take a context can also
// wait for a box.
type Conversation interface {
	News() <-chan struct{}
	Next() conv.Update
	Before(ctx context.Context, id int64) (entries []conv.Entry, fromStart bool, err error)
	Entry(ctx context.Context, id int64) (conv.Entry, error)
	Close()
}

// boxAnswer is how long conv.before and conv.fetch may take. Until then the
// updates of the same conversation wait, as an answer must fit the page that the
// app has.
const boxAnswer = 10 * time.Second

// boxFill is how long conv.before goes on reading for a full page once it has
// something to show.
const boxFill = time.Second

// boxPace is the least time between two updates of a conversation. One that is
// slow to make, as with very many small parts, rests boxRest times as long as
// it took, so that no conversation keeps a processor busy.
const (
	boxPace = 100 * time.Millisecond
	boxRest = 4
)

// boxFrames is the most frames that one update is sent in, about 1 MiB. The
// connection closes above 4 MiB queued, including the list.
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
	Cleared *clearedPage `json:"cleared,omitempty"` // on a whole page
}

// isSteps says that a conversation is one of history.Steps: this computer's, and Antigravity's.
func isSteps(m, key string) bool { return m == "local" && strings.HasPrefix(key, "agy/") }

// boxConversation serves a conv message whose m is a box's address, or whose key isSteps. It runs
// on the connection's read loop, and never waits.
func (x *connection) boxConversation(t, id, m string, req map[string]json.RawMessage) {
	key := get[string](req, "key")
	watchKey := m + "\x00" + key
	steps := isSteps(m, key)
	switch {
	case t == "conv.close":
		x.mu.Lock()
		if stop := x.watches[watchKey]; stop != nil {
			stop()
			delete(x.watches, watchKey)
		}
		x.mu.Unlock()
	case steps && x.s.Files == nil:
		x.err(id, "machine_unreachable")
	case !steps && x.s.Boxes == nil:
		x.err(id, "bad_request")
	case !steps && x.s.Boxes.Off != "":
		x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": "failed"}), 0)
	case !steps && x.s.Boxes.Converse == nil || t == "conv.more" || req["parent"] != nil:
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
	v := &boxView{x: x, id: id, m: m, pages: conv.Pages{Key: key}}
	if isSteps(m, key) {
		v.who, v.open = "this computer", func() (Conversation, error) { return x.s.Files.Converse(key) }
	} else {
		// The hub's own list says which box and agent an address and a key are.
		agents := x.s.State.All()
		i := slices.IndexFunc(agents, func(a hub.Agent) bool {
			return a.M == m && a.Box != nil && a.Conv != nil && a.Conv.Key == key
		})
		if i >= 0 {
			v.box = agents[i].Box.Box
			agent := agents[i].Box.Agent
			v.who, v.open = "box "+v.box+": agent "+agent, func() (Conversation, error) { return x.s.Boxes.Converse(v.box, agent) }
		} else {
			var p *boxes.Past
			if box, ok := strings.CutPrefix(m, "box:"); ok && x.s.Boxes.ConversePast != nil {
				p = x.past(box, key)
			}
			if p == nil {
				x.err(id, "not_found")
				return
			}
			v.box = p.Box
			v.who, v.open = "box "+p.Box+": before a /clear of agent "+p.Agent, func() (Conversation, error) {
				return x.s.Boxes.ConversePast(p.Box, p.Agent, p.Session)
			}
		}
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
	go x.serveBox(c, watchKey, before, v)
}

// boxView is what one conversation's goroutine knows of it.
type boxView struct {
	x     *connection
	id, m string // id is conv.open's, until something has answered it
	box   string // or "" for none
	who   string // for the hub's log
	open  func() (Conversation, error)
	pages conv.Pages
	r     Conversation
	paged bool       // the app has a page, of the session that the reader reads
	state conv.State // the last update's

	cleared *clearedPage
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
	r, err := v.open()
	if err != nil {
		code := "not_found"
		if errors.Is(err, boxes.ErrTooManyOpen) {
			code = "queue_full"
		} else {
			log.Printf("%s: conversation: %v", v.who, err)
		}
		x.fail(v.id, code)
		return
	}
	v.r = r
	defer func() { v.r.Close() }()
	if v.box != "" {
		v.cleared = x.cleared(v.box, v.pages.Key)
	}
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
			ctx, cancel := context.WithTimeout(c.ctx, boxAnswer)
			v.answer(ctx, a)
			cancel()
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
				r, err := v.open()
				if err != nil {
					log.Printf("%s: conversation: %v", v.who, err)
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
	// An agent can go on in another session, and then has another key. The reader
	// tells that before or after the list does, and the app opens the new one.
	if u.Session != "" && !strings.HasSuffix(v.pages.Key, "/"+u.Session) {
		v.paged = false
		return nil, true
	}
	switch u.State {
	case conv.Reading:
		return nil, true
	case conv.Away, conv.Unread:
		if !v.paged && v.id != "" {
			v.x.reply(v.id, v.refusal(u.State), 2)
			v.id = ""
		}
		return nil, true
	}
	v.state = u.State
	v.linkFiles(u.Entries)
	reason := "replaced"
	if !v.paged { // every conv.open replaces the app's page
		u.Whole, reason = true, "opened"
	}
	replies := v.pages.Take(u, v.liveness(), reason, v.envelope("conv.events"))
	if len(replies) > boxFrames {
		return nil, false
	}
	for i, reply := range replies {
		// Re is set unless conv.open has had its answer.
		p := boxPage{T: "conv.events", Re: v.id, M: v.m, Key: v.pages.Key, Reply: reply}
		if reply.Reset != nil {
			p.T, p.Cleared = "conv.page", v.cleared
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

// refusal says why there is nothing to show. The conversation stays open: after a
// conv.open its page follows, and conv.before and conv.fetch can be sent again.
func (v *boxView) refusal(state conv.State) map[string]any {
	if v.box == "" {
		return map[string]any{"t": "err", "code": "internal", "msg": "internal"} // as for others of this computer's
	}
	if state != conv.Away {
		return boxError("box_failed", "box_failed", map[string]string{"box": v.box, "reason": "unread"})
	}
	b, _ := v.x.s.State.ListedBox(v.box)
	status := boxState(b)
	if status == "running" { // and yet it can't be read
		status = "recovering"
	}
	return boxError("box_unavailable", "box_unavailable", map[string]string{"reason": status})
}

// liveness is what the reader's last state says of the page. The agent's own state
// is in the list only: a page could tell it late.
func (v *boxView) liveness() conv.Liveness {
	if v.box == "" {
		return conv.Liveness{State: "none", Reason: "unwatched"}
	}
	out := conv.Liveness{State: "live"}
	switch v.state {
	case conv.Empty:
		out.State = "none"
	case conv.Limited:
		out.Reason = "limited"
	}
	return out
}

// linkFiles gives each attached file of the entries, and each picture of a host
// agent's, an address that this connection's device can read it from. The
// entries are copies, and so are their files and pictures.
func (v *boxView) linkFiles(entries []conv.Entry) {
	for _, e := range entries {
		for _, event := range e.Events {
			if v.m == hostMachine {
				v.linkPictures(event)
			}
			if event.User == nil {
				continue
			}
			for i := range event.User.Files {
				event.User.Files[i].URL = v.x.blobURL(event.User.Files[i].Blob)
			}
		}
	}
}

func (v *boxView) envelope(t string) int {
	n := convEnvelopeBytes(v.id, v.m, v.pages.Key, t)
	if v.cleared != nil {
		b, _ := json.Marshal(v.cleared)
		n += len(b) + len(`,"cleared":`)
	}
	return n
}

// answer serves conv.before and conv.fetch, for the page the app has.
func (v *boxView) answer(ctx context.Context, a boxAsk) {
	err := adapter.ErrReplaced
	switch {
	case !v.paged:
	case a.t == "conv.before":
		err = v.before(ctx, a)
	default:
		err = v.fetch(ctx, a)
	}
	switch {
	case err == nil:
	case errors.Is(err, adapter.ErrReplaced) || errors.Is(err, context.Canceled): // canceled as the conversation was closed
		v.x.fail(a.id, "not_found")
	case errors.Is(err, boxes.ErrAway):
		v.x.reply(a.id, v.refusal(conv.Away), 2)
	default:
		log.Printf("%s: earlier messages: %v", v.who, err)
		v.x.reply(a.id, v.refusal(conv.Unread), 2)
	}
}

// before sends one full page, or less at the start of the conversation or if no
// more can be read in time.
func (v *boxView) before(ctx context.Context, a boxAsk) error {
	start, entries := get[string](a.req, "before"), []conv.Entry(nil)
	first, err := v.pages.From(start)
	if err != nil {
		return adapter.ErrReplaced
	}
	fromStart, envelope, began := false, convEnvelopeBytes(a.id, v.m, v.pages.Key, "conv.page"), time.Now()
	for !fromStart && !v.pages.Full(entries, envelope) && (len(entries) == 0 || time.Since(began) < boxFill) {
		more, top, err := v.r.Before(ctx, first)
		if err != nil && len(entries) == 0 {
			return err
		}
		if fromStart = top; len(more) == 0 {
			break
		}
		v.linkFiles(more) // first: the addresses count in the page's size
		entries, first = append(more, entries...), more[0].ID
	}
	reply, err := v.pages.Earlier(start, entries, fromStart, v.liveness(), envelope)
	if err != nil {
		return adapter.ErrReplaced
	}
	v.x.out.push(boxPage{T: "conv.page", Re: a.id, M: v.m, Key: v.pages.Key, Reply: reply}, 2)
	return nil
}

func (v *boxView) fetch(ctx context.Context, a boxAsk) error {
	handle := get[string](a.req, "handle")
	id, err := v.pages.Handle(handle)
	if err != nil {
		return adapter.ErrReplaced
	}
	e, err := v.r.Entry(ctx, id)
	if err != nil {
		return err
	}
	v.linkFiles([]conv.Entry{e})
	limit := get[int](a.req, "limit")
	if limit <= 0 || limit > 18<<10 {
		limit = 18 << 10
	}
	text, err := v.pages.Text(handle, e, get[int](a.req, "offset"), limit,
		convEnvelopeBytes(a.id, v.m, v.pages.Key, "conv.text"))
	if err != nil {
		return adapter.ErrReplaced
	}
	// FetchReply encodes itself, so the address can't be embedded around it.
	var out map[string]json.RawMessage
	b, err := json.Marshal(text)
	if err != nil || json.Unmarshal(b, &out) != nil {
		return adapter.ErrReplaced
	}
	out["t"], _ = json.Marshal("conv.text")
	out["m"], _ = json.Marshal(v.m)
	out["key"], _ = json.Marshal(v.pages.Key)
	v.x.reply(a.id, out, 2)
	return nil
}
