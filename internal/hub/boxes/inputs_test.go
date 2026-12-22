package boxes

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
)

func (f *fixture) worker(t *testing.T, b box, agent string, id uint64, p int) child {
	t.Helper()
	i := agentIntent(agent, agent, "")
	if agent == "" {
		i = helperIntent("login")
	}
	s := f.save(t, b, i, id)
	check(t, f.settleStart(t.Context(), s.startKey, "started", p))
	return child{s.startKey, p}
}

func message(key string) request {
	return request{Source: "device", Key: key, Kind: "message"}
}

func answer(key string) request {
	return request{"device", key, "answer", "t", "q"}
}

func (f *fixture) send(t *testing.T, k child, q request, body []byte, id uint64) input {
	t.Helper()
	w, send, err := f.saveInput(t.Context(), k, q, body, false)
	check(t, err)
	if !send || w.child != k || w.request != q || w.InputID != id || w.State != "dispatched" || w.Outcome != "pending" || !bytes.Equal(w.Body, body) {
		t.Fatalf("bad dispatch %+v send=%v, want input %d", w, send, id)
	}
	return w
}

func (f *fixture) reject(t *testing.T, op string, k child, q request, body []byte) {
	t.Helper()
	w, send, err := f.saveInput(t.Context(), k, q, body, false)
	if err == nil || send || w.InputID != 0 {
		t.Fatalf("accepted %s: %+v, send=%v, err=%v", op, w, send, err)
	}
}

func (f *fixture) retry(t *testing.T, w input, outcome client.Outcome) {
	t.Helper()
	got, send, err := f.saveInput(t.Context(), w.child, w.request, w.Body, false)
	check(t, err)
	w.Outcome = outcome
	if outcome != "pending" {
		w.Body = nil
	}
	if send || !reflect.DeepEqual(got, w) {
		t.Fatalf("retry got %+v send=%v, want %+v", got, send, w)
	}
}

func (f *fixture) open(t *testing.T, b box, want ...input) {
	t.Helper()
	all, err := f.openInputs(t.Context(), b)
	check(t, err)
	if len(all) != len(want) {
		t.Fatalf("open inputs %+v, want %+v", all, want)
	}
	for _, w := range want {
		found := false
		for _, x := range all {
			if reflect.DeepEqual(w, x) {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing %+v in %+v", w, all)
		}
	}
}

func TestBoxSendLink(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 3)
	link := func(w input) {
		t.Helper()
		f.exec(t, `INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,accepted_at,at,version)
			VALUES('device',?,zeroblob(32),?,'one','message',?,1,1,?)`, w.Key[len("send/"):], b.ID, w.HubID, w.HubID)
	}
	q := message("send/b" + string(bytes.Repeat([]byte("a"), 64)))
	held, _, err := f.saveInput(ctx, k, q, []byte("held"), true)
	check(t, err)
	if _, err := f.openInputs(ctx, b); !errors.Is(err, errStale) {
		t.Fatalf("app request without its send: %v", err)
	}
	link(held)
	f.reopen(t)
	f.open(t, b, held)
	// The composite foreign key alone permits all these mismatches.
	for _, change := range []string{
		"device_id='other'", "rid=printf('b%064x',1)", "agent='other'", "kind='interrupt'", "reason='expired'",
	} {
		f.exec(t, "UPDATE box_sends SET "+change)
		if _, err := f.openInputs(ctx, b); !errors.Is(err, errStale) {
			t.Fatalf("recovery with %s: %v", change, err)
		}
		if _, send, err := f.dispatchHeld(ctx, held); send || !errors.Is(err, errStale) {
			t.Fatalf("promotion with %s: send=%v, err=%v", change, send, err)
		}
		f.exec(t, "DELETE FROM box_sends")
		link(held)
	}
	check(t, f.discardHeld(ctx, held))
	if _, err := loadInput(ctx, f.db.DB, k, q); !errors.Is(err, errStale) {
		t.Fatalf("discard without a reason: %v", err)
	}
	f.exec(t, "UPDATE box_sends SET reason='cancelled'")
	got, err := loadInput(ctx, f.db.DB, k, q)
	check(t, err)
	if got.State != "discarded" || got.Body != nil {
		t.Fatalf("discarded input: %+v", got)
	}

	w := f.send(t, k, message("send/b"+string(bytes.Repeat([]byte("b"), 64))), []byte("pending"), 1)
	link(w)
	f.reopen(t)
	f.open(t, b, w)
	check(t, f.ended(ctx, b, "lost", false))
	f.reopen(t)
	got, err = loadInput(ctx, f.db.DB, k, w.request)
	check(t, err)
	if got.Outcome != client.Unknown || got.Body != nil || got.InputID != w.InputID {
		t.Fatalf("retired input: %+v", got)
	}
}

func TestInputJob(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	a := f.worker(t, b, "a", 1, 7)
	z := f.worker(t, b, "b", 2, 8)
	// Both foreign keys are valid. Only the job comparison stops this.
	wrong := a
	wrong.Job = z.Job
	f.reject(t, "other job on same process", wrong, message("a"), nil)
	wrong = a
	wrong.ID = z.ID
	f.reject(t, "other start ID", wrong, message("a"), nil)
	w := f.send(t, a, message("a"), nil, 1)
	f.reject(t, "retargeted retry", z, w.request, nil)
	bad := w
	bad.Job = z.Job
	refused(t, "other job result", f.settleInput(ctx, bad, client.Written))
	f.open(t, b, w)
	// A mismatched row must not disappear from recovery as if settled.
	f.exec(t, "UPDATE box_requests SET job=?", z.Job)
	if _, err := f.openInputs(ctx, b); !errors.Is(err, errStale) {
		t.Fatalf("wrong recovery owner: %v", err)
	}
	refused(t, "mismatched input result", f.settleInput(ctx, w, client.Written))
	f.exec(t, "UPDATE box_requests SET job=?", a.Job)
	f.open(t, b, w)
	check(t, f.settleInput(ctx, w, client.Written))
}

func TestInputRetry(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	a, z := f.worker(t, b, "one", 1, 7), f.worker(t, b, "two", 2, 8)
	data := []byte("hello")
	w := f.send(t, a, message("m"), data, 1)
	f.reopen(t)
	f.retry(t, w, "pending")
	f.reject(t, "changed body", a, w.request, []byte("bye"))
	q := w.request
	q.Kind = "control"
	f.reject(t, "changed kind", a, q, data)
	f.reject(t, "overtaking pending write", a, message("later"), data)
	x := f.send(t, z, message("other"), data, 1)
	f.open(t, b, w, x)
	for _, edit := range []func(*input){
		func(y *input) { y.InputID++ },
		func(y *input) { y.Instance = "I" },
		func(y *input) { y.Process = x.Process },
		func(y *input) { y.Source = "another" },
		func(y *input) { y.Key = x.Key },
		func(y *input) { y.Kind = "control" },
	} {
		bad := w
		edit(&bad)
		refused(t, "wrong input result", f.settleInput(ctx, bad, client.Written))
	}
	refused(t, "unsettled reply", f.settleInput(ctx, w, ""))
	check(t, f.settleInput(ctx, w, client.Written))
	f.reopen(t)
	f.open(t, b, x)
	refused(t, "late result", f.settleInput(ctx, w, client.NotWritten))
	f.retry(t, w, client.Written)
	f.reject(t, "changed body after settlement", a, w.request, []byte("bye"))
	sum := sha256.Sum256(data)
	if !bytes.Equal(w.digest, sum[:]) {
		t.Fatal("wrong digest")
	}
	q = w.request
	q.Source = "another"
	y := f.send(t, a, q, data, 2)
	check(t, f.settleInput(ctx, y, client.NotWritten))
	f.retry(t, y, client.NotWritten)
	f.send(t, a, message("later"), data, 3)
}

func TestHeldInput(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 3)
	f.event(t, k, "turn", "t", "")
	q, data := message("held"), []byte("hello")
	held, send, err := f.saveInput(ctx, k, q, data, true)
	check(t, err)
	if send || held.InputID != 0 || held.State != "held" || held.Outcome != "" {
		t.Fatalf("held input %+v send=%v", held, send)
	}
	f.reopen(t)
	_, _, err = f.dispatchHeld(ctx, held)
	refused(t, "busy dispatch", err)
	f.open(t, b, held)
	f.event(t, k, "result", "t", "")
	f.reject(t, "changed held body", k, q, []byte("other"))
	retry, send, err := f.saveInput(ctx, k, q, data, false)
	check(t, err)
	if send || !reflect.DeepEqual(retry, held) {
		t.Fatal("retry promoted a hold")
	}
	w, send, err := f.dispatchHeld(ctx, held)
	check(t, err)
	if !send || w.InputID != 1 || w.HubID != held.HubID {
		t.Fatalf("bad dispatch: %+v", w)
	}
	refused(t, "discard after dispatch", f.discardHeld(ctx, held))
	got, send, err := f.saveInput(ctx, k, q, data, true)
	check(t, err)
	if send || !reflect.DeepEqual(got, w) {
		t.Fatal("assigned input returned to held")
	}
	h, _, err := f.saveInput(ctx, k, message("discard"), data, true)
	check(t, err)
	f.open(t, b, w, h)
	stale := h
	stale.Instance = "old"
	refused(t, "stale discard", f.discardHeld(ctx, stale))
	check(t, f.discardHeld(ctx, h))
	refused(t, "discard twice", f.discardHeld(ctx, h))
	got, send, err = f.saveInput(ctx, k, h.request, data, false)
	check(t, err)
	if send || got.InputID != 0 || got.State != "discarded" || got.Body != nil {
		t.Fatal("discarded request reissued or retained")
	}
	f.open(t, b, w)
}

func TestInputLimitsAndLogin(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 3)
	h := f.worker(t, b, "", 2, 4)
	login := request{Source: "device", Key: "copy", Kind: "login"}
	if _, send, err := f.saveInput(ctx, h, login, []byte("sentinel"), false); send || !errors.Is(err, errStale) {
		t.Fatal("login reached storage")
	}
	f.reject(t, "message to login helper", h, message("copy"), []byte("sentinel"))
	f.reject(t, "login to agent", k, login, nil)
	w := f.send(t, h, login, nil, 1)
	f.reopen(t)
	f.open(t, b, w)
	var clean bool
	check(t, f.db.DB.QueryRow("SELECT body IS NULL AND body_sha IS NULL FROM box_requests").Scan(&clean))
	if !clean {
		t.Fatal("saved login bytes or digest")
	}
	// Base64 alone still fits. The envelope pushes this write past the limit.
	_, send, err := f.saveInput(ctx, k, message("large"), make([]byte, wire.MaxRequest/4*3-3), false)
	if send || !errors.Is(err, wire.ErrSize) {
		t.Fatalf("oversize write: %v", err)
	}
	f.exec(t, "UPDATE box_processes SET last_input_id=? WHERE process=3", math.MaxInt64-1)
	last := f.send(t, k, message("last"), nil, math.MaxInt64)
	check(t, f.settleInput(ctx, last, client.Written))
	f.reject(t, "overflow", k, message("overflow"), nil)
}

func TestInputIsolation(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, z := f.live(t, "same"), f.live(t, "same")
	a := f.worker(t, b, "one", 1, 1)
	s := f.plan(t, z, agentIntent("one", "one", ""), 1)
	s.Job = a.Job
	check(t, f.saveStart(ctx, s, s.Pending))
	check(t, f.settleStart(ctx, s.startKey, "started", 1))
	other := child{s.startKey, 1}
	w := f.send(t, a, message("same"), []byte("first"), 1)
	x := f.send(t, other, w.request, []byte("second"), 1)
	f.open(t, b, w)
	check(t, f.settleInput(ctx, w, client.Written))
	f.open(t, z, x)
	w = f.send(t, a, message("next"), []byte("pending"), 2)
	held, _, err := f.saveInput(ctx, other, message("held"), []byte("keep"), true)
	check(t, err)
	f.exec(t, "CREATE TRIGGER interrupt BEFORE UPDATE ON box_requests BEGIN SELECT RAISE(ABORT,'interrupted'); END")
	refused(t, "partial retirement", f.ended(ctx, z, "restart", true))
	f.exec(t, "DROP TRIGGER interrupt")
	f.open(t, z, x, held)
	check(t, f.ended(ctx, z, "restart", true))
	got, _, err := f.saveInput(ctx, other, held.request, held.Body, true)
	check(t, err)
	if !reflect.DeepEqual(got, held) {
		t.Fatal("lost held message on retirement")
	}
	f.open(t, b, w)
	check(t, f.stopping(ctx, b))
	check(t, f.settleInput(ctx, w, client.Written))
	f.reject(t, "input while stopping", a, message("extra"), nil)
	f.open(t, z)
	refused(t, "retired input", f.settleInput(ctx, x, client.Written))
	check(t, f.running(ctx, f.want(t, z.ID, "starting", 1, 1, ""), "new", 1))
	z = f.want(t, z.ID, "running", 1, 1, "new")
	current := f.worker(t, z, "new", 1, 1)
	f.reject(t, "retargeted retired input", current, x.request, x.Body)
	f.send(t, current, message("fresh"), nil, 1)
	f.retry(t, w, client.Written)
	f.retry(t, x, client.Unknown)
}

func TestInputInterruptions(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 7)
	f.event(t, k, "question", "t", "q")
	q, data := answer("one"), []byte("yes")
	for _, op := range []string{"UPDATE ON boxes", "INSERT ON box_requests", "UPDATE ON box_processes", "INSERT ON box_inputs"} {
		f.exec(t, "CREATE TRIGGER interrupt BEFORE "+op+" BEGIN SELECT RAISE(IGNORE); END")
		f.reject(t, op, k, q, data)
		f.exec(t, "DROP TRIGGER interrupt")
		var requests, inputs, last, hub int
		check(t, f.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_requests),(SELECT count(*) FROM box_inputs),
			last_input_id,last_request_id FROM box_processes JOIN boxes ON boxes.id=box_processes.box`).Scan(&requests, &inputs, &last, &hub))
		if requests != 0 || inputs != 0 || last != 0 || hub != 0 {
			t.Fatalf("partial allocation at %s", op)
		}
	}
	w := f.send(t, k, q, data, 1)
	for _, op := range []string{"UPDATE ON box_inputs", "UPDATE ON box_processes", "UPDATE ON box_requests"} {
		f.exec(t, "CREATE TRIGGER interrupt BEFORE "+op+" BEGIN SELECT RAISE(IGNORE); END")
		refused(t, op, f.settleInput(ctx, w, client.Unknown))
		f.exec(t, "DROP TRIGGER interrupt")
		f.open(t, b, w)
		f.claimed(t, w, true)
	}
	check(t, f.settleInput(ctx, w, client.NotWritten))
	f.send(t, k, answer("again"), data, 2)
}

func TestInputGates(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 3)
	for _, q := range []request{{Key: "a", Kind: "message"}, {Source: "d", Kind: "message"}, {Source: "d", Key: "k"},
		{"d", "k", "answer", "", "q"}, {"d", "k", "answer", "t", ""}, {"d", "k", "message", "t", "q"},
		{"d", "k", "control", "missing", ""}} {
		f.reject(t, "invalid request", k, q, nil)
	}
	for _, state := range []string{"input_state='closed'", "exit_code=0", "exit_unknown=1", "forget_state='pending'"} {
		f.exec(t, "UPDATE box_processes SET "+state)
		f.reject(t, state, k, message("m"), nil)
		f.exec(t, "UPDATE box_processes SET input_state='open',exit_code=NULL,exit_unknown=0,forget_state='kept'")
	}
	f.exec(t, "UPDATE box_drivers SET disposition='unknown'")
	f.reject(t, "uncertain driver", k, message("m"), nil)
	f.exec(t, "UPDATE box_drivers SET disposition='live'")
	check(t, f.deleting(ctx, b))
	f.reject(t, "deleting box", k, message("m"), nil)
}

func TestCompetingInputs(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.worker(t, b, "one", 1, 7)
	f.event(t, k, "question", "t", "q")
	type result struct {
		w    input
		send bool
		err  error
	}
	run := func(a, b request) (result, result) {
		begin, done := make(chan struct{}), make(chan result, 2)
		for _, q := range []request{a, b} {
			go func() {
				<-begin
				w, send, err := f.saveInput(ctx, k, q, []byte("yes"), false)
				done <- result{w, send, err}
			}()
		}
		close(begin)
		first, second := <-done, <-done
		if !first.send {
			first, second = second, first
		}
		if !first.send || first.err != nil || second.send {
			t.Fatalf("dispatch race: %+v, %+v", first, second)
		}
		return first, second
	}
	first, retry := run(answer("same"), answer("same"))
	check(t, retry.err)
	if !reflect.DeepEqual(first.w, retry.w) {
		t.Fatal("duplicate input allocation")
	}
	check(t, f.settleInput(ctx, first.w, client.NotWritten))
	winner, loser := run(answer("second"), answer("third"))
	refused(t, "competing answer", loser.err)
	check(t, f.settleInput(ctx, winner.w, client.Written))
	f.reject(t, "late competing answer", k, answer("fourth"), nil)
}
