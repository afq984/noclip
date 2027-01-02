package boxes

import (
	"database/sql"
	"strings"
	"testing"
)

func TestRegisterResultCancellationRequiresInterrupt(t *testing.T) {
	h := agyCodec()
	h.interrupt = nil
	defer func() {
		if recover() == nil {
			t.Fatal("accepted cancellation by result without an interrupt")
		}
	}()
	register(h)
}

func TestRegistrySQL(t *testing.T) {
	p, w := openAgy(t)
	db := p.db.DB
	t.Cleanup(func() { register(claudeCodec(), codexCodec(), agyCodec()) })
	h := agyCodec()
	h.harness.Kind = "synthetic"
	h.line = "test'/1"
	h.onPromptResult = nil
	h.beforeDispatch = nil
	h.dropsEmptySession = true
	h.receipt, h.endedTurns = codexReceipt, endedTurns
	register(claudeCodec(), codexCodec(), agyCodec(), h,
		codec{harness: Harness{Kind: "a"}, line: "a/1"},
		codec{harness: Harness{Kind: "b"}, line: "b/1"})
	for _, tc := range []struct {
		match      func(codec) bool
		want, line string
		found      bool
	}{
		{func(c codec) bool { return len(c.harness.Kind) == 1 }, "IN ('a/1','b/1')", "b/1", true},
		{func(c codec) bool { return c.line == h.line }, "IN ('test''/1')", h.line, true},
		{func(codec) bool { return false }, "IN ()", h.line, false},
	} {
		clause := sqlLines(tc.match)
		if clause != tc.want {
			t.Errorf("got %s, want %s", clause, tc.want)
		}
		var found bool
		check(t, db.QueryRow("SELECT ? "+clause, tc.line).Scan(&found))
		if found != tc.found {
			t.Errorf("%q %s = %v", tc.line, clause, found)
		}
	}
	for name, query := range map[string]string{"cancelled": cancelled, "sendStates": sendStates, "openSends": openSends} {
		if !strings.Contains(query, "'test''/1'") {
			t.Errorf("%s missing synthetic line", name)
		}
	}
	if !strings.Contains(turnOpened, "'synthetic'") {
		t.Error("turnOpened missing synthetic receipt")
	}
	var kept bool
	check(t, db.QueryRow("SELECT "+keptThread+" FROM (SELECT ? AS harness,0 AS completions,NULL AS resume_turn)d,(SELECT 'create' AS operation)s", h.harness.Kind).Scan(&kept))
	if kept {
		t.Error("kept empty session")
	}

	// A matched result must leave the existing question alone without a result hook.
	p.exec(t, "INSERT INTO agy_questions(box,job,call,since) VALUES(?,?,?,0)", p.k.Box, p.k.Job, "old")
	batch := &decodedBatch{}
	batch.in.Harness = h.harness.Kind
	e := event{Kind: "result", Turn: w.LineID, Correlation: w.LineID, End: 1, Version: 1, Payload: []byte(`{"stopReason":"cancelled","question":"new"}`)}
	ctx := t.Context()
	check(t, p.db.Tx(ctx, func(c *sql.Conn) error { return recordPrefix(ctx, c, p.k, "stdout", 0, 1, 1, []event{e}, false, batch) }))
	if count(t, p.db, "box_events WHERE kind='result' AND decision='applied' AND matched_hub_id IS NOT NULL") != 1 {
		t.Fatal("result was not applied")
	}
	if count(t, p.db, "agy_questions WHERE call='old'") != 1 {
		t.Fatal("unrelated question changed")
	}
	var stopped bool
	check(t, db.QueryRow("SELECT "+cancelled+` FROM (SELECT 'interrupt' AS kind, ? AS line_version,? AS turn) r,
        (SELECT 'written' AS outcome,? AS box, ? AS instance,? AS process) i`, h.line, w.LineID, p.k.Box, p.k.Instance, p.k.Process).Scan(&stopped))
	if !stopped {
		t.Error("missed cancellation by result")
	}
}

func TestSQLSnapshotPlans(t *testing.T) {
	p := newOutputPeer(t)
	for name, q := range map[string]string{"readAgent": readAgentSQL(), "openSends": openSends} {
		plan := queryPlan(t, p.db.DB, q)
		t.Log(name, strings.Join(plan, "\n"))
		if len(plan) < 5 {
			t.Fatal(name, plan)
		}
		for _, step := range plan {
			// The outer SELECT in openSends adds a single constant row.
			if step == "SCAN CONSTANT ROW" {
				continue
			}
			if !strings.HasPrefix(step, "SEARCH ") || !strings.Contains(step, "=?") {
				t.Errorf("%s: %s", name, step)
			}
		}
	}
}
