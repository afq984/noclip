package main

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentswatch"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
)

const (
	holdScreenDebounce      = 120 * time.Millisecond
	holdScreenReadTimeout   = 100 * time.Millisecond
	holdScreenDecisionLimit = 300 * time.Millisecond
)

type holdScreenState uint8

const (
	holdScreenUnknown holdScreenState = iota
	holdScreenVisible
	holdScreenDismissing
	holdScreenAnswered
)

type holdScreenSample struct {
	dialog *coordapi.Dialog
	clear  bool
	size   [2]int
}

// claudeHoldScreen is shared by the background watcher and the last check
// before writing a decision to the hook. Screen samples never leave the coordinator.
type claudeHoldScreen struct {
	mu           sync.Mutex
	open         agentwire.AskOpen
	read         func(context.Context) holdScreenSample
	matchedSize  [2]int
	sampled      time.Time
	lastClear    time.Time
	missingSince time.Time
	answered     bool
	decided      bool
	hidden       bool // Claude shows a subagent's dialog only after its hooks end.
}

func (s *server) claudeHoldScreen(hook context.Context, who agentwire.Attribution, open agentwire.AskOpen) *claudeHoldScreen {
	return &claudeHoldScreen{open: open, read: func(ctx context.Context) holdScreenSample {
		if hook.Err() != nil {
			return holdScreenSample{}
		}
		a, err := s.client.Resolve(ctx, who.Term)
		if err != nil || a.Agent != "claude" {
			return holdScreenSample{}
		}
		process := (agentswatch.Service{Client: s.client, Boot: agentBoot()}).Process(ctx, a.Agent, a.Pane)
		if process == nil || process.PID != who.AgentPID || process.Start != who.AgentStart {
			return holdScreenSample{}
		}
		a.Status = "" // The hold itself may still make herdr report blocked.
		view, err := screen.Read(ctx, s.client, a, profile.For(a.Agent))
		if err != nil || hook.Err() != nil {
			return holdScreenSample{}
		}
		return classifyHoldScreen(view)
	}}
}

func classifyHoldScreen(view screen.Snapshot) holdScreenSample {
	if view.Frame.Scrolled {
		return holdScreenSample{}
	}
	sample := holdScreenSample{dialog: view.Frame.Analysis.Dialog, size: [2]int{len(view.Text), 0}}
	for _, row := range view.Text {
		sample.size[1] = max(sample.size[1], utf8.RuneCountInString(row))
	}
	if view.Analysis.Dialog != nil || !view.Analysis.Input.Found {
		return sample
	}
	// A live composer has a mode/shortcut footer. A clipped or half-drawn
	// dialog can escape menu parsing, so also reject surviving dialog rows.
	first, last := view.Analysis.Input.Rows[0]-1, view.Analysis.Input.Rows[1]
	if !strings.HasPrefix(view.Text[first], "──") || view.Text[first] != view.Text[last] {
		return sample
	}
	footer := ""
	for i, row := range view.Text {
		line := strings.TrimSpace(row)
		if strings.HasPrefix(line, "╌╌") || strings.HasPrefix(line, "Do you want to ") ||
			strings.HasPrefix(line, "Esc to cancel") || strings.Contains(line, "Tab to amend") {
			return sample
		}
		if i > last && line != "" {
			if footer != "" {
				return sample
			}
			footer = line
		}
	}
	sample.clear = strings.HasSuffix(footer, "← for agents") || footer == "? for shortcuts"
	return sample
}

func (w *claudeHoldScreen) observe(ctx context.Context) holdScreenState {
	w.mu.Lock()
	answered := w.answered
	w.mu.Unlock()
	if answered {
		return holdScreenAnswered
	}
	ctx, cancel := context.WithTimeout(ctx, holdScreenReadTimeout)
	defer cancel()
	started := time.Now()
	sample := w.read(ctx)
	if ctx.Err() != nil {
		sample = holdScreenSample{}
	}
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.answered {
		return holdScreenAnswered
	}
	// A used decision also clears the dialog.
	if w.decided || started.Before(w.sampled) {
		return holdScreenUnknown
	}
	w.sampled = started
	dialog := sample.dialog
	matches := dialog != nil && dialog.Parsed && dialog.Kind == "permission" && coordapi.MatchesToolApproval(dialog.ApprovalMatch, w.open)
	if sample.size != [2]int{} && sample.size != w.matchedSize {
		w.matchedSize = [2]int{}
	}
	if matches {
		w.hidden = false
		w.matchedSize = sample.size
		w.missingSince = time.Time{}
	}
	if matches || w.hidden { // Nobody can have answered a hidden dialog.
		return holdScreenVisible
	}
	if dialog != nil || !sample.clear || w.matchedSize == [2]int{} {
		w.missingSince = time.Time{}
		return holdScreenUnknown
	}
	if w.missingSince.IsZero() || now.Sub(w.lastClear) > 2*holdScreenDebounce {
		w.missingSince = now
	}
	w.lastClear = now
	if now.Sub(w.missingSince) < holdScreenDebounce {
		return holdScreenDismissing
	}
	w.answered = true
	return holdScreenAnswered
}

// checkDecision reports whether the dialog was still open. It looks again after
// an inconclusive read, and lets the decision through when time runs out.
func (w *claudeHoldScreen) checkDecision(ctx context.Context) (bool, error) {
	// Leave at least 700 ms of the hub's frame budget for transport and
	// writing to the hook. Watcher reads run without holding the state lock.
	ctx, cancel := context.WithTimeout(ctx, holdScreenDecisionLimit)
	defer cancel()
	ticker := time.NewTicker(holdScreenDebounce / 4)
	defer ticker.Stop()
	state := holdScreenUnknown
	for ctx.Err() == nil {
		if state = w.observe(ctx); state == holdScreenVisible || state == holdScreenAnswered {
			break
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.answered {
		return false, agentsock.ErrApprovalAnswered
	}
	w.decided = true
	return state == holdScreenVisible, nil
}
