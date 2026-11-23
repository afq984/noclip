package sendq_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/sendq"
)

func TestObserveSendRecovery(t *testing.T) {
	for _, outcome := range []string{"unconfirmed", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			f := setup(t, "blocked")
			a := f.a
			a.Ask = &hub.Dialog{Kind: "permission", Parsed: true, Hash: "screen", ApprovalMatch: &coordapi.ApprovalMatch{Family: "bash", Lines: []string{"true"}},
				Options: []hub.Option{{N: "1", ScreenRole: "approve_once"}}}
			if err := f.st.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			hash := strings.Repeat("a", 64)
			open := agentwire.AskOpen{SessionID: "session", InputSHA: hash, Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}, Input: json.RawMessage(`{"command":"true"}`)}
			id, err := f.st.OpenExact(ctx, hub.AgentRef{M: a.M, Term: a.Term}, open, time.Time{})
			if err != nil || id == "" {
				t.Fatalf("exact: %s %v", id, err)
			}
			f.f.Handler = func(_ context.Context, method string, params, result any) error {
				if method == "input.send" && params.(coordapi.SendParams).Option != "1" {
					t.Errorf("sent option %+v", params)
				}
				return hubtest.Put(result, coordapi.SendResult{Outcome: outcome})
			}
			req := sendq.Request{RID: "exact-uncertain", M: a.M, Term: a.Term, Kind: "ask",
				Aim: map[string]any{"dialog": id, "hash": a.Ask.Hash, "inputSha": hash}, Payload: map[string]any{"option": "allow"}}
			submit(t, f, f.device, req)
			if done := wait(t, f, f.device, req.RID, "done"); done.Outcome != outcome {
				t.Fatal(done)
			}
			req.RID = "exact-stale"
			submit(t, f, f.device, req)
			if done := wait(t, f, f.device, req.RID, "done"); done.Reason != "dialog_gone" {
				t.Fatal(done)
			}
			current, _, _ := f.st.Get(a.M, a.Term)
			if current.Status != "blocked" || current.Ask == nil || current.Ask.Source != "screen" || current.Ask.ID == id {
				t.Fatalf("no fresh screen Ask: %+v", current.Ask)
			}
			if err := f.st.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			req.RID = "screen-recovery"
			req.Aim = map[string]any{"dialog": current.Ask.ID, "hash": current.Ask.Hash}
			req.Payload = map[string]any{"option": "1"}
			submit(t, f, f.device, req)
			if done := wait(t, f, f.device, req.RID, "done"); done.Outcome != outcome || f.f.Count("input.send") != 2 {
				t.Fatal(done)
			}
		})
	}
}
