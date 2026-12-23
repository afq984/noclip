package main

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
)

func (s *server) summaries(ctx context.Context, raw json.RawMessage) (any, error) {
	var p coordapi.SummariesParams
	if e := json.Unmarshal(raw, &p); e != nil {
		return nil, e
	}
	if len(p.Keys) > 32 {
		return nil, &proto.Error{Code: "bad_request", Message: "at most 32 keys"}
	}
	items, e := s.transcriptResolver().Summaries(ctx, &s.summaryCache, p.Keys)
	if e != nil {
		return nil, e
	}
	return coordapi.SummariesResult{Items: items}, nil
}
