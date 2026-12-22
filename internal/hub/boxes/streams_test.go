package boxes

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
)

func (f *fixture) decisions(t *testing.T, k child, want string) {
	t.Helper()
	var got string
	check(t, f.db.DB.QueryRow(`SELECT group_concat(decision||coalesce(matched_hub_id,0) ORDER BY stream DESC,end_offset,ordinal)
		FROM box_events WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process).Scan(&got))
	if got != want {
		t.Fatalf("decisions %q, want %q", got, want)
	}
}

func TestEventMatches(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, z := f.live(t, "i"), f.live(t, "i")
	k, other := f.claude(t, b, "one", 1), f.claude(t, b, "two", 2)
	foreign := f.claude(t, z, "one", 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	// A held line and a reply in another box are both ineligible.
	h := f.hold(t, k, "hold", firstLine)
	w, _, err := f.dispatchHeld(ctx, f.hold(t, foreign, "hold", firstLine))
	check(t, err)
	check(t, f.settleInput(ctx, w, client.Written))
	p := prefix{[]byte("x"), []event{{Kind: "receipt", Version: 1, End: 1, Correlation: firstLine}}}
	check(t, f.observe(ctx, k, checkpoint{}, p, prefix{}, decoder{}))
	w, _, err = f.dispatchHeld(ctx, h)
	check(t, err)
	check(t, f.settleInput(ctx, w, client.Written))
	f.reopen(t)
	check(t, f.observe(ctx, k, checkpoint{}, p, prefix{}, decoder{}))
	f.decisions(t, k, "recorded0")
	// Both foreign keys still hold if a request and input belong to
	// different children. Neither child may claim this receipt.
	f.exec(t, "UPDATE box_inputs SET process=2 WHERE box=?", b.ID)
	f.control(t, k, "receipt", firstLine)
	f.control(t, other, "receipt", firstLine)
	f.decisions(t, k, "recorded0,recorded0")
	f.decisions(t, other, "recorded0")
	f.exec(t, "UPDATE box_inputs SET process=1 WHERE box=?", b.ID)
	f.control(t, k, "control_ok", firstLine)
	f.control(t, k, "receipt", firstLine)
	out := prefix{[]byte("x"), []event{
		{Kind: "listed", Turn: "t", End: 5, Correlation: firstLine, Version: 1},
		{Kind: "listed", Turn: "t", End: 5, Correlation: secondLine, Version: 1},
	}}
	old := f.point(t, k)
	check(t, f.observe(ctx, k, old, out, p, decoder{}))
	f.reopen(t)
	f.decisions(t, k, "recorded0,recorded0,recorded0,applied1,applied1,recorded0,recorded0")
	// No matching or decision writes on replay.
	f.exec(t, "CREATE TRIGGER immutable BEFORE UPDATE ON box_events BEGIN SELECT RAISE(ABORT,'rewritten'); END")
	check(t, f.observe(ctx, k, old, out, p, decoder{}))
}

func TestStreamSuspension(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	held := f.hold(t, k, "hold", firstLine)
	end := int64(3)
	fault := streamRange{Stream: "stdout", Start: 1, End: &end, Code: "session_change", Reason: "another session"}
	out := prefix{[]byte("xyz"), []event{
		{Kind: "turn", Turn: "t", End: 1, Version: 1},
		{Kind: "result", Turn: "t", End: 3, Version: 1},
		{Kind: "session", Correlation: "wrong", End: 3, Version: 1},
	}}
	next := decoder{1, []byte("open t")}
	save := func() error { return f.observe(ctx, k, checkpoint{}, out, prefix{}, next, fault) }
	for _, op := range []string{"INSERT ON box_stream_ranges", "INSERT ON box_events", "UPDATE ON box_processes"} {
		f.exec(t, "CREATE TRIGGER interrupt BEFORE "+op+" BEGIN SELECT RAISE(IGNORE); END")
		refused(t, op, save())
		f.exec(t, "DROP TRIGGER interrupt")
		f.progress(t, k, checkpoint{}, 0)
		var n int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges").Scan(&n))
		if n != 0 {
			t.Fatal("fault leaked")
		}
	}
	check(t, save())
	f.reopen(t)
	f.progress(t, k, checkpoint{Stdout: 3, decoder: next}, 3)
	f.decisions(t, k, "applied0,refused0,refused0")
	check(t, f.observe(ctx, k, checkpoint{}, out, prefix{}, next))
	f.event(t, k, "result", "t", "")
	// Continue a safe stream without changing the suspended turn.
	p := f.point(t, k)
	check(t, f.observe(ctx, k, p, prefix{}, prefix{Bytes: []byte("diagnostic")}, p.decoder))
	f.progress(t, k, checkpoint{4, 10, next}, 4)
	d, err := f.loadDriver(ctx, b.ID, "one")
	check(t, err)
	if d.Turn != "t" || d.Session != "one" {
		t.Fatalf("suspended driver %+v", d)
	}
	f.decisions(t, k, "applied0,refused0,refused0,refused0")
	_, _, err = f.saveLine(ctx, k, request{Source: "device", Key: "stop", Kind: "stop"}, nil, func() (inputLine, error) { return encoded(secondLine) })
	refused(t, "final interrupt after fault", err)
	check(t, f.discardHeld(ctx, held, "cancelled"))
	_, send, err := f.saveLine(ctx, k, request{Source: "device", Key: "stop", Kind: "stop"}, nil, nil)
	check(t, err)
	if send {
		t.Fatal("local stop sent a line")
	}
	f.status(t, k, "ready/closing")
}

func TestZeroProgressFault(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, z := f.live(t, "i"), f.live(t, "i")
	k, other := f.claude(t, b, "one", 1), f.claude(t, b, "two", 2)
	foreign := f.claude(t, z, "one", 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	h := f.hold(t, k, "held", firstLine)
	observe := func(k child, span streamRange) error {
		return f.observe(ctx, k, checkpoint{}, prefix{}, prefix{}, decoder{}, span)
	}
	gap := streamRange{Stream: "stderr", Code: "gap", Reason: "missing"}
	wrong := k
	wrong.Job = other.Job
	refused(t, "stale fault", observe(wrong, gap))
	refused(t, "changed state without progress", f.observe(ctx, k, checkpoint{}, prefix{}, prefix{}, decoder{1, []byte("state")}, gap))
	check(t, observe(k, gap))
	check(t, observe(k, streamRange{Stream: "stderr", Code: "later"}))
	f.reopen(t)
	f.progress(t, k, checkpoint{}, 0)
	_, _, err := f.dispatchHeld(ctx, h)
	refused(t, "held dispatch after fault", err)
	_, _, err = f.saveLine(ctx, k, message("after"), blocks(), func() (inputLine, error) { return encoded(secondLine) })
	refused(t, "new hold after fault", err)
	f.hold(t, other, "other", firstLine)
	f.hold(t, foreign, "other", firstLine)
	end := int64(7)
	check(t, observe(k, streamRange{Stream: "stdout", Code: "oversize", End: &end}))
	check(t, f.db.Tx(ctx, func(c *sql.Conn) error {
		return saveRange(ctx, c, k, "loss", streamRange{Stream: "stderr", Code: "discard", End: &end})
	}))
	f.reopen(t)
	var got string
	check(t, f.db.DB.QueryRow(`SELECT group_concat(stream||'-'||kind||'-'||code||'-'||reason||'-'||coalesce(end_offset,-1)
		ORDER BY stream,kind) FROM box_stream_ranges`).Scan(&got))
	if got != "stderr-fault-gap-missing--1,stderr-loss-discard--7,stdout-fault-oversize--7" {
		t.Fatalf("stream ranges %q", got)
	}
}

func TestFaultBoundary(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	k := f.claude(t, f.live(t, "i"), "one", 1)
	f.event(t, k, "turn", "t", "")
	old := f.point(t, k)
	end, early := int64(3), int64(2)
	for _, tc := range []struct {
		name     string
		start    int64
		end      *int64
		eventEnd int64
	}{
		{"before checkpoint", 0, &end, 3},
		{"beyond prefix", 4, nil, 3},
		{"later frame", 1, &early, 3},
		{"unknown frame", 1, nil, 3},
		{"crossed frame", 1, &end, 2},
	} {
		out := prefix{[]byte("xx"), []event{{Kind: "fault", End: tc.eventEnd, Version: 1}}}
		span := streamRange{Stream: "stdout", Code: "bad", Start: tc.start, End: tc.end}
		refused(t, tc.name, f.observe(ctx, k, old, out, prefix{}, decoder{}, span))
	}
	f.progress(t, k, old, 1)
}

func TestStreamConstraints(t *testing.T) {
	f := newFixture(t)
	b, z := f.live(t, "i"), f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	f.hold(t, f.claude(t, z, "one", 1), "hold", firstLine)
	f.event(t, k, "turn", "t", "")
	f.exec(t, `INSERT INTO box_stream_ranges VALUES(?,'i',1,'stdout','fault',1,1,?,?)`, b.ID, strings.Repeat("x", 64), strings.Repeat("字", 1365)+"a")
	f.exec(t, "UPDATE box_processes SET adapter_version=1,adapter_state=zeroblob(65536)")
	fail := func(query, reason string) {
		t.Helper()
		_, err := f.db.DB.Exec(query)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("%s: want %s, got %v", query, reason, err)
		}
	}
	for _, edit := range []string{"stream='bad'", "kind='bad'", "start_offset=-1", "end_offset=0", "code=''", "code=code||'x'", "reason=reason||'x'"} {
		fail("UPDATE box_stream_ranges SET "+edit, "CHECK")
	}
	fail("UPDATE box_stream_ranges SET process=2", "FOREIGN KEY")
	fail("INSERT INTO box_stream_ranges SELECT * FROM box_stream_ranges", "UNIQUE")
	fail("UPDATE box_events SET decision=NULL", "NOT NULL")
	fail("UPDATE box_events SET decision='unknown'", "CHECK")
	fail("UPDATE box_events SET matched_hub_id=1", "FOREIGN KEY")
	fail("UPDATE box_processes SET startup='bad'", "CHECK")
	fail("UPDATE box_processes SET adapter_state=zeroblob(65537)", "CHECK")
	fail("UPDATE box_processes SET adapter_state=x''", "CHECK")
	f.exec(t, "DELETE FROM box_processes WHERE box=?", b.ID)
	var count int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges").Scan(&count))
	if count != 0 {
		t.Fatal("orphaned ranges")
	}
}
