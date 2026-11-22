package conv

import (
	"context"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

var ErrPromptAnchor = errors.New("prompt anchor unavailable")

func (s Service) previousPrompt(r *jsonl.Reader, before int64) (string, error) {
	s.Redactor = transcript.Identity{}
	s.promptHash = true
	for before > 0 {
		row, ok, err := r.Prev(before)
		if err != nil || !ok {
			return "", err
		}
		before = row.Off
		events := s.row(row)
		for i := len(events) - 1; i >= 0; i-- {
			if ev := events[i]; ev.User != nil && ev.User.Source == "prompt" {
				return ev.ID.String(), nil
			}
		}
	}
	return "", nil
}

// PromptShas reads complete, unredacted parser events, before display clipping.
// after is an event ID, not a byte cursor; a missing anchor fails closed.
func (s Service) PromptShas(ctx context.Context, after *string) ([]coordapi.PromptSha, error) {
	var anchor transcript.EventID
	if after != nil {
		var e error
		anchor, e = transcript.ParseID(*after)
		if e != nil {
			return nil, fmt.Errorf("%w: %v", ErrPromptAnchor, e)
		}
	}
	r, e := s.open()
	if e != nil {
		return nil, e
	}
	defer r.Close()
	if after != nil && (!r.IsBoundary(anchor.Off) || anchor.Off >= r.End) {
		return nil, ErrPromptAnchor
	}
	// Hashes need the raw text: transcript.Redact treats a nil redactor as the real rules.
	s.Redactor = transcript.Identity{}
	s.promptHash = true
	out := []coordapi.PromptSha{}
	found := after == nil
	off := int64(0)
	if after != nil {
		off = anchor.Off
	}
	for off < r.End {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		row, ok, e := r.Next(off)
		if e != nil {
			return nil, e
		}
		if !ok {
			break
		}
		off = row.Next
		if row.TooLarge {
			continue
		}
		if _, e := transcript.Decode(row.Data); e != nil {
			return nil, fmt.Errorf("invalid transcript row")
		}
		for _, ev := range s.row(row) {
			if ev.User == nil || ev.User.Source != "prompt" {
				continue
			}
			if after != nil && ev.ID == anchor {
				found = true
				continue
			}
			if after != nil && ev.ID.Compare(anchor) <= 0 {
				continue
			}
			out = append(out, coordapi.PromptSha{ID: ev.ID.String(), Sha: coordapi.TextSha(ev.User.Text)})
		}
	}
	if !found {
		return nil, ErrPromptAnchor
	}
	return out, nil
}
