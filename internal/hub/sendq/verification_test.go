package sendq_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/sendq"
	"github.com/afq984/noclip/internal/proto"
)

func unknownSend(t *testing.T, f *fixture, rid string) sendq.Request {
	t.Helper()
	f.f.Handler = func(context.Context, string, any, any) error { return errors.New("coordinator disconnected") }
	r := request(rid)
	submit(t, f, f.device, r)
	s := wait(t, f, f.device, rid, "done")
	if s.Outcome != "unknown" || s.Verification != sendq.VerifyPending {
		t.Fatal(s)
	}
	return r
}
func TestVerifyInProgressThenDeliveredNeverResends(t *testing.T) {
	f := setup(t, "idle")
	r := unknownSend(t, f, "orphan-001")
	probes := 0
	f.f.Handler = func(_ context.Context, method string, _ any, out any) error {
		if method != "input.verify" {
			return fmt.Errorf("unexpected input call")
		}
		probes++
		if probes <= 3 {
			return fmt.Errorf("wrapped: %w", &proto.Error{Code: "in_progress"})
		}
		return hubtest.Put(out, coordapi.VerifyResult{Found: true, PromptID: "42:0"})
	}
	waits := 0
	f.q.VerifyWait = func(_ context.Context, _ time.Duration) error {
		waits++
		s, e := f.q.Query(ctx, f.device, r.RID)
		if e != nil || s.Outcome != "unknown" || s.Verification != sendq.VerifyPending {
			t.Fatal(s, e)
		}
		for i, d := range []string{f.device, f.other} {
			retry := request(fmt.Sprintf("pending-%d%d", waits, i))
			if _, e = f.q.Submit(ctx, d, retry); e == nil || e.Error() != "verification_pending" {
				t.Fatal("new rid bypassed probe", e)
			}
			retry.ResendOf = r.RID
			if _, e = f.q.Submit(ctx, d, retry); e == nil || e.Error() != "verification_pending" {
				t.Fatal("explicit resend bypassed pending probe", e)
			}
		}
		raw := request(fmt.Sprintf("raw-copy-%d", waits))
		raw.Kind = "raw"
		raw.Aim = map[string]any{"stable": "screen"}
		if _, e = f.q.Submit(ctx, f.device, raw); e == nil || e.Error() != "verification_pending" {
			t.Fatal("raw bypass", e)
		}
		// A transport retry of the original request remains an idempotent query.
		again := submit(t, f, f.device, r)
		if again.Outcome != "unknown" {
			t.Fatal(again)
		}
		return nil
	}
	if e := f.q.Reconcile(ctx, "local"); e != nil {
		t.Fatal(e)
	}
	s, _ := f.q.Query(ctx, f.device, r.RID)
	if waits != 3 || probes != 4 || s.Outcome != "delivered" || s.PromptID != "42:0" || s.Verification != "" || f.f.Count("input.send") != 1 {
		t.Fatal(s, waits, probes, f.f.Count("input.send"))
	}
}
func TestVerifyExhaustionPersistsGateAndRequiresExplicitRecovery(t *testing.T) {
	f := setup(t, "idle")
	r := unknownSend(t, f, "exhaust-001")
	f.f.Handler = func(context.Context, string, any, any) error { return &proto.Error{Code: "in_progress"} }
	var duration time.Duration
	f.q.VerifyWait = func(_ context.Context, d time.Duration) error { duration += d; return nil }
	if e := f.q.Reconcile(ctx, "local"); e != nil {
		t.Fatal(e)
	}
	s, _ := f.q.Query(ctx, f.device, r.RID)
	if duration < 15*time.Second || s.Verification != sendq.VerifyExhausted || s.Outcome != "unknown" || !json.Valid(s.Detail) {
		t.Fatal(duration, s)
	}
	for _, explicit := range []bool{false, true} {
		retry := request("exhaust-copy")
		if explicit {
			retry.ResendOf = r.RID
		}
		if _, e := f.q.Submit(ctx, f.device, retry); e == nil || e.Error() != "verification_required" {
			t.Fatal("exhaustion unlocked resend", e)
		}
	}
	// The gate is in SQLite and survives a new queue/process instance.
	f.q.Close()
	f.q = sendq.New(f.s, f.st, f.f)
	t.Cleanup(f.q.Close)
	s, _ = f.q.Query(ctx, f.device, r.RID)
	if s.Verification != sendq.VerifyExhausted {
		t.Fatal("gate not durable", s)
	}
	var verify atomic.Int32
	f.f.Handler = func(_ context.Context, m string, _ any, out any) error {
		if m == "input.verify" {
			verify.Add(1)
			return hubtest.Put(out, coordapi.VerifyResult{Found: false})
		}
		return hubtest.Put(out, coordapi.SendResult{Outcome: "delivered"})
	}
	if _, e := f.q.Verify(ctx, f.device, r.RID); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s, _ = f.q.Query(ctx, f.device, r.RID)
		if s.Verification == sendq.VerifyNotFound {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if s.Verification != sendq.VerifyNotFound || verify.Load() != 1 || s.Outcome != "unknown" {
		t.Fatal(s)
	}
	retry := request("explicit-copy")
	if _, e := f.q.Submit(ctx, f.device, retry); e == nil || e.Error() != "verification_required" {
		t.Fatal("negative probe retried automatically", e)
	}
	retry.ResendOf = r.RID
	submit(t, f, f.device, retry)
	s = wait(t, f, f.device, retry.RID, "done")
	if s.Outcome != "delivered" || f.f.Count("input.send") != 2 {
		t.Fatal(s)
	}
	if original, _ := f.q.Query(ctx, f.device, r.RID); original.Outcome != "unknown" {
		t.Fatal("original result replaced by user resend", original)
	}
}
func TestAlreadyAcceptedDuplicateIsGatedAtExecution(t *testing.T) {
	f := setup(t, "idle")
	started, release := make(chan struct{}), make(chan struct{})
	f.f.Handler = func(context.Context, string, any, any) error { close(started); <-release; return errors.New("lost") }
	submit(t, f, f.device, request("first-flight"))
	<-started
	submit(t, f, f.device, request("accepted-copy"))
	close(release)
	s := wait(t, f, f.device, "accepted-copy", "done")
	if s.Outcome != "refused" || s.Reason != "verification_pending" || f.f.Count("input.send") != 1 {
		t.Fatal(s)
	}
}
func TestUnknownSHAAllowListIsUnchanged(t *testing.T) {
	f := setup(t, "idle")
	r := unknownSend(t, f, "allow-orphan")
	s, _ := f.q.Query(ctx, f.device, r.RID)
	got := make(chan []coordapi.PromptAllowance, 1)
	f.f.Handler = func(_ context.Context, _ string, p, out any) error {
		got <- p.(coordapi.SendParams).Conv.Allow
		return hubtest.Put(out, coordapi.SendResult{Outcome: "delivered"})
	}
	next := request("different-text")
	next.Payload["text"] = "a genuinely different message"
	submit(t, f, f.device, next)
	wait(t, f, f.device, next.RID, "done")
	if allow := <-got; len(allow) != 1 || allow[0].Sha != hex.EncodeToString(s.TextSHA) || allow[0].After != nil {
		t.Fatal("unknown SHA removed from allow", allow)
	}
}
func TestVerifyCancellationAndLateReplyPreserveResults(t *testing.T) {
	f := setup(t, "idle")
	r := unknownSend(t, f, "cancel-probe")
	f.f.Handler = func(context.Context, string, any, any) error { return &proto.Error{Code: "in_progress"} }
	entered := make(chan struct{})
	f.q.VerifyWait = func(ctx context.Context, _ time.Duration) error { close(entered); <-ctx.Done(); return ctx.Err() }
	f.q.StartReconcile(context.Background(), "local")
	<-entered
	start := time.Now()
	f.q.Close()
	if time.Since(start) > time.Second {
		t.Fatal("verification delayed shutdown")
	}
	s, _ := f.q.Query(ctx, f.device, r.RID)
	if s.Outcome != "unknown" || s.Verification != sendq.VerifyFailed {
		t.Fatal(s)
	}
}

func TestCoordinatorOutcomesReachPhoneState(t *testing.T) {
	for _, c := range []struct{ kind, status, outcome, reason string }{{"text", "idle", "refused", "input_busy"}, {"raw", "idle", "refused", "input_busy"}, {"keys", "idle", "refused", "input_busy"}, {"interrupt", "idle", "refused", "input_busy"}, {"ask", "blocked", "refused", "input_busy"}, {"ask", "blocked", "refused", "not_supported"}, {"text", "idle", "unconfirmed", "not_submitted"}, {"ask", "blocked", "unconfirmed", "not_submitted"}} {
		t.Run(c.kind+"-"+c.outcome+"-"+c.reason, func(t *testing.T) {
			f := setup(t, c.status)
			f.f.Handler = func(_ context.Context, _ string, _ any, out any) error {
				return hubtest.Put(out, coordapi.SendResult{Outcome: c.outcome, Reason: c.reason})
			}
			r := request("outcome-state")
			r.Kind = c.kind
			switch c.kind {
			case "raw":
				r.Aim = map[string]any{"stable": "hash"}
			case "keys":
				r.Aim = map[string]any{"stable": "hash"}
				r.Payload = map[string]any{"keys": []string{"Tab"}, "count": 1}
			case "interrupt":
				r.Aim = map[string]any{}
				r.Payload = map[string]any{"key": "ctrl+c"}
			case "ask":
				r.Aim = map[string]any{"dialog": f.a.Ask.ID, "hash": f.a.Ask.Hash}
				r.Payload = map[string]any{"option": "1"}
			}
			submit(t, f, f.device, r)
			s := wait(t, f, f.device, r.RID, "done")
			if c.kind == "ask" && c.outcome == "unconfirmed" {
				a, _, _ := f.st.Get("local", "t1")
				if a.Answered != nil {
					t.Fatal("unconfirmed answer shown as successful", a.Answered)
				}
			}
			if s.Outcome != c.outcome || s.Reason != c.reason {
				t.Fatal(s)
			}
		})
	}
}
