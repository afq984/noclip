package boxes

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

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
