package api

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"sync"
	"time"
)

type item struct {
	done     chan error
	priority int
	data     []byte
}
type outbound struct {
	mu     sync.Mutex
	items  []item
	bytes  int
	wake   chan struct{}
	conn   *websocket.Conn
	closed bool
}

func newOutbound(c *websocket.Conn) *outbound {
	return &outbound{wake: make(chan struct{}, 1), conn: c}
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
	return o.add(item{priority: priority, data: b, done: done})
}
func (o *outbound) queued() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.bytes
}
func (o *outbound) add(x item) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	o.bytes += len(x.data)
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
	o.bytes -= len(x.data)
	return x, true
}

func (o *outbound) write(ctx context.Context, x item) error {
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return o.conn.Write(deadline, websocket.MessageText, x.data)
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

func (o *outbound) replySync(ctx context.Context, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	done := make(chan error, 1)
	if !o.add(item{priority: 0, data: b, done: done}) {
		return context.Canceled
	}
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
		return ctx.Err()
	}
}
