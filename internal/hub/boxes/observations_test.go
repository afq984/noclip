package boxes

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
)

func (f *fixture) point(t *testing.T, k child) checkpoint {
	t.Helper()
	got, err := position(t.Context(), f.db.DB, k)
	check(t, err)
	return got
}

func (f *fixture) progress(t *testing.T, k child, want checkpoint, events int) {
	t.Helper()
	got := f.point(t, k)
	var n int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE box=? AND instance=? AND process=?", k.Box, k.Instance, k.Process).Scan(&n))
	if !reflect.DeepEqual(got, want) || n != events {
		t.Fatalf("progress %+v and %d events, want %+v and %d", got, n, want, events)
	}
}

func (f *fixture) event(t *testing.T, k child, kind, turn, question string) {
	t.Helper()
	p := f.point(t, k)
	e := event{End: p.Stdout + 1, Kind: kind, Turn: turn, Question: question, Version: 1}
	check(t, f.observe(t.Context(), k, p, prefix{[]byte("x"), []event{e}}, prefix{}, p.decoder))
}

func (f *fixture) claimed(t *testing.T, w input, want bool) {
	t.Helper()
	var got bool
	check(t, f.db.DB.QueryRow("SELECT claimed FROM box_requests WHERE box=? AND source=? AND request_key=?", w.Box, w.Source, w.Key).Scan(&got))
	if got != want {
		t.Fatalf("claim %s = %v, want %v", w.Key, got, want)
	}
}

func TestQuestionClaims(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 1)
	f.event(t, k, "turn", "t", "")
	f.reject(t, "missing question", k, answer("a"), nil)
	f.event(t, k, "question", "t", "q")
	bad := answer("a")
	bad.Question = "different"
	f.reject(t, "wrong question", k, bad, nil)
	bad = answer("a")
	bad.Turn = "other"
	f.reject(t, "wrong turn", k, bad, nil)
	first := f.send(t, k, answer("a"), []byte("yes"), 1)
	f.claimed(t, first, true)
	f.reopen(t)
	f.retry(t, first, "pending")
	check(t, f.settleInput(ctx, first, client.NotWritten))
	f.claimed(t, first, false)
	f.retry(t, first, client.NotWritten)
	second := f.send(t, k, answer("b"), []byte("no"), 2)
	refused(t, "late release", f.settleInput(ctx, first, client.NotWritten))
	check(t, f.settleInput(ctx, second, client.Written))
	f.claimed(t, second, true)
	f.reject(t, "second answer", k, answer("c"), nil)
	f.event(t, k, "result", "t", "")
	f.event(t, k, "turn", "next", "")
	f.reject(t, "stale answer", k, answer("late"), nil)
	next := answer("d")
	next.Turn = "next"
	f.reject(t, "previous turn question", k, next, nil)
	f.event(t, k, "question", "next", "q")
	w := f.send(t, k, next, nil, 3)
	check(t, f.settleInput(ctx, w, client.Unknown))
	f.claimed(t, w, true)
	f.retry(t, w, client.Unknown)
	f.event(t, k, "result", "next", "")
	f.reject(t, "input after partial write", k, message("more"), nil)
}

func TestObservedAnswerWins(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 1)
	f.event(t, k, "question", "t", "q")
	w := f.send(t, k, answer("a"), nil, 1)
	f.event(t, k, "answer", "t", "q")
	check(t, f.settleInput(ctx, w, client.NotWritten))
	f.claimed(t, w, true)
	f.event(t, k, "question", "t", "other")
	f.event(t, k, "answer", "t", "other")
	q := answer("other")
	q.Question = "other"
	f.reject(t, "observed answer", k, q, nil)
	f.event(t, k, "question", "t", "last")
	q.Key, q.Question = "last", "last"
	w = f.send(t, k, q, nil, 2)
	f.event(t, k, "result", "t", "")
	check(t, f.settleInput(ctx, w, client.NotWritten))
	f.claimed(t, w, true)
	f.event(t, k, "question", "t", "late")
	q.Key, q.Question = "late", "late"
	f.reject(t, "finished turn", k, q, nil)
	f.send(t, k, message("after"), nil, 3)
}

func TestQuestionReleaseGuards(t *testing.T) {
	for _, tc := range []struct {
		name, turn string
		result     bool
	}{
		{"driver moved without a result", "other", false},
		{"result with a stale driver", "t", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			k := f.worker(t, f.live(t, "i"), "one", 1, 1)
			f.event(t, k, "question", "t", "q")
			w := f.send(t, k, answer("a"), nil, 1)
			if tc.result {
				f.event(t, k, "result", "t", "")
			}
			// Make the current turn and event history disagree. Either
			// one alone must prevent a late refusal reopening the claim.
			f.exec(t, "UPDATE box_drivers SET turn=?", tc.turn)
			check(t, f.settleInput(ctx, w, client.NotWritten))
			f.claimed(t, w, true)
		})
	}
}

func TestSessionClaimRollback(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	a, z := f.worker(t, b, "one", 1, 1), f.worker(t, b, "two", 2, 2)
	check(t, f.claim(t, a.startKey, "taken"))
	p := prefix{[]byte("abc"), []event{
		{End: 1, Kind: "question", Turn: "t", Question: "q", Version: 1},
		{End: 3, Kind: "session", Correlation: "taken", Version: 1},
	}}
	stderr := prefix{Bytes: []byte("err")}
	next := decoder{1, []byte("decoder")}
	err := f.observe(ctx, z, checkpoint{}, p, stderr, next)
	if err == nil || !strings.Contains(err.Error(), "box_drivers.session") {
		t.Fatalf("session conflict: %v", err)
	}
	f.reopen(t)
	f.progress(t, z, checkpoint{}, 0)
	for agent, session := range map[string]string{"one": "taken", "two": ""} {
		d, err := f.loadDriver(ctx, b.ID, agent)
		check(t, err)
		if d.Turn != "" || d.Session != session {
			t.Fatalf("claim leaked: %+v", d)
		}
	}
	// Part 8 can record the conflict on replay without taking the session.
	p.Events[1].Kind = "sessionConflict"
	check(t, f.observe(ctx, z, checkpoint{}, p, stderr, next))
	f.progress(t, z, checkpoint{3, 3, next}, 2)
	refused(t, "stolen session", f.claim(t, z.startKey, "taken"))
}

func TestObservationReplay(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	k := f.worker(t, f.live(t, "i"), "one", 1, 7)
	out := prefix{[]byte("abcd"), []event{
		{End: 2, Kind: "ack", Correlation: "request", Version: 1, Payload: []byte{1, 0, 2}},
		{End: 2, Kind: "session", Correlation: "s", Version: 1},
		{End: 4, Kind: "question", Turn: "t", Question: "q", Version: 2},
	}}
	stderr := prefix{[]byte("ef"), []event{{End: 2, Kind: "stop", Version: 1, Payload: []byte("reason")}}}
	next := decoder{2, []byte("adapter")}
	check(t, f.observe(ctx, k, checkpoint{}, out, stderr, next))
	f.reopen(t)
	want := checkpoint{4, 2, next}
	f.progress(t, k, want, 4)
	d, err := f.loadDriver(ctx, k.Box, "one")
	check(t, err)
	if d.Session != "s" || d.Turn != "t" {
		t.Fatal(d)
	}
	var keys string
	check(t, f.db.DB.QueryRow(`SELECT group_concat(stream||end_offset||'.'||ordinal||'-'||kind,',' ORDER BY stream,end_offset,ordinal) FROM box_events`).Scan(&keys))
	if keys != "stderr2.0-stop,stdout2.0-ack,stdout2.1-session,stdout4.0-question" {
		t.Fatal(keys)
	}
	check(t, f.observe(ctx, k, checkpoint{}, out, stderr, next))
	for _, edit := range []func(*event){
		func(e *event) { e.Payload = []byte("changed") },
		func(e *event) { e.Correlation = "different" },
		func(e *event) { e.Kind = "question" },
		func(e *event) { e.Version++ },
		func(e *event) { e.End = 1 },
		func(e *event) { e.Turn = "turn" },
		func(e *event) { e.Question = "q" },
	} {
		p := prefix{out.Bytes, append([]event(nil), out.Events...)}
		edit(&p.Events[0])
		refused(t, "changed replay", f.observe(ctx, k, checkpoint{}, p, stderr, next))
	}
	refused(t, "omitted replay event", f.observe(ctx, k, checkpoint{}, out, prefix{Bytes: stderr.Bytes}, next))
	refused(t, "extra replay event", f.observe(ctx, k, checkpoint{}, out, prefix{stderr.Bytes, append(stderr.Events, stderr.Events[0])}, next))
	refused(t, "changed decoder", f.observe(ctx, k, checkpoint{}, out, stderr, decoder{2, []byte("different")}))
	f.progress(t, k, want, 4)
	check(t, f.observe(ctx, k, want, prefix{}, prefix{Bytes: []byte("diagnostic")}, decoder{}))
	f.progress(t, k, checkpoint{Stdout: 4, Stderr: 12}, 4)
}

func TestDecoderRoundTrip(t *testing.T) {
	state := decoder{1, []byte("state")}
	for _, tc := range []struct {
		name       string
		next, want decoder
	}{
		{"stateless", decoder{}, decoder{}},
		{"empty", decoder{0, []byte{}}, decoder{}},
		{"stateful", state, state},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			k := f.worker(t, f.live(t, "i"), "one", 1, 1)
			out := prefix{Bytes: []byte("a")}
			check(t, f.observe(ctx, k, checkpoint{}, out, prefix{}, tc.next))
			f.reopen(t)
			f.progress(t, k, checkpoint{Stdout: 1, decoder: tc.want}, 0)
			check(t, f.observe(ctx, k, checkpoint{}, out, prefix{}, tc.next))
			// Continue from the caller's copy, which may contain an empty slice.
			old := checkpoint{Stdout: 1, decoder: tc.next}
			check(t, f.observe(ctx, k, old, prefix{}, out, state))
			f.progress(t, k, checkpoint{1, 1, state}, 0)
		})
	}
}

func TestDecoderMismatch(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	k := f.worker(t, f.live(t, "i"), "one", 1, 1)
	out := prefix{Bytes: []byte("a")}
	bad := []decoder{{Version: 1}, {1, []byte{}}, {State: []byte("orphan")}, {-1, []byte("state")}}
	for _, d := range bad {
		if err := f.observe(ctx, k, checkpoint{}, out, prefix{}, d); err != errStale {
			t.Errorf("invalid next decoder %#v: %v", d, err)
		}
	}
	f.progress(t, k, checkpoint{}, 0)
	check(t, f.observe(ctx, k, checkpoint{}, out, prefix{}, decoder{}))
	for _, d := range bad {
		// Replay would otherwise bypass the old checkpoint comparison.
		if err := f.observe(ctx, k, checkpoint{decoder: d}, out, prefix{}, decoder{}); err != errStale {
			t.Errorf("invalid old decoder %#v: %v", d, err)
		}
	}
	f.progress(t, k, checkpoint{Stdout: 1}, 0)
}

func TestReplaySkipsDriverChanges(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	k := f.worker(t, f.live(t, "i"), "one", 1, 1)
	out := prefix{[]byte("abc"), []event{
		{End: 1, Kind: "turn", Turn: "t1", Version: 1},
		{End: 2, Kind: "result", Turn: "t1", Version: 1},
		{End: 3, Kind: "turn", Turn: "t2", Version: 1},
	}}
	check(t, f.observe(ctx, k, checkpoint{}, out, prefix{}, decoder{}))
	f.reopen(t)
	check(t, f.observe(ctx, k, checkpoint{}, out, prefix{}, decoder{}))
	d, err := f.loadDriver(ctx, k.Box, "one")
	check(t, err)
	if d.Turn != "t2" {
		t.Fatalf("turn after replay: %q", d.Turn)
	}
	f.progress(t, k, checkpoint{Stdout: 3}, 3)
}

func TestObservationBounds(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 7)
	p := prefix{Bytes: []byte("abc")}
	check(t, f.observe(ctx, k, checkpoint{}, p, p, decoder{}))
	want := checkpoint{Stdout: 3, Stderr: 3}
	for _, old := range []checkpoint{{Stdout: 2, Stderr: 3}, {Stdout: 3, Stderr: 2}, {Stdout: 4, Stderr: 3}, {Stdout: 3, Stderr: 4},
		{3, 3, decoder{1, []byte("wrong")}}, {Stdout: -1, Stderr: -1}} {
		refused(t, "stale or skipped position", f.observe(ctx, k, old, p, p, decoder{}))
	}
	for _, ends := range [][]int64{{3}, {2}, {7}, {6, 5}} {
		bad := prefix{Bytes: p.Bytes}
		for _, end := range ends {
			bad.Events = append(bad.Events, event{End: end, Kind: "ack", Version: 1})
		}
		refused(t, "event outside prefix", f.observe(ctx, k, want, p, bad, decoder{}))
	}
	bad := k
	bad.Job = "other"
	refused(t, "wrong event job", f.observe(ctx, bad, want, p, p, decoder{}))
	f.exec(t, "UPDATE box_processes SET forget_state='pending'")
	refused(t, "observation during forget", f.observe(ctx, k, want, p, p, decoder{}))
	f.exec(t, "UPDATE box_processes SET forget_state='kept'")
	f.progress(t, k, want, 0)
	f.exec(t, "UPDATE box_processes SET stdout_consumed=?", math.MaxInt64)
	want.Stdout = math.MaxInt64
	refused(t, "wrapped position", f.observe(ctx, k, want, p, p, decoder{}))
	check(t, f.ended(ctx, b, "exit", false))
	refused(t, "retired observation", f.observe(ctx, k, want, prefix{}, p, decoder{}))
}

func TestObservationInterruption(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	k := f.worker(t, f.live(t, "i"), "one", 1, 7)
	out := prefix{[]byte("start"), []event{
		{End: 3, Kind: "session", Correlation: "s", Version: 1},
		{End: 5, Kind: "turn", Turn: "t", Version: 1},
	}}
	stderr := prefix{[]byte("end"), []event{{End: 3, Kind: "ack", Version: 1}}}
	next := decoder{1, []byte("state")}
	for _, op := range []string{"UPDATE ON box_drivers WHEN NEW.turn IS NOT NULL", "INSERT ON box_events WHEN NEW.stream='stderr'", "UPDATE ON box_processes"} {
		f.exec(t, "CREATE TRIGGER interrupt BEFORE "+op+" BEGIN SELECT RAISE(IGNORE); END")
		refused(t, op, f.observe(ctx, k, checkpoint{}, out, stderr, next))
		f.exec(t, "DROP TRIGGER interrupt")
		f.progress(t, k, checkpoint{}, 0)
		d, err := f.loadDriver(ctx, k.Box, "one")
		check(t, err)
		if d.Turn != "" || d.Session != "" {
			t.Fatalf("partial driver change at %s", op)
		}
	}
	check(t, f.observe(ctx, k, checkpoint{}, out, stderr, next))
	f.progress(t, k, checkpoint{5, 3, next}, 3)
}

func TestQuestionScopes(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, z := f.live(t, "same"), f.live(t, "same")
	a, other, foreign := f.worker(t, b, "one", 1, 1), f.worker(t, b, "two", 2, 2), f.worker(t, z, "one", 1, 1)
	f.event(t, a, "question", "t", "q")
	for _, k := range []child{other, foreign} {
		f.event(t, k, "turn", "t", "")
		f.reject(t, "another child's question", k, answer("same"), nil)
		f.event(t, k, "question", "t", "q")
	}
	w := f.send(t, a, answer("same"), nil, 1)
	x := f.send(t, other, answer("second"), nil, 1)
	y := f.send(t, foreign, answer("same"), nil, 1)
	f.event(t, a, "answer", "t", "q")
	for _, in := range []input{w, x, y} {
		check(t, f.settleInput(ctx, in, client.NotWritten))
	}
	f.claimed(t, w, true)
	f.claimed(t, x, false)
	f.claimed(t, y, false)
	f.progress(t, a, checkpoint{Stdout: 2}, 2)
	f.progress(t, other, checkpoint{Stdout: 2}, 2)
	f.progress(t, foreign, checkpoint{Stdout: 2}, 2)
}
