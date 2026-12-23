package api

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/hub"
	"github.com/coder/websocket"
	"sync"
	"time"
)

type item struct {
	done     chan error
	priority int
	data     []byte
	screen   *screenItem
	key      string
	size     int
}
type screenItem struct {
	m, t  string
	frame hub.Frame
	full  bool
	reply string
}
type viewBase struct {
	rev    int64
	rows   []string
	styles string
}
type outbound struct {
	mu     sync.Mutex
	items  []item
	bytes  int
	wake   chan struct{}
	conn   *websocket.Conn
	rev    map[string]int64
	base   map[string]viewBase
	closed bool
}

func newOutbound(c *websocket.Conn) *outbound {
	return &outbound{wake: make(chan struct{}, 1), conn: c, rev: map[string]int64{}, base: map[string]viewBase{}}
}
func (o *outbound) push(v any, priority int) bool { return o.pushTracked(v, priority, nil) }

// pushTracked also reports on done, if it has room, how the write ended.
func (o *outbound) pushTracked(v any, priority int, done chan error) bool {
	b, e := json.Marshal(v)
	if e != nil {
		return false
	}
	var envelope map[string]json.RawMessage
	json.Unmarshal(b, &envelope)
	typ := get[string](envelope, "t")
	limit := 4 << 20
	switch typ {
	case "welcome":
		limit = 1024
	case "agents.snapshot", "agents.page":
		limit = 128 << 10
	case "agents.delta":
		limit = 128 << 10
	case "conv.page", "conv.events", "chat.peerRefs", "ask.detail", "elsewhere.words":
		limit = 64 << 10
	case "conv.text":
		limit = 20 << 10
	case "send.state":
		limit = 300
	case "box.send.state":
		limit = 400
	}
	if len(b) > limit {
		if typ == "send.state" {
			delete(envelope, "detail")
			b, _ = json.Marshal(envelope)
			// The rid identifies a retained request; optional routing metadata
			// must not crowd out its durable verification gate.
			if len(b) > limit {
				delete(envelope, "m")
				delete(envelope, "term")
				b, _ = json.Marshal(envelope)
			}
		}
		if len(b) > limit {
			o.mu.Lock()
			if !o.closed {
				o.closed = true
				if o.conn != nil {
					go o.conn.Close(websocket.StatusCode(4408), "message budget exceeded")
				}
			}
			o.mu.Unlock()
			return false
		}
	}
	return o.add(item{priority: priority, data: b, size: len(b), done: done})
}
func (o *outbound) queued() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.bytes
}
func (o *outbound) screen(m, t string, f hub.Frame, full bool, reply string) {
	b, _ := json.Marshal(f)
	if len(b) > 48<<10 {
		return
	}
	priority := 3
	if reply != "" {
		priority = 0
	}
	o.add(item{priority: priority, screen: &screenItem{m, t, f, full, reply}, key: m + "\x00" + t, size: len(b)})
}
func (o *outbound) add(x item) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	if x.screen != nil {
		for i, old := range o.items {
			if old.screen != nil && old.key == x.key {
				o.bytes -= old.size
				o.items = append(o.items[:i], o.items[i+1:]...)
				break
			}
		}
	}
	o.bytes += x.size
	if o.bytes > 4<<20 {
		o.closed = true
		go o.conn.Close(websocket.StatusCode(4408), "outbound budget exceeded")
		return false
	}
	o.items = append(o.items, x)
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return true
}
func (o *outbound) pop() (item, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.items) == 0 {
		return item{}, false
	}
	best := 0
	for i := range o.items {
		if o.items[i].priority < o.items[best].priority {
			best = i
		}
	}
	x := o.items[best]
	o.items = append(o.items[:best], o.items[best+1:]...)
	o.bytes -= x.size
	return x, true
}

// The baseline changes only after a successful socket write, so coalescing never
// creates a diff against a frame this viewer did not receive.
func (o *outbound) write(ctx context.Context, x item) error {
	b := x.data
	var next viewBase
	if x.screen != nil {
		s := x.screen
		k := x.key
		rev := s.frame.Rev
		if rev == 0 {
			o.rev[k]++
			rev = o.rev[k]
		}
		old, ok := o.base[k]
		f := s.frame
		msg := map[string]any{"t": "screen.frame", "m": s.m, "term": s.t, "rev": rev, "hash": f.Hash, "stable": f.Stable, "dialogExact": f.DialogExact, "scrolled": f.Scrolled, "asOf": f.At, "styles": f.Styles, "lines": f.Lines}
		if s.reply != "" {
			msg["re"] = s.reply
		}
		if ok && !s.full && len(old.rows) == len(f.RowHashes) && len(f.RowHashes) == len(f.Lines) {
			set := []any{}
			for i, h := range f.RowHashes {
				if old.rows[i] != h || old.styles != string(f.Styles) {
					set = append(set, []any{i, f.Lines[i]})
				}
			}
			msg["t"] = "screen.diff"
			msg["base"] = old.rev
			msg["set"] = set
			delete(msg, "lines")
		}
		b, _ = json.Marshal(msg)
		next = viewBase{rev, append([]string{}, f.RowHashes...), string(f.Styles)}
	}
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := o.conn.Write(deadline, websocket.MessageText, b); err != nil {
		return err
	}
	if x.screen != nil {
		o.base[x.key] = next
	}
	return nil
}
func (o *outbound) run(ctx context.Context) error {
	for {
		if x, ok := o.pop(); ok {
			err := o.write(ctx, x)
			if x.done != nil {
				x.done <- err
			}
			if err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-o.wake:
		}
	}
}

func (o *outbound) dropScreen(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := 0; i < len(o.items); {
		x := o.items[i]
		if x.screen != nil && x.key == key {
			o.bytes -= x.size
			o.items = append(o.items[:i], o.items[i+1:]...)
		} else {
			i++
		}
	}
}

func (o *outbound) replySync(ctx context.Context, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	done := make(chan error, 1)
	if !o.add(item{priority: 0, data: b, size: len(b), done: done}) {
		return context.Canceled
	}
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
		return ctx.Err()
	}
}
