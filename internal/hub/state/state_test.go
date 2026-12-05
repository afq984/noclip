package state_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"strings"
	"testing"
	"time"
)

func TestDeltaJSONAlwaysIncludesChangeArrays(t *testing.T) {
	for name, tc := range map[string]struct {
		delta             state.Delta
		upserts, removals int
		machines          bool
	}{
		"upsert only":   {delta: state.Delta{Upsert: []hub.Agent{{Term: "t"}}}, upserts: 1},
		"remove only":   {delta: state.Delta{Remove: []state.Removed{{Term: "t"}}}, removals: 1},
		"machines only": {delta: state.Delta{Machines: []hub.Machine{{M: "local"}}}, machines: true},
	} {
		t.Run(name, func(t *testing.T) {
			wire, err := json.Marshal(tc.delta)
			if err != nil {
				t.Fatal(err)
			}
			var got state.Delta
			if err := json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			if got.Upsert == nil || len(got.Upsert) != tc.upserts || got.Remove == nil || len(got.Remove) != tc.removals || (got.Machines != nil) != tc.machines {
				t.Fatalf("incorrect delta arrays: %s", wire)
			}
		})
	}
}

func TestJournalSnapshotDeltaEpochAndAskEpisodes(t *testing.T) {
	s := hubtest.Store(t)
	r := state.New(s)
	ctx := context.Background()
	a := hub.Agent{M: "local", Term: "t", Kind: "claude", Status: "blocked", StateSeq: 1, Ask: &hub.Dialog{Hash: "h", Title: "private screen title"}, Conv: &hub.Conv{Key: "claude/s"}}
	if e := r.Snapshot(ctx, "local", []hub.Agent{a}); e != nil {
		t.Fatal(e)
	}
	first, _, _ := r.Get("local", "t")
	if first.Ask == nil || first.Ask.ID == "" {
		t.Fatal("no episode")
	}
	snap := r.Catchup("wrong", 0)[0].(state.Snapshot)
	if e := r.Observe(ctx, a); e != nil {
		t.Fatal(e)
	}
	same, _, _ := r.Get("local", "t")
	if same.Ask.ID != first.Ask.ID {
		t.Fatal("unchanged dialog reminted")
	}
	a.Ask.Hash = "next"
	r.Observe(ctx, a)
	next, _, _ := r.Get("local", "t")
	if next.Ask.ID == first.Ask.ID {
		t.Fatal("new hash kept episode")
	}
	deltas := r.Catchup(r.Epoch, snap.V)
	if len(deltas) < 1 {
		t.Fatal("no catch-up")
	}
	for _, d := range deltas {
		if d.(state.Delta).V <= snap.V {
			t.Fatal("replayed old delta")
		}
	}
	a.Status = "working"
	a.Ask = nil
	r.Observe(ctx, a)
	a.Status = "blocked"
	a.Ask = &hub.Dialog{Hash: "h"}
	r.Observe(ctx, a)
	again, _, _ := r.Get("local", "t")
	if again.Ask.ID == first.Ask.ID {
		t.Fatal("closed episode reopened")
	}
	for i := 0; i < 1030; i++ {
		a.CompletionSeq++
		a.Ask.Exact = fmt.Sprint(i)
		r.Observe(ctx, a)
	}
	if _, ok := r.Catchup(r.Epoch, 0)[0].(state.Snapshot); !ok {
		t.Fatal("journal eviction did not force snapshot")
	}
	var leaked int
	if e := s.DB.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE sql LIKE '%private screen title%'").Scan(&leaked); e != nil || leaked != 0 {
		t.Fatal("screen text persisted")
	}
}

func TestAskHintsShrinkBeforeLabelsAndStayWithinLimit(t *testing.T) {
	for _, extreme := range []bool{false, true} {
		t.Run(fmt.Sprint(extreme), func(t *testing.T) {
			r := state.New(hubtest.Store(t))
			a := hub.Agent{M: "local", Term: "t", Kind: "claude", Status: "blocked", StateSeq: 1, Ask: &hub.Dialog{Hash: "h", Parsed: true, Kind: "question"}}
			n := 4
			if extreme {
				n = 12
			}
			for i := 0; i < n; i++ {
				label := fmt.Sprint("Choice ", i)
				if extreme {
					label = strings.Repeat("界", 200)
				}
				a.Ask.Options = append(a.Ask.Options, hub.Option{N: fmt.Sprint(i + 1), Label: label, Hint: strings.Repeat("界", 3400), NeedsText: i == n-1})
			}
			if e := r.Observe(context.Background(), a); e != nil {
				t.Fatal(e)
			}
			got, _, _ := r.Get("local", "t")
			wire, _ := json.Marshal(got.Ask)
			if len(wire) > 3<<10 {
				t.Fatal("oversized Ask", len(wire))
			}
			for i, o := range got.Ask.Options {
				if o.Label == "" || !o.Clipped || len([]rune(o.Hint)) > 200 {
					t.Fatal(o)
				}
				if !extreme && o.Label != a.Ask.Options[i].Label {
					t.Fatal("hint shortened a label", o)
				}
			}
		})
	}
}

func TestTypedReceiptContainsNoAnswerText(t *testing.T) {
	r := state.New(hubtest.Store(t))
	a := hub.Agent{M: "local", Term: "t", Kind: "claude", Status: "working"}
	if e := r.Observe(context.Background(), a); e != nil {
		t.Fatal(e)
	}
	r.Answered("local", "t", "dialog", "Phone", "private typed answer", true)
	got, _, _ := r.Get("local", "t")
	raw, _ := json.Marshal(got)
	if got.Answered == nil || !got.Answered.Typed || got.Answered.Label != "" || strings.Contains(string(raw), "private typed answer") {
		t.Fatal(string(raw))
	}
}

func observedAsk(t *testing.T, ask hub.Dialog) *hub.Dialog {
	t.Helper()
	r := state.New(hubtest.Store(t))
	a := hub.Agent{M: "local", Term: "t", Kind: "claude", Status: "blocked", StateSeq: 1, Ask: &ask}
	if err := r.Observe(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Get("local", "t")
	wire, err := json.Marshal(got.Ask)
	if err != nil || len(wire) > 3<<10 {
		t.Fatalf("Ask must stay within 3 KiB: %d bytes, %v", len(wire), err)
	}
	return got.Ask
}

func TestDialogTextCutsEndWithEllipsis(t *testing.T) {
	for _, character := range []string{"x", "界"} {
		t.Run(character, func(t *testing.T) {
			// Isolate each initial cap so the overall budget need not shrink other fields.
			for _, field := range []string{"title", "subject", "question", "label", "hint"} {
				t.Run(field, func(t *testing.T) {
					text := strings.Repeat(character, 1300)
					ask := hub.Dialog{Hash: "hash", Kind: "question", Parsed: true}
					limit := 200
					switch field {
					case "title":
						ask.Title = text
					case "subject":
						ask.Subject = text
						limit = 1024
					case "question":
						ask.Question = text
						limit = 1024
					case "label":
						ask.Options = []hub.Option{{N: "1", Label: text, Role: "answer"}}
					case "hint":
						ask.Options = []hub.Option{{N: "1", Label: "Choice", Hint: text, Role: "answer"}}
					}
					got := observedAsk(t, ask)
					var clipped string
					switch field {
					case "title":
						clipped = got.Title
					case "subject":
						clipped = got.Subject
					case "question":
						clipped = got.Question
					case "label":
						clipped = got.Options[0].Label
					case "hint":
						clipped = got.Options[0].Hint
					}
					if !strings.HasSuffix(clipped, "…") || len([]rune(clipped)) > limit {
						t.Fatalf("%s must visibly clip within %d characters: %q", field, limit, clipped)
					}
					if field == "question" && character == "x" && len([]rune(clipped)) != 1024 {
						t.Fatalf("question initial limit must be 1024, got %d", len([]rune(clipped)))
					}
					if (field == "label" || field == "hint") && !got.Options[0].Clipped {
						t.Fatal("clipped option lost Clipped marker")
					}
				})
			}
		})
	}
}

func TestAskBudgetShrinkOrder(t *testing.T) {
	for stage, tc := range []struct {
		name               string
		options, labelSize int
	}{
		{"hints", 2, 100}, {"subject", 4, 200}, {"title", 7, 190}, {"question", 8, 190}, {"labels", 12, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := hub.Dialog{Hash: "hash", Kind: "question", Parsed: true, Title: strings.Repeat("t", 200), Subject: strings.Repeat("s", 1024), Question: strings.Repeat("q", 1024)}
			for i := 0; i < tc.options; i++ {
				ask.Options = append(ask.Options, hub.Option{N: fmt.Sprint(i + 1), Label: strings.Repeat("l", tc.labelSize), Hint: strings.Repeat("h", 200), Role: "answer"})
			}
			got := observedAsk(t, ask)
			before := []string{ask.Options[0].Hint, ask.Subject, ask.Title, ask.Question, ask.Options[0].Label}
			after := []string{got.Options[0].Hint, got.Subject, got.Title, got.Question, got.Options[0].Label}
			for i, field := range []string{"hints", "subject", "title", "question", "labels"} {
				switch {
				case i < stage:
					if after[i] != "…" {
						t.Errorf("%s must be exhausted before shrinking %s: %q", field, tc.name, after[i])
					}
				case i == stage:
					if after[i] == before[i] || !strings.HasSuffix(after[i], "…") {
						t.Errorf("%s must visibly shrink: %q", field, after[i])
					}
				default:
					if after[i] != before[i] {
						t.Errorf("%s shrank before %s was exhausted", field, tc.name)
					}
				}
			}
			for _, o := range got.Options {
				if o.Label == "" || !o.Clipped {
					t.Fatalf("budget-clipped option must retain visible text and Clipped: %+v", o)
				}
			}
		})
	}
}

func TestManagedDurabilityPaneReuseAndCleanup(t *testing.T) {
	ctx := context.Background()
	db := hubtest.Store(t)
	r := state.New(db)
	r.Machine(hub.Machine{M: "local", State: "up"})
	a := hub.Agent{M: "local", Term: "worker", Pane: "w3:p6", Status: "working"}
	if err := r.Snapshot(ctx, "local", []hub.Agent{a}); err != nil {
		t.Fatal(err)
	}
	ref, err := r.Resolve("local", "w3:p6")
	if err != nil || ref.Term != "worker" {
		t.Fatal(ref, err)
	}
	if _, err = r.Resolve("other", "w3:p6"); err == nil {
		t.Fatal("resolved pane on wrong machine")
	}
	if err = r.Manage(ctx, ref, true, &hub.AgentRef{M: "other", Term: "owner"}); err == nil || err.Error() != "other_machine" {
		t.Fatalf("cross-machine link: %v", err)
	}
	by := &hub.AgentRef{M: "local", Term: "owner"}
	if err = r.Manage(ctx, ref, true, by); err != nil {
		t.Fatal(err)
	}
	by.Term = "mutated"
	if err = r.Observe(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Get("local", "worker")
	if got.Managed == nil || got.Managed.By.Term != "owner" {
		t.Fatal(got)
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), `"managed":{"by":{"m":"local","term":"owner"}}`) || strings.Contains(string(raw), "w3:p6") {
		t.Fatal(string(raw))
	}
	now := time.Now()
	check := func(want int) {
		t.Helper()
		var n int
		if err := db.DB.QueryRow("SELECT COUNT(*) FROM managed_agents").Scan(&n); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	cleanup := func(at time.Time) {
		t.Helper()
		if err := r.CleanupManaged(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if err = r.Gone(ctx, "local", "worker"); err != nil {
		t.Fatal(err)
	}
	cleanup(now)
	cleanup(now.Add(59 * time.Second))
	check(1)
	// Reusing the terminal for another conversation preserves its explicit mark.
	a.Conv = &hub.Conv{Key: "claude/new"}
	if err = r.Observe(ctx, a); err != nil {
		t.Fatal(err)
	}
	cleanup(now.Add(time.Minute))
	check(1)
	r = state.New(db)
	r.Machine(hub.Machine{M: "local", State: "up"})
	if err = r.Snapshot(ctx, "local", []hub.Agent{a}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.Get("local", "worker")
	if got.Managed == nil || got.Managed.By.Term != "owner" {
		t.Fatal("mark lost on restart", got)
	}
	if err = r.Snapshot(ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	cleanup(now)
	r.Machine(hub.Machine{M: "local", State: "down"})
	cleanup(now.Add(2 * time.Minute))
	check(1)
	r.Machine(hub.Machine{M: "local", State: "up"})
	cleanup(now.Add(3 * time.Minute))
	check(1) // No fresh snapshot yet.
	if err = r.Snapshot(ctx, "local", nil); err != nil {
		t.Fatal(err)
	}
	cleanup(now.Add(4 * time.Minute))
	cleanup(now.Add(4*time.Minute + 59*time.Second))
	check(1)
	cleanup(now.Add(5 * time.Minute))
	check(0)
	if err = r.Observe(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.Get("local", "worker")
	if got.Managed != nil {
		t.Fatal("expired mark reapplied")
	}
}

func TestChatPreviewSurvivesEveryAgentPublish(t *testing.T) {
	ctx := t.Context()
	r := state.New(hubtest.Store(t))
	ref := hub.AgentRef{M: "local", Term: "t"}
	r.Machine(hub.Machine{M: ref.M, State: "up"})
	a := hub.Agent{M: ref.M, Term: ref.Term, Kind: "claude", Status: "working",
		Process: coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40},
		Line2:   json.RawMessage(`{"src":"step","text":"running"}`)}
	if err := r.Snapshot(ctx, ref.M, []hub.Agent{a}); err != nil {
		t.Fatal(err)
	}
	r.SetChat(ref.M, ref.Term, hub.ChatView{State: "on"}, 1, nil, "new preview")
	baseline := r.Catchup("", 0)[0].(state.Snapshot).V
	r.Answered(ref.M, ref.Term, "dialog", "Phone", "Yes")
	if err := r.SetApprovalDefault(ctx, a.Kind, false); err != nil {
		t.Fatal(err)
	}
	if err := r.Manage(ctx, ref, true, nil); err != nil {
		t.Fatal(err)
	}
	r.Machine(hub.Machine{M: ref.M, State: "down"})
	deltas := r.Catchup(r.Epoch, baseline)
	if len(deltas) != 4 {
		t.Fatalf("got %d updates, want 4", len(deltas))
	}
	for _, d := range deltas {
		up := d.(state.Delta).Upsert
		if len(up) != 1 || !strings.Contains(string(up[0].Line2), `"src":"chat"`) ||
			!strings.Contains(string(up[0].Line2), "new preview") {
			t.Fatalf("chat preview missing from update: %+v", up)
		}
	}
}

func TestFirstObservedConversationAssignsUnboundChatOnce(t *testing.T) {
	ctx := t.Context()
	db := hubtest.Store(t)
	r := state.New(db)
	a := hub.Agent{M: "local", Term: "t", Kind: "claude", Status: "idle"}
	if err := r.Observe(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.ExecContext(ctx, `INSERT INTO channel_sessions(principal,boot_id,pid,start,session)
		VALUES('agent:local/t','boot',20,30,'current');
		INSERT INTO threads(id,created_by,created_at,owner_of,owner_boot,owner_pid,owner_start)
		VALUES('fixture','owner',1,'agent:local/t','boot',20,30),
		      ('previous-pid','owner',1,'agent:local/t','boot',19,30),
		      ('previous-start','owner',1,'agent:local/t','boot',20,29),
		      ('previous-boot','owner',1,'agent:local/t','old-boot',20,30)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.ExecContext(ctx, `INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
		SELECT id,id,1,'owner','Owner',x'','',x'',0,1,2 FROM threads`); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := db.DB.QueryRowContext(ctx, "SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version'").Scan(&version); err != nil {
		t.Fatal(err)
	}
	a.Process = coordapi.AgentProcess{Boot: "boot", PID: 19, Start: 30}
	a.Conv = &hub.Conv{Key: "claude/ended"}
	if err := r.Observe(ctx, a); err != nil {
		t.Fatal(err)
	}
	a.Process.PID = 20
	for _, key := range []string{"claude/first", "claude/next"} {
		a.Conv = &hub.Conv{Key: key}
		if err := r.Observe(ctx, a); err != nil {
			t.Fatal(err)
		}
		var conv string
		var updated int64
		if err := db.DB.QueryRowContext(ctx, "SELECT chat_conv,version FROM messages WHERE id='fixture'").Scan(&conv, &updated); err != nil || conv != "claude/first" || updated != version+1 {
			t.Fatalf("after %s: conversation=%q version=%d, %v", key, conv, updated, err)
		}
	}
	var leaked int
	if err := db.DB.QueryRowContext(ctx, "SELECT count(*) FROM messages WHERE id LIKE 'previous-%' AND chat_conv IS NOT NULL").Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("ended process messages reassigned: %d, %v", leaked, err)
	}
	if err := r.Gone(ctx, a.M, a.Term); err != nil {
		t.Fatal(err)
	}
	var recorded bool
	if err := db.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM chat_observed_conversations WHERE principal='agent:local/t')").
		Scan(&recorded); err != nil || recorded {
		t.Fatalf("terminal gone: active conversation recorded=%t, %v", recorded, err)
	}
}
