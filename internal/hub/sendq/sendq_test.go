package sendq_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/sendq"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

type fixture struct {
	s             *store.Store
	st            *state.Registry
	q             *sendq.Queue
	f             *hubtest.Fake
	device, other string
	a             hub.Agent
}

func setup(t *testing.T, status string) *fixture {
	t.Helper()
	s := hubtest.Store(t)
	auth := hubtest.Auth(t, s)
	d, _ := hubtest.Pair(t, auth, "Phone")
	other, _ := hubtest.Pair(t, auth, "Laptop")
	st := state.New(s)
	f := &hubtest.Fake{Up: true}
	q := sendq.New(s, st, f)
	t.Cleanup(q.Close)
	a := hub.Agent{M: "local", Term: "t1", Kind: "claude", Status: status, StateSeq: 7, CompletionSeq: 2, Conv: &hub.Conv{Key: "claude/session"}}
	if status == "blocked" {
		a.Ask = &hub.Dialog{Hash: "abc", Kind: "permission", Options: []hub.Option{{N: "1"}}}
	}
	if e := st.Snapshot(ctx, "local", []hub.Agent{a}); e != nil {
		t.Fatal(e)
	}
	a, _, _ = st.Get("local", "t1")
	return &fixture{s, st, q, f, d.ID, other.ID, a}
}
func request(rid string) sendq.Request {
	return sendq.Request{RID: rid, M: "local", Term: "t1", Kind: "text", Aim: map[string]any{"conv": "claude/session", "lastPrompt": nil, "dialog": nil}, Payload: map[string]any{"text": "private test prompt"}, ClientAt: time.Now().UnixMilli()}
}
func submit(t *testing.T, f *fixture, device string, r sendq.Request) sendq.Send {
	t.Helper()
	s, e := f.q.Submit(ctx, device, r)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func wait(t *testing.T, f *fixture, device, rid, want string) sendq.Send {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		s, e := f.q.Query(ctx, device, rid)
		if e != nil {
			t.Fatal(e)
		}
		if s.State == want {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	s, _ := f.q.Query(ctx, device, rid)
	t.Fatalf("wanted %s, got %+v", want, s)
	return s
}
func TestPhoneRetryIsDurableAndNeverRetypes(t *testing.T) {
	f := setup(t, "idle")
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	r := request("retry-0001")
	submit(t, f, f.device, r)
	done := wait(t, f, f.device, r.RID, "done")
	if done.Outcome != "delivered" {
		t.Fatal(done)
	}
	again := submit(t, f, f.device, r)
	if again.Version != done.Version || again.Outcome != "delivered" || f.f.Count("input.send") != 1 {
		t.Fatal("retry ran again", again)
	}
	r.Payload["text"] = "changed"
	if _, e := f.q.Submit(ctx, f.device, r); e == nil || e.Error() != "rid_conflict" {
		t.Fatal(e)
	}
	var text sql.NullString
	f.s.DB.QueryRow("SELECT text FROM sends").Scan(&text)
	if text.Valid {
		t.Fatal("final send text retained")
	}
	if bytes.Contains(logs.Bytes(), []byte("private test prompt")) {
		t.Fatal("text leaked to logs")
	}
}

func TestConversationConfirmationReachesCoordinator(t *testing.T) {
	f := setup(t, "idle")
	f.f.Handler = func(_ context.Context, _ string, params, result any) error {
		p := params.(coordapi.SendParams)
		if p.ConfirmMoved {
			return hubtest.Put(result, coordapi.SendResult{Outcome: "delivered"})
		}
		return hubtest.Put(result, coordapi.SendResult{
			Outcome: "refused",
			Reason:  "conversation_moved",
			Detail:  map[string]any{"latest": "42:0"},
		})
	}
	original := request("stale-prompt")
	submit(t, f, f.device, original)
	refused := wait(t, f, f.device, original.RID, "done")
	if refused.Reason != "conversation_moved" {
		t.Fatal(refused)
	}
	retry := request("fresh-confirmation")
	retry.Aim["lastPrompt"] = "42:0"
	retry.Aim["confirmMoved"] = true
	submit(t, f, f.device, retry)
	delivered := wait(t, f, f.device, retry.RID, "done")
	if delivered.Outcome != "delivered" || f.f.Count("input.send") != 2 {
		t.Fatal(delivered)
	}
}

func TestOwnReceiptSurvivesNewerReceiptlessSends(t *testing.T) {
	f := setup(t, "idle")
	anchor := "100:1"
	now := time.Now()
	n := 0
	insert := func(device, text, aim string, promptID any, outcome, detail string, accepted time.Time) {
		t.Helper()
		n++
		sha, err := hex.DecodeString(coordapi.TextSha(text))
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.DB.Exec(`INSERT INTO sends
			(device_id,rid,req_sha,machine,terminal,conv_key,kind,aim,text_sha,state,outcome,detail,prompt_id,client_at,accepted_at,version)
			VALUES(?,?,'','local','t1','claude/session','text',json_object('lastPrompt',?),?,'done',?,?,?,0,?,0)`,
			device, fmt.Sprintf("history-%03d", n), aim, sha, outcome, detail, promptID, accepted.UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
	}
	insert(f.device, "our older prompt", "0:0", "145:0", "delivered", "{}", now.Add(-48*time.Hour))
	insert(f.other, "external receipt", anchor, "210:0", "delivered", "{}", now.Add(-time.Hour))
	insert(f.device, "the anchor", "0:0", anchor, "delivered", "{}", now.Add(-time.Hour))
	insert(f.device, "older anchor unknown", "100:0", nil, "unknown", "{}", now)
	insert(f.device, "verified absent", anchor, nil, "unknown", `{"verification":"not_found"}`, now)
	insert(f.other, "other device unknown", anchor, nil, "unknown", "{}", now)
	for i := 0; i < 40; i++ {
		insert(f.device, fmt.Sprintf("missing %d", i), anchor, nil, "unconfirmed", "{}", now.Add(-time.Second))
	}
	got := make(chan *coordapi.Conversation, 1)
	f.f.Handler = func(_ context.Context, _ string, params, result any) error {
		got <- params.(coordapi.SendParams).Conv
		return hubtest.Put(result, coordapi.SendResult{Outcome: "delivered"})
	}
	r := request("after-many-sends")
	r.Aim["lastPrompt"] = anchor
	submit(t, f, f.device, r)
	wait(t, f, f.device, r.RID, "done")
	conv := <-got
	if len(conv.Receipts) != 2 {
		t.Fatalf("expected two receipts after the anchor: %+v", conv.Receipts)
	}
	want := coordapi.PromptReceipt{PromptSha: coordapi.PromptSha{ID: "145:0", Sha: coordapi.TextSha("our older prompt")}, Own: true}
	if conv.Receipts[1] != want || conv.Receipts[0].ID != "210:0" || conv.Receipts[0].Own {
		t.Fatalf("receipt ownership lost: %+v", conv.Receipts)
	}
	if len(conv.Allow) != 32 {
		t.Fatalf("fallback bound: got %d entries", len(conv.Allow))
	}
	for i, allow := range conv.Allow {
		if allow.After == nil || *allow.After != anchor || allow.Sha != coordapi.TextSha(fmt.Sprintf("missing %d", 39-i)) {
			t.Fatalf("unexpected fallback %d: %+v", i, allow)
		}
	}
}

func TestHubRestartWithQueuedAndInFlightSends(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, e := store.Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	auth := hubtest.Auth(t, s)
	device, _ := hubtest.Pair(t, auth, "Phone")
	st := state.New(s)
	fake := &hubtest.Fake{Up: true}
	q := sendq.New(s, st, fake)
	a := hub.Agent{M: "local", Term: "t1", Kind: "claude", Status: "working", CompletionSeq: 5, Conv: &hub.Conv{Key: "claude/session"}}
	st.Snapshot(ctx, "local", []hub.Agent{a})
	f := &fixture{s: s, st: st, q: q, f: fake, device: device.ID}
	r := request("restart-01")
	submit(t, f, f.device, r)
	wait(t, f, f.device, r.RID, "queued")
	q.Close()
	if _, e = s.DB.Exec("UPDATE sends SET queued_completion=5"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = store.Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	st = state.New(s)
	q = sendq.New(s, st, fake)
	defer q.Close()
	if e = q.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	f.s, f.st, f.q = s, st, q
	time.Sleep(150 * time.Millisecond)
	if fake.Count("input.send") != 0 {
		t.Fatal("sent before initial snapshot")
	}
	a.Status = "idle"
	a.CompletionSeq = 6
	st.Snapshot(ctx, "local", []hub.Agent{a})
	if done := wait(t, f, f.device, r.RID, "done"); done.Outcome != "delivered" {
		t.Fatal(done)
	}
	// Model a crash after the durable sending transition, before its reply.
	q.Close()
	s.DB.Exec("UPDATE sends SET state='sending',outcome=NULL,finished_at=NULL,text='in flight' WHERE rid=?", r.RID)
	q = sendq.New(s, state.New(s), fake)
	defer q.Close()
	f.q = q
	if e = q.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	done := wait(t, f, f.device, r.RID, "done")
	if done.Outcome != "unknown" || done.Reason != "hub_restart" || done.Text != "" {
		t.Fatal(done)
	}
	if fake.Count("input.send") != 1 {
		t.Fatal("in flight input repeated")
	}
}
func TestCoordinatorDisconnectReconcilesWithoutRetry(t *testing.T) {
	f := setup(t, "idle")
	f.f.Handler = func(_ context.Context, m string, _ any, out any) error {
		if m == "input.send" {
			return errors.New("channel lost")
		}
		if m == "input.verify" {
			return hubtest.Put(out, map[string]any{"found": true, "promptId": "42:0"})
		}
		return nil
	}
	r := request("lost-send1")
	submit(t, f, f.device, r)
	done := wait(t, f, f.device, r.RID, "done")
	if done.Outcome != "unknown" || done.Reason != "coordinator_lost" {
		t.Fatal(done)
	}
	if e := f.q.Reconcile(ctx, "local"); e != nil {
		t.Fatal(e)
	}
	done, _ = f.q.Query(ctx, f.device, r.RID)
	if done.Outcome != "delivered" || done.PromptID != "42:0" || f.f.Count("input.send") != 1 {
		t.Fatal(done)
	}
}
func TestTwoDevicesAnswerOneAsk(t *testing.T) {
	f := setup(t, "blocked")
	r := request("answer-001")
	r.Kind = "ask"
	r.Aim = map[string]any{"dialog": f.a.Ask.ID, "hash": "abc"}
	r.Payload = map[string]any{"option": "1"}
	var wg sync.WaitGroup
	for _, d := range []string{f.device, f.other} {
		wg.Add(1)
		go func(d string) {
			defer wg.Done()
			_, e := f.q.Submit(ctx, d, r)
			if e != nil {
				t.Error(e)
			}
		}(d)
	}
	wg.Wait()
	first := wait(t, f, f.device, r.RID, "done")
	second := wait(t, f, f.other, r.RID, "done")
	if f.f.Count("input.send") != 1 {
		t.Fatal("answer ran twice", first, second)
	}
	if first.Outcome != "refused" && second.Outcome != "refused" {
		t.Fatal(first, second)
	}
	var spent sql.NullInt64
	f.s.DB.QueryRow("SELECT spent_by FROM asks WHERE id=?", f.a.Ask.ID).Scan(&spent)
	if !spent.Valid {
		t.Fatal("ask not spent")
	}
}
func TestPaneClosesWithQueuedSends(t *testing.T) {
	f := setup(t, "working")
	r := request("gone-send1")
	submit(t, f, f.device, r)
	wait(t, f, f.device, r.RID, "queued")
	if e := f.st.Gone(ctx, "local", "t1"); e != nil {
		t.Fatal(e)
	}
	done := wait(t, f, f.device, r.RID, "done")
	if done.Outcome != "refused" || done.Reason != "agent_gone" || done.Text != "" || f.f.Count("input.send") != 0 {
		t.Fatal(done)
	}
	var ended sql.NullInt64
	f.s.DB.QueryRow("SELECT ended_at FROM sightings").Scan(&ended)
	if !ended.Valid {
		t.Fatal("sighting did not end")
	}
}
func TestQueueWaitsEachTurnAndSessionChangeRefuses(t *testing.T) {
	f := setup(t, "working")
	for _, rid := range []string{"fifo-0001", "fifo-0002"} {
		submit(t, f, f.device, request(rid))
		wait(t, f, f.device, rid, "queued")
	}
	f.a.Status = "idle"
	f.a.CompletionSeq++
	f.st.Observe(ctx, f.a)
	wait(t, f, f.device, "fifo-0001", "done")
	time.Sleep(150 * time.Millisecond)
	if f.f.Count("input.send") != 1 {
		t.Fatal("second send did not wait for turn")
	}
	f.a.Status = "working"
	f.st.Observe(ctx, f.a)
	time.Sleep(150 * time.Millisecond)
	f.a.Status = "idle"
	f.a.CompletionSeq++
	f.a.Conv = &hub.Conv{Key: "claude/new-session"}
	f.st.Observe(ctx, f.a)
	done := wait(t, f, f.device, "fifo-0002", "done")
	if done.Reason != "session_changed" || f.f.Count("input.send") != 1 {
		t.Fatal(done)
	}
}
func TestExpiryLimitsCancelAndValidation(t *testing.T) {
	f := setup(t, "working")
	for i, rid := range []string{"limit-001", "limit-002", "limit-003", "limit-004", "limit-005", "limit-006", "limit-007", "limit-008", "limit-009"} {
		submit(t, f, f.device, request(rid))
		if i == 8 {
			done := wait(t, f, f.device, rid, "done")
			if done.Reason != "queue_full" {
				t.Fatal(done)
			}
		} else {
			wait(t, f, f.device, rid, "queued")
		}
	}
	if _, e := f.q.Cancel(ctx, f.device, "limit-001"); e != nil {
		t.Fatal(e)
	}
	f.s.DB.Exec("UPDATE sends SET accepted_at=? WHERE rid='limit-002'", time.Now().Add(-25*time.Hour).UnixMilli())
	done := wait(t, f, f.device, "limit-002", "done")
	if done.Outcome != "expired" {
		t.Fatal(done)
	}
	for _, text := range []string{"bad\x1b[201~", "bad\x7f", "bad\x00"} {
		r := request("bad-00001")
		r.Payload["text"] = text
		if _, e := f.q.Submit(ctx, f.device, r); e == nil {
			t.Fatal("accepted control characters")
		}
	}
	r := request("held-0001")
	r.HeldMS = int64(31 * time.Minute / time.Millisecond)
	submit(t, f, f.device, r)
	if done := wait(t, f, f.device, r.RID, "done"); done.Reason != "held_too_long" {
		t.Fatal(done)
	}
}
func TestTimeoutHoldsLaneUntilLateReply(t *testing.T) {
	f := setup(t, "idle")
	f.q.Timeout = 30 * time.Millisecond
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	f.f.Handler = func(ctx context.Context, _ string, _ any, out any) error {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
		}
		return hubtest.Put(out, coordapi.SendResult{Outcome: "delivered"})
	}
	r := request("timeout01")
	submit(t, f, f.device, r)
	<-started
	done := wait(t, f, f.device, r.RID, "done")
	if done.Reason != "timeout" {
		t.Fatal(done)
	}
	r = request("timeout02")
	r.Kind = "interrupt"
	r.Aim = map[string]any{}
	r.Payload = map[string]any{"key": "Escape"}
	submit(t, f, f.device, r)
	time.Sleep(80 * time.Millisecond)
	if f.f.Count("input.send") != 1 {
		t.Fatal("late call lost lane")
	}
	close(release)
	first := wait(t, f, f.device, "timeout01", "done")
	deadline := time.Now().Add(time.Second)
	for first.Outcome == "unknown" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		first, _ = f.q.Query(ctx, f.device, "timeout01")
	}
	if first.Outcome != "delivered" {
		t.Fatal(first)
	}
	wait(t, f, f.device, "timeout02", "done")
}

func TestCompletionAdvanceReleasesAfterMissedWorkingFrame(t *testing.T) {
	f := setup(t, "idle")
	submit(t, f, f.device, request("missed-first"))
	wait(t, f, f.device, "missed-first", "done")
	submit(t, f, f.device, request("missed-next1"))
	wait(t, f, f.device, "missed-next1", "queued")
	f.a.CompletionSeq++
	if e := f.st.Observe(ctx, f.a); e != nil {
		t.Fatal(e)
	}
	if done := wait(t, f, f.device, "missed-next1", "done"); done.Outcome != "delivered" {
		t.Fatal(done)
	}
}

func TestUnknownAskRejectsAnswersAndDialogKeys(t *testing.T) {
	f := setup(t, "blocked")
	d := *f.a.Ask
	d.State, d.Exact = "unknown", "screen-exact"
	f.a.Ask = &d
	if err := f.st.Observe(ctx, f.a); err != nil {
		t.Fatal(err)
	}
	a, _, _ := f.st.Get("local", "t1")
	for _, req := range []sendq.Request{
		{RID: "unknown-ask", Kind: "ask", Aim: map[string]any{"dialog": a.Ask.ID, "hash": a.Ask.Hash},
			Payload: map[string]any{"option": "1"}},
		{RID: "unknown-keys", Kind: "keys", Aim: map[string]any{"dialog": a.Ask.ID, "exact": a.Ask.Exact},
			Payload: map[string]any{"keys": []string{"Enter"}}},
	} {
		req.M, req.Term, req.ClientAt = a.M, a.Term, time.Now().UnixMilli()
		submit(t, f, f.device, req)
		if got := wait(t, f, f.device, req.RID, "done"); got.Outcome != "refused" || got.Reason != "dialog_gone" {
			t.Fatalf("unknown prompt accepted %s: %+v", req.Kind, got)
		}
	}
	if f.f.Count("input.send") != 0 {
		t.Fatal("an unknown prompt reached the coordinator")
	}
}

func TestTypedAskStoresTextSeparatelyAndWipesAtCompletion(t *testing.T) {
	f := setup(t, "blocked")
	f.a.Ask.Kind = "question"
	f.a.Ask.Options = []hub.Option{{N: "3", NeedsText: true, Label: "Type something."}}
	if e := f.st.Observe(ctx, f.a); e != nil {
		t.Fatal(e)
	}
	f.a, _, _ = f.st.Get("local", "t1")
	var got coordapi.SendParams
	entered, release := make(chan struct{}), make(chan struct{})
	f.f.Handler = func(_ context.Context, method string, p, out any) error {
		if method == "input.send" {
			got = p.(coordapi.SendParams)
			close(entered)
			<-release
			*(out.(*coordapi.SendResult)) = coordapi.SendResult{Outcome: "delivered"}
		}
		return nil
	}
	r := request("typed-0001")
	r.Kind = "ask"
	r.Aim = map[string]any{"dialog": f.a.Ask.ID, "hash": f.a.Ask.Hash}
	r.Payload = map[string]any{"option": "3", "text": "private typed answer"}
	submit(t, f, f.device, r)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("typed Ask did not reach coordinator")
	}
	var text, keys string
	if e := f.s.DB.QueryRow("SELECT text,keys FROM sends WHERE rid=?", r.RID).Scan(&text, &keys); e != nil {
		t.Fatal(e)
	}
	if text != "private typed answer" || strings.Contains(keys, "private") {
		t.Fatal(text, keys)
	}
	close(release)
	done := wait(t, f, f.device, r.RID, "done")
	if done.Outcome != "delivered" || done.Text != "" || len(done.TextSHA) != 32 || got.Text != "private typed answer" || got.Option != "3" || got.Dialog.BlockSeq != 7 {
		t.Fatal(done, got)
	}
	deadline := time.Now().Add(time.Second)
	for {
		agent, _, _ := f.st.Get("local", "t1")
		if agent.Answered != nil {
			if agent.Answered.Label != "" || !agent.Answered.Typed {
				t.Fatal(agent.Answered)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("typed receipt missing")
		}
		time.Sleep(time.Millisecond)
	}
	var wiped sql.NullString
	f.s.DB.QueryRow("SELECT text FROM sends WHERE rid=?", r.RID).Scan(&wiped)
	if wiped.Valid {
		t.Fatal("answer text retained")
	}
	// Retrying the same rid is safe after the plaintext is gone.
	submit(t, f, f.device, r)
	if f.f.Count("input.send") != 1 {
		t.Fatal("typed twice")
	}
}

func TestTypedAskValidationAndUnsupportedRows(t *testing.T) {
	for _, mode := range []string{"ordinary", "missing", "plan", "codex_no_notes", "too_large", "control", "wrong_type"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, "blocked")
			f.a.Ask.Kind = "question"
			f.a.Ask.Options = []hub.Option{{N: "3", NeedsText: mode != "ordinary" && mode != "codex_no_notes"}}
			if mode == "plan" {
				f.a.Ask.Kind = "plan"
			}
			if mode == "codex_no_notes" {
				f.a.Kind = "codex"
			}
			if e := f.st.Observe(ctx, f.a); e != nil {
				t.Fatal(e)
			}
			f.a, _, _ = f.st.Get("local", "t1")
			r := request("typed-check-01")
			r.Kind = "ask"
			r.Aim = map[string]any{"dialog": f.a.Ask.ID, "hash": f.a.Ask.Hash}
			r.Payload = map[string]any{"option": "3", "text": "answer"}
			switch mode {
			case "missing":
				delete(r.Payload, "text")
			case "too_large":
				r.Payload["text"] = strings.Repeat("x", 16385)
			case "control":
				r.Payload["text"] = "bad\x1b"
			case "wrong_type":
				r.Payload["text"] = 42
			}
			_, e := f.q.Submit(ctx, f.device, r)
			if mode == "too_large" || mode == "control" || mode == "wrong_type" {
				if e == nil {
					t.Fatal("bad payload accepted")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			done := wait(t, f, f.device, r.RID, "done")
			if done.Reason != "not_supported" || f.f.Count("input.send") != 0 {
				t.Fatal(done)
			}
		})
	}
}

func TestTypedAskRejectsUnverifiableWhitespace(t *testing.T) {
	for _, text := range []string{"Kiwi ", " Kiwi", "Kiwi\nPear", "Kiwi\rPear"} {
		t.Run(text, func(t *testing.T) {
			f := setup(t, "blocked")
			r := request("whitespace-01")
			r.Kind = "ask"
			r.Aim = map[string]any{"dialog": f.a.Ask.ID, "hash": f.a.Ask.Hash}
			r.Payload = map[string]any{"option": "3", "text": text}
			if _, e := f.q.Submit(ctx, f.device, r); e == nil || e.Error() != "bad_request" {
				t.Fatal(e)
			}
			if f.f.Count("input.send") != 0 {
				t.Fatal("coordinator called")
			}
		})
	}
}

func TestTypedAskCannotClearClippedDeskValue(t *testing.T) {
	f := setup(t, "blocked")
	f.a.Ask.Kind = "question"
	f.a.Ask.Options = []hub.Option{{N: "3", NeedsText: true, Clipped: true, Label: "Partial value"}}
	if e := f.st.Observe(ctx, f.a); e != nil {
		t.Fatal(e)
	}
	f.a, _, _ = f.st.Get("local", "t1")
	r := request("clipped-ask-1")
	r.Kind = "ask"
	r.Aim = map[string]any{"dialog": f.a.Ask.ID, "hash": f.a.Ask.Hash}
	r.Payload = map[string]any{"option": "3", "text": "Teal"}
	submit(t, f, f.device, r)
	done := wait(t, f, f.device, r.RID, "done")
	if done.Outcome != "refused" || done.Reason != "answer_field_busy" || f.f.Count("input.send") != 0 {
		t.Fatal(done)
	}
}
