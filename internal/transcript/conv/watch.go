package conv

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"time"
)

// Ticker/Clock make both poll intervals controllable without sleeping in tests.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}
type Clock interface{ Ticker(time.Duration) Ticker }
type realClock struct{}
type realTicker struct{ *time.Ticker }

func (realClock) Ticker(d time.Duration) Ticker { return realTicker{time.NewTicker(d)} }
func (t realTicker) C() <-chan time.Time        { return t.Ticker.C }

type Moved struct {
	Key  string `json:"key"`
	Type string `json:"type"`
}

// Lookup is stateless: it rebinds the key to a pane through local process_info.
// A subagent inherits its main session's liveness, never its text or parser state.
func (r Resolver) Lookup(ctx context.Context, key string) (Located, *Pane) {
	base := r.ByKey(key)
	k, e := transcript.ParseKey(key)
	if e != nil {
		return base, nil
	}
	mainKey := key
	if k.Subagent != "" {
		mainKey = "claude/" + k.Session
	}
	if r.Panes != nil {
		panes, e := r.Panes(ctx)
		if e == nil {
			for _, p := range panes {
				if p.Agent != k.Agent {
					continue
				}
				l := r.Primary(ctx, p)
				if l.Key == mainKey && (l.Liveness.State == "live" || l.Liveness.State == "pending") {
					if k.Subagent == "" {
						return l, &p
					}
					base.Liveness = l.Liveness
					return base, &p
				}
			}
		}
	}
	return base, nil
}
// Empty answers a read when the transcript has no file. A cursor for another
// key resets as foreign, and a legacy cursor for this key resets as version;
// both get a fresh cursor for this stream at offset 0, as Since would.
func (s Service) Empty(c transcript.Cursor) Reply {
	var reset *Reset
	switch {
	case c.KeyH != transcript.KeyHash(s.Key):
		reset = &Reset{Reason: "foreign"}
	case c.Legacy:
		reset = &Reset{Reason: "version"}
	}
	if reset != nil {
		c = transcript.Cursor{KeyH: transcript.KeyHash(s.Key), PV: s.version()}
	}
	out := Reply{Reset: reset, Stream: Stream{s.Key, c.Gen, s.version()}, Liveness: s.Liveness, Events: []transcript.Event{}, Cursor: c, Start: transcript.Pos{KeyH: transcript.KeyHash(s.Key), Gen: c.Gen, Off: c.Off}}
	out.FromStart = c.Off == 0
	return out
}

// Watch holds only a request-scoped cursor and discovery binding. Moved ends
// this watch; the caller opens the new stream and starts a new watch.
func (r Resolver) Watch(ctx context.Context, key string, c transcript.Cursor, clock Clock, send func(any) error, budgets ...Budget) error {
	b := Budget{}
	if len(budgets) > 0 {
		b = budgets[0]
	}
	if _, e := transcript.ParseKey(key); e != nil {
		return e
	}
	if c.KeyH != transcript.KeyHash(key) {
		return fmt.Errorf("foreign watch cursor")
	}
	if clock == nil {
		clock = realClock{}
	}
	poll := clock.Ticker(500 * time.Millisecond)
	discover := clock.Ticker(2 * time.Second)
	defer poll.Stop()
	defer discover.Stop()
	loc, bound := r.Lookup(ctx, key)
	svc := r.Service(loc)
	var lastMeta string
	var observed os.FileInfo
	var observedPath string
	read := func(force bool) error {
		for {
			if e := ctx.Err(); e != nil {
				return e
			}
			var reply Reply
			var e error
			if svc.Path == "" || svc.Liveness.State == "stale" {
				reply = svc.Empty(c)
				observed = nil
			} else {
				path, pathErr := svc.path()
				info, statErr := os.Stat(path)
				if !force && pathErr == nil && statErr == nil && path == observedPath && jsonl.SameSnapshot(observed, info) {
					reply = svc.Empty(c)
				} else {
					svc.ctx = ctx
					reply, e = svc.Since(c, b)
					// Only suppress reads once the entire observed snapshot is drained.
					// Stamping before Since ensures concurrent appends are polled again.
					if e == nil && !reply.More && pathErr == nil && statErr == nil {
						observed, observedPath = info, path
					}
				}
				if e != nil {
					return e
				}
			}
			meta, _ := json.Marshal(struct {
				L Liveness
				A map[string]AgentInfo
			}{reply.Liveness, reply.Agents})
			changed := force || reply.Cursor != c || reply.Reset != nil || string(meta) != lastMeta || len(reply.Events) > 0
			c = reply.Cursor
			lastMeta = string(meta)
			if changed {
				if e = send(reply); e != nil {
					return e
				}
			}
			if !reply.More {
				return nil
			}
			force = false
		}
	}
	if e := read(true); e != nil {
		return e
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C():
			if e := read(false); e != nil {
				return e
			}
		case <-discover.C():
			var next Located
			if bound != nil {
				next = r.Primary(ctx, *bound)
			} else {
				next, bound = r.Lookup(ctx, key)
			}
			current, _ := transcript.ParseKey(key)
			mainKey := key
			if current.Subagent != "" {
				mainKey = "claude/" + current.Session
			}
			if (next.Liveness.State == "live" || next.Liveness.State == "pending") && next.Key != "" && next.Key != mainKey {
				return send(Moved{Key: next.Key, Type: "moved"})
			}
			if bound != nil {
				if next.Key == mainKey {
					if current.Subagent == "" {
						nextSvc := r.Service(next)
						if nextSvc.Path == "" {
							nextSvc.Path = svc.Path
						}
						svc = nextSvc
					} else {
						svc.Liveness = next.Liveness
					}
				} else if next.Liveness.State == "stale" {
					svc.Liveness = next.Liveness
				} else {
					svc.Liveness = Liveness{State: "exited"}
				}
			} else {
				svc = r.Service(next)
			}
			if e := read(false); e != nil {
				return e
			}
		}
	}
}
