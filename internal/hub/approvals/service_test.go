package approvals

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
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

func TestReleaseFrameDoesNotHoldServiceLock(t *testing.T) {
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(nil, r, time.Minute)
	h := testHold(t, s, "release", "bash", 1)
	other := testHold(t, s, "other", "question", 2)
	h.ready = true
	started := make(chan struct{})
	unblock := make(chan struct{})
	h.write = func(_ context.Context, relay agentwire.Relay) error {
		if relay.Frame.Push != "release" {
			t.Error(relay.Frame.Push)
		}
		close(started)
		<-unblock
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- s.Release(h.id) }()
	t.Cleanup(func() {
		close(unblock)
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("release frame never started")
	}
	progress := make(chan struct{})
	go func() { s.Stop(other.ref, "s"); close(progress) }()
	select {
	case <-progress:
	case <-time.After(time.Second):
		t.Fatal("unrelated Stop waited for the release frame")
	}
	waitState(t, r, observedState{"release", "released"})
	waitState(t, r, observedState{"other", "answered_elsewhere"})
}

func TestDecisionAckCanArriveDuringFrameWrite(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('phone','Phone',X'00',X'00',1,1)`,
		`INSERT INTO sends(id,device_id,rid,req_sha,machine,terminal,kind,aim,state,client_at,accepted_at,version)
			VALUES(1,'phone','fixture-send',X'00','local','pane','ask','{}','sending',1,1,1)`,
		`INSERT INTO asks(id,machine,terminal,block_seq,dialog_hash,kind,opened_at) VALUES('approval','local','pane',1,'h','permission',1)`,
	} {
		if _, err := db.DB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(db, r, time.Minute)
	h := testHold(t, s, "approval", "bash", 1)
	h.ready = true
	h.opened = make(chan struct{})
	close(h.opened)
	h.open.InputSHA = "digest"
	h.write = func(ctx context.Context, relay agentwire.Relay) error {
		if relay.Frame.Push != "decide" {
			t.Error(relay.Frame.Push)
		}
		acked := make(chan error, 1)
		go func() { acked <- s.Ack(h.ref, h.conn) }()
		select {
		case err := <-acked:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("ACK waited for frame write")
		}
		return errors.New("lost coordinator reply")
	}
	if got := s.Decide(t.Context(), h.ref, h.id, "phone", "Yes", 1, agentwire.Decision{InputSHA: "digest", Behavior: "allow"}); got.Outcome != "delivered" {
		t.Fatal(got)
	}
	waitState(t, r, observedState{"approval", "sending"})
	waitState(t, r, observedState{"approval", "answered"})
}
