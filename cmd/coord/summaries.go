package main

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func (s *server) summaries(ctx context.Context, raw json.RawMessage) (any, error) {
	var p coordapi.SummariesParams
	if e := json.Unmarshal(raw, &p); e != nil {
		return nil, e
	}
	if len(p.Keys) > 32 {
		return nil, &proto.Error{Code: "bad_request", Message: "at most 32 keys"}
	}
	items := make([]conv.Summary, 0, len(p.Keys))
	r := s.transcriptResolver()
	for _, key := range p.Keys {
		if _, e := transcript.ParseKey(key); e != nil {
			return nil, e
		}
		loc := r.ByKey(key)
		v := conv.Summary{Key: key, State: "missing"}
		if loc.Path != "" {
			var e error
			v, e = s.summaryCache.Summary(ctx, r.Service(loc))
			if e != nil {
				return nil, e
			}
		}
		items = append(items, v)
	}
	return coordapi.SummariesResult{Items: items}, nil
}
