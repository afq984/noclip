package boxes

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

func (f *fixture) admit(ctx context.Context, s boxSend, open bool, limits sendLimits) (sendRecord, error) {
	var r *router
	if open {
		r = &router{}
	}
	return f.records.admit(ctx, s, r, limits)
}

var rid = "b" + strings.Repeat("0", 64)

// A running Claude Code agent "one" with its first run, not yet ready.
func (f *fixture) claudeAgent(t *testing.T) (box, child) {
	t.Helper()
	b := f.live(t, "i")
	i := startIntent{Source: "device", Key: "start", Kind: "agent", Agent: "one", Harness: "claude", Operation: "create"}
	s := f.plan(t, b, i, 1)
	s.Session, s.Starter, s.SnapshotPolicy, s.StockVersion = firstLine, "owner", "default", 1
	s.Resolved = startChoices{Folder: "/work", Mode: "mode", Model: "default"}
	check(t, f.saveStart(t.Context(), s, s.Pending))
	check(t, f.settleStart(t.Context(), s.startKey, "started", 3))
	return b, child{s.startKey, 3}
}

func prompt(b box, k child) boxSend {
	return boxSend{Device: "device", RID: rid, Box: b.ID, Agent: "one", Kind: "text", Run: k.Job, Text: "hello"}
}

func (f *fixture) target(t *testing.T, s boxSend, open bool) (k child, reason string, failed error) {
	t.Helper()
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		k, reason, failed = target(context.Background(), c, s, open)
		return nil
	}))
	return k, reason, failed
}

func TestBoxSendEnvelope(t *testing.T) {
	ok := boxSend{Device: "d", RID: rid, Box: "b-1", Agent: "a", Kind: "text", Run: "j-1", Text: "x"}
	interrupt := ok
	interrupt.Kind, interrupt.Turn, interrupt.Text = "interrupt", "t", ""
	images := ok
	images.Text, images.Blocks = "", []promptBlock{{Kind: "image"}}
	lines := ok
	lines.Text = "a\n\tb"
	for name, s := range map[string]boxSend{"prompt": ok, "lines": lines, "interrupt": interrupt, "images": images} {
		if !s.valid() {
			t.Errorf("%s: refused", name)
		}
	}
	for name, change := range map[string]func(*boxSend){
		"no device":                func(s *boxSend) { s.Device = "" },
		"terminal rid":             func(s *boxSend) { s.RID = "12345678" },
		"rid case":                 func(s *boxSend) { s.RID = "b" + strings.Repeat("A", 64) },
		"long rid":                 func(s *boxSend) { s.RID += "0" },
		"box":                      func(s *boxSend) { s.Box = "../b" },
		"agent":                    func(s *boxSend) { s.Agent = "a b" },
		"long agent":               func(s *boxSend) { s.Agent = strings.Repeat("a", 65) },
		"owner":                    func(s *boxSend) { s.Agent = "owner" },
		"no run":                   func(s *boxSend) { s.Run = "" },
		"long run":                 func(s *boxSend) { s.Run = strings.Repeat("j", 65) },
		"negative age":             func(s *boxSend) { s.HeldMS = -1 },
		"no text":                  func(s *boxSend) { s.Text = "" },
		"not UTF-8":                func(s *boxSend) { s.Text = "\xff" },
		"escape":                   func(s *boxSend) { s.Text = "a\x1b[201~" },
		"carriage return":          func(s *boxSend) { s.Text = "a\r" },
		"delete":                   func(s *boxSend) { s.Text = "a\x7f" },
		"kind":                     func(s *boxSend) { s.Kind = "keys" },
		"prompt with a turn":       func(s *boxSend) { s.Turn = "t" },
		"interrupt with text":      func(s *boxSend) { s.Kind, s.Turn = "interrupt", "t" },
		"interrupt without a turn": func(s *boxSend) { s.Kind, s.Text = "interrupt", "" },
	} {
		s := ok
		change(&s)
		if s.valid() {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Everything but the age is part of the message.
func TestBoxSendDigest(t *testing.T) {
	s := boxSend{Device: "d", RID: rid, Box: "b-1", Agent: "ab", Kind: "text", Run: "c", Text: "x"}
	seen := map[string]string{string(s.digest()): "original"}
	for name, change := range map[string]func(*boxSend){
		"box":            func(s *boxSend) { s.Box = "b-2" },
		"agent":          func(s *boxSend) { s.Agent = "other" },
		"kind":           func(s *boxSend) { s.Kind = "interrupt" },
		"run":            func(s *boxSend) { s.Run = "d" },
		"turn":           func(s *boxSend) { s.Turn = "t" },
		"text":           func(s *boxSend) { s.Text = "y" },
		"moved boundary": func(s *boxSend) { s.Agent, s.Kind = "a", "btext" },
		"blocks":         func(s *boxSend) { s.Blocks = []promptBlock{{Kind: "image", Data: []byte("1")}} },
		"other blocks":   func(s *boxSend) { s.Blocks = []promptBlock{{Kind: "image", Data: []byte("2")}} },
		"answer":         func(s *boxSend) { s.Kind = "ask" },
		"question":       func(s *boxSend) { s.Kind, s.Question = "ask", "q" },
		"picks":          func(s *boxSend) { s.Kind, s.Answers = "ask", []agentwire.Answer{{Picks: []int{1}}} },
		"approval":       func(s *boxSend) { s.Kind, s.Approve = "ask", true },
		"other picks":    func(s *boxSend) { s.Kind, s.Answers = "ask", []agentwire.Answer{{Picks: []int{2}}} },
	} {
		changed := s
		change(&changed)
		if with, ok := seen[string(changed.digest())]; ok {
			t.Errorf("%s: the same digest as %s", name, with)
		}
		seen[string(changed.digest())] = name
	}
	later := s
	later.HeldMS, later.Device, later.RID = 5, "e", "other"
	if string(later.digest()) != string(s.digest()) {
		t.Error("the age, device or rid changed the digest")
	}
	// An answer that a hub saved before plans could be approved is the same message.
	s.Kind, s.Question, s.Answers, s.Text = "ask", "q-c-1", []agentwire.Answer{{Picks: []int{1}, Text: "x"}}, ""
	if got := fmt.Sprintf("%x", s.digest()); got != "d4ba4aa98df547aa6013436f3963a9f35c7a753095f0a543a462625ff9cf1586" {
		t.Error("an answer has another digest:", got)
	}
}

func TestBoxSendSaved(t *testing.T) {
	f := newFixture(t)
	s := boxSend{Device: "device", RID: rid, Box: "b-1", Agent: "one", Kind: "text", Run: "j", Text: "hello"}
	f.exec(t, `INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,reason,accepted_at,at,version)
		VALUES('device',?,?,'b-1','one','message','run_changed',1,2,3)`, rid, s.digest())
	saved := func(s boxSend) (out sendRecord, found bool, failed error) {
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
			out, found, failed = savedSend(t.Context(), c, s)
			return nil
		}))
		return
	}
	retry := s
	retry.HeldMS = 1000
	if out, found, err := saved(retry); err != nil || !found || out != (sendRecord{Version: 3, At: 2, Reason: "run_changed"}) {
		t.Fatalf("retry: %+v %v %v", out, found, err)
	}
	changed := s
	changed.Text = "other"
	if out, found, err := saved(changed); err != sendError("rid_conflict") || found || out != (sendRecord{}) {
		t.Fatalf("changed: %+v %v %v", out, found, err)
	}
	other := changed
	other.Device = "second"
	if _, found, err := saved(other); err != nil || found {
		t.Fatalf("another device: %v %v", found, err)
	}
}

// Each state of a run, and which refusal comes first when several apply.
func TestBoxSendTarget(t *testing.T) {
	const gone, changed, suspended = "agent_gone", "run_changed", "agent_suspended"
	const unavailable, starting = sendError("box_unavailable"), sendError("agent_starting")
	const fault = `INSERT INTO box_stream_ranges SELECT box,instance,process,'stdout','fault',0,NULL,'reset','' FROM box_processes`
	for _, tc := range []struct {
		name, edit, reason string
		err                error
		closed, otherRun   bool
	}{
		{name: "initializing"},
		{name: "ready", edit: "UPDATE box_processes SET startup='ready'"},
		{name: "starting", edit: "UPDATE box_drivers SET disposition='starting'", err: starting},
		{name: "ended", edit: "UPDATE box_drivers SET disposition='ended'", reason: gone},
		{name: "unconfirmed", edit: "UPDATE box_drivers SET disposition='unknown'", reason: gone},
		{name: "start failed", edit: "UPDATE box_processes SET startup='failed'", reason: gone},
		{name: "closing", edit: "UPDATE box_processes SET input_state='closing'", reason: gone},
		{name: "exited", edit: "UPDATE box_processes SET exit_code=1", reason: gone},
		{name: "exit unknown", edit: "UPDATE box_processes SET exit_unknown=1", reason: gone},
		{name: "forgotten", edit: "UPDATE box_processes SET forget_state='pending'", reason: gone},
		{name: "suspended", edit: fault, reason: suspended},
		{name: "recovering", closed: true, err: unavailable},
		{name: "box stopping", edit: "UPDATE boxes SET phase='stopping'", err: unavailable},
		{name: "retired instance", edit: "UPDATE box_instances SET retired_at=1,retired_reason='x'", err: unavailable},
		{name: "old run", otherRun: true, reason: changed},
		{name: "old run, ended", otherRun: true, edit: "UPDATE box_drivers SET disposition='ended'", reason: gone},
		{name: "old run, recovering", otherRun: true, closed: true, reason: changed},
		{name: "old run, suspended", otherRun: true, edit: fault, reason: changed},
		{name: "suspended, recovering", edit: fault, closed: true, err: unavailable},
		{name: "starting, recovering", edit: "UPDATE box_drivers SET disposition='starting'", closed: true, err: unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			b, k := f.claudeAgent(t)
			s := prompt(b, k)
			if tc.otherRun {
				s.Run = "j-earlier"
			}
			if tc.edit != "" {
				f.exec(t, "PRAGMA foreign_keys=OFF")
				f.exec(t, tc.edit)
			}
			got, reason, err := f.target(t, s, !tc.closed)
			if reason != tc.reason || !errors.Is(err, tc.err) {
				t.Fatalf("reason %q, error %v", reason, err)
			}
			if tc.reason == "" && tc.err == nil && got != k {
				t.Fatalf("run %+v, want %+v", got, k)
			}
		})
	}
	// A start with no answer has no process yet.
	f := newFixture(t)
	b := f.live(t, "i")
	pending := f.save(t, b, agentIntent("start", "one", ""), 1)
	if _, reason, err := f.target(t, prompt(b, child{startKey: pending.startKey}), true); reason != "" || err != starting {
		t.Fatalf("pending start: reason %q, error %v", reason, err)
	}
	// Only Claude Code takes prompts in a box.
	check(t, f.settleStart(t.Context(), pending.startKey, "started", 3))
	if _, reason, err := f.target(t, prompt(b, child{startKey: pending.startKey}), true); reason != "not_supported" || err != nil {
		t.Fatalf("Codex: reason %q, error %v", reason, err)
	}
	f = newFixture(t)
	b, k := f.claudeAgent(t)
	for _, change := range []func(*boxSend){
		func(s *boxSend) { s.Agent = "two" },
		func(s *boxSend) { s.Box = "b-none" },
	} {
		s := prompt(b, k)
		change(&s)
		if _, reason, err := f.target(t, s, false); reason != gone || err != nil {
			t.Fatalf("%+v: reason %q, error %v", s, reason, err)
		}
	}
}

var limits = sendLimits{Text: 16 << 10, PerAgent: 8}

func (f *fixture) paired(t *testing.T, device string) {
	t.Helper()
	f.exec(t, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES(?,'d',x'00',?,1,1)`, device, device)
}

func testRID(n int) string { return fmt.Sprintf("b%064x", n) }

func (f *fixture) admitted(t *testing.T, s boxSend) sendRecord {
	t.Helper()
	out, err := f.admit(t.Context(), s, true, limits)
	check(t, err)
	if out.Version == 0 || out.At == 0 || (out.HubID == 0) == (out.Reason == "") {
		t.Fatalf("record %+v", out)
	}
	return out
}

// Records, requests and the two counters.
func (f *fixture) sendState(t *testing.T) (state string) {
	t.Helper()
	check(t, f.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_sends)||' records, '||(SELECT count(*) FROM box_requests)||
		' requests, version '||(SELECT v FROM meta WHERE k='send_version')||', request '||
		coalesce((SELECT max(last_request_id) FROM boxes),0)`).Scan(&state))
	return state
}

func TestBoxSendHeld(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	f.paired(t, "second")
	b, k := f.claudeAgent(t)
	s := prompt(b, k)
	out := f.admitted(t, s)
	// The link passes the loader's checks, also after a restart.
	f.reopen(t)
	q := request{Source: "device", Key: "send/" + rid, Kind: "message"}
	w, err := loadInput(ctx, f.db.DB, k, q)
	check(t, err)
	line, err := claudeLine(claude.PromptLine(claude.LineID(b.ID, q.Source, q.Key), []claude.Block{{Text: "hello"}}))
	check(t, err)
	if w.State != "held" || w.HubID != out.HubID || !bytes.Equal(w.Body, line.Body) || w.LineID != line.LineID ||
		!bytes.Equal(w.digest, promptDigest([]promptBlock{{Kind: "text", Data: []byte("hello")}})) {
		t.Fatalf("hold %+v", w)
	}
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	heads, err := f.holdHeads(ctx, f.want(t, b.ID, "running", 1, 1, "i"))
	check(t, err)
	if len(heads) != 1 || heads[0].HubID != out.HubID {
		t.Fatalf("heads %+v", heads)
	}
	// The same message gets the saved record, also once the run has ended.
	before := f.sendState(t)
	retry := s
	retry.HeldMS = sendMaxHeld + 1
	kept := out
	kept.Again = true
	if again := f.admitted(t, retry); again != kept {
		t.Fatalf("retry %+v, want %+v", again, out)
	}
	check(t, f.ended(ctx, f.want(t, b.ID, "running", 1, 1, "i"), "lost", false))
	f.reopen(t)
	before = f.sendState(t)
	again, err := f.admit(ctx, retry, false, limits)
	check(t, err)
	if again.Reason != "agent_gone" || again.HubID != out.HubID || again.Version <= out.Version {
		t.Fatalf("retry after the run: %+v", again)
	}
	changed := s
	changed.Text = "other"
	if _, err := f.admit(ctx, changed, true, limits); err != sendError("rid_conflict") {
		t.Fatal(err)
	}
	if after := f.sendState(t); after != before {
		t.Fatalf("retries wrote: %s, was %s", after, before)
	}
	if old, err := f.oldHolds(ctx, b.ID); err != nil || len(old) != 0 {
		t.Fatalf("old holds %+v %v", old, err)
	}
	other := s
	other.Device = "second"
	if second := f.admitted(t, other); second.Reason != "agent_gone" || second.Version <= again.Version {
		t.Fatalf("another device: %+v", second)
	}
}

// A message can be taken back by its device while it waits, once for all. The next one
// takes its place.
func TestBoxSendCancel(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	f.paired(t, "second")
	b, k := f.claudeAgent(t)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	m := &Manager{store: f.db, wakes: map[string]chan struct{}{b.ID: make(chan struct{}, 1)}}
	first, next := prompt(b, k), prompt(b, k)
	next.RID = testRID(1)
	was := f.admitted(t, first)
	f.admitted(t, next)
	for _, no := range [][2]string{{"second", rid}, {"device", testRID(9)}} {
		if _, err := m.Cancel(ctx, no[0], no[1]); err != ErrNoSend {
			t.Fatal(no, err)
		}
	}
	if len(m.wakes[b.ID]) != 0 {
		t.Fatal("woken for nothing")
	}
	got, err := m.Cancel(ctx, "device", rid)
	check(t, err)
	if got.State != "done" || got.Outcome != "cancelled" || got.Reason != "" || got.Version <= was.Version || len(m.wakes[b.ID]) != 1 {
		t.Fatalf("%+v", got)
	}
	f.reopen(t)
	m.store = f.db
	if again, err := m.Cancel(ctx, "device", rid); err != nil || again.Version != got.Version {
		t.Fatalf("%+v %v", again, err)
	}
	if again, err := f.admit(ctx, first, true, limits); err != nil || !again.Again || again.Reason != "cancelled" { // posted once more
		t.Fatalf("%+v %v", again, err)
	}
	heads, err := f.holdHeads(ctx, f.want(t, b.ID, "running", 1, 1, "i"))
	check(t, err)
	if len(heads) != 1 || heads[0].Key != "send/"+next.RID {
		t.Fatalf("%+v", heads)
	}
	_, sent, err := f.promote(ctx, heads[0], &gate{eligible: allowPrompt})
	if err != nil || !sent {
		t.Fatal(sent, err)
	}
	if _, err := m.Cancel(ctx, "device", next.RID); err != ErrTooLate {
		t.Fatal(err)
	}
	var state string
	check(t, f.db.DB.QueryRow("SELECT state FROM box_requests WHERE hub_id=?", heads[0].HubID).Scan(&state))
	if state != "dispatched" {
		t.Fatal(state)
	}
}

func TestBoxSendRefused(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	big := strings.Repeat("x", limits.Text+1)
	images := []promptBlock{{Kind: "image", MediaType: "image/png", Data: []byte("p")}}
	var last int64
	for n, tc := range []struct {
		reason string
		change func(*boxSend)
	}{
		{"held_too_long", func(s *boxSend) { s.HeldMS = sendMaxHeld + 1 }},
		{"too_large", func(s *boxSend) { s.Text = big }},
		{"not_supported", func(s *boxSend) { s.Blocks = images }},
		{"agent_gone", func(s *boxSend) { s.Agent = "nobody" }},
		{"agent_gone", func(s *boxSend) { s.Box = "b-none" }},
		{"run_changed", func(s *boxSend) { s.Run = "j-earlier" }},
		// The message's age and size come before the target, its blocks after.
		{"held_too_long", func(s *boxSend) { s.HeldMS, s.Text, s.Agent = sendMaxHeld+1, big, "nobody" }},
		{"too_large", func(s *boxSend) { s.Text, s.Run = big, "j-earlier" }},
		{"run_changed", func(s *boxSend) { s.Blocks, s.Run = images, "j-earlier" }},
	} {
		s := prompt(b, k)
		s.RID = testRID(n)
		tc.change(&s)
		out := f.admitted(t, s)
		if out.Reason != tc.reason || out.HubID != 0 || out.Version <= last {
			t.Errorf("%d: %+v, want %s", n, out, tc.reason)
		}
		last = out.Version
		out.Again = true
		if again, err := f.admit(ctx, s, false, limits); err != nil || again != out {
			t.Errorf("%d: retry %+v %v", n, again, err)
		}
	}
	if got := f.sendState(t); !strings.HasPrefix(got, "9 records, 0 requests,") {
		t.Fatal(got)
	}
	s := prompt(b, k)
	s.RID, s.Text = testRID(100), big[1:]
	s.HeldMS = sendMaxHeld
	if out := f.admitted(t, s); out.Reason != "" {
		t.Fatalf("at both limits: %+v", out)
	}
}

// "Not now" and errors leave nothing behind, so the rid can be admitted later.
func TestBoxSendNotSaved(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	f.paired(t, "revoked")
	b, k := f.claudeAgent(t)
	s := prompt(b, k)
	s.RID = testRID(1)
	f.admitted(t, s)
	f.exec(t, "UPDATE devices SET revoked_at=1 WHERE id='revoked'")
	before := f.sendState(t)
	for name, tc := range map[string]struct {
		change func(*boxSend)
		closed bool
		want   error
	}{
		"recovering":          {func(*boxSend) {}, true, sendError("box_unavailable")},
		"recovering, expired": {func(s *boxSend) { s.HeldMS = sendMaxHeld + 1 }, true, sendError("box_unavailable")},
		"interrupt":           {func(s *boxSend) { s.Kind, s.Turn, s.Text = "interrupt", "t", "" }, false, sendError("bad_request")},
		"malformed":           {func(s *boxSend) { s.Text = "" }, false, sendError("bad_request")},
		"revoked":             {func(s *boxSend) { s.Device = "revoked" }, false, errRevoked},
		"unknown device":      {func(s *boxSend) { s.Device = "nobody" }, false, errRevoked},
		"revoked retry":       {func(s *boxSend) { s.Device, s.RID = "revoked", testRID(1) }, false, errRevoked},
	} {
		s := prompt(b, k)
		tc.change(&s)
		if out, err := f.admit(ctx, s, !tc.closed, limits); !errors.Is(err, tc.want) || out != (sendRecord{}) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
	if after := f.sendState(t); after != before {
		t.Fatalf("saved something: %s, was %s", after, before)
	}
	if out := f.admitted(t, prompt(b, k)); out.Reason != "" {
		t.Fatalf("after recovery: %+v", out)
	}
}

func TestBoxSendLimit(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	send := func(n int) boxSend {
		s := prompt(b, k)
		s.RID = testRID(n)
		return s
	}
	full := func(when string) {
		t.Helper()
		s := send(99)
		s.HeldMS = sendMaxHeld + 1 // the limit is looked at first
		if _, err := f.admit(ctx, s, true, limits); err != sendError("queue_full") {
			t.Fatalf("%s: %v", when, err)
		}
	}
	f.hold(t, k, "the hub's own", firstLine) // not counted
	for n := range 8 {
		f.admitted(t, send(n))
	}
	full("eight held")
	// One being written is still open.
	heads, err := f.holdHeads(ctx, f.want(t, b.ID, "running", 1, 1, "i"))
	check(t, err)
	own, _, err := f.dispatchHeld(ctx, heads[0])
	check(t, err)
	check(t, f.settleInput(ctx, own, client.Written))
	heads, err = f.holdHeads(ctx, f.want(t, b.ID, "running", 1, 1, "i"))
	check(t, err)
	w, written, err := f.dispatchHeld(ctx, heads[0])
	check(t, err)
	if !written {
		t.Fatalf("not dispatched: %+v", w)
	}
	full("seven held and one being written")
	check(t, f.settleInput(ctx, w, client.Written))
	full("seven held and one that the agent may not have")
	p := f.point(t, k)
	check(t, f.observe(ctx, k, p, prefix{[]byte("x"), []event{{End: p.Stdout + 1, Kind: "receipt", Correlation: w.LineID, Version: 1,
		Payload: []byte(`{"state":"queued"}`)}}}, prefix{}, p.decoder))
	f.admitted(t, send(8))
	full("eight held again")
	old, err := loadInput(ctx, f.db.DB, k, request{Source: "device", Key: "send/" + testRID(1), Kind: "message"})
	check(t, err)
	check(t, f.discardHeld(ctx, old, "cancelled"))
	f.admitted(t, send(9))
	// A message refused for good needs no room.
	gone := send(10)
	gone.Run = "j-earlier"
	if out := f.admitted(t, gone); out.Reason != "run_changed" {
		t.Fatal(out)
	}
}

func TestBoxSendAtOnce(t *testing.T) {
	for _, same := range []bool{true, false} {
		f := newFixture(t)
		f.paired(t, "device")
		b, k := f.claudeAgent(t)
		type result struct {
			sendRecord
			error
		}
		results := make(chan result)
		for n := range 8 {
			s := prompt(b, k)
			if !same {
				s.Text = fmt.Sprint(n)
			}
			go func() {
				out, err := f.admit(context.Background(), s, true, limits)
				results <- result{out, err}
			}()
		}
		saved, first, conflicts := map[sendRecord]int{}, 0, 0
		for range 8 {
			switch r := <-results; r.error {
			case nil:
				if !r.Again {
					first++
				}
				r.Again = false
				saved[r.sendRecord]++
			case sendError("rid_conflict"):
				conflicts++
			default:
				t.Fatal(r.error)
			}
		}
		if len(saved) != 1 || first != 1 || same && conflicts != 0 || !same && conflicts != 7 {
			t.Fatalf("same=%t: %v, %d conflicts", same, saved, conflicts)
		}
		if got := f.sendState(t); !strings.HasPrefix(got, "1 records, 1 requests,") {
			t.Fatal(got)
		}
	}
}

// The run ends right before or right after a message is saved, never between
// the look at the run and the save. The admission and the end both wait for the
// store's one connection, and the next one to get it is picked at random, so the
// rounds take both orders.
func TestBoxSendOneTransaction(t *testing.T) {
	for range 30 {
		f, ctx := newFixture(t), t.Context()
		f.paired(t, "device")
		b, k := f.claudeAgent(t)
		result, ended := make(chan sendRecord, 1), make(chan int, 1)
		waits := func(n int64) {
			for f.db.DB.Stats().WaitCount < n {
				runtime.Gosched()
			}
		}
		check(t, f.db.Tx(ctx, func(*sql.Conn) error {
			n := f.db.DB.Stats().WaitCount
			go func() {
				out, err := f.admit(context.Background(), prompt(b, k), true, limits)
				if err != nil {
					t.Error(err)
				}
				result <- out
			}()
			waits(n + 1)
			go func() {
				saved := 0
				err := f.db.Tx(context.Background(), func(c *sql.Conn) error {
					if err := c.QueryRowContext(ctx, "SELECT count(*) FROM box_sends").Scan(&saved); err != nil {
						return err
					}
					_, err := c.ExecContext(ctx, "UPDATE box_drivers SET disposition='ended'")
					return err
				})
				if err != nil {
					t.Error(err)
				}
				ended <- saved
			}()
			waits(n + 2)
			return nil
		}))
		out, saved := <-result, <-ended
		if (saved == 1) != (out.Reason == "") {
			t.Fatalf("the run ended with %d messages saved, and then %+v was", saved, out)
		}
	}
}

// A failed write at any step rolls all of it back.
func TestBoxSendFailedWrite(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	before := f.sendState(t)
	for _, step := range []string{"UPDATE ON main.meta", "UPDATE ON main.boxes", "INSERT ON main.box_requests", "INSERT ON main.box_sends"} {
		f.exec(t, "CREATE TEMP TRIGGER stop BEFORE "+step+" BEGIN SELECT RAISE(ABORT,'stop'); END")
		if out, err := f.admit(ctx, prompt(b, k), true, limits); err == nil || out != (sendRecord{}) {
			t.Fatalf("%s: %+v %v", step, out, err)
		}
		f.exec(t, "DROP TRIGGER stop")
		if after := f.sendState(t); after != before {
			t.Fatalf("%s left %s, was %s", step, after, before)
		}
	}
	out := f.admitted(t, prompt(b, k))
	// The discard and its reason are saved together.
	w, err := loadInput(ctx, f.db.DB, k, request{Source: "device", Key: "send/" + rid, Kind: "message"})
	check(t, err)
	held := f.sendState(t)
	for _, step := range []string{"UPDATE ON main.meta", "UPDATE ON main.box_sends"} {
		f.exec(t, "CREATE TEMP TRIGGER stop BEFORE "+step+" BEGIN SELECT RAISE(ABORT,'stop'); END")
		if err := f.discardHeld(ctx, w, "cancelled"); err == nil {
			t.Fatal(step, " didn't fail")
		}
		f.exec(t, "DROP TRIGGER stop")
	}
	if err := f.discardHeld(ctx, w, ""); err == nil {
		t.Fatal("discarded without a reason")
	}
	if got, err := loadInput(ctx, f.db.DB, k, w.request); err != nil || got.State != "held" || f.sendState(t) != held {
		t.Fatalf("part of a discard was saved: %+v %v", got, err)
	}
	check(t, f.discardHeld(ctx, w, "cancelled"))
	f.reopen(t)
	got, err := loadInput(ctx, f.db.DB, k, w.request)
	check(t, err)
	again, err := f.admit(ctx, prompt(b, k), true, limits)
	check(t, err)
	if got.State != "discarded" || again.Reason != "cancelled" || again.HubID != out.HubID || again.Version <= out.Version {
		t.Fatalf("discarded: %+v, record %+v", got, again)
	}
}

// The hub from before boxes uses the terminal tables and the same version
// counter, and leaves box records alone.
func TestBoxSendOlderProgram(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	out := f.admitted(t, prompt(b, k))
	check(t, f.db.Close())
	old, err := store.Open(f.dir)
	check(t, err)
	var version int64
	check(t, old.Tx(ctx, func(c *sql.Conn) (err error) {
		version, err = store.Version(ctx, c)
		return err
	}))
	check(t, old.Close())
	f.db = nil
	f.reopen(t)
	out.Again = true
	if again := f.admitted(t, prompt(b, k)); again != out {
		t.Fatalf("%+v, want %+v", again, out)
	}
	s := prompt(b, k)
	s.RID = testRID(1)
	if next := f.admitted(t, s); version <= out.Version || next.Version <= version {
		t.Fatalf("versions %d, %d, %d", out.Version, version, next.Version)
	}
}

// A box takes messages only through a router that has recovered. A lasting
// refusal needs none.
func TestBoxSendManager(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	r := &router{ctx: ctx, recovering: make(chan struct{}), active: map[chan struct{}]struct{}{}}
	m := &Manager{store: f.db}
	for _, routers := range []map[string]*router{nil, {b.ID: r}} {
		m.routers = routers
		if _, err := m.send(ctx, prompt(b, k), limits); err != sendError("box_unavailable") {
			t.Fatal(err)
		}
		gone := prompt(b, k)
		gone.RID, gone.Agent = testRID(len(routers)+1), "nobody"
		if out, err := m.send(ctx, gone, limits); err != nil || out.Reason != "agent_gone" {
			t.Fatal(out, err)
		}
	}
	r.recovering = nil
	if out, err := m.send(ctx, prompt(b, k), limits); err != nil || out.HubID == 0 {
		t.Fatal(out, err)
	}
	if len(r.active) != 0 {
		t.Fatal("call left registered")
	}
}
