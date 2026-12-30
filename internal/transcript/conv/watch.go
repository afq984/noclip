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

// Watch follows a file by key, including a file that appears after opening.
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
	loc := r.ByKey(key)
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
			svc = r.Service(r.ByKey(key))
			if e := read(false); e != nil {
				return e
			}
		}
	}
}
