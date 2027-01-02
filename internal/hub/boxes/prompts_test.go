package boxes

import (
	"bytes"
	"context"
	"errors"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func allowPrompt(claude.Queue) (bool, error) { return true, nil }

// Record tests supply a permissive adapter to exercise the hub's own guards.
func (r records) dispatchHeld(ctx context.Context, w input) (input, bool, error) {
	return r.promote(ctx, w, &gate{eligible: allowPrompt})
}

func TestPromptSlotGuard(t *testing.T) {
	for _, field := range []string{"child", "request"} {
		t.Run(field, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			k, other := f.worker(t, b, "one", 1, 7), f.worker(t, b, "two", 2, 8)
			r := getRouter(t, m, b)
			admit(r)
			w, err := rawInput(k, message("one"), []byte("data"), false)
			check(t, err)
			wrong := w
			if field == "child" {
				wrong.child = other
			} else {
				wrong.Key = "other"
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			_, err = r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
				return db.recordInput(ctx, wrong, false)
			})
			if !errors.Is(err, errStale) {
				t.Fatalf("mismatched %s: %v", field, err)
			}
			barred(t, r)
			saved, err := loadInput(t.Context(), f.db.DB, wrong.child, wrong.request)
			check(t, err)
			if saved.Outcome != "pending" {
				t.Fatalf("outcome %s", saved.Outcome)
			}
			check(t, l.SetDeadline(time.Now().Add(20*time.Millisecond)))
			if c, err := l.Accept(); err == nil {
				c.Close()
				t.Fatal("unexpected dial on the wrong slot")
			}
		})
	}
}

func promptAsync(fn func() (input, error)) <-chan writeResult {
	ch := make(chan writeResult, 1)
	go func() { w, err := fn(); ch <- writeResult{w, err} }()
	return ch
}

func initAsync(ctx context.Context, r *router, k child) <-chan writeResult {
	return promptAsync(func() (input, error) { return r.initialize(ctx, k) })
}

func dispatchAsync(ctx context.Context, r *router, w input, yes eligibility) <-chan writeResult {
	return promptAsync(func() (input, error) { return r.dispatchPrompt(ctx, w, yes) })
}

func initFrame(t *testing.T, l *net.UnixListener, k child) (net.Conn, string) {
	t.Helper()
	id := claude.LineID(k.Box, "hub", "init:"+k.Job)
	line, err := claude.InitializeLine(id)
	check(t, err)
	c := startPeer(t, l, k.Instance)
	inputFrame(t, c, "write", k, 1, line.Bytes)
	return c, id
}

func checkHold(t *testing.T, w input, k child, key string, id uint64) {
	t.Helper()
	q := message(key)
	line, err := claude.PromptLine(claude.LineID(k.Box, q.Source, key), []claude.Block{{Text: "hi"}, {MediaType: "image/png", Data: []byte{0, 255}}})
	check(t, err)
	if w.child != k || w.request != q || w.HubID != id || w.State != "held" || w.InputID != 0 || w.Outcome != "" ||
		w.LineID != line.ID || w.LineVersion != claude.LineVersion || w.LineBytes != len(line.Bytes) ||
		!bytes.Equal(w.Body, line.Bytes) || !bytes.Equal(w.digest, promptDigest(blocks())) {
		t.Fatalf("wrong hold %+v, want %q at %d", w, key, id)
	}
}

func waitTicket(t *testing.T, r *router, slots map[int]*inputSlot, k child, key string, depth int) {
	t.Helper()
	until := time.Now().Add(time.Minute)
	for {
		r.mu.Lock()
		s := slots[k.Process]
		ok := s != nil && len(s.tickets) == depth && s.tickets[depth-1].Key == key
		r.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("missing ticket %q at depth %d", key, depth)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPromptOrder(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	// Fresh Initialize waits for reconciliation, unlike a saved one.
	init := initAsync(ctx, r, k)
	waitWrite(t, init)
	f.open(t, b)
	admit(r)
	c, id := initFrame(t, l, k)
	duplicate := initAsync(ctx, r, k)
	waitWrite(t, duplicate)
	r.pause()
	submit := func(key string) <-chan writeResult {
		return promptAsync(func() (input, error) { return r.holdPrompt(ctx, k, message(key), blocks()) })
	}
	// Hold twice behind a pause, then retry the first. Neither hold
	// should have to wait for the pipe outcome or the control response.
	a := submit("z")
	waitTicket(t, r, r.holds, k, "z", 1)
	bch := submit("a")
	waitTicket(t, r, r.holds, k, "a", 2)
	again := submit("z")
	waitTicket(t, r, r.holds, k, "z", 3)
	admit(r)
	one, two := receive(t, a), receive(t, bch)
	check(t, one.err)
	check(t, two.err)
	checkHold(t, one.input, k, "z", 2)
	checkHold(t, two.input, k, "a", 3)
	if !reflect.DeepEqual(one, receive(t, again)) {
		t.Fatal("duplicate hold changed")
	}
	f.control(t, k, "control_ok", id)
	f.status(t, k, "waiting/open")
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	w := wantWrite(t, init, 1, client.Written)
	if w.HubID != 1 || w.LineID != id || !reflect.DeepEqual(w, wantWrite(t, duplicate, 1, client.Written)) {
		t.Fatal("Initialize allocated twice")
	}
	f.status(t, k, "ready/open")
	// Hold after settlement. The active head has the largest request key.
	third := receive(t, submit("b"))
	check(t, third.err)
	checkHold(t, third.input, k, "b", 4)
	for _, next := range []writeResult{two, third} {
		got, err := r.dispatchPrompt(ctx, next.input, func(claude.Queue) (bool, error) {
			t.Error("evaluated a follower")
			return false, nil
		})
		check(t, err)
		if !reflect.DeepEqual(got, next.input) {
			t.Fatal("skipped head")
		}
	}
	stale := one.input
	stale.Body, stale.LineBytes = []byte("changed"), 1
	first := dispatchAsync(ctx, r, stale, allowPrompt)
	inputFrame(t, c, "write", k, 2, one.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	sent := wantWrite(t, first, 2, client.Written)
	r.pause()
	if got := receive(t, submit("z")); got.err != nil || !reflect.DeepEqual(got.input, sent) {
		t.Fatal("lost dispatched retry")
	}
	if got := receive(t, submit("a")); !reflect.DeepEqual(got, two) {
		t.Fatal("retry promoted a hold")
	}
	changed := blocks()
	changed[1].Data[0]++
	bad, err := r.holdPrompt(ctx, k, two.request, changed)
	if !errors.Is(err, errStale) || bad.Body != nil {
		t.Fatal("payload mismatch accepted")
	}
	admit(r)
	second := dispatchAsync(ctx, r, two.input, allowPrompt)
	inputFrame(t, c, "write", k, 3, two.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, second, 3, client.Written)
	f.open(t, b, third.input)
	m.detach(r)
	startEOF(t, c)
}

func TestPromptRecovery(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	h, err := r.holdPrompt(ctx, k, message("early"), blocks())
	check(t, err)
	checkHold(t, h, k, "early", 1)
	init := initAsync(ctx, r, k)
	c, id := initFrame(t, l, k)
	check(t, c.Close())
	ctl := startPeer(t, l, b.Instance)
	inputFrame(t, ctl, "query", k, 1, nil)
	check(t, wire.Write(ctl, wire.Reply{Error: "refused"}))
	lost := receive(t, init)
	refused(t, "lost initialize", lost.err)
	barred(t, r)
	f.open(t, b, h, lost.input)
	m.Close()
	startEOF(t, ctl)
	f.reopen(t)
	m = lockRoot(t, m.runtime)
	check(t, m.Attach(f.db))
	r = getRouter(t, m, b)
	retry := initAsync(ctx, r, k)
	ctl = startPeer(t, l, b.Instance)
	inputFrame(t, ctl, "query", k, 1, nil)
	check(t, wire.Write(ctl, wire.Reply{Outcome: "written"}))
	saved := wantWrite(t, retry, 1, client.Written)
	if saved.HubID != 2 || saved.LineID != id || saved.HubID != lost.HubID {
		t.Fatal("queried another input")
	}
	barred(t, r)
	f.control(t, k, "control_ok", h.LineID)
	f.status(t, k, "waiting/open")
	if got := wantWrite(t, initAsync(ctx, r, k), 1, client.Written); !reflect.DeepEqual(got, saved) {
		t.Fatal("lost settled initialization")
	}
	admit(r)
	_, err = r.dispatchPrompt(ctx, h, allowPrompt)
	refused(t, "no matching response", err)
	f.open(t, b, h)
	f.control(t, k, "control_ok", id)
	f.status(t, k, "ready/open")
	next := dispatchAsync(ctx, r, h, allowPrompt)
	c = startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 2, h.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, next, 2, client.Written)
	m.detach(r)
	startEOF(t, ctl)
	startEOF(t, c)
}

func TestPromptDetach(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	h, err := r.holdPrompt(ctx, k, message("one"), blocks())
	check(t, err)
	entered, wait := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(wait) })
	defer unblock()
	writing := dispatchAsync(ctx, r, h, func(claude.Queue) (bool, error) {
		close(entered)
		<-wait
		return true, nil
	})
	receive(t, entered)
	queued := promptAsync(func() (input, error) { return r.holdPrompt(ctx, k, message("next"), blocks()) })
	waitTicket(t, r, r.holds, k, "next", 1)
	done := attempt(func() error { m.detach(r); return nil })
	receive(t, r.ctx.Done())
	refused(t, "detached hold", receive(t, queued).err)
	runtimeFDs(t, m.runtime, 3)
	select {
	case <-done:
		t.Fatal("dropped pin before dispatcher left")
	default:
	}
	unblock()
	refused(t, "detached dispatch", receive(t, writing).err)
	check(t, receive(t, done))
	runtimeFDs(t, m.runtime, 2)
	f.open(t, b, h)
	_, err = r.holdPrompt(ctx, k, h.request, blocks())
	refused(t, "retry after detach", err)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.writers)+len(r.holds) != 0 {
		t.Fatal("leaked ticket")
	}
}

func TestPromptStartupFailure(t *testing.T) {
	for _, cause := range []string{"control_error", "unknown", "notWritten", "exit", "stop"} {
		t.Run(cause, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			k := f.claude(t, b, "one", 1)
			ctx, r := t.Context(), getRouter(t, m, b)
			admit(r)
			h, err := r.holdPrompt(ctx, k, message("early"), blocks())
			check(t, err)
			out := client.Written
			init := initAsync(ctx, r, k)
			c, id := initFrame(t, l, k)
			switch cause {
			case "control_error":
				f.control(t, k, "control_error", id)
			case "exit":
				f.exec(t, "UPDATE box_processes SET exit_code=1")
			case "stop":
				_, _, err = f.saveLine(ctx, k, request{Source: "device", Key: "end", Kind: "stop"}, nil, nil)
				check(t, err)
			default:
				out = client.Outcome(cause)
			}
			f.control(t, k, "control_ok", id)
			check(t, wire.Write(c, wire.Reply{Outcome: string(out)}))
			wantWrite(t, init, 1, out)
			f.status(t, k, "failed/closing")
			_, err = r.dispatchPrompt(ctx, h, allowPrompt)
			refused(t, "dispatch after failed Initialize", err)
			_, err = r.holdPrompt(ctx, k, message("late"), blocks())
			refused(t, "new hold after failure", err)
			got, err := r.holdPrompt(ctx, k, h.request, blocks())
			check(t, err)
			if !reflect.DeepEqual(got, h) {
				t.Fatal("lost early hold")
			}
			f.open(t, b, h)
			m.detach(r)
			startEOF(t, c)
		})
	}
}

func TestPromptRecheck(t *testing.T) {
	for _, cause := range []string{"ended", "session", "agent", "harness", "fault", "stop", "exit", "unknown", "forget", "pending", "discard", "waiting"} {
		t.Run(cause, func(t *testing.T) {
			m, f := manager(t)
			b, _ := f.peer(t, m)
			k := f.claude(t, b, "one", 1)
			ctx, r := t.Context(), getRouter(t, m, b)
			admit(r)
			f.exec(t, "UPDATE box_processes SET startup='ready'")
			h, err := r.holdPrompt(ctx, k, message("waiting"), blocks())
			check(t, err)
			// Queue while eligible. Change only the named fact before
			// letting the dispatcher acquire the slot.
			_, release := r.inputSlot(r.writers, &input{child: k})
			ch := dispatchAsync(ctx, r, h, func(claude.Queue) (bool, error) {
				t.Error("adapter consulted for barred prompt")
				return false, nil
			})
			waitTicket(t, r, r.writers, k, h.Key, 2)
			want := []input{h}
			switch cause {
			case "ended":
				f.exec(t, "UPDATE box_drivers SET disposition='ended'")
			case "session":
				f.exec(t, "UPDATE box_drivers SET session='changed'")
			case "agent":
				f.exec(t, "UPDATE box_drivers SET agent='different'")
			case "harness":
				f.exec(t, "UPDATE box_drivers SET harness='another'")
			case "fault":
				check(t, f.observe(ctx, k, checkpoint{}, prefix{}, prefix{}, decoder{}, streamRange{Stream: "stdout", Code: "session_change"}))
			case "stop":
				_, _, err = f.saveLine(ctx, k, request{Source: "device", Key: "bar", Kind: "stop"}, nil, nil)
				check(t, err)
			case "exit":
				f.exec(t, "UPDATE box_processes SET exit_code=0")
			case "unknown":
				f.exec(t, "UPDATE box_processes SET exit_unknown=1")
			case "forget":
				f.exec(t, "UPDATE box_processes SET forget_state='pending'")
			case "pending":
				f.event(t, k, "turn", "t", "")
				w, _, err := f.saveLine(ctx, k, request{Source: "device", Key: "interrupt", Kind: "interrupt", Turn: "t"}, nil, func() (inputLine, error) { return encoded(firstLine) })
				check(t, err)
				want = append(want, w)
			case "discard":
				check(t, f.discardHeld(ctx, h, "cancelled"))
				want = nil
			case "waiting":
				f.exec(t, "UPDATE box_processes SET startup='waiting'")
			}
			release()
			got := receive(t, ch)
			if cause == "discard" {
				check(t, got.err)
				if got.State != "discarded" || got.Body != nil {
					t.Fatal("missed discard")
				}
			} else {
				refused(t, cause, got.err)
			}
			f.open(t, b, want...)
		})
	}
}

func TestPromptIntent(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	for _, p := range [][]promptBlock{
		nil,
		{{Kind: "unknown", Data: []byte("hi")}},
		{{Kind: "text", MediaType: "text/plain", Data: []byte("hi")}},
		{{Kind: "text", Data: []byte{255}}},
		{{Kind: "image", MediaType: "bogus", Data: []byte{1}}},
	} {
		_, err := r.holdPrompt(ctx, k, message("invalid"), p)
		refused(t, "invalid blocks", err)
	}
	for _, q := range []request{
		{Source: "hub", Kind: "message", Key: "fake"},
		{Source: "device", Kind: "interrupt", Key: "bad", Turn: "t"},
		{Source: "device", Kind: "message", Key: "aimed", Turn: "t"},
	} {
		_, err := r.holdPrompt(ctx, k, q, blocks())
		refused(t, "invalid request", err)
	}
	f.open(t, b)
	// An old encoding still owns this key. It must not be re-encoded.
	h := f.hold(t, k, "old", firstLine)
	saved, err := r.holdPrompt(ctx, k, h.request, blocks())
	check(t, err)
	if !reflect.DeepEqual(saved, h) {
		t.Fatal("changed old line")
	}
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	for _, edit := range []func(*input){
		func(w *input) { w.HubID = 0 },
		func(w *input) { w.LineID = "" },
		func(w *input) { w.HubID++ },
		func(w *input) { w.LineID = secondLine },
	} {
		w := h
		edit(&w)
		_, err := r.dispatchPrompt(ctx, w, func(claude.Queue) (bool, error) {
			t.Error("consulted adapter for changed identity")
			return false, nil
		})
		refused(t, "invalid hold", err)
	}
	_, err = r.dispatchPrompt(ctx, h, nil)
	refused(t, "no adapter", err)
	f.open(t, b, h)
}

func TestPromptSnapshot(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	first, err := r.holdPrompt(ctx, k, message("first"), blocks())
	check(t, err)
	second, err := r.holdPrompt(ctx, k, message("second"), []promptBlock{{Kind: "text", Data: []byte("short")}})
	check(t, err)
	send := dispatchAsync(ctx, r, first, allowPrompt)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, first.Body)
	calls := 0
	decision := func(q claude.Queue) (bool, error) {
		calls++
		if q.Session != "one" || q.Turn != "" || q.CandidateBytes != second.LineBytes || q.Version != 0 ||
			len(q.Written) != 1 || q.Written[0].LineID != first.LineID || q.Written[0].LineBytes != first.LineBytes ||
			len(q.Written[0].Events) != 0 {
			t.Errorf("wrong snapshot after settlement %+v", q)
		}
		return false, nil
	}
	stale := second
	stale.LineBytes = 3
	waiting := dispatchAsync(ctx, r, stale, decision)
	waitTicket(t, r, r.writers, k, second.Key, 2)
	// Neither stream advances. Settlement alone changes the next decision.
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, send, 1, client.Written)
	got := receive(t, waiting)
	check(t, got.err)
	if calls != 1 || !reflect.DeepEqual(got.input, second) {
		t.Fatalf("eligibility calls %d, got %+v", calls, got.input)
	}
	f.open(t, b, second)
	broken := errors.New("invalid checkpoint")
	short, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err = r.dispatchPrompt(short, second, func(claude.Queue) (bool, error) { return true, broken })
	if !errors.Is(err, broken) {
		t.Fatalf("ignored adapter error: %v", err)
	}
	f.open(t, b, second)
	// Read the saved state again after an observation with no change to
	// any input. Busy dispatch depends on the adapter, even with a turn.
	next := decoder{1, []byte("new state")}
	e := event{Kind: "turn", Turn: "t", End: 2, Version: 1}
	check(t, f.observe(ctx, k, checkpoint{}, prefix{[]byte("ok"), []event{e}}, prefix{Bytes: []byte("err")}, next))
	send = dispatchAsync(ctx, r, second, func(q claude.Queue) (bool, error) {
		if q.Stdout != 2 || q.Stderr != 3 || q.Version != 1 || !bytes.Equal(q.State, next.State) || q.Turn != "t" {
			t.Errorf("stale checkpoint or turn %+v", q)
		}
		return true, nil
	})
	inputFrame(t, c, "write", k, 2, second.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	if got := wantWrite(t, send, 2, client.Written); got.Turn != "" {
		t.Fatal("assigned a turn at dispatch")
	}
	m.detach(r)
	startEOF(t, c)
}

func TestPromptRows(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k, j := f.claude(t, b, "one", 1), f.claude(t, b, "other", 2)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	init := f.initialize(t, k)
	f.control(t, k, "control_ok", init.LineID)
	check(t, f.settleInput(ctx, init, client.Written))
	f.exec(t, "UPDATE box_processes SET startup='ready' WHERE process=2")
	written := func(k child, key, line string, outcome client.Outcome) input {
		t.Helper()
		w, send, err := f.dispatchHeld(ctx, f.hold(t, k, key, line))
		check(t, err)
		if !send {
			t.Fatal("fixture didn't dispatch")
		}
		check(t, f.settleInput(ctx, w, outcome))
		return w
	}
	// A concurrent job can have the same turn and line IDs. Its older
	// hold must not bar this job, nor can its result release these bytes.
	other := written(j, "foreign", secondLine, client.Written)
	f.control(t, j, "receipt", other.LineID)
	f.hold(t, j, "foreign-head", firstLine)
	never := written(k, "never", claude.LineID(b.ID, "device", "never"), client.NotWritten)
	never, err := loadInput(ctx, f.db.DB, k, never.request)
	check(t, err)
	check(t, f.discardHeld(ctx, never, "cancelled")) // it was back on hold
	w := written(k, "z", secondLine, client.Written)
	x := written(k, "a", claude.LineID(b.ID, "device", "a"), client.Written)
	h, err := r.holdPrompt(ctx, k, message("head"), blocks())
	check(t, err)
	f.hold(t, k, "follower", claude.LineID(k.Box, "device", "follower"))
	add := func(kind, turn, id, body string) event {
		return event{Kind: kind, Turn: turn, Correlation: id, Version: 2, Payload: []byte(body)}
	}
	p := f.point(t, k)
	events := []event{
		add("receipt", "", w.LineID, `{"state":"queued"}`),
		add("receipt", "", w.LineID, `{"state":"cancelled"}`),
		add("receipt", "", w.LineID, `{"state":"cancelled"}`),
		add("turn", "joined", "", ""),
		add("listed", "joined", w.LineID, `{"list":"user_message_uuids"}`),
		add("listed", "joined", x.LineID, `{"list":"user_message_uuids"}`),
		add("listed", "", x.LineID, `{"list":"still_queued"}`),
		add("receipt", "", h.LineID, "held"),
		add("receipt", "", w.LineID, "refused"),
	}
	for i := range events {
		events[i].End = p.Stdout + int64(i+1)
	}
	events[5].End = events[4].End
	data := bytes.Repeat([]byte("x"), len(events))
	state := decoder{1, []byte("latest system/init")}
	check(t, f.observe(ctx, k, p, prefix{data, events}, prefix{}, state))
	f.exec(t, "UPDATE box_events SET decision='refused' WHERE payload=?", []byte("refused"))
	f.event(t, j, "turn", "joined", "")
	for range len(events) {
		f.control(t, j, "receipt", other.LineID)
	}
	f.event(t, j, "result", "joined", "")
	want := claude.Queue{
		Checkpoint: claude.Checkpoint{Stdout: p.Stdout + int64(len(events)), Version: 1, State: state.State},
		Session:    "one", Turn: "joined", CandidateBytes: h.LineBytes,
		Written: []claude.WrittenPrompt{
			{LineID: w.LineID, LineBytes: w.LineBytes, Events: []claude.PromptEvent{
				{Kind: "receipt", Version: 2, Payload: events[0].Payload},
				{Kind: "receipt", Version: 2, Payload: events[1].Payload},
				{Kind: "receipt", Version: 2, Payload: events[2].Payload},
				{Kind: "listed", Version: 2, Payload: events[4].Payload, Turn: "joined"},
			}},
			{LineID: x.LineID, LineBytes: x.LineBytes, Events: []claude.PromptEvent{
				{Kind: "listed", Version: 2, Payload: events[5].Payload, Turn: "joined"},
				{Kind: "listed", Version: 2, Payload: events[6].Payload},
			}},
		},
	}
	inspect := func() {
		t.Helper()
		calls := 0
		short, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		got, err := r.dispatchPrompt(short, h, func(q claude.Queue) (bool, error) {
			calls++
			if !reflect.DeepEqual(q, want) {
				t.Errorf("wrong queue\n got %+v\nwant %+v", q, want)
			}
			return false, nil
		})
		check(t, err)
		if calls != 1 || !reflect.DeepEqual(got, h) {
			t.Fatalf("calls %d hold %+v", calls, got)
		}
	}
	inspect()
	m.Close()
	f.reopen(t)
	m = lockRoot(t, m.runtime)
	check(t, m.Attach(f.db))
	r = getRouter(t, m, b)
	admit(r)
	inspect()
	f.event(t, k, "result", "joined", "")
	want.Turn = ""
	want.Stdout++
	// The prompt/turn relation survives the decoder moving on. Neither
	// control lists nor a refused result count as a turn boundary.
	f.exec(t, "UPDATE box_events SET decision='refused' WHERE process=1 AND kind='result'")
	inspect()
	f.exec(t, "UPDATE box_events SET decision='applied' WHERE process=1 AND kind='result'")
	want.Written[0].Events[3].Result = true
	want.Written[1].Events[0].Result = true
	inspect()
	f.event(t, k, "turn", "next", "")
	want.Turn = "next"
	want.Stdout++
	inspect()
}

func TestPromptHistory(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	f.claude(t, b, "two", 2)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	h := f.hold(t, k, "first", firstLine)
	w, _, err := f.dispatchHeld(ctx, h)
	check(t, err)
	check(t, f.settleInput(ctx, w, client.Written))
	stale := h
	stale.HubID++
	_, err = r.dispatchPrompt(ctx, stale, allowPrompt)
	refused(t, "wrong dispatched ID", err)
	next := f.hold(t, k, "next", secondLine)
	for _, query := range []string{
		"UPDATE box_inputs SET process=2",
		"UPDATE box_inputs SET process=1,outcome='unknown'",
		"DELETE FROM box_inputs",
	} {
		f.exec(t, query)
		_, err = r.dispatchPrompt(ctx, next, func(claude.Queue) (bool, error) {
			t.Error("discounted an unverified write")
			return false, nil
		})
		refused(t, query, err)
	}
	got, err := loadInput(ctx, f.db.DB, k, next.request)
	check(t, err)
	if !reflect.DeepEqual(got, next) {
		t.Fatal("damaged history changed a hold")
	}
}

func TestPromptTickets(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k := f.claude(t, b, "one", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	// Hold the first ticket as though hashing a large image. There is
	// space in the channel, but the next caller cannot use it yet.
	_, release := r.inputSlot(r.holds, &input{child: k})
	second := promptAsync(func() (input, error) { return r.holdPrompt(ctx, k, message("small"), blocks()) })
	waitTicket(t, r, r.holds, k, "small", 2)
	admit(r)
	waitWrite(t, second)
	f.open(t, b)
	first := f.hold(t, k, "image", firstLine)
	release()
	got := receive(t, second)
	check(t, got.err)
	checkHold(t, got.input, k, "small", first.HubID+1)
	f.open(t, b, first, got.input)
}

// A previous hub must be able to read and dispatch each saved form.
func TestHeldLineEncoding(t *testing.T) {
	const text = "/example <tag>\n"
	const body = "\"/example \\u003ctag\\u003e\\n\"\n"
	prompt, err := claude.PromptLine(firstLine, []claude.Block{{Text: text}})
	check(t, err)
	for _, tc := range []struct{ harness, text, version, body string }{
		{"claude", text, claude.LineVersion, string(prompt.Bytes)},
		{"codex", text, "noclip-codex-slash/1", body},
		{"codex", "hello", "noclip-text/1", "\"hello\"\n"},
		{"agy", text, "noclip-text/1", body},
	} {
		line, err := heldLine(tc.harness, firstLine, tc.text)
		check(t, err)
		if line.LineID != firstLine || line.LineVersion != tc.version || string(line.Body) != tc.body {
			t.Errorf("%s: %s %s %q", tc.harness, line.LineID, line.LineVersion, line.Body)
		}
	}
}
