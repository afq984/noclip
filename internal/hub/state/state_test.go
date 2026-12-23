package state_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"slices"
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
	if err := r.Snapshot(ctx, "local", []hub.Agent{a, {Term: "owner"}}); err != nil {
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

func TestManageRequiresCurrentAcyclicManager(t *testing.T) {
	ctx := t.Context()
	r := state.New(hubtest.Store(t))
	if err := r.Snapshot(ctx, "local", []hub.Agent{{Term: "a"}, {Term: "b"}, {Term: "c"}, {Term: "d"}}); err != nil {
		t.Fatal(err)
	}
	ref := func(term string) *hub.AgentRef { return &hub.AgentRef{M: "local", Term: term} }
	manage := func(target string, by *hub.AgentRef, want string) {
		t.Helper()
		err := r.Manage(ctx, *ref(target), true, by)
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Errorf("manage %s by %v: got %v, want %q", target, by, err, want)
		}
	}
	manage("a", nil, "manager_required")
	manage("a", &hub.AgentRef{M: "remote", Term: "b"}, "other_machine")
	manage("a", ref("a"), "self")
	manage("a", ref("missing"), "unknown_manager")
	manage("a", ref("b"), "")
	manage("b", ref("c"), "")
	manage("c", ref("a"), "cycle")
	if err := r.Gone(ctx, "local", "b"); err != nil {
		t.Fatal(err)
	}
	manage("c", ref("a"), "cycle") // A durable link through an absent agent still counts.
	manage("a", ref("d"), "")
	got, _, _ := r.Get("local", "a")
	if got.Managed == nil || got.Managed.By == nil || *got.Managed.By != *ref("d") {
		t.Fatalf("replacement manager: %+v", got.Managed)
	}
	if err := r.Manage(ctx, *ref("a"), false, nil); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.Get("local", "a")
	if got.Managed != nil {
		t.Fatalf("unmark left management: %+v", got.Managed)
	}
}

func TestManageRequiresFreshSnapshotAfterReconnect(t *testing.T) {
	ctx := t.Context()
	r := state.New(hubtest.Store(t))
	worker := hub.AgentRef{M: "local", Term: "worker"}
	manager := hub.AgentRef{M: "local", Term: "owner"}
	agents := []hub.Agent{{Term: worker.Term}, {Term: manager.Term}}
	r.Machine(hub.Machine{M: "local", State: "up"})
	if err := r.Snapshot(ctx, "local", agents); err != nil {
		t.Fatal(err)
	}
	r.Machine(hub.Machine{M: "local", State: "down"})
	r.Machine(hub.Machine{M: "local", State: "up"})
	if err := r.Manage(ctx, worker, true, &manager); err == nil || err.Error() != "unknown_manager" {
		t.Fatalf("cached manager accepted before a fresh snapshot: %v", err)
	}
	if err := r.Snapshot(ctx, "local", agents); err != nil {
		t.Fatal(err)
	}
	if err := r.Manage(ctx, worker, true, &manager); err != nil {
		t.Fatalf("fresh manager refused: %v", err)
	}
}

func TestGoneManagerHandsAgentBack(t *testing.T) {
	ctx := t.Context()
	r := state.New(hubtest.Store(t))
	r.Machine(hub.Machine{M: "local", State: "up"})
	worker := hub.Agent{M: "local", Term: "worker", Status: "blocked"}
	manager := hub.Agent{M: "local", Term: "owner"}
	snapshot := func(agents ...hub.Agent) {
		t.Helper()
		if err := r.Snapshot(ctx, "local", agents); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(worker, manager)
	if err := r.Manage(ctx, hub.AgentRef{M: worker.M, Term: worker.Term}, true, &hub.AgentRef{M: manager.M, Term: manager.Term}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	check := func(seconds int, away bool) {
		t.Helper()
		if err := r.CleanupManaged(ctx, now.Add(time.Duration(seconds)*time.Second)); err != nil {
			t.Fatal(err)
		}
		got, _, _ := r.Get(worker.M, worker.Term)
		if got.Managed == nil || got.Managed.By == nil || got.Managed.By.Term != manager.Term || got.Managed.Away != away {
			t.Fatalf("at %ds: managed=%+v, want away=%t with the original manager", seconds, got.Managed, away)
		}
		if needsAttention := got.Status == "blocked" && !got.Quiet(); needsAttention != away {
			t.Fatalf("at %ds: worker attention=%t, want %t", seconds, needsAttention, away)
		}
	}
	snapshot(worker)
	check(0, false)
	check(59, false)
	snapshot(worker, manager)
	check(60, false)
	snapshot(worker)
	check(61, false)
	check(100, false)
	r.Machine(hub.Machine{M: "local", State: "down"})
	check(130, false)
	r.Machine(hub.Machine{M: "local", State: "up"})
	check(190, false)
	snapshot(worker)
	check(200, false)
	check(259, false)
	v := r.Catchup("", 0)[0].(state.Snapshot).V
	check(260, true)
	deltas := r.Catchup(r.Epoch, v)
	if len(deltas) != 1 || len(deltas[0].(state.Delta).Upsert) != 1 || !deltas[0].(state.Delta).Upsert[0].Managed.Away {
		t.Fatalf("handing back the agent did not publish its new mark: %+v", deltas)
	}
	v = r.Catchup("", 0)[0].(state.Snapshot).V
	r.Machine(hub.Machine{M: "local", State: "down"})
	check(261, true)
	r.Machine(hub.Machine{M: "local", State: "up"})
	if err := r.Observe(ctx, manager); err != nil {
		t.Fatal(err)
	}
	check(262, true)
	snapshot(worker)
	check(263, true)
	for _, update := range r.Catchup(r.Epoch, v) {
		for _, a := range update.(state.Delta).Upsert {
			if a.Term == worker.Term && (a.Quiet() || a.Status != "blocked") {
				t.Fatalf("reconnect removed worker from attention: %+v", a)
			}
		}
	}
	// A temporarily absent worker retains the same link and away state.
	snapshot()
	snapshot(worker)
	check(263, true)
	snapshot(worker, manager)
	if err := r.Gone(ctx, "local", manager.Term); err != nil {
		t.Fatal(err)
	}
	check(264, false)
	snapshot(worker)
	check(265, false)
	check(324, true)
	db := r.Store
	r = state.New(db)
	r.Machine(hub.Machine{M: "local", State: "up"})
	if err := r.Observe(ctx, worker); err != nil {
		t.Fatal(err)
	}
	check(500, false) // The hub restarted and has no fresh snapshot.
	snapshot(worker)
	check(501, false)
	check(561, true)
}

func TestChatPreviewSurvivesEveryAgentPublish(t *testing.T) {
	ctx := t.Context()
	r := state.New(hubtest.Store(t))
	ref := hub.AgentRef{M: "local", Term: "t"}
	r.Machine(hub.Machine{M: ref.M, State: "up"})
	a := hub.Agent{M: ref.M, Term: ref.Term, Kind: "claude", Status: "working",
		Process: coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40},
		Line2:   json.RawMessage(`{"src":"step","text":"running"}`)}
	if err := r.Snapshot(ctx, ref.M, []hub.Agent{a, {Term: "owner"}}); err != nil {
		t.Fatal(err)
	}
	r.SetChat(ref.M, ref.Term, hub.ChatView{State: "on"}, 1, nil, "new preview")
	baseline := r.Catchup("", 0)[0].(state.Snapshot).V
	r.Answered(ref.M, ref.Term, "dialog", "Phone", "Yes")
	if err := r.SetApprovalDefault(ctx, a.Kind, false); err != nil {
		t.Fatal(err)
	}
	if err := r.Manage(ctx, ref, true, &hub.AgentRef{M: ref.M, Term: "owner"}); err != nil {
		t.Fatal(err)
	}
	r.Machine(hub.Machine{M: ref.M, State: "down"})
	deltas := r.Catchup(r.Epoch, baseline)
	if len(deltas) != 4 {
		t.Fatalf("got %d updates, want 4", len(deltas))
	}
	for _, d := range deltas {
		up := d.(state.Delta).Upsert
		found := false
		for _, agent := range up {
			if agent.Term == ref.Term && strings.Contains(string(agent.Line2), `"src":"chat"`) &&
				strings.Contains(string(agent.Line2), "new preview") {
				found = true
			}
		}
		if !found {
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

// A box's agents follow the box: told after it, stale while it can't be watched,
// and removed with their records.
func TestBoxAgents(t *testing.T) {
	r := state.New(hubtest.Store(t))
	agent := func(term, driver string) hub.Agent {
		return hub.Agent{M: "box:b-1", Term: term, Box: &hub.BoxRef{Box: "b-1", Agent: term}, Driver: &hub.Driver{State: driver, Run: "j"}}
	}
	box := func(router, reason string) hub.Box {
		return hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running", Router: router, Reason: reason}
	}
	r.BoxAgents("b-1", []hub.Agent{agent("a-1", "live")})
	if all := r.All(); len(all) != 0 {
		t.Fatal("an agent without a box", all)
	}
	at := r.Catchup("", 0)[0].(state.Snapshot)
	epoch, v := at.Epoch, at.V
	next := func(want ...string) {
		t.Helper()
		var got []string
		for _, m := range r.Catchup(epoch, v) {
			d := m.(state.Delta)
			v = d.V
			told := ""
			slices.SortFunc(d.Upsert, func(a, b hub.Agent) int { return strings.Compare(a.Term, b.Term) })
			for _, b := range d.BoxUpsert {
				told += "box " + b.Router + "; "
			}
			for _, a := range d.Upsert {
				told += fmt.Sprintf("%s %s %v; ", a.Term, a.Driver.State, a.Stale)
			}
			for _, a := range d.Remove {
				told += "-" + a.Term + "; "
			}
			got = append(got, strings.TrimSuffix(told, "; "))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("told %q, want %q", got, want)
		}
	}
	two := []hub.Agent{agent("a-1", "live"), agent("a-2", "stopped")}
	r.Box(box("recovering", ""))
	r.BoxAgents("b-1", two)
	next("box recovering", "a-1 live true; a-2 stopped false")
	r.Box(box("recovering", ""))
	r.BoxAgents("b-1", two)
	next()
	r.Box(box("", ""))
	next("box ") // the box alone doesn't show that its agents are watched again
	r.BoxAgents("b-1", two)
	next("a-1 live false") // an ended agent isn't sent again
	r.BoxAgents("b-1", []hub.Agent{agent("a-2", "live")})
	next("a-2 live false; -a-1")
	stopping := box("", "")
	stopping.Phase = "stopping"
	r.Box(stopping)
	next("box ; a-2 live true")
	if a, _, _ := r.Get("box:b-1", "a-2"); a.AsOf == 0 {
		t.Fatal("a lost agent isn't dated")
	}
	r.Box(box("", "closed"))
	next("box ")
	// One that ends while its box is out of sight is no longer stale.
	r.BoxAgents("b-1", []hub.Agent{agent("a-2", "stopped")})
	next("a-2 stopped false")
	r.BoxAgents("b-1", nil)
	next("-a-2")
	// A box that isn't running is out of sight, and an agent whose records
	// couldn't be read stays stale in a running one.
	stopped := box("", "")
	stopped.Phase = "stopped"
	r.Box(stopped)
	r.BoxAgents("b-1", []hub.Agent{agent("a-3", "live")})
	next("box ", "a-3 live true")
	r.Box(box("", ""))
	unread := agent("a-3", "live")
	unread.Stale = true
	r.BoxAgents("b-1", []hub.Agent{unread})
	next("box ")
}

// Boxes keep their places: the oldest first, by ID where two are as old, however
// they were told of. The app adds a new one at the end.
func TestBoxesAreListedOldestFirst(t *testing.T) {
	r := state.New(hubtest.Store(t))
	box := func(id string, created int64, label string) hub.Box {
		return hub.Box{Box: id, Label: label, Harnesses: []string{}, Phase: "running", Created: created}
	}
	for _, b := range []hub.Box{box("b-m", 20, "m"), box("b-z", 10, "z"), box("b-a", 30, "a"), box("b-k", 20, "k")} {
		r.Box(b)
	}
	r.Box(box("b-z", 10, "renamed"))
	got := []string{}
	for _, b := range r.Catchup("", 0)[0].(state.Snapshot).Boxes {
		got = append(got, b.Box+" "+b.Label)
	}
	if want := []string{"b-z renamed", "b-k k", "b-m m", "b-a a"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
	for _, id := range []string{"b-z", "b-k", "b-m", "b-a"} {
		if b, ok := r.ListedBox(id); !ok || b.Box != id {
			t.Fatal("not found:", id, b)
		}
		r.BoxAgents(id, []hub.Agent{{M: "box:" + id, Term: "a-" + id}})
	}
	if _, ok := r.ListedBox("b-none"); ok || len(r.All()) != 4 {
		t.Fatal(ok, r.All())
	}
}
