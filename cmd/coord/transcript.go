package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/transcript/conv"
	"strings"
	"time"
)

func (s *server) transcriptResolver() conv.Resolver {
	if s.transcripts != nil {
		return *s.transcripts
	}
	return conv.Resolver{
		PaneRead:     s.client.PaneRead,
		ProcessStart: agentsock.ProcessStart,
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
		out, e := r.OpenStream(ctx, p.OpenRequest)
		if e != nil {
			return nil, e
		}
		return out, nil
	case "transcript.read":
		return r.Read(ctx, raw)
	case "transcript.fetch":
		return r.FetchRequest(ctx, raw)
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
	if !sameAgentProcess(who) {
		return nil
	}
	key, event := s.transcriptResolver().SendPosition(who.Kind, who.AgentPID)
	if event == "" || !sameAgentProcess(who) {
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
		if !sameAgentProcess(who) {
			return nil
		}
		loc := r.ForStop(who.Kind, session, who.AgentPID)
		if loc.Path != "" && strings.HasPrefix(loc.Key, who.Kind+"/") {
			event, err := r.Service(loc).LastText(body)
			if err == nil && event != "" && sameAgentProcess(who) {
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

func sameAgentProcess(who agentwire.Attribution) bool {
	return who.AgentStart != 0 && agentsock.ProcessStart(who.AgentPID) == who.AgentStart
}
