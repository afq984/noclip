package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/redact"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"strings"
	"time"
)

func (s *server) transcriptResolver() conv.Resolver {
	if s.transcripts != nil {
		return *s.transcripts
	}
	return conv.Resolver{
		Redactor: redact.Rules{},
		PaneRead: s.client.PaneRead,
		ProcessInfo: func(ctx context.Context, pane string) ([]conv.Process, error) {
			ps, e := s.client.ProcessInfo(ctx, pane)
			out := make([]conv.Process, 0, len(ps))
			for _, p := range ps {
				out = append(out, conv.Process{PID: p.PID, Name: p.Name, Argv: p.Argv, CWD: p.CWD})
			}
			return out, e
		},
		Panes: func(ctx context.Context) ([]conv.Pane, error) {
			raw, e := s.client.Call(ctx, "pane.list", map[string]any{})
			if e != nil {
				return nil, e
			}
			var response struct {
				Panes []struct {
					ID    string `json:"pane_id"`
					Agent string `json:"agent"`
				} `json:"panes"`
			}
			if e = json.Unmarshal(raw, &response); e != nil {
				return nil, e
			}
			out := make([]conv.Pane, 0, len(response.Panes))
			for _, p := range response.Panes {
				out = append(out, conv.Pane{ID: p.ID, Agent: p.Agent})
			}
			return out, nil
		},
	}
}

type openReply struct {
	Stream   *conv.Stream  `json:"stream,omitempty"`
	Liveness conv.Liveness `json:"liveness"`
}

func (s *server) transcriptCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	r := s.transcriptResolver()
	switch method {
	case "transcript.open":
		var p struct {
			conv.OpenRequest
			Terminal string `json:"terminal"`
			Agent    string `json:"agent"`
		}
		if e := json.Unmarshal(raw, &p); e != nil {
			return nil, e
		}
		if p.Terminal != "" {
			a, e := s.client.Resolve(ctx, p.Terminal)
			if e != nil {
				return nil, e
			}
			if p.Agent != "" && p.Agent != a.Agent {
				return nil, fmt.Errorf("agent mismatch")
			}
			p.Pane = conv.Pane{ID: a.Pane, Agent: a.Agent}
		}
		loc := r.Open(ctx, p.OpenRequest)
		out := openReply{Liveness: loc.Liveness}
		if loc.Key != "" && loc.Liveness.State != "stale" {
			header, e := r.Service(loc).Header()
			if e != nil {
				return nil, e
			}
			out.Stream = &header
		}
		return out, nil
	case "transcript.read":
		var p struct {
			Key    string             `json:"key"`
			Mode   string             `json:"mode"`
			Filter string             `json:"filter"`
			Cursor *transcript.Cursor `json:"cursor"`
			Before *transcript.Pos    `json:"before"`
			Budget conv.Budget        `json:"budget"`
		}
		if e := json.Unmarshal(raw, &p); e != nil {
			return nil, e
		}
		if _, e := transcript.ParseKey(p.Key); e != nil {
			return nil, e
		}
		if p.Filter != "" && p.Filter != "all" && p.Filter != "chat" {
			return nil, fmt.Errorf("invalid transcript filter")
		}
		p.Budget.Filter = p.Filter
		loc, _ := r.Lookup(ctx, p.Key)
		svc := r.Service(loc)
		if svc.Path == "" {
			if p.Filter == "chat" && (svc.Liveness.State == "none" || svc.Liveness.State == "pending") {
				svc.Liveness.State = "missing"
			}
			if p.Mode == "since" && p.Cursor != nil {
				out := svc.Empty(*p.Cursor)
				out.Filter = p.Filter
				return out, nil
			}
			if p.Mode == "tail" {
				header, _ := svc.Header()
				c := transcript.Cursor{KeyH: transcript.KeyHash(p.Key), PV: header.PV, RV: header.RV}
				out := svc.Empty(c)
				out.Filter = p.Filter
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
	case "transcript.fetch":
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
		return r.Service(loc).Fetch(p.Handle, p.Offset, p.Limit, p.EnvelopeBytes)
	}
	return nil, fmt.Errorf("unknown transcript method")
}

func (s *server) sendPosition(ctx context.Context, who agentwire.Attribution) *agentwire.LastText {
	if who.Kind == "claude" {
		// Claude can start a command before flushing its call to JSONL.
		timer := time.NewTimer(150 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil
		}
	}
	key, event := s.transcriptResolver().SendPosition(who.Kind, who.AgentPID)
	if event == "" {
		return nil
	}
	return &agentwire.LastText{Key: key, Event: event}
}

func (s *server) lastText(ctx context.Context, who agentwire.Attribution, session, body string) *agentwire.LastText {
	if ctx.Err() != nil || session == "" {
		return nil
	}
	r := s.transcriptResolver()
	deadline := time.NewTimer(175 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		loc := r.ForStop(who.Kind, session, who.AgentPID)
		if loc.Path != "" && strings.HasPrefix(loc.Key, who.Kind+"/") {
			event, err := r.Service(loc).LastText(body)
			if err == nil && event != "" {
				return &agentwire.LastText{Key: loc.Key, Event: event}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-deadline.C:
			return nil
		case <-ticker.C:
		}
	}
}
