package conv

// What a transcript request reads and answers, for a coordinator and for the hub
// reading its own computer.

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/afq984/noclip/internal/transcript"
)

// OpenReply is the answer to transcript.open.
type OpenReply struct {
	Stream   *Stream  `json:"stream,omitempty"`
	Liveness Liveness `json:"liveness"`
}

// OpenStream is transcript.open, once the request names its pane.
func (r Resolver) OpenStream(ctx context.Context, req OpenRequest) (OpenReply, error) {
	loc := r.Open(ctx, req)
	out := OpenReply{Liveness: loc.Liveness}
	if loc.Key != "" && loc.Liveness.State != "stale" {
		header, e := r.Service(loc).Header()
		if e != nil {
			return out, e
		}
		out.Stream = &header
	}
	return out, nil
}

// Read is transcript.read.
func (r Resolver) Read(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Key    string             `json:"key"`
		Mode   string             `json:"mode"`
		Cursor *transcript.Cursor `json:"cursor"`
		Before *transcript.Pos    `json:"before"`
		Budget Budget             `json:"budget"`
	}
	if e := json.Unmarshal(raw, &p); e != nil {
		return nil, e
	}
	if _, e := transcript.ParseKey(p.Key); e != nil {
		return nil, e
	}
	loc, _ := r.Lookup(ctx, p.Key)
	svc := r.Service(loc)
	svc.ctx = ctx
	if svc.Path == "" {
		if p.Mode == "since" && p.Cursor != nil {
			return svc.Empty(*p.Cursor), nil
		}
		if p.Mode == "tail" {
			header, _ := svc.Header()
			c := transcript.Cursor{KeyH: transcript.KeyHash(p.Key), PV: header.PV}
			out := svc.Empty(c)
			out.Subagent = svc.self()
			return out, nil
		}
		return nil, fmt.Errorf("transcript unavailable")
	}
	switch p.Mode {
	case "tail":
		return svc.Tail(p.Budget)
	case "since":
		if p.Cursor != nil {
			return svc.Since(*p.Cursor, p.Budget)
		}
	case "before":
		if p.Before != nil {
			return svc.Before(*p.Before, p.Budget)
		}
	}
	return nil, fmt.Errorf("read requires mode and matching position")
}

// FetchRequest is transcript.fetch.
func (r Resolver) FetchRequest(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Key           string `json:"key"`
		Handle        string `json:"handle"`
		Offset        int    `json:"offset"`
		Limit         int    `json:"limit"`
		EnvelopeBytes int    `json:"envelopeBytes"`
	}
	if e := json.Unmarshal(raw, &p); e != nil {
		return nil, e
	}
	if _, e := transcript.ParseKey(p.Key); e != nil {
		return nil, e
	}
	loc := r.ByKey(p.Key)
	if loc.Path == "" {
		return nil, fmt.Errorf("transcript unavailable")
	}
	svc := r.Service(loc)
	svc.ctx = ctx
	return svc.Fetch(p.Handle, p.Offset, p.Limit, p.EnvelopeBytes)
}

// Summaries is transcript.summaries.
func (r Resolver) Summaries(ctx context.Context, cache *SummaryCache, keys []string) ([]Summary, error) {
	items := make([]Summary, 0, len(keys))
	for _, key := range keys {
		if _, e := transcript.ParseKey(key); e != nil {
			return nil, e
		}
		loc := r.ByKey(key)
		v := Summary{Key: key, State: "missing"}
		if loc.Path != "" {
			var e error
			v, e = cache.Summary(ctx, r.Service(loc))
			if e != nil {
				return nil, e
			}
		}
		items = append(items, v)
	}
	return items, nil
}
