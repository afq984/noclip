package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/afq984/noclip/internal/proto"
)

type pane struct {
	ID       string `json:"pane_id"`
	Revision uint64 `json:"revision"`
}
type notice struct {
	raw        json.RawMessage
	err        error
	pane       string
	generation uint64
}

// Lifecycle is subscribed before snapshots. Every pane has a status subscription.
// 0.9.5 rejects output-change subscriptions, so text/revision polling fills
// that gap. All upstream sockets are merged into this request's single ordered stream.
func (s *server) watch(ctx context.Context, send func(any) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inbox := make(chan notice, 128)
	var generation uint64
	subscribe := func(types []map[string]any, id string) (context.CancelFunc, uint64, error) {
		subctx, stop := context.WithCancel(ctx)
		dec, close, err := s.client.Subscribe(subctx, types)
		if err != nil {
			stop()
			return nil, 0, err
		}
		generation++
		gen := generation
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer close()
			for {
				var raw json.RawMessage
				err := dec.Decode(&raw)
				select {
				case inbox <- notice{raw: raw, err: err, pane: id, generation: gen}:
				case <-subctx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		}()
		return stop, gen, nil
	}
	_, _, err := subscribe([]map[string]any{{"type": "pane.created"}, {"type": "pane.closed"}}, "")
	if err != nil {
		return err
	}
	type tracked struct {
		stop       context.CancelFunc
		generation uint64
		revision   uint64
		content    string
	}
	panes := map[string]tracked{}
	reconcile := func(initial bool) (json.RawMessage, error) {
		raw, err := s.client.Call(ctx, "pane.list", map[string]any{})
		if err != nil {
			return nil, err
		}
		var list struct {
			Panes []pane `json:"panes"`
		}
		if err = json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, p := range list.Panes {
			seen[p.ID] = true
			old, exists := panes[p.ID]
			if !exists {
				stop, gen, e := subscribe([]map[string]any{{"type": "pane.agent_status_changed", "pane_id": p.ID}}, p.ID)
				if e != nil {
					var api *proto.Error
					if errors.As(e, &api) && api.Code == "pane_not_found" {
						continue
					}
					return nil, fmt.Errorf("subscribe %s: %w", p.ID, e)
				}
				old = tracked{stop: stop, generation: gen, revision: p.Revision}
			}
			// Headless 0.9.5 can leave revisions at zero even as pane.read changes.
			// Compare visible text as well; expose the hash rather than inventing a
			// herdr revision. Polling provides a lightweight fallback for output changes.
			output, e := s.client.Call(ctx, "pane.read", map[string]any{"pane_id": p.ID, "source": "visible", "format": "text"})
			if e != nil {
				var api *proto.Error
				if errors.As(e, &api) && api.Code == "pane_not_found" {
					old.stop()
					delete(panes, p.ID)
					delete(seen, p.ID)
					continue
				}
				old.stop()
				return nil, e
			}
			var read struct {
				Read struct {
					Text string `json:"text"`
				} `json:"read"`
			}
			if e = json.Unmarshal(output, &read); e != nil {
				old.stop()
				return nil, e
			}
			sum := sha256.Sum256([]byte(read.Read.Text))
			content := hex.EncodeToString(sum[:])
			if exists && !initial && (old.revision != p.Revision || old.content != content) {
				if err = send(map[string]any{"type": "event", "source": "text_hash_poll", "event": map[string]any{"type": "pane_output_changed", "pane_id": p.ID, "revision": p.Revision, "content_sha256": content}}); err != nil {
					return nil, err
				}
			}
			old.content = content
			old.revision = p.Revision
			panes[p.ID] = old
		}
		for id, p := range panes {
			if !seen[id] {
				p.stop()
				delete(panes, id)
			}
		}
		return raw, nil
	}
	// Establish all status subscriptions before taking the published snapshot.
	if _, err = reconcile(true); err != nil {
		return err
	}
	agents, err := s.client.Call(ctx, "agent.list", map[string]any{})
	if err != nil {
		return err
	}
	snapshot, err := reconcile(true)
	if err != nil {
		return err
	}
	if err = send(map[string]any{"type": "snapshot", "agents": agents, "panes": snapshot, "output_mode": "text_hash_poll", "poll_ms": 250}); err != nil {
		return err
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case n := <-inbox:
			if n.err != nil {
				if n.pane != "" {
					p, ok := panes[n.pane]
					if !ok || p.generation != n.generation {
						continue
					}
				}
				return fmt.Errorf("herdr subscription disconnected: %w", n.err)
			}
			if n.pane == "" {
				if _, err = reconcile(false); err != nil {
					return err
				}
			}
			if err = send(map[string]any{"type": "event", "source": "subscription", "event": n.raw}); err != nil {
				return err
			}
		case <-tick.C:
			if _, err = reconcile(false); err != nil {
				return err
			}
		}
	}
}
