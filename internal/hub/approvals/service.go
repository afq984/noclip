// Package approvals owns the lifetime of held PermissionRequest connections.
package approvals

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/redact"
)

var NotFound = errors.New("not_found")

// The Claude hook starts its 3600-second timer before it opens the hold.
const questionHold = time.Hour - 5*time.Second

type Registry interface {
	OpenExact(context.Context, hub.AgentRef, agentwire.AskOpen, time.Time) (string, error)
	ExactState(hub.AgentRef, string, string, string, string)
	SetApprovalSettings(hub.AgentRef, string, hub.ApprovalSettings)
	SetApprovalOverride(context.Context, hub.AgentRef, string, *bool) (hub.ApprovalSettings, error)
	SetApprovalDefault(context.Context, string, bool) error
}

type Service struct {
	store    *store.Store
	registry Registry
	duration time.Duration
	mu       sync.Mutex
	held     map[string]*held
}

type WriteFrame func(context.Context, agentwire.Relay) error

type held struct {
	frameMu      sync.Mutex
	opened       chan struct{}
	ref          hub.AgentRef
	boot         string
	who          agentwire.Attribution
	open         agentwire.AskOpen
	id           string
	conn         uint64
	write        WriteFrame
	ctx          context.Context
	until        time.Time
	stop         chan struct{}
	ack          chan bool
	ready        bool
	deciding     bool
	typedAnswers bool
	answered     bool
	by           string
	expected     map[string]string
	result       *agentwire.AskResult
}

func New(db *store.Store, registry Registry, duration time.Duration) *Service {
	return &Service{store: db, registry: registry, duration: duration, held: make(map[string]*held)}
}

func (s *Service) settings(ctx context.Context, ref hub.AgentRef, boot string, who agentwire.Attribution) (hub.ApprovalSettings, error) {
	if !hub.HarnessFor(who.Kind).Caps.Hold {
		return hub.ApprovalSettings{}, nil
	}
	var defaultHold bool
	var override sql.NullBool
	err := s.store.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_defaults WHERE harness=?), (
		SELECT hold FROM approval_holds WHERE machine=? AND terminal=? AND boot_id=? AND agent_pid=? AND agent_start=?
	)`, who.Kind, ref.M, ref.Term, boot, who.AgentPID, who.AgentStart).Scan(&defaultHold, &override)
	settings := hub.ApprovalSettings{Hold: override.Bool, Overridden: override.Valid}
	return settings.WithDefault(defaultHold), err
}

func (s *Service) Refresh(ctx context.Context, ref hub.AgentRef, boot string, who agentwire.Attribution) {
	if boot == "" || who.AgentPID <= 0 || who.AgentStart == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.store.DB.ExecContext(ctx, `DELETE FROM approval_holds WHERE machine=? AND terminal=?
		AND (boot_id<>? OR agent_pid<>? OR agent_start<>?)`, ref.M, ref.Term, boot, who.AgentPID, who.AgentStart)
	if settings, err := s.settings(ctx, ref, boot, who); err == nil {
		s.registry.SetApprovalSettings(ref, who.Kind, settings)
	}
}

func (s *Service) Set(ctx context.Context, ref hub.AgentRef, device string, hold *bool) error {
	s.mu.Lock()
	settings, err := s.registry.SetApprovalOverride(ctx, ref, device, hold)
	var releases []*held
	if err == nil && !settings.Hold {
		releases = s.releaseToolHolds(func(h *held) bool { return h.ref == ref })
	}
	s.mu.Unlock()
	releaseFrames(releases)
	return err
}

func (s *Service) SetDefault(ctx context.Context, kind string, hold bool) error {
	s.mu.Lock()
	err := s.registry.SetApprovalDefault(ctx, kind, hold)
	var releases []*held
	if err == nil && !hold {
		releases = s.releaseToolHolds(func(h *held) bool {
			if h.who.Kind != kind {
				return false
			}
			settings, err := s.settings(context.WithoutCancel(ctx), h.ref, h.boot, h.who)
			return err == nil && !settings.Hold
		})
	}
	s.mu.Unlock()
	releaseFrames(releases)
	return err
}

// releaseToolHolds runs under the service lock. A committed decision owns its hold.
func (s *Service) releaseToolHolds(matches func(*held) bool) []*held {
	var releases []*held
	for _, h := range s.held {
		if h.open.Tool.Kind != "question" && !h.deciding && matches(h) {
			s.finish(h, "released")
			releases = append(releases, h)
		}
	}
	return releases
}

func (s *Service) Open(ctx context.Context, ref hub.AgentRef, boot string, who agentwire.Attribution, open agentwire.AskOpen, conn uint64, write WriteFrame) (agentwire.AskMode, func(bool), error) {
	mode := agentwire.AskMode{Mode: "observe"}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return mode, nil, ctx.Err()
	}
	var until time.Time
	switch open.Tool.Kind {
	case "question":
		until = time.Now().Add(questionHold)
	case "bash", "codex_exec", "codex_patch", "edit", "write", "webfetch", "mcp":
		if settings, err := s.settings(ctx, ref, boot, who); err == nil && settings.Hold {
			until = time.Now().Add(s.duration)
		}
	}
	if open.Clipped {
		until = time.Time{}
	}
	id, err := s.registry.OpenExact(ctx, ref, open, until)
	if err != nil || id == "" || until.IsZero() {
		return mode, nil, err
	}
	h := &held{ref: ref, boot: boot, who: who, open: open, id: id, conn: conn, write: write, ctx: ctx, until: until, stop: make(chan struct{}), opened: make(chan struct{}), ack: make(chan bool, 1),
		typedAnswers: hub.HarnessFor(who.Kind).Caps.TypedAnswers}
	s.held[id] = h
	return agentwire.AskMode{Mode: "hold", Ask: id}, func(written bool) {
		s.mu.Lock()
		if s.held[id] != h {
			s.mu.Unlock()
			// A release can win before the opening reply.
			if written {
				_ = h.frame(agentwire.Frame{Push: "release"}, true)
			}
			return
		}
		if !written {
			s.finish(h, "released")
			s.mu.Unlock()
			return
		}
		h.ready = true
		close(h.opened)
		s.mu.Unlock()
		go s.keepalive(h)
	}, nil
}

func (h *held) frame(frame agentwire.Frame, close bool) error {
	h.frameMu.Lock()
	defer h.frameMu.Unlock()
	if frame.Push != "release" {
		select {
		case <-h.stop:
			return NotFound
		default:
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), time.Second)
	defer cancel()
	return h.write(ctx, agentwire.Relay{Conn: h.conn, Frame: frame, Close: close})
}

func (s *Service) keepalive(h *held) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	expires := time.NewTimer(time.Until(h.until))
	defer expires.Stop()
	closed := h.ctx.Done()
	for {
		var trigger string
		select {
		case <-h.stop:
			return
		case <-closed:
			trigger = "closed"
			closed = nil
		case <-expires.C:
			trigger = "expired"
		case <-ticker.C:
			trigger = "keepalive"
		}
		s.mu.Lock()
		if s.held[h.id] != h {
			s.mu.Unlock()
			return
		}
		release := false
		switch {
		case h.answered:
			if trigger == "expired" {
				s.questionReceipt(h, nil)
			}
		case h.deciding:
			if trigger == "closed" {
				go s.closedHook(h)
			}
		case trigger == "keepalive" && closed != nil:
			s.mu.Unlock()
			err := h.frame(agentwire.Frame{Push: "keepalive"}, false)
			s.mu.Lock()
			if err != nil && s.held[h.id] == h && !h.deciding {
				if socketGone(err) {
					closed = nil
					if waitsForTerminalResult(h.open.Tool.Kind) {
						go s.closedHook(h)
					} else {
						s.finish(h, "interrupted")
					}
				} else {
					s.finish(h, "interrupted")
					release = true
				}
			}
		case trigger == "closed" && waitsForTerminalResult(h.open.Tool.Kind):
			// The terminal may have killed the hook just before writing its
			// result. Wait briefly for the transcript or Stop to identify it.
			go s.closedHook(h)
		case trigger == "closed":
			s.finish(h, "interrupted")
		case trigger == "expired":
			s.finish(h, "released")
			release = true
		}
		s.mu.Unlock()
		if release {
			releaseFrames([]*held{h})
		}
	}
}

func waitsForTerminalResult(kind string) bool {
	return kind != "codex_exec" && kind != "codex_patch"
}

func socketGone(err error) bool {
	var relayError *proto.Error
	return errors.As(err, &relayError) && relayError.Code == "agent_socket_gone"
}

func (s *Service) closedHook(h *held) {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-h.stop:
		return
	case <-timer.C:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[h.id] != h || h.answered {
		return
	}
	state := "interrupted"
	if h.deciding {
		state = "unknown"
	}
	s.finish(h, state)
}

// finish removes the hold and publishes its disposition under the service lock.
func (s *Service) finish(h *held, state string) {
	delete(s.held, h.id)
	close(h.stop)
	if h.deciding && !h.answered {
		h.ack <- state == "answered"
	}
	label := ""
	if state == "answered_elsewhere" {
		label = "Answered at the terminal"
	}
	s.registry.ExactState(h.ref, h.id, state, h.by, label)
}

// The holds have been removed from the live map, so ready can no longer change.
func releaseFrames(holds []*held) {
	for _, h := range holds {
		if h.ready {
			_ = h.frame(agentwire.Frame{Push: "release"}, true)
		}
	}
}

func (s *Service) Release(dialog string) error {
	s.mu.Lock()
	h := s.held[dialog]
	if h == nil || h.deciding {
		s.mu.Unlock()
		return NotFound
	}
	s.finish(h, "released")
	s.mu.Unlock()
	releaseFrames([]*held{h})
	return nil
}

func (s *Service) ReleaseAgent(ref *hub.AgentRef) int {
	var releases []*held
	s.mu.Lock()
	for _, h := range s.held {
		if !h.deciding && (ref == nil || h.ref == *ref) {
			s.finish(h, "released")
			releases = append(releases, h)
		}
	}
	s.mu.Unlock()
	releaseFrames(releases)
	return len(releases)
}

func (s *Service) Gone(dialog string) {
	s.mu.Lock()
	h := s.held[dialog]
	release := h != nil && !h.deciding
	if h != nil {
		s.finish(h, "released")
	}
	s.mu.Unlock()
	if release {
		releaseFrames([]*held{h})
	}
}

func (s *Service) LinkLost(machine string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.held {
		if h.ref.M == machine {
			state := "disconnected"
			if h.deciding {
				state = "unknown"
			}
			s.finish(h, state)
		}
	}
}

func (s *Service) Decide(ctx context.Context, ref hub.AgentRef, id, device, label string, sendID int64, decision agentwire.Decision) coordapi.SendResult {
	s.mu.Lock()
	pending := s.held[id]
	s.mu.Unlock()
	if pending != nil {
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-pending.opened:
		case <-pending.stop:
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	result, h := s.pushDecision(ctx, ref, id, device, label, sendID, decision)
	if h == nil {
		return result
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case ok := <-h.ack:
		if ok {
			return coordapi.SendResult{Outcome: "delivered"}
		}
	case <-timer.C:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.answered {
		return coordapi.SendResult{Outcome: "delivered"}
	}
	if s.held[id] == h {
		s.finish(h, "unknown")
	}
	return coordapi.SendResult{Outcome: "unknown", Reason: "coordinator_lost"}
}

func (s *Service) pushDecision(ctx context.Context, ref hub.AgentRef, id, device, label string, sendID int64, decision agentwire.Decision) (coordapi.SendResult, *held) {
	result, h := s.reserveDecision(ctx, ref, id, device, label, sendID, decision)
	if h == nil {
		return result, nil
	}
	err := h.frame(agentwire.Frame{Push: "decide", Decision: &decision}, false)
	if err == nil {
		return coordapi.SendResult{}, h
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if h.answered {
		return coordapi.SendResult{Outcome: "delivered"}, nil
	}
	if s.held[id] == h {
		if socketGone(err) {
			_, _ = s.store.DB.ExecContext(context.WithoutCancel(ctx), "UPDATE asks SET spent_by=NULL WHERE id=? AND spent_by=?", id, sendID)
			s.finish(h, "interrupted")
			return coordapi.SendResult{Outcome: "refused", Reason: "dialog_gone"}, nil
		}
		// A coordinator can disconnect after writing the commit frame.
		s.finish(h, "unknown")
	}
	return coordapi.SendResult{Outcome: "unknown", Reason: "coordinator_lost"}, nil
}

func (s *Service) reserveDecision(ctx context.Context, ref hub.AgentRef, id, device, label string, sendID int64, decision agentwire.Decision) (coordapi.SendResult, *held) {
	s.mu.Lock()
	defer s.mu.Unlock()
	refuse := func(reason string) (coordapi.SendResult, *held) {
		return coordapi.SendResult{Outcome: "refused", Reason: reason}, nil
	}
	h := s.held[id]
	if h == nil || h.ref != ref || h.deciding || h.ctx.Err() != nil || !h.ready {
		return refuse("dialog_gone")
	}
	if h.open.InputSHA != decision.InputSHA {
		return refuse("dialog_changed")
	}
	if h.open.Tool.Kind == "question" {
		for _, answer := range decision.Answers {
			if answer.Text != "" && !h.typedAnswers {
				return refuse("not_supported")
			}
		}
		expected, ok := agentwire.QuestionAnswers(h.open.Questions, decision.Answers)
		if !ok || decision.Behavior != "allow" || decision.Message != "" {
			return refuse("not_supported")
		}
		for q, answer := range expected {
			expected[q] = redact.Text(answer)
		}
		h.expected = expected
	} else if len(decision.Answers) != 0 || decision.Behavior != "allow" && decision.Behavior != "deny" || decision.Behavior == "allow" && decision.Message != "" {
		return refuse("not_supported")
	}
	_ = s.store.DB.QueryRowContext(ctx, "SELECT name FROM devices WHERE id=?", device).Scan(&h.by)
	result, err := s.store.DB.ExecContext(ctx, "UPDATE asks SET spent_by=? WHERE id=? AND closed_at IS NULL AND spent_by IS NULL", sendID, id)
	if err != nil {
		return refuse("dialog_gone")
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return refuse("dialog_gone")
	}
	h.deciding = true
	if h.open.Tool.Kind != "question" {
		h.expected = map[string]string{"label": label}
	}
	s.registry.ExactState(ref, id, "sending", "", "")
	return coordapi.SendResult{}, h
}

func (s *Service) Ack(ref hub.AgentRef, conn uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.held {
		if h.ref != ref || h.conn != conn || !h.deciding || h.answered {
			continue
		}
		h.answered = true
		h.ack <- true
		if h.open.Tool.Kind != "question" {
			delete(s.held, h.id)
			close(h.stop)
			s.registry.ExactState(h.ref, h.id, "answered", h.by, h.expected["label"])
		} else if h.result != nil {
			s.questionReceipt(h, h.result.Answers)
		} else {
			// The coordinator follows the transcript briefly after the ACK.
			time.AfterFunc(4*time.Second, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.held[h.id] == h {
					s.questionReceipt(h, nil)
				}
			})
		}
		return nil
	}
	return NotFound
}

func (s *Service) Result(ref hub.AgentRef, conn uint64, result agentwire.AskResult) {
	var releases []*held
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		releaseFrames(releases)
	}()
	for _, h := range s.held {
		if h.ref != ref || h.conn != conn || h.open.SessionID != result.SessionID || result.CallID != "" && h.open.CallID != "" && h.open.CallID != result.CallID {
			continue
		}
		if !h.deciding {
			s.finish(h, "answered_elsewhere")
			releases = append(releases, h)
		} else if h.open.Tool.Kind == "question" {
			if h.answered {
				s.questionReceipt(h, result.Answers)
			} else {
				h.result = &result
			}
		}
	}
}

func (s *Service) questionReceipt(h *held, answers map[string]string) {
	if len(answers) == 0 {
		s.finish(h, "unknown")
		return
	}
	matched := len(answers) == len(h.expected)
	for q, answer := range answers {
		matched = matched && h.expected[q] == answer
	}
	if matched {
		delete(s.held, h.id)
		close(h.stop)
		s.registry.ExactState(h.ref, h.id, "answered", h.by, "your answers")
	} else {
		s.finish(h, "answered_elsewhere")
	}
}

// Stop is the session-level backstop when a question has no result row.
func (s *Service) Stop(ref hub.AgentRef, session string) {
	var releases []*held
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		releaseFrames(releases)
	}()
	for _, h := range s.held {
		if h.ref != ref || h.open.SessionID != session || h.open.Tool.Kind != "question" {
			continue
		}
		if !h.deciding {
			s.finish(h, "answered_elsewhere")
			releases = append(releases, h)

		}
	}
}
