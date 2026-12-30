// Package history reads the conversations that Claude Code, Codex and Antigravity
// keep on the hub's own computer, for when no coordinator is linked to read them.
// It only reads, and only the folders the harnesses keep their conversations in:
// what comes from the app is a conversation's key, never a path.
package history

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Computer answers the coordinator's transcript requests from the files. With no
// herdr to ask, it can't tell whether a session still runs.
type Computer struct {
	resolver  conv.Resolver
	summaries conv.SummaryCache
	mu        sync.Mutex
	heads     map[string]headEntry // by path
	folders   map[string]string    // and the folder each file started in
}

var _ hub.Coordinator = (*Computer)(nil)

// Home is the user's, below which the files are read.
func (c *Computer) Home() string { return c.resolver.Home }

// New reads below home, the user's.
func New(home string) *Computer {
	return &Computer{resolver: conv.Resolver{Home: home, Unwatched: true}}
}

func (c *Computer) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var result any
	switch method {
	case "transcript.open":
		var p conv.OpenRequest
		if err = json.Unmarshal(raw, &p); err == nil {
			result, err = c.resolver.OpenStream(ctx, p)
		}
	case "transcript.read":
		result, err = c.resolver.Read(ctx, raw)
	case "transcript.fetch":
		result, err = c.resolver.FetchRequest(ctx, raw)
	case "transcript.summaries":
		var p coordapi.SummariesParams
		if err = json.Unmarshal(raw, &p); err == nil {
			var items []conv.Summary
			items, err = c.resolver.Summaries(ctx, &c.summaries, p.Keys)
			result = coordapi.SummariesResult{Items: items}
		}
	default:
		return fmt.Errorf("%s needs herdr", method)
	}
	if err != nil {
		return err
	}
	if raw, err = json.Marshal(result); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Watch follows a conversation's file as it grows.
func (c *Computer) Watch(ctx context.Context, method string, params any) (hub.Stream, error) {
	if method != "transcript.watch" {
		return nil, fmt.Errorf("%s needs herdr", method)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var p struct {
		Key    string            `json:"key"`
		Cursor transcript.Cursor `json:"cursor"`
		Budget conv.Budget       `json:"budget"`
	}
	if err = json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &watch{pages: make(chan json.RawMessage), cancel: cancel}
	go func() {
		defer close(w.pages)
		c.resolver.Watch(ctx, p.Key, p.Cursor, nil, func(page any) error {
			b, err := json.Marshal(page)
			if err != nil {
				return err
			}
			select {
			case w.pages <- b:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}, p.Budget)
	}()
	return w, nil
}

type watch struct {
	pages  chan json.RawMessage
	cancel context.CancelFunc
}

func (w *watch) Recv(ctx context.Context) (json.RawMessage, error) {
	select {
	case page, ok := <-w.pages:
		if !ok {
			return nil, io.EOF
		}
		return page, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (w *watch) Close() { w.cancel() }
