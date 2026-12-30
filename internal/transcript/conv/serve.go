package conv

import (
	"context"

	"fmt"

	"github.com/afq984/noclip/internal/transcript"
)

// OpenReply is the answer to transcript.open.
type OpenReply struct {
	Stream   *Stream  `json:"stream,omitempty"`
	Liveness Liveness `json:"liveness"`
}

// OpenStream resolves a key or a tool call to its conversation.
func (r Resolver) OpenStream(ctx context.Context, req OpenRequest) (OpenReply, error) {
	loc := r.Open(req)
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

type ReadRequest struct {
	Key    string
	Mode   string
	Cursor *transcript.Cursor
	Before *transcript.Pos
	Budget Budget
}

func (r Resolver) Read(ctx context.Context, p ReadRequest) (Reply, error) {
	if _, e := transcript.ParseKey(p.Key); e != nil {
		return Reply{}, e
	}
	loc := r.ByKey(p.Key)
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
		return Reply{}, fmt.Errorf("transcript unavailable")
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
	return Reply{}, fmt.Errorf("read requires mode and matching position")
}

type FetchRequest struct {
	Key           string
	Handle        string
	Offset        int
	Limit         int
	EnvelopeBytes int
}

func (r Resolver) FetchRequest(ctx context.Context, p FetchRequest) (FetchReply, error) {
	if _, e := transcript.ParseKey(p.Key); e != nil {
		return FetchReply{}, e
	}
	loc := r.ByKey(p.Key)
	if loc.Path == "" {
		return FetchReply{}, fmt.Errorf("transcript unavailable")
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
