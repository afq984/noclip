package conv

import (
	"context"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"sync"
)

// Scan visits a bounded file snapshot without clipping text. Redaction follows
// the Service policy; prompt hashing uses a separate unredacted Service copy.
func (s Service) Scan(ctx context.Context, fn func(transcript.Event) bool) error {
	r, e := s.open()
	if e != nil {
		return e
	}
	defer r.Close()
	for off := int64(0); off < r.End; {
		if e = ctx.Err(); e != nil {
			return e
		}
		row, ok, e := r.Next(off)
		if e != nil {
			return e
		}
		if !ok {
			break
		}
		off = row.Next
		if row.TooLarge {
			continue
		}
		for _, ev := range s.row(row) {
			if !fn(ev) {
				return nil
			}
		}
	}
	return nil
}

type Summary = coordapi.Summary

type summaryKey struct {
	path, key, pv, rv string
	subagent          bool
}
type summaryEntry struct {
	follow    Follower
	value     Summary
	largeInfo os.FileInfo
}

// SummaryCache belongs to a coordinator channel. Bound its retained metadata;
// entries contain no transcript bodies and do not outlive the channel.
type SummaryCache struct {
	mu      sync.Mutex
	entries map[summaryKey]*summaryEntry
}

func (c *SummaryCache) Summary(ctx context.Context, s Service) (Summary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pv, rv := s.versions()
	k := summaryKey{s.Path, s.Key, pv, rv, s.Subagent}
	if c.entries == nil {
		c.entries = map[summaryKey]*summaryEntry{}
	}
	v := c.entries[k]
	if v == nil {
		if len(c.entries) >= 128 {
			for old := range c.entries {
				delete(c.entries, old)
				break
			}
		}
		v = &summaryEntry{value: Summary{Key: s.Key, State: "ok"}}
		c.entries[k] = v
	}
	path, e := s.path()
	if e != nil {
		return v.value, e
	}
	info, e := os.Stat(path)
	if e != nil {
		return v.value, e
	}
	// Preserve the bounded first-prompt/tail policy for very large histories.
	if info.Size() > 64<<20 {
		if jsonl.SameSnapshot(v.largeInfo, info) {
			return v.value, ctx.Err()
		}
		out, e := s.Summary(ctx)
		if e == nil {
			v.value, v.largeInfo, v.follow = out, info, Follower{}
		}
		return out, e
	}
	v.largeInfo = nil
	e = v.follow.Scan(ctx, s, func() { v.value = Summary{Key: s.Key, State: "ok"} }, func(ev transcript.Event) {
		if !ev.TS.IsZero() {
			v.value.LastTS = ev.TS.UnixMilli()
		}
		if ev.User != nil && ev.User.Source == "prompt" {
			if v.value.FirstPrompt == "" {
				v.value.FirstPrompt = transcript.Chars(ev.User.Text, 160)
			}
			v.value.Prompts++
		}
	})
	out := v.value
	return out, e
}

func (s Service) Summary(ctx context.Context) (Summary, error) {
	out := Summary{Key: s.Key, State: "ok"}
	r, e := s.open()
	if e != nil {
		return out, e
	}
	large := r.Size > 64<<20
	r.Close()
	if large {
		out.Prompts = -1
	}
	e = s.Scan(ctx, func(ev transcript.Event) bool {
		if !ev.TS.IsZero() {
			out.LastTS = ev.TS.UnixMilli()
		}
		if ev.User != nil && ev.User.Source == "prompt" {
			if out.FirstPrompt == "" {
				out.FirstPrompt = transcript.Chars(ev.User.Text, 160)
			}
			if !large {
				out.Prompts++
			}
		}
		return !large || out.FirstPrompt == ""
	})
	if large && e == nil {
		page, e := s.Tail(Budget{Bytes: 4 << 10, Turns: 1})
		if e != nil {
			return out, e
		}
		for _, ev := range page.Events {
			if !ev.TS.IsZero() {
				out.LastTS = ev.TS.UnixMilli()
			}
		}
	}
	return out, e
}
