package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"time"
)

func (s *server) readScreen(ctx context.Context, terminal string) (coordapi.CFrame, error) {
	if terminal == "" {
		return coordapi.CFrame{}, &proto.Error{Code: "bad_request", Message: "terminal required"}
	}
	a, e := s.client.Resolve(ctx, terminal)
	if e != nil {
		return coordapi.CFrame{}, e
	}
	v, e := screen.Read(ctx, s.client, a, profile.For(a.Agent))
	return v.Frame, e
}
func (s *server) watchScreen(ctx context.Context, p coordapi.TerminalParams, send func(any) error) error {
	if p.IntervalMS == 0 {
		p.IntervalMS = 250
	}
	if p.IntervalMS < 250 || int64(p.IntervalMS) > int64((1<<63-1)/time.Millisecond) {
		return &proto.Error{Code: "bad_request", Message: "intervalMs must be at least 250"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type notice struct {
		generation int
		err        error
	}
	events := make(chan notice, 8)
	generation := 0
	pane := ""
	var stop context.CancelFunc
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	last := ""
	read := func() error {
		a, e := s.client.Resolve(ctx, p.Terminal)
		if e != nil {
			return e
		}
		if a.Pane != pane {
			if stop != nil {
				stop()
			}
			subctx, substop := context.WithCancel(ctx)
			stop = substop
			dec, close, e := s.client.Subscribe(subctx, []map[string]any{{"type": "pane.agent_status_changed", "pane_id": a.Pane}})
			if e != nil {
				return e
			}
			pane = a.Pane
			generation++
			g := generation
			go func() {
				defer close()
				for {
					var raw json.RawMessage
					e := dec.Decode(&raw)
					select {
					case events <- notice{g, e}:
					case <-subctx.Done():
						return
					}
					if e != nil {
						return
					}
				}
			}()
		}
		v, e := screen.Read(ctx, s.client, a, profile.For(a.Agent))
		if e != nil {
			return e
		}
		mark := v.Frame.Hash + "/" + v.Frame.DialogExact + fmt.Sprint(v.Frame.Scrolled)
		if mark != last {
			if e = send(v.Frame); e != nil {
				return e
			}
			last = mark
		}
		return nil
	}
	if e := read(); e != nil {
		return e
	}
	tick := time.NewTicker(time.Duration(p.IntervalMS) * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case n := <-events:
			if n.generation != generation {
				continue
			}
			e := n.err
			if e != nil {
				return fmt.Errorf("status subscription: %w", e)
			}
			if e = read(); e != nil {
				return e
			}
		case <-tick.C:
			if e := read(); e != nil {
				return e
			}
		}
	}
}
