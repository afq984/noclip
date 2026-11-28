package approvals

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/proto"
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

func (*testRegistry) SetApprovalSettings(hub.AgentRef, string, hub.ApprovalSettings) {}

func (*testRegistry) SetApprovalOverride(context.Context, hub.AgentRef, string, *bool) (hub.ApprovalSettings, error) {
	return hub.ApprovalSettings{}, nil
}

func (*testRegistry) SetApprovalDefault(context.Context, string, bool) error { return nil }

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
	waitState(t, r, observedState{"approval", "disconnected"})
	if len(s.held) != 0 {
		t.Fatal("disconnected hold remains answerable")
	}
}

func TestHarnessHoldDefaultsAndProcessOverrides(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := state.New(db)
	s := New(db, r, 10*time.Minute)
	if _, err := db.DB.Exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('phone','Phone',X'00',X'00',1,1)`); err != nil {
		t.Fatal(err)
	}
	agent := func(term, kind string) hub.Agent {
		return hub.Agent{M: "local", Term: term, Kind: kind, Status: "idle", Conv: &hub.Conv{Key: kind + "/session", Liveness: "live"}}
	}
	inherited, pinned, codex := agent("inherited", "claude"), agent("pinned", "claude"), agent("codex", "codex")
	r.Machine(hub.Machine{M: "local", State: "up"})
	if err := r.Snapshot(ctx, "local", []hub.Agent{inherited, pinned, codex}); err != nil {
		t.Fatal(err)
	}
	who := agentwire.Attribution{Kind: "claude", AgentPID: 30, AgentStart: 40}
	for _, a := range []hub.Agent{inherited, pinned} {
		if _, err := db.DB.Exec(`INSERT INTO channel_sessions(principal,boot_id,pid,start,session)
			VALUES(?,'boot',30,40,'session')`, "agent:local/"+a.Term); err != nil {
			t.Fatal(err)
		}
	}
	ref := func(a hub.Agent) hub.AgentRef { return hub.AgentRef{M: a.M, Term: a.Term} }
	check := func(a hub.Agent, hold, defaultHold, override bool) {
		t.Helper()
		got, _, _ := r.Get(a.M, a.Term)
		want := hub.ApprovalSettings{Hold: hold, DefaultHold: defaultHold, Overridden: override}
		if got.Approvals != want {
			t.Fatalf("%s approval settings %+v, want %+v", a.Term, got.Approvals, want)
		}
	}
	check(inherited, false, false, false)
	if err := s.SetDefault(ctx, "claude", true); err != nil {
		t.Fatal(err)
	}
	check(inherited, true, true, false)
	check(codex, false, false, false)
	off := false
	if err := s.Set(ctx, ref(inherited), "phone", &off); err != nil {
		t.Fatal(err)
	}
	check(inherited, false, true, true)
	if settings, err := s.settings(ctx, ref(inherited), "boot", who); err != nil || settings.Hold {
		t.Fatalf("explicit off must beat the default on: %+v %v", settings, err)
	}
	if err := s.Set(ctx, ref(inherited), "phone", nil); err != nil {
		t.Fatal(err)
	}
	check(inherited, true, true, false)

	late := agent("late", "claude")
	if err := r.Observe(ctx, late); err != nil {
		t.Fatal(err)
	}
	check(late, true, true, false)
	on := true
	if err := s.Set(ctx, ref(pinned), "phone", &on); err != nil {
		t.Fatal(err)
	}
	open := agentwire.AskOpen{SessionID: "session", InputSHA: strings.Repeat("a", 64), Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}}
	released := make(chan uint64, 2)
	write := func(_ context.Context, frame agentwire.Relay) error {
		if frame.Frame.Push == "release" {
			released <- frame.Conn
		}
		return nil
	}
	for i, a := range []hub.Agent{late, pinned} {
		mode, ready, err := s.Open(ctx, ref(a), "boot", who, open, uint64(i+1), write)
		if err != nil || mode.Mode != "hold" {
			t.Fatalf("%s tool approval should hold: %+v %v", a.Term, mode, err)
		}
		ready(true)
		if got, _, _ := r.Get(a.M, a.Term); got.Ask == nil || got.Ask.Hold == nil ||
			time.Until(time.UnixMilli(got.Ask.Hold.Until)) < 9*time.Minute {
			t.Fatalf("%s hold did not get the command approval deadline", a.Term)
		}
	}
	if err := s.SetDefault(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	check(late, false, false, false)
	check(pinned, true, false, true)
	if len(released) != 1 || <-released != 1 {
		t.Fatal("turning off the default must release only the inherited hold")
	}
	if err := s.Set(ctx, ref(pinned), "phone", nil); err != nil {
		t.Fatal(err)
	}
	check(pinned, false, false, false)
	if len(released) != 1 || <-released != 2 {
		t.Fatal("clearing an override must release its hold when the default is off")
	}
	if err := s.Set(ctx, ref(inherited), "phone", &on); err != nil {
		t.Fatal(err)
	}
	who.AgentStart++
	s.Refresh(ctx, ref(inherited), "boot", who)
	check(inherited, false, false, false)
	if err := s.SetDefault(ctx, "agy", true); err == nil {
		t.Fatal("a harness without the Hold capability accepted a default")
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

func TestCodexHookCloseBeforeDeadlineIsInterrupted(t *testing.T) {
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(nil, r, time.Minute)
	h := testHold(t, s, "approval", "codex_exec", 1)
	ctx, cancel := context.WithCancel(h.ctx)
	h.ctx = ctx
	go s.keepalive(h)
	cancel()
	waitState(t, r, observedState{h.id, "interrupted"})
}

func TestQuestionWithoutAnswerEvidenceStaysUnknown(t *testing.T) {
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(nil, r, time.Minute)
	h := testHold(t, s, "q", "question", 1)
	h.deciding, h.answered = true, true
	s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s"})
	waitState(t, r, observedState{"q", "unknown"})
}

func questionFixture(t *testing.T, write WriteFrame) (*Service, *state.Registry, hub.Agent, *held, func(bool), context.CancelFunc) {
	return questionFixtureFor(t, "claude", write)
}

func questionFixtureFor(t *testing.T, kind string, write WriteFrame) (*Service, *state.Registry, hub.Agent, *held, func(bool), context.CancelFunc) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := state.New(db)
	s := New(db, r, time.Minute)
	me := hub.AgentRef{M: "local", Term: "pane"}
	const question = "Which colour?"
	a := hub.Agent{M: me.M, Term: me.Term, Kind: kind, Status: "blocked", StateSeq: 1, Conv: &hub.Conv{Key: kind + "/session"},
		Ask: &hub.Dialog{Hash: "screen-hash", Exact: "screen-exact", Kind: "question", Parsed: true, Question: question,
			Options: []hub.Option{{N: "1", Label: "Blue", Role: "answer"}}}}
	r.Machine(hub.Machine{M: me.M, State: "up"})
	if err := r.Snapshot(t.Context(), me.M, []hub.Agent{a}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	start := time.Now()
	open, ready, err := s.Open(ctx, me, "", agentwire.Attribution{Kind: kind}, agentwire.AskOpen{
		SessionID: "session", CallID: "question", InputSHA: strings.Repeat("a", 64),
		Tool: agentwire.Tool{Kind: "question", Name: "AskUserQuestion"}, Targets: []string{question},
		Questions: []agentwire.Question{{Question: question, Options: []agentwire.QuestionOption{{Label: "Blue"}}}},
	}, 1, write)
	if err != nil || open.Mode != "hold" {
		t.Fatalf("open question hold: %+v %v", open, err)
	}
	h := s.held[open.Ask]
	if h.until.Before(start.Add(questionHold)) || !h.until.Before(start.Add(time.Hour)) {
		t.Fatalf("hub deadline %v must precede the harness deadline %v", h.until, start.Add(time.Hour))
	}
	return s, r, a, h, ready, cancel
}

func questionSendRow(t *testing.T, s *Service) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('phone','Phone',X'00',X'00',1,1)`,
		`INSERT INTO sends(id,device_id,rid,req_sha,machine,terminal,kind,aim,state,client_at,accepted_at,version)
			VALUES(1,'phone','fixture-send',X'00','local','pane','ask','{}','sending',1,1,1)`,
	} {
		if _, err := s.store.DB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHookQuestionTypedAnswersRequireCapability(t *testing.T) {
	s, _, _, h, ready, _ := questionFixtureFor(t, "agy", func(_ context.Context, relay agentwire.Relay) error {
		t.Errorf("unsupported answer reached the hook: %s", relay.Frame.Push)
		return &proto.Error{Code: "agent_socket_gone"}
	})
	questionSendRow(t, s)
	ready(true)
	decision := agentwire.Decision{InputSHA: h.open.InputSHA, Behavior: "allow", Answers: []agentwire.Answer{{Q: 0, Text: "Green"}}}
	if got := s.Decide(t.Context(), h.ref, h.id, "phone", "Green", 1, decision); got.Outcome != "refused" || got.Reason != "not_supported" {
		t.Fatalf("typed answer on a harness without the capability: %+v", got)
	}
	decision.Answers[0] = agentwire.Answer{Q: 0, Picks: []int{0}}
	if got, held := s.reserveDecision(t.Context(), h.ref, h.id, "phone", "Blue", 1, decision); held != h {
		t.Fatalf("indexed answer could not reserve the same hold: %+v", got)
	}
}

func TestDecisionOnClosedSocketRecoversWithLinkLostCause(t *testing.T) {
	s, r, _, h, ready, _ := questionFixture(t, func(_ context.Context, relay agentwire.Relay) error {
		if relay.Frame.Push != "decide" {
			t.Errorf("unexpected relay: %s", relay.Frame.Push)
		}
		return &proto.Error{Code: "agent_socket_gone"}
	})
	questionSendRow(t, s)
	ready(true)
	decision := agentwire.Decision{InputSHA: h.open.InputSHA, Behavior: "allow", Answers: []agentwire.Answer{{Q: 0, Text: "Green"}}}
	if got := s.Decide(t.Context(), h.ref, h.id, "phone", "Green", 1, decision); got.Outcome != "refused" || got.Reason != "dialog_gone" {
		t.Fatal(got)
	}
	got, _, _ := r.Get(h.ref.M, h.ref.Term)
	if got.Ask == nil || got.Ask.State != "fallback" || got.Ask.Prev != h.id || got.Ask.FallbackCause != "interrupted" {
		t.Fatalf("decision over closed socket must recover with link-lost copy: %+v", got.Ask)
	}
}

func TestUnansweredQuestionHoldEndingsRecoverScreen(t *testing.T) {
	for _, ending := range []string{"link loss", "keepalive error", "hook closes first", "hub expires first"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{}, 1)
			s, r, terminal, h, ready, closeHook := questionFixture(t, func(_ context.Context, relay agentwire.Relay) error {
				if relay.Frame.Push == "keepalive" {
					return errors.New("relay unavailable")
				}
				if relay.Frame.Push != "release" || !relay.Close {
					t.Errorf("unexpected frame %+v", relay)
				}
				release <- struct{}{}
				return nil
			})
			if ending == "hub expires first" {
				h.until = time.Now().Add(20 * time.Millisecond)
			}
			ready(true)
			switch ending {
			case "link loss":
				r.Machine(hub.Machine{M: terminal.M, State: "down"})
				s.LinkLost(terminal.M)
				a, _, _ := r.Get(terminal.M, terminal.Term)
				if a.Ask == nil || a.Ask.State != "unknown" || a.Ask.Hold != nil || !a.Stale {
					t.Fatalf("stale card should be locked until a new observation: %+v", a.Ask)
				}
				r.Machine(hub.Machine{M: terminal.M, State: "up"})
				terminal.Ask.Exact = "reconnected-screen-exact"
				if err := r.Snapshot(t.Context(), terminal.M, []hub.Agent{terminal}); err != nil {
					t.Fatal(err)
				}
			case "hook closes first":
				closeHook()
			}
			deadline := time.Now().Add(12 * time.Second)
			for {
				a, _, _ := r.Get(terminal.M, terminal.Term)
				d := a.Ask
				if d != nil && d.State == "fallback" {
					if d.ID == h.id || d.Prev != h.id || d.Source != "screen" || d.Hold != nil || d.InputSHA != "" ||
						d.Exact != terminal.Ask.Exact || d.Question != terminal.Ask.Question || len(d.Options) != 1 || d.Options[0].N != "1" {
						t.Fatalf("want a new card from the terminal screen, got %+v", d)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("terminal still shows %q, card did not recover: %+v", terminal.Ask.Question, d)
				}
				time.Sleep(10 * time.Millisecond)
			}
			wantCause := "interrupted"
			if ending == "link loss" {
				wantCause = "disconnected"
			} else if ending == "hub expires first" {
				wantCause = ""
			}
			if err := r.Observe(t.Context(), terminal); err != nil {
				t.Fatal(err)
			}
			a, _, _ := r.Get(terminal.M, terminal.Term)
			if a.Ask == nil || a.Ask.FallbackCause != wantCause {
				t.Fatalf("wrong fallback cause after a screen update: got %+v, want %q", a.Ask, wantCause)
			}
			if result := s.Decide(t.Context(), h.ref, h.id, "", "", 1, agentwire.Decision{}); result.Reason != "dialog_gone" {
				t.Fatalf("old hold accepted a decision: %+v", result)
			}
			if ending == "keepalive error" || ending == "hub expires first" {
				select {
				case <-release:
				case <-time.After(time.Second):
					t.Fatal("hook did not receive a release")
				}
			}
		})
	}
}

func TestPossiblyAnsweredQuestionKeepsItsScreenLocked(t *testing.T) {
	for _, ending := range []string{"link loss", "hook close", "ACK with missing result"} {
		t.Run(ending, func(t *testing.T) {
			s, r, terminal, h, ready, closeHook := questionFixture(t, func(context.Context, agentwire.Relay) error { return nil })
			questionSendRow(t, s)
			ready(true)
			decision := agentwire.Decision{InputSHA: h.open.InputSHA, Behavior: "allow", Answers: []agentwire.Answer{{Q: 0, Picks: []int{0}}}}
			if result, reserved := s.pushDecision(t.Context(), h.ref, h.id, "phone", "", 1, decision); reserved != h {
				t.Fatalf("fixture decision was not written: %+v", result)
			}
			switch ending {
			case "link loss":
				s.LinkLost(terminal.M)
			case "hook close":
				closeHook()
			case "ACK with missing result":
				if err := s.Ack(h.ref, h.conn); err != nil {
					t.Fatal(err)
				}
				s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: h.open.SessionID})
			}
			select {
			case <-h.stop:
			case <-time.After(4 * time.Second):
				t.Fatal("hold never ended")
			}
			// finish closes stop before publishing the new registry state.
			s.mu.Lock()
			s.mu.Unlock()
			if err := r.Observe(t.Context(), terminal); err != nil {
				t.Fatal(err)
			}
			a, _, _ := r.Get(terminal.M, terminal.Term)
			if a.Ask == nil || a.Ask.ID != h.id || a.Ask.State != "unknown" || a.Ask.Hold != nil {
				t.Fatalf("possibly answered terminal question became answerable: %+v", a.Ask)
			}
			if id, err := r.OpenExact(t.Context(), h.ref, h.open, time.Now().Add(time.Minute)); err != nil || id != "" {
				t.Fatalf("reopening the same hook gave it a fresh binding: %q %v", id, err)
			}
			if result := s.Decide(t.Context(), h.ref, h.id, "phone", "", 1, decision); result.Reason != "dialog_gone" {
				t.Fatalf("duplicate decision accepted: %+v", result)
			}
			terminal.Status, terminal.Ask = "working", nil
			terminal.ScreenCheck, terminal.ScreenClear = h.id, true
			if err := r.Observe(t.Context(), terminal); err != nil {
				t.Fatal(err)
			}
			if a, _, _ := r.Get(terminal.M, terminal.Term); a.Ask != nil {
				t.Fatalf("unknown card stuck after question left the terminal: %+v", a.Ask)
			}
		})
	}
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
