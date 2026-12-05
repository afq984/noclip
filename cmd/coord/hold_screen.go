package main

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentswatch"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
)

const holdScreenDebounce = 120 * time.Millisecond

type holdScreenState uint8

const (
	holdScreenUnknown holdScreenState = iota
	holdScreenVisible
	holdScreenAnswered
)

// claudeHoldScreen is shared by the background watcher and the last check
// before writing a decision to the hook. Screen samples never leave the coordinator.
type claudeHoldScreen struct {
	mu           sync.Mutex
	open         agentwire.AskOpen
	read         func(context.Context) (*coordapi.Dialog, bool)
	seen         bool
	missingSince time.Time
	answered     bool
}

func (s *server) claudeHoldScreen(hook context.Context, who agentwire.Attribution, open agentwire.AskOpen) *claudeHoldScreen {
	return &claudeHoldScreen{open: open, read: func(ctx context.Context) (*coordapi.Dialog, bool) {
		if hook.Err() != nil {
			return nil, false
		}
		ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
		a, err := s.client.Resolve(ctx, who.Term)
		if err != nil || a.Agent != "claude" {
			return nil, false
		}
		process := (agentswatch.Service{Client: s.client, Boot: agentBoot()}).Process(ctx, a.Agent, a.Pane)
		if process == nil || process.PID != who.AgentPID || process.Start != who.AgentStart {
			return nil, false
		}
		a.Status = "" // The hold itself may still make herdr report blocked.
		view, err := screen.Read(ctx, s.client, a, profile.For(a.Agent))
		if err != nil || hook.Err() != nil || strings.TrimSpace(strings.Join(view.Text, "")) == "" {
			return nil, false
		}
		return view.Frame.Analysis.Dialog, true
	}}
}

func (w *claudeHoldScreen) observe(ctx context.Context) holdScreenState {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.answered {
		return holdScreenAnswered
	}
	dialog, ok := w.read(ctx)
	if !ok || dialog != nil && !dialog.Parsed {
		w.missingSince = time.Time{}
		return holdScreenUnknown
	}
	if dialog != nil && dialog.Kind == "permission" && coordapi.MatchesToolApproval(dialog.ApprovalMatch, w.open) {
		w.seen = true
		w.missingSince = time.Time{}
		return holdScreenVisible
	}
	if w.seen {
		if w.missingSince.IsZero() {
			w.missingSince = time.Now()
		} else if time.Since(w.missingSince) >= holdScreenDebounce {
			w.answered = true
			return holdScreenAnswered
		}
	}
	return holdScreenUnknown
}

func (w *claudeHoldScreen) checkDecision(ctx context.Context) error {
	// An immediate phone answer can precede Claude's first paint by several
	// hundred milliseconds. Wait briefly for a live menu or a stable dismissal.
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		switch w.observe(ctx) {
		case holdScreenVisible:
			return nil
		case holdScreenAnswered:
			return agentsock.ErrApprovalAnswered
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return agentsock.ErrApprovalUnverified
}
