package approvals

import (
	"context"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
)

type observedState struct {
	dialog string
	state  string
}

type testRegistry struct {
	states chan observedState
}

func (r *testRegistry) OpenExact(context.Context, hub.AgentRef, agentwire.AskOpen, time.Time) (string, error) {
	return "", nil
}

func (r *testRegistry) ExactState(_ hub.AgentRef, id, state, _, _ string) {
	r.states <- observedState{id, state}
}

func (r *testRegistry) SetApprovalHold(string, string, bool) {}

func testHold(t *testing.T, s *Service, id, kind string, conn uint64) *held {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	h := &held{id: id, ref: hub.AgentRef{M: "local", Term: "pane"}, conn: conn, ctx: ctx, until: time.Now().Add(time.Minute),
		open: agentwire.AskOpen{SessionID: "s", Tool: agentwire.Tool{Kind: kind}}, stop: make(chan struct{}), ack: make(chan bool, 1)}
	s.held[id] = h
	return h
}

func waitState(t *testing.T, registry *testRegistry, want observedState) {
	t.Helper()
	select {
	case got := <-registry.states:
		if got != want {
			t.Fatalf("state %+v want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("missing state %+v", want)
	}
}

func TestHeldAskLinkLossAndStop(t *testing.T) {
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(nil, r, time.Minute)
	q := testHold(t, s, "question", "question", 1)
	approval := testHold(t, s, "approval", "bash", 2)
	s.Stop(q.ref, "s")
	waitState(t, r, observedState{"question", "answered_elsewhere"})
	if s.held[approval.id] != approval {
		t.Fatal("Stop consumed an approval")
	}
	s.LinkLost(approval.ref.M)
	waitState(t, r, observedState{"approval", "unknown"})
	if len(s.held) != 0 {
		t.Fatal("disconnected hold remains answerable")
	}
}

func TestClaudeApprovalUsesCloseGrace(t *testing.T) {
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(nil, r, time.Minute)
	h := testHold(t, s, "approval", "edit", 1)
	ctx, cancel := context.WithCancel(h.ctx)
	h.ctx = ctx
	go s.keepalive(h)
	cancel()
	select {
	case got := <-r.states:
		t.Fatalf("closed hook skipped evidence grace: %+v", got)
	case <-time.After(30 * time.Millisecond):
	}
	s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s"})
	waitState(t, r, observedState{"approval", "answered_elsewhere"})
}

func TestQuestionWithoutAnswerEvidenceStaysUnknown(t *testing.T) {
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(nil, r, time.Minute)
	h := testHold(t, s, "q", "question", 1)
	h.deciding, h.answered = true, true
	s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s"})
	waitState(t, r, observedState{"q", "unknown"})
}
