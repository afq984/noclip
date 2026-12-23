package approvals

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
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
	check  func(hub.AgentRef, string)
}

func (r *testRegistry) OpenExact(context.Context, hub.AgentRef, agentwire.AskOpen, time.Time) (string, error) {
	return "", nil
}

func (r *testRegistry) ExactState(_ hub.AgentRef, id, state, _, _ string) {
	r.states <- observedState{id, state}
}

func (r *testRegistry) CheckTerminalAnswer(ref hub.AgentRef, id string) {
	if r.check != nil {
		r.check(ref, id)
	}
}

func (*testRegistry) ApprovalSettingsFor(context.Context, hub.AgentRef, string, coordapi.AgentProcess) (hub.ApprovalSettings, error) {
	return hub.ApprovalSettings{}, nil
}

func (*testRegistry) SetApprovalOverride(context.Context, hub.AgentRef, string, *bool, *coordapi.AgentProcess) (hub.ApprovalSettings, error) {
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
		return hub.Agent{M: "local", Term: term, Kind: kind, Status: "idle", Conv: &hub.Conv{Key: kind + "/session", Liveness: "live"},
			Process: coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40}}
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
	check(inherited, true, true, false)
	before := r.Catchup("", 0)[0].(state.Snapshot)
	if err := s.SetDefault(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	deltas := r.Catchup(before.Epoch, before.V)
	if len(deltas) != 1 {
		t.Fatalf("default change published %d deltas, want one", len(deltas))
	}
	if delta := deltas[0].(state.Delta); len(delta.ApprovalDefaults) != 2 || len(delta.Upsert) != 2 {
		t.Fatalf("default and affected agents must publish together: %+v", delta)
	}
	check(inherited, false, false, false)
	settings, err := r.ApprovalSettingsFor(ctx, ref(inherited), inherited.Kind, inherited.Process)
	if err != nil || settings.Hold || settings.DefaultHold {
		t.Fatalf("explicit off must beat the built-in default on for a hook: %+v %v", settings, err)
	}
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
	open := agentwire.AskOpen{SessionID: "session", InputSHA: strings.Repeat("a", 64), Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}}
	if mode, _, err := s.Open(ctx, ref(inherited), "boot", who, open, 10, nil); err != nil || mode.Mode != "observe" {
		t.Fatalf("explicit off must beat the default on: %+v %v", mode, err)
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
	inherited.Process.Start++
	if err := r.Observe(ctx, inherited); err != nil {
		t.Fatal(err)
	}
	check(inherited, false, false, false)
	if err := s.SetDefault(ctx, "agy", true); err == nil {
		t.Fatal("a harness without the Hold capability accepted a default")
	}
}

func TestUnverifiedApprovalProcessCannotHoldOrOverride(t *testing.T) {
	for _, staleBinding := range []bool{false, true} {
		name := "no binding"
		if staleBinding {
			name = "old session binding"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			r := state.New(db)
			s := New(db, r, time.Minute)
			if _, err := db.DB.Exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
				VALUES('phone','Phone',X'00',X'00',1,1)`); err != nil {
				t.Fatal(err)
			}
			if staleBinding {
				if _, err := db.DB.Exec("INSERT INTO channel_sessions VALUES('agent:local/pane','boot',100,1,'old')"); err != nil {
					t.Fatal(err)
				}
			}
			ref := hub.AgentRef{M: "local", Term: "pane"}
			r.Machine(hub.Machine{M: ref.M, State: "up"})
			a := hub.Agent{Term: ref.Term, Kind: "claude", Status: "idle", Conv: &hub.Conv{Key: "claude/new", Liveness: "live"}}
			if err := r.Snapshot(ctx, ref.M, []hub.Agent{a}); err != nil {
				t.Fatal(err)
			}
			if err := s.SetDefault(ctx, "claude", true); err != nil {
				t.Fatal(err)
			}
			off := false
			if err := s.Set(ctx, ref, "phone", &off); err == nil || err.Error() != "approval_process_unavailable" {
				t.Errorf("cannot verify live process: override returned %v", err)
			}
			who := agentwire.Attribution{Kind: "claude", AgentPID: 200, AgentStart: 2}
			open := agentwire.AskOpen{SessionID: "new", InputSHA: strings.Repeat("a", 64), Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}}
			if mode, _, err := s.Open(ctx, ref, "boot", who, open, 1, nil); err != nil || mode.Mode != "observe" {
				t.Errorf("an unverifiable process was held by default: %+v %v", mode, err)
			}
			got, _, _ := r.Get(ref.M, ref.Term)
			if got.Approvals.Hold || got.Approvals.Overridden {
				t.Errorf("projection retained an unverifiable Hold choice: %+v", got.Approvals)
			}
		})
	}
}

func TestOverrideUsesForegroundAcrossReconnect(t *testing.T) {
	for _, staleBinding := range []bool{false, true} {
		name := "no binding"
		if staleBinding {
			name = "stale binding"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			r := state.New(db)
			s := New(db, r, time.Minute)
			if _, err := db.DB.Exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
				VALUES('phone','Phone',X'00',X'00',1,1)`); err != nil {
				t.Fatal(err)
			}
			ref := hub.AgentRef{M: "local", Term: "pane"}
			old := coordapi.AgentProcess{Boot: "boot", PID: 100, Start: 1}
			a := hub.Agent{M: ref.M, Term: ref.Term, Kind: "claude", Status: "idle", Process: old, Conv: &hub.Conv{Key: "claude/old", Liveness: "live"}}
			if staleBinding {
				if _, err := db.DB.Exec("INSERT INTO channel_sessions VALUES('agent:local/pane','boot',100,1,'old')"); err != nil {
					t.Fatal(err)
				}
			}
			r.Machine(hub.Machine{M: ref.M, State: "up"})
			if err := r.Snapshot(ctx, ref.M, []hub.Agent{a}); err != nil {
				t.Fatal(err)
			}
			if err := s.SetDefault(ctx, "claude", true); err != nil {
				t.Fatal(err)
			}
			r.Machine(hub.Machine{M: ref.M, State: "down"})
			s.LinkLost(ref.M)
			a.Process = coordapi.AgentProcess{Boot: "boot", PID: 200, Start: 2}
			a.Conv = &hub.Conv{Key: "claude/new", Liveness: "live"}
			r.Machine(hub.Machine{M: ref.M, State: "up"})
			if err := r.Snapshot(ctx, ref.M, []hub.Agent{a}); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := r.Get(ref.M, ref.Term); !got.Approvals.Hold || got.Approvals.Overridden {
				t.Fatalf("new process did not inherit default on: %+v", got.Approvals)
			}
			fresh := old
			s.CheckProcess = func(context.Context, hub.AgentRef) (coordapi.AgentProcess, error) { return fresh, nil }
			off := false
			if err := s.Set(ctx, ref, "phone", &off); !errors.Is(err, state.ErrApprovalProcessUnavailable) {
				t.Fatalf("mismatched fresh observation accepted: %v", err)
			}
			fresh = a.Process
			if err := s.Set(ctx, ref, "phone", &off); err != nil {
				t.Fatal(err)
			}
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			want := hub.ApprovalSettings{DefaultHold: true, Overridden: true}
			if got, _, _ := r.Get(ref.M, ref.Term); got.Approvals != want {
				t.Fatalf("reconnect snapshot lost the live override: %+v", got.Approvals)
			}
			who := agentwire.Attribution{Kind: "claude", AgentPID: 200, AgentStart: 2}
			open := agentwire.AskOpen{SessionID: "new", InputSHA: strings.Repeat("a", 64), Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}}
			if mode, _, err := s.Open(ctx, ref, "boot", who, open, 1, nil); err != nil || mode.Mode != "observe" {
				t.Fatalf("live off override did not beat default on: %+v %v", mode, err)
			}
			if _, err := db.DB.Exec(`INSERT OR REPLACE INTO channel_sessions VALUES('agent:local/pane','boot',200,2,'new')`); err != nil {
				t.Fatal(err)
			}
			restarted := state.New(db)
			a.Conv = nil
			if err := restarted.Snapshot(ctx, ref.M, []hub.Agent{a}); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := restarted.Get(ref.M, ref.Term); got.Approvals != want {
				t.Fatalf("restart hid the override before a conversation: %+v", got.Approvals)
			}
		})
	}
}

func TestDefaultOffSpareQuestionAndDecidingTool(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := t.Context()
	r := state.New(db)
	s := New(db, r, time.Minute)
	process := coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40}
	tool := hub.Agent{Term: "pane", Kind: "claude", Status: "idle", Process: process, Conv: &hub.Conv{Key: "claude/s"}}
	question := tool
	question.Term = "question"
	pending := tool
	pending.Term = "pending"
	if err := r.Snapshot(ctx, "local", []hub.Agent{tool, question, pending}); err != nil {
		t.Fatal(err)
	}
	questionSendRow(t, s)
	if err := s.SetDefault(ctx, "claude", true); err != nil {
		t.Fatal(err)
	}
	who := agentwire.Attribution{Kind: "claude", AgentPID: process.PID, AgentStart: process.Start}
	released := make(chan uint64, 3)
	write := func(_ context.Context, relay agentwire.Relay) error {
		if relay.Frame.Push == "release" {
			released <- relay.Conn
		}
		return nil
	}
	open := agentwire.AskOpen{SessionID: "s", InputSHA: strings.Repeat("a", 64), Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}}
	toolRef := hub.AgentRef{M: "local", Term: tool.Term}
	toolMode, start, err := s.Open(ctx, toolRef, process.Boot, who, open, 1, write)
	if err != nil || toolMode.Mode != "hold" {
		t.Fatalf("tool hold: %+v %v", toolMode, err)
	}
	start(true)
	if result, h := s.pushDecision(ctx, toolRef, toolMode.Ask, "phone", "Yes", 1,
		agentwire.Decision{InputSHA: open.InputSHA, Behavior: "allow"}); h == nil {
		t.Fatalf("decision did not reach the relay: %+v", result)
	}
	pendingRef := hub.AgentRef{M: "local", Term: pending.Term}
	pendingMode, start, err := s.Open(ctx, pendingRef, process.Boot, who, open, 2, write)
	if err != nil || pendingMode.Mode != "hold" {
		t.Fatalf("pending tool hold: %+v %v", pendingMode, err)
	}
	start(true)
	off := false
	if err := s.Set(ctx, pendingRef, "phone", &off); err != nil || len(released) != 1 || <-released != 2 {
		t.Fatalf("agent off failed to release its inherited tool hold: %v", err)
	}
	open.Tool = agentwire.Tool{Name: "AskUserQuestion", Kind: "question"}
	questionMode, start, err := s.Open(ctx, hub.AgentRef{M: "local", Term: question.Term}, process.Boot, who, open, 3, write)
	if err != nil || questionMode.Mode != "hold" {
		t.Fatalf("question hold: %+v %v", questionMode, err)
	}
	start(true)
	if err := s.SetDefault(ctx, "claude", false); err != nil {
		t.Fatal(err)
	}
	if len(released) != 0 {
		t.Fatal("turning the default off released a question or deciding tool")
	}
	if err := s.Ack(toolRef, 1, false); err != nil {
		t.Fatalf("deciding tool lost its hold: %v", err)
	}
	if err := s.Release(questionMode.Ask); err != nil {
		t.Fatalf("question lost its hold: %v", err)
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

// The receipt compares the typed answer with what the terminal reports, and
// token-shaped text is compared as typed.
func TestTypedAnswerExpectationKeepsTokenShapedText(t *testing.T) {
	s, _, _, h, ready, _ := questionFixture(t, func(context.Context, agentwire.Relay) error { return nil })
	questionSendRow(t, s)
	ready(true)
	token := "sk-" + strings.Repeat("a", 40)
	decision := agentwire.Decision{InputSHA: h.open.InputSHA, Behavior: "allow", Answers: []agentwire.Answer{{Q: 0, Text: token}}}
	if got, held := s.reserveDecision(t.Context(), h.ref, h.id, "phone", token, 1, decision); held != h {
		t.Fatalf("typed answer did not reserve the hold: %+v", got)
	}
	if len(h.expected) != 1 {
		t.Fatalf("expected answers: %v", h.expected)
	}
	for _, answer := range h.expected {
		if answer != token {
			t.Fatalf("expected answer %q, want %q", answer, token)
		}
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
				if err := s.Ack(h.ref, h.conn, false); err != nil {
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
		go func() { acked <- s.Ack(h.ref, h.conn, false) }()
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

func TestTerminalToolResultRefusesPendingPhoneDecision(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &testRegistry{states: make(chan observedState, 4)}
	s := New(db, r, time.Minute)
	questionSendRow(t, s)
	if _, err := db.DB.Exec(`INSERT INTO asks(id,machine,terminal,block_seq,dialog_hash,kind,opened_at)
		VALUES('approval','local','pane',1,'h','permission',1)`); err != nil {
		t.Fatal(err)
	}
	h := testHold(t, s, "approval", "bash", 1)
	h.who.Kind, h.ready = "claude", true
	h.open.CallID, h.open.InputSHA = "tool", "digest"
	h.opened = make(chan struct{})
	close(h.opened)
	reached := make(chan struct{}, 1)
	released := make(chan struct{})
	checked := false
	r.check = func(ref hub.AgentRef, id string) {
		if ref != h.ref || id != h.id {
			t.Errorf("checked the wrong terminal answer: %+v %s", ref, id)
		}
		select {
		case <-released:
			checked = true
		default:
			t.Error("the screen was checked before the release frame")
		}
	}
	h.write = func(_ context.Context, relay agentwire.Relay) error {
		switch relay.Frame.Push {
		case "decide":
			reached <- struct{}{}
		case "release":
			close(released)
		default:
			t.Errorf("unexpected frame: %s", relay.Frame.Push)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan coordapi.SendResult, 1)
	go func() {
		done <- s.Decide(ctx, h.ref, h.id, "phone", "Yes", 1, agentwire.Decision{InputSHA: "digest", Behavior: "allow"})
	}()
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal("decision did not start")
	}
	s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s", CallID: "tool"})
	if err := s.Ack(h.ref, h.conn, false); !errors.Is(err, NotFound) {
		t.Fatalf("late ACK was accepted: %v", err)
	}
	if got := <-done; got.Outcome != "refused" || got.Reason != "dialog_gone" {
		t.Fatalf("racing phone answer: %+v", got)
	}
	waitState(t, r, observedState{"approval", "sending"})
	waitState(t, r, observedState{"approval", "answered_elsewhere"})
	assertApprovalUnspent(t, s, h.id)
	if !checked {
		t.Fatal("the screen was not checked after releasing the hold")
	}
}

func assertApprovalUnspent(t *testing.T, s *Service, id string) {
	t.Helper()
	var spent sql.NullInt64
	if err := s.store.DB.QueryRow("SELECT spent_by FROM asks WHERE id=?", id).Scan(&spent); err != nil || spent.Valid {
		t.Fatalf("approval %s still has a phone reservation: %v (%v)", id, spent, err)
	}
}

func TestPushClaudeDecision(t *testing.T) {
	for _, code := range []string{"approval_answered_at_terminal", "agent_socket_gone"} {
		t.Run(code, func(t *testing.T) {
			db, err := store.Open(filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r := &testRegistry{states: make(chan observedState, 6)}
			s := New(db, r, time.Minute)
			questionSendRow(t, s)
			if _, err := db.DB.Exec(`INSERT INTO asks(id,machine,terminal,block_seq,dialog_hash,kind,opened_at)
				VALUES('approval','local','pane',1,'h','permission',1)`); err != nil {
				t.Fatal(err)
			}
			h := testHold(t, s, "approval", "bash", 1)
			h.who.Kind, h.ready, h.open.InputSHA = "claude", true, "digest"
			writes := 0
			h.write = func(_ context.Context, relay agentwire.Relay) error {
				if relay.Frame.Push == "release" {
					return nil
				}
				writes++
				return &proto.Error{Code: code}
			}
			decision := agentwire.Decision{InputSHA: "digest", Behavior: "deny"}
			got, pending := s.pushDecision(t.Context(), h.ref, h.id, "phone", "No", 1, decision)
			waitState(t, r, observedState{h.id, "sending"})
			if pending != nil || got.Outcome != "refused" || got.Reason != "dialog_gone" {
				t.Fatalf("closed decision: %+v", got)
			}
			assertApprovalUnspent(t, s, h.id)
			if code == "approval_answered_at_terminal" {
				waitState(t, r, observedState{h.id, "answered_elsewhere"})
				return
			}
			waitState(t, r, observedState{h.id, "holding"})
			got, pending = s.pushDecision(t.Context(), h.ref, h.id, "phone", "No", 1, decision)
			if pending != nil || got.Outcome != "refused" || got.Reason != "dialog_gone" || writes != 1 {
				t.Fatalf("a second decision reached the closed hook: %+v, %d writes", got, writes)
			}
			select {
			case <-h.stop:
			case <-time.After(2 * time.Second):
				t.Fatal("closedHook did not settle the hold")
			}
			waitState(t, r, observedState{h.id, "interrupted"})
		})
	}
}

// Claude ignores a hook's decision once the terminal has answered, so the ACK
// alone must not report a decision as delivered.
func TestClaudeTranscriptSettlesPhoneDecision(t *testing.T) {
	for _, tc := range []struct {
		name, behavior string
		shown          bool
		source         string // "none": the transcript has no result.
		outcome, state string
		after, before  time.Duration
	}{
		{"deny used", "deny", true, "hook", "delivered", "answered", 0, time.Second},
		{"deny after terminal Yes", "deny", true, "user_temporary", "refused", "answered_elsewhere", 0, time.Second},
		{"deny with no result", "deny", true, "none", "unknown", "unknown", 3 * time.Second, 5 * time.Second},
		{"deny with no source", "deny", true, "", "unknown", "unknown", 0, time.Second},
		{"allow with the dialog shown", "allow", true, "none", "delivered", "answered", 0, time.Second},
		{"allow used", "allow", false, "hook", "delivered", "answered", 0, time.Second},
		{"allow after terminal No", "allow", false, "user", "refused", "answered_elsewhere", 0, time.Second},
		{"allow with no rejection", "allow", false, "none", "delivered", "answered", 900 * time.Millisecond, 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, r, h := claudeDecisionFixture(t)
			result := agentwire.AskResult{SessionID: "s", CallID: "tool", Source: tc.source}
			h.write = func(_ context.Context, relay agentwire.Relay) error {
				if relay.Frame.Push == "decide" {
					if err := s.Ack(h.ref, h.conn, tc.shown); err != nil {
						t.Error(err)
					}
					if tc.source != "none" {
						go s.Result(h.ref, h.conn, result)
					}
				}
				return nil
			}
			start := time.Now()
			got := s.Decide(t.Context(), h.ref, h.id, "phone", "label", 1, agentwire.Decision{InputSHA: "digest", Behavior: tc.behavior})
			if took := time.Since(start); got.Outcome != tc.outcome || took < tc.after || took > tc.before {
				t.Fatalf("%+v after %v, want %s in %v to %v", got, took, tc.outcome, tc.after, tc.before)
			}
			waitState(t, r, observedState{h.id, "sending"})
			waitState(t, r, observedState{h.id, tc.state})
			if tc.name != "allow with the dialog shown" {
				return
			}
			s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s", CallID: "another", Source: "user"})
			result.Source = "hook"
			s.Result(h.ref, h.conn, result)
			result.Source = "user"
			s.Result(h.ref, h.conn, result)
			waitState(t, r, observedState{h.id, "answered_elsewhere"})
			if len(r.states) != 0 {
				t.Fatalf("a result that names no terminal answer changed the card: %+v", <-r.states)
			}
		})
	}
}

func claudeDecisionFixture(t *testing.T) (*Service, *testRegistry, *held) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &testRegistry{states: make(chan observedState, 8)}
	s := New(db, r, time.Minute)
	questionSendRow(t, s)
	if _, err := db.DB.Exec(`INSERT INTO asks(id,machine,terminal,block_seq,dialog_hash,kind,opened_at)
		VALUES('approval','local','pane',1,'h','permission',1)`); err != nil {
		t.Fatal(err)
	}
	h := testHold(t, s, "approval", "bash", 1)
	h.who.Kind, h.ready, h.open.CallID, h.open.InputSHA = "claude", true, "tool", "digest"
	h.opened = make(chan struct{})
	close(h.opened)
	return s, r, h
}

func TestAcknowledgedDenySurvivesALostWriteReply(t *testing.T) {
	s, _, h := claudeDecisionFixture(t)
	h.write = func(context.Context, agentwire.Relay) error {
		if err := s.Ack(h.ref, h.conn, false); err != nil {
			t.Error(err)
		}
		time.AfterFunc(50*time.Millisecond, func() {
			s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s", CallID: "tool", Source: "hook"})
		})
		return errors.New("lost coordinator reply")
	}
	if got := s.Decide(t.Context(), h.ref, h.id, "phone", "No", 1, agentwire.Decision{InputSHA: "digest", Behavior: "deny"}); got.Outcome != "delivered" {
		t.Fatal(got)
	}
}

type openRegistry struct {
	*testRegistry
	opened func()
}

func (r openRegistry) OpenExact(context.Context, hub.AgentRef, agentwire.AskOpen, time.Time) (string, error) {
	r.opened()
	return "", nil
}

// The registry gives no hold while an earlier answer is still on its way.
func TestNextQuestionWaitsForTheDenyBeforeIt(t *testing.T) {
	for _, settles := range []bool{true, false} {
		s, r, h := claudeDecisionFixture(t)
		var took time.Duration
		start, settled := time.Now(), false
		s.registry = openRegistry{r, func() {
			took = time.Since(start)
			select {
			case <-h.stop:
				settled = true
			default:
			}
		}}
		h.deciding, h.expected = true, map[string]string{"behavior": "deny"}
		if err := s.Ack(h.ref, h.conn, true); err != nil {
			t.Fatal(err)
		}
		if settles {
			time.AfterFunc(50*time.Millisecond, func() {
				s.Result(h.ref, h.conn, agentwire.AskResult{SessionID: "s", CallID: "tool", Source: "hook"})
			})
		}
		next := agentwire.AskOpen{SessionID: "s", CallID: "next", Tool: agentwire.Tool{Kind: "bash"}}
		if _, _, err := s.Open(t.Context(), h.ref, "", h.who, next, 2, h.write); err != nil {
			t.Fatal(err)
		}
		if settled != settles || took > 800*time.Millisecond {
			t.Fatalf("opened after %v, earlier deny settled=%t, want %t", took, settled, settles)
		}
	}
}
