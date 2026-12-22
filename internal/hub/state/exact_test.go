package state_test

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
	"github.com/afq984/noclip/internal/hub/notify"
	"github.com/afq984/noclip/internal/hub/state"
)

func approvalFixture() (hub.AgentRef, hub.Agent, agentwire.AskOpen) {
	ref := hub.AgentRef{M: "local", Term: "t"}
	a := hub.Agent{M: ref.M, Term: ref.Term, Kind: "claude", Status: "blocked", StateSeq: 1, Conv: &hub.Conv{Key: "claude/s"}}
	a.Ask = &hub.Dialog{Hash: "dialog", Parsed: true, Kind: "permission", Subject: "Bash command\nfalse\nDo you want to proceed?",
		Options: []hub.Option{{N: "1", ScreenRole: "approve_once"}}, ApprovalMatch: &coordapi.ApprovalMatch{Family: "bash", Lines: []string{"false"}}}
	open := agentwire.AskOpen{SessionID: "s", InputSHA: strings.Repeat("a", 64), Input: json.RawMessage(`{"command":"false"}`), Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}}
	return ref, a, open
}

func TestUnknownHoldIgnoresStaleCallAttribution(t *testing.T) {
	ref, terminal, open := approvalFixture()
	open.CallID = "held-call"
	terminal.Ask.CallID = "earlier-pending-call"
	r := state.New(hubtest.Store(t))
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute))
	if err != nil || id == "" {
		t.Fatalf("open hold: %q %v", id, err)
	}
	r.ExactState(ref, id, "sending", "", "")
	r.ExactState(ref, id, "unknown", "", "")
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Get(ref.M, ref.Term)
	if got.Ask == nil || got.Ask.ID != id || got.Ask.State != "unknown" || got.Ask.Hold != nil {
		t.Fatalf("stale call attribution unlocked the same screen prompt: %+v", got.Ask)
	}
	other := open
	other.CallID = "different-hook-call"
	if next, err := r.OpenExact(t.Context(), ref, other, time.Now().Add(time.Minute)); err != nil || next != "" {
		t.Fatalf("a new call ID unlocked the same session: %q %v", next, err)
	}
	terminal.Status, terminal.Ask = "working", nil
	terminal.ScreenCheck, terminal.ScreenClear = "old-check", true
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.Get(ref.M, ref.Term)
	if got.Ask == nil || got.Ask.ID != id || got.Ask.State != "unknown" {
		t.Fatalf("stale screen observation unlocked the prompt: %+v", got.Ask)
	}
	terminal.ScreenCheck = id
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.Get(ref.M, ref.Term)
	if got.Ask != nil || got.Status != "working" {
		t.Fatalf("fresh clear screen did not dismiss the locked card: %+v", got)
	}
}

func TestEndedHoldRestoresUnmatchedScreen(t *testing.T) {
	for _, ending := range []string{"released", "interrupted"} {
		for _, parsed := range []bool{true, false} {
			name := "unparsed"
			if parsed {
				name = "parsed"
			}
			t.Run(ending+"/"+name, func(t *testing.T) {
				ref, terminal, open := approvalFixture()
				r := state.New(hubtest.Store(t))
				var checked string
				r.CheckScreen = func(target hub.AgentRef, id string) {
					if target != ref {
						t.Errorf("screen check targets %+v, want %+v", target, ref)
					}
					checked = id
				}
				if err := r.Observe(t.Context(), terminal); err != nil {
					t.Fatal(err)
				}
				id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute))
				if err != nil || id == "" {
					t.Fatalf("open hold: %q %v", id, err)
				}
				terminal.Ask = &hub.Dialog{Kind: "question", Hash: "next", Exact: "next-exact", Parsed: parsed}
				if err := r.Observe(t.Context(), terminal); err != nil {
					t.Fatal(err)
				}
				r.ExactState(ref, id, ending, "", "")
				if checked != id {
					t.Errorf("hold end did not request a new screen read: %q", checked)
				}
				got, _, _ := r.Get(ref.M, ref.Term)
				if got.Status != "blocked" || got.Ask == nil || got.Ask.ID == id || got.Ask.Hold != nil ||
					got.Ask.Source != "screen" || got.Ask.Prev != "" || got.Ask.Parsed != parsed || got.Ask.Exact != "next-exact" {
					t.Fatalf("hold swallowed the current screen: %+v", got.Ask)
				}
			})
		}
	}
}

func TestTerminalAnswerRecoversStillVisibleDialog(t *testing.T) {
	ref, terminal, open := approvalFixture()
	db := hubtest.Store(t)
	r := state.New(db)
	var checked string
	r.CheckScreen = func(_ hub.AgentRef, id string) { checked = id }
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute))
	if err != nil || id == "" {
		t.Fatalf("open hold: %q %v", id, err)
	}
	r.ExactState(ref, id, "answered_elsewhere", "", "Answered at the terminal")
	if checked != "" {
		t.Fatalf("terminal receipt checked the screen before release: %q", checked)
	}
	r.CheckTerminalAnswer(ref, id)
	if checked != id {
		t.Errorf("terminal answer did not request a fresh screen read: %q", checked)
	}
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Get(ref.M, ref.Term)
	if got.Ask != nil {
		t.Fatalf("an older screen observation reopened the dialog: %+v", got.Ask)
	}
	for _, sample := range []hub.Agent{
		{Status: "blocked"},
		{Status: "blocked", ScreenCheck: id, Ask: &hub.Dialog{Parsed: false, Hash: "composer"}},
		{Status: "blocked", ScreenCheck: id, Ask: &hub.Dialog{Parsed: true, Kind: "question", Hash: "unrelated"}},
	} {
		observed := terminal
		observed.Status, observed.ScreenCheck, observed.Ask = sample.Status, sample.ScreenCheck, sample.Ask
		if err := r.Observe(t.Context(), observed); err != nil {
			t.Fatal(err)
		}
		got, _, _ := r.Get(ref.M, ref.Term)
		if got.Status != "working" || got.Ask != nil {
			t.Fatalf("unverified screen observation reopened the dialog: %+v", got)
		}
	}
	terminal.ScreenCheck = id
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.Get(ref.M, ref.Term)
	if got.Status != "blocked" || got.Ask == nil || got.Ask.ID == id || got.Ask.Hold != nil || got.Ask.Source != "screen" {
		t.Fatalf("the still-visible dialog did not recover as a screen ask: %+v", got)
	}
	notifier := notify.New(db, r, nil)
	if err := notifier.Tick(t.Context(), time.UnixMilli(got.Since).Add(notifier.NeedsDelay)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM notifications WHERE machine=? AND terminal=? AND kind='needs_you'",
		ref.M, ref.Term).Scan(&count); err != nil || count != 1 {
		t.Fatalf("recovered screen has %d needs_you notifications: %v", count, err)
	}
}

func TestDisconnectedHoldDetailExpires(t *testing.T) {
	t.Parallel()
	ref, terminal, open := approvalFixture()
	r := state.New(hubtest.Store(t))
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute))
	if err != nil || id == "" {
		t.Fatalf("open hold: %q %v", id, err)
	}
	r.Machine(hub.Machine{M: ref.M, State: "down"})
	r.ExactState(ref, id, "disconnected", "", "")
	if detail, found := r.AskDetail(id); !found || detail.InputSHA != open.InputSHA {
		t.Errorf("held prompt detail disappeared while disconnected: %+v %t", detail, found)
	}
	deadline := time.Now().Add(7 * time.Second)
	for {
		got, _, _ := r.Get(ref.M, ref.Term)
		if got.Ask == nil && got.Status == "unknown" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("disconnected hold survived its fallback window: %+v", got.Ask)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, found := r.AskDetail(id); found {
		t.Fatal("expired detail is still available")
	}
}

func TestDisconnectedHoldDoesNotClaimDifferentCall(t *testing.T) {
	ref, terminal, open := approvalFixture()
	open.CallID, terminal.Ask.CallID = "first", "first"
	r := state.New(hubtest.Store(t))
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute))
	if err != nil || id == "" {
		t.Fatalf("open hold: %q %v", id, err)
	}
	r.Machine(hub.Machine{M: ref.M, State: "down"})
	r.ExactState(ref, id, "disconnected", "", "")
	r.Machine(hub.Machine{M: ref.M, State: "up"})
	terminal.Ask.CallID = "second"
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Get(ref.M, ref.Term)
	if got.Ask == nil || got.Ask.ID == id || got.Ask.Prev != "" || got.Ask.CallID != "second" {
		t.Fatalf("same-looking prompt attributed to the disconnected hold: %+v", got.Ask)
	}
}

func TestObserveClaims(t *testing.T) {
	for _, steps := range [][]string{
		{"screen", "other", "real"},
		{"screen", "real", "other"},
		{"other", "real", "screen"},
		{"real", "real", "screen"},
		{"screen", "real", "real"},
	} {
		t.Run(strings.Join(steps, "-"), func(t *testing.T) {
			ctx := context.Background()
			db := hubtest.Store(t)
			r := state.New(db)
			ref, a, real := approvalFixture()
			other := real
			other.InputSHA = strings.Repeat("b", 64)
			other.Input = json.RawMessage(`{"command":"true"}`)
			initial := a
			initial.Status, initial.Ask = "working", nil
			if err := r.Observe(ctx, initial); err != nil {
				t.Fatal(err)
			}

			for _, step := range steps {
				switch step {
				case "screen":
					if err := r.Observe(ctx, a); err != nil {
						t.Fatal(err)
					}
				case "real":
					if _, err := r.OpenExact(ctx, ref, real, time.Time{}); err != nil {
						t.Fatal(err)
					}
				case "other":
					if _, err := r.OpenExact(ctx, ref, other, time.Time{}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			got, _, _ := r.Get(ref.M, ref.Term)
			if got.Ask == nil || got.Ask.Source != "screen" || got.Ask.InputSHA != "" || got.Ask.Options[0].N != "1" {
				t.Fatalf("want screen-only numeric approval, got %+v", got.Ask)
			}
			if _, ok := r.AskDetail(got.Ask.ID); ok {
				t.Fatal("conflict served hook detail")
			}
			if _, err := r.ObserveOption(ref, got.Ask.ID, "allow"); err == nil {
				t.Fatal("conflict used semantic approval")
			}
			if err := r.Observe(ctx, initial); err != nil {
				t.Fatal(err)
			}
			a.StateSeq++
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			if _, err := r.OpenExact(ctx, ref, real, time.Time{}); err != nil {
				t.Fatal(err)
			}
			got, _, _ = r.Get(ref.M, ref.Term)
			if got.Ask == nil || got.Ask.Source != "hook" {
				t.Fatalf("new dialog did not bind: %+v", got.Ask)
			}
		})
	}
}

func TestObserveMatchContent(t *testing.T) {
	for _, tc := range []struct {
		name, family, tool, target, command string
		shown                               []string
		want                                bool
	}{
		{"path suffix", "file", "edit", "/src/docs/README.md", "", []string{"docs/README.md"}, true},
		{"basename from boilerplate", "bash", "edit", "/src/README.md", "", []string{"cat README.md"}, false},
		{"one letter", "bash", "write", "/src/a", "", []string{"cat notes"}, false},
		{"boilerplate word", "bash", "write", "/src/proceed", "", []string{"cat notes"}, false},
		{"substring", "file", "edit", "/src/NOTREADME.md", "", []string{"README.md"}, false},
		{"other directory", "file", "edit", "/src/other/README.md", "", []string{"docs/README.md"}, false},
		{"full bash", "bash", "bash", "", "printf a\nprintf b", []string{"printf a", "printf b"}, true},
		{"different later line", "bash", "bash", "", "printf a\nprintf b", []string{"printf a", "printf c"}, false},
		{"missing later line", "bash", "bash", "", "printf a\nprintf b", []string{"printf a"}, false},
		{"cut line", "bash", "bash", "", "printf abc", []string{"printf a…"}, true},
		{"literal ellipsis", "bash", "bash", "", "printf abc", []string{"printf a…"}, false},
		{"long shared prefix", "bash", "bash", "", strings.Repeat("a", 70) + "b", []string{strings.Repeat("a", 70) + "c"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			r := state.New(hubtest.Store(t))
			ref, a, open := approvalFixture()
			a.Ask.ApprovalMatch = &coordapi.ApprovalMatch{Family: tc.family, Lines: tc.shown, Truncated: tc.name == "cut line"}
			open.Tool.Kind = tc.tool
			open.Targets = []string{tc.target}
			open.Input, _ = json.Marshal(map[string]string{"command": tc.command})
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			if _, err := r.OpenExact(ctx, ref, open, time.Time{}); err != nil {
				t.Fatal(err)
			}
			got, _, _ := r.Get(ref.M, ref.Term)
			if (got.Ask.Source == "hook") != tc.want {
				t.Fatalf("source=%s want hook=%v", got.Ask.Source, tc.want)
			}
		})
	}
}

func TestExactRemovalAllowsTerminalReuse(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		t.Run(map[bool]string{false: "gone", true: "snapshot"}[snapshot], func(t *testing.T) {
			ctx := context.Background()
			db := hubtest.Store(t)
			r := state.New(db)
			ref, a, open := approvalFixture()
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			id, err := r.OpenExact(ctx, ref, open, time.Now().Add(time.Minute))
			if err != nil || id == "" {
				t.Fatalf("first hold: %s %v", id, err)
			}
			var released string
			r.ExactGone = func(dialog string) {
				released = dialog
				r.ExactState(ref, dialog, "released", "", "")
			}
			if snapshot {
				err = r.Snapshot(ctx, ref.M, nil)
			} else {
				err = r.Gone(ctx, ref.M, ref.Term)
			}
			if err != nil || released != id {
				t.Fatalf("removal released %s, want %s: %v", released, id, err)
			}
			var closed bool
			if err := db.DB.QueryRow("SELECT closed_at IS NOT NULL FROM asks WHERE id=?", id).Scan(&closed); err != nil || !closed {
				t.Fatalf("old hold remains open: %v", err)
			}
			a.Conv = &hub.Conv{Key: "claude/new"}
			a.Status, a.Ask = "idle", nil
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			got, _, _ := r.Get(ref.M, ref.Term)
			if got.Status != "idle" || got.Ask != nil {
				t.Fatalf("reused terminal inherited hold: %+v", got)
			}
			open.SessionID = "new"
			if id2, err := r.OpenExact(ctx, ref, open, time.Now().Add(time.Minute)); err != nil || id2 == "" || id2 == id {
				t.Fatalf("new hold: %s %v", id2, err)
			}
		})
	}
}

func TestExactWriteCountsAndDetailSize(t *testing.T) {
	ctx := t.Context()
	r := state.New(hubtest.Store(t))
	ref, a, open := approvalFixture()
	if err := r.Observe(ctx, a); err != nil {
		t.Fatal(err)
	}
	open.Tool = agentwire.Tool{Name: "Write", Kind: "write"}
	open.Input, _ = json.Marshal(map[string]any{"content": map[string]string{"text": strings.Repeat("fixture \u202econtent\r", 6000)}})
	id, err := r.OpenExact(ctx, ref, open, time.Now().Add(time.Minute))
	if err != nil || id == "" {
		t.Fatalf("hold: %s %v", id, err)
	}
	agent, _, _ := r.Get(ref.M, ref.Term)
	if !agent.Ask.More || agent.Ask.Lines != 6000 {
		t.Fatalf("preview line count: %+v", agent.Ask)
	}
	detail, ok := r.AskDetail(id)
	if !ok || detail.Truncated == nil {
		t.Fatal("expected clipped detail")
	}
	var represented struct{ Content struct{ Text string } }
	if err := json.Unmarshal(detail.Input, &represented); err != nil || !strings.HasPrefix(represented.Content.Text, "fixture \\u202econtent\n") ||
		strings.ContainsAny(represented.Content.Text, "\r\u202e") {
		t.Fatalf("unsafe detail prefix: %q %v", represented.Content.Text[:min(20, len(represented.Content.Text))], err)
	}
	truncated := *detail.Truncated
	detail.Truncated = nil
	shown, _ := json.Marshal(detail)
	if truncated.Lines != 6000 || truncated.ShownBytes != len(shown) || truncated.ShownBytes >= truncated.Bytes || truncated.ShownBytes >= 64<<10 {
		t.Fatalf("detail counts: %+v; encoded %d", truncated, len(shown))
	}
}

func TestReleasedEpisodeTransition(t *testing.T) {
	for _, tc := range []struct {
		name              string
		seen, match, wait bool
	}{
		{"matching existing screen row", true, true, false},
		{"matching newly rendered screen", false, true, false},
		{"unrelated screen", false, false, false},
		{"matching screen after TTL", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := hubtest.Store(t)
			r := state.New(db)
			ref, a, open := approvalFixture()
			initial := a
			initial.Status, initial.Ask = "working", nil
			if err := r.Observe(ctx, initial); err != nil {
				t.Fatal(err)
			}
			if tc.seen {
				if err := r.Observe(ctx, a); err != nil {
					t.Fatal(err)
				}
			}
			id, err := r.OpenExact(ctx, ref, open, time.Now().Add(time.Minute))
			if err != nil || id == "" {
				t.Fatalf("hold: %s %v", id, err)
			}
			if tc.seen {
				// A held dialog can have a separate screen row before release.
				if _, err := db.DB.Exec("UPDATE asks SET dialog_hash=? WHERE id=?", "hook-hash", id); err != nil {
					t.Fatal(err)
				}
				if _, err := db.DB.Exec(`INSERT INTO asks(id,machine,terminal,conv_key,block_seq,dialog_hash,kind,opened_at)
					VALUES('screen-preexisting',?,?,?,?,?,?,1)`, a.M, a.Term, a.Conv.Key, a.StateSeq, a.Ask.Hash, a.Ask.Kind); err != nil {
					t.Fatal(err)
				}
			}
			r.ExactState(ref, id, "released", "", "")
			if tc.wait {
				deadline := time.Now().Add(6 * time.Second)
				for r.WasReleased(ref, id) && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				if r.WasReleased(ref, id) {
					t.Fatal("release did not expire")
				}
			}
			if !tc.match {
				a.Ask.ApprovalMatch = &coordapi.ApprovalMatch{Family: "bash", Lines: []string{"true"}}
			}
			if err := r.Observe(ctx, a); err != nil {
				t.Fatal(err)
			}
			got, _, _ := r.Get(ref.M, ref.Term)
			fallback := tc.match && !tc.wait
			if got.Ask == nil || got.Ask.ID == id || (got.Ask.State == "fallback") != fallback || (got.Ask.Prev == id) != fallback {
				t.Fatalf("wrong released projection %+v", got.Ask)
			}
			var count int
			if err := db.DB.QueryRow("SELECT COUNT(*) FROM asks WHERE closed_at IS NULL").Scan(&count); err != nil || count != 1 {
				t.Fatalf("open rows=%d %v", count, err)
			}
		})
	}
}

func TestHookOnlyTitleUsesToolSummary(t *testing.T) {
	r := state.New(hubtest.Store(t))
	ref, a, open := approvalFixture()
	a.Status, a.Ask = "working", nil
	if err := r.Observe(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	open.Input = json.RawMessage(`{"command":"false","description":"Run the fixture"}`)
	if id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute)); err != nil || id == "" {
		t.Fatal(id, err)
	}
	got, _, _ := r.Get(ref.M, ref.Term)
	if got.Ask.Title != "Run the fixture" || got.Ask.Subject != "false" {
		t.Fatalf("title or subject: %+v", got.Ask)
	}
}

// A rejection can reach the hub after the prompt has left the screen and its
// episode has closed. It corrects that prompt's receipt, and no other.
func TestLateTerminalAnswerCorrectsTheReceipt(t *testing.T) {
	ref, terminal, open := approvalFixture()
	r := state.New(hubtest.Store(t))
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	id, err := r.OpenExact(t.Context(), ref, open, time.Now().Add(time.Minute))
	if err != nil || id == "" {
		t.Fatalf("open hold: %q %v", id, err)
	}
	r.ExactState(ref, id, "sending", "", "")
	r.ExactState(ref, id, "answered", "Phone", "Yes")
	terminal.Status, terminal.Ask = "working", nil
	if err := r.Observe(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		id        string
		elsewhere bool
	}{{"another", false}, {id, true}} {
		r.ExactState(ref, step.id, "answered_elsewhere", "", "Answered at the terminal")
		got, _, _ := r.Get(ref.M, ref.Term)
		if got.Answered == nil || got.Answered.Dialog != id || got.Answered.Elsewhere != step.elsewhere || got.Status != "working" {
			t.Fatalf("after correcting %s: %+v %+v", step.id, got.Status, got.Answered)
		}
	}
}
