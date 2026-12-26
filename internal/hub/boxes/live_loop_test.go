package boxes

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

// A pause ends the wait at once, and the box opens again.
func TestLivePause(t *testing.T) {
	old := steady
	t.Cleanup(func() { steady = old })
	steady = 0 // so that each retry is the first
	f := liveFleet(t, 1)
	quickest := time.Hour
	for range 5 {
		r := f.opened(t, f.ids[0])
		time.Sleep(150 * time.Millisecond) // it waits for news
		begun := time.Now()
		r.pause()
		until(t, "the next router", func() bool { return r.ctx.Err() != nil && f.m.open(f.ids[0]) })
		quickest = min(quickest, time.Since(begun))
	}
	// A pause that waits for the news takes most of a second each time. A busy
	// computer slows some of the five, and not all.
	if quickest > 500*time.Millisecond {
		t.Errorf("opened again after %v at the soonest", quickest)
	}
	// It can also come before the loop.
	p := newOutputPeer(t)
	if err := receive(t, attempt(func() error { return p.m.live(p.r, outputPass{}, nil) })); !errors.Is(err, context.Canceled) {
		t.Fatal("read a closed box:", err)
	}
}

// A journal that stays full closes the box, and the loop says whose output it is.
func TestLiveBlocked(t *testing.T) {
	p := newOutputPeer(t)
	admit(p.r)
	proc := wire.Process{Number: p.k.Process, Stdout: wire.Stream{End: 1, Full: true}}
	prev := outputPass{owner: p.r, status: map[child]wire.Process{p.k: proc}, seen: map[child]readProgress{
		p.k: {Partial: true, Stdout: streamProgress{End: 1, Full: true}}}}
	ch := attempt(func() error { return p.m.live(p.r, prev, nil) })
	listed(t, startPeer(t, p.l, p.b.Instance), proc)
	wantReason(t, receive(t, ch), firstLine, "its unread output blocks the box")
}

func TestLivePace(t *testing.T) {
	for _, tc := range []struct{ others, busy, ms int32 }{{0, 0, 50}, {0, 1, 50}, {2, 1, 60}, {9, 1, 200}, {9, 0, 180}} {
		synctest.Test(t, func(t *testing.T) {
			x := &liveLoop{m: &Manager{}}
			x.m.busy.Store(tc.others)
			for range 3 { // a box counts once
				begun := time.Now()
				check(t, x.rest(t.Context(), outputPass{More: true}, tc.busy, nil))
				if d := time.Since(begun); d != time.Duration(tc.ms)*time.Millisecond || x.m.busy.Load() != tc.others+tc.busy {
					t.Errorf("%+v: paused %v, %d busy", tc, d, x.m.busy.Load())
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if begun := time.Now(); !errors.Is(x.rest(ctx, outputPass{More: true}, 1, nil), context.Canceled) || time.Since(begun) != 0 {
				t.Error("paused although it was cancelled")
			}
		})
	}
}

// A box that doesn't answer gives up its place, but its time doesn't count
// before it has one.
func TestLiveTimeLimit(t *testing.T) {
	old := callTimeout
	t.Cleanup(func() { callTimeout = old })
	callTimeout = 100 * time.Millisecond
	p := newOutputPeer(t)
	for range cap(p.r.pool) {
		p.r.pool <- struct{}{}
	}
	ch := attempt(func() error {
		_, err := p.r.readOutput(t.Context(), p.k, 0, p.commit, nil)
		return err
	})
	time.Sleep(3 * callTimeout)
	select {
	case err := <-ch:
		t.Fatal("gave up while it waited for a place:", err)
	default:
	}
	begun := time.Now()
	<-p.r.pool
	err := receive(t, ch)
	if d := time.Since(begun); !errors.Is(err, context.DeadlineExceeded) || d < callTimeout {
		t.Fatalf("%v after %v", err, d)
	}
	if len(p.r.pool) != cap(p.r.pool)-1 {
		t.Fatal("kept its place")
	}

	p = newOutputPeer(t)
	err = receive(t, attempt(func() error {
		_, err := p.r.readBox(t.Context(), []child{p.k}, outputPass{}, p.commit, nil)
		return err
	}))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a question without an answer:", err)
	}
}

// A box that stops answering while an ended agent is released is opened again.
func TestLiveHungRelease(t *testing.T) {
	old := callTimeout
	t.Cleanup(func() { callTimeout = old })
	callTimeout = 100 * time.Millisecond
	p := readyPeer(t)
	admit(p.r)
	proc := drainedProcess()
	prev := p.confirm(t, proc)
	proc.Number = p.k.Process
	proc.Stdout.End, proc.Stderr.End = prev.seen[p.k].Stdout.End, prev.seen[p.k].Stderr.End
	ch := attempt(func() error { return p.m.live(p.r, prev, nil) })
	listed(t, p.watch, proc)
	inputFrame(t, p.c, "forget", p.k, 0, nil) // it gets no answer
	refused(t, "a release that hangs", receive(t, ch))
	if !p.r.closedNow() {
		t.Error("the box still takes work")
	}
	p.state(t, "0/0/11/00/pending") // the next opening finishes it
}

// closedNow reports whether the router takes no work.
func (r *router) closedNow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recovering != nil
}

// When the loop ends, nothing that it began is still running, and the box takes no
// work until it's opened again.
func TestLiveEnds(t *testing.T) {
	p := newOutputPeer(t)
	admit(p.r)
	proc := wire.Process{Number: p.k.Process}
	prev := outputPass{owner: p.r, status: map[child]wire.Process{p.k: proc}, seen: map[child]readProgress{p.k: {}}}
	ch := attempt(func() error { return p.m.live(p.r, prev, nil) })
	listed(t, startPeer(t, p.l, p.b.Instance), proc)
	_, line := initBytes(t, p.k)
	// The write, which gets no answer. The loop's watch is a list on a connection
	// of its own, and dials first where saving the Initialize takes longer than
	// the loop rests.
	var q wire.Request
	check(t, wire.Read(startPeer(t, p.l, p.b.Instance), &q))
	if q.Op == "list" {
		check(t, wire.Read(startPeer(t, p.l, p.b.Instance), &q))
	}
	if q.Op != "write" || q.Process != p.k.Process || q.ID != 1 || !bytes.Equal(q.Data, line) {
		t.Fatalf("got %s %d/%d (%d bytes), want the Initialize", q.Op, q.Process, q.ID, len(q.Data))
	}
	p.r.pause()
	refused(t, "the loop of a closed box", receive(t, ch))
	p.r.mu.Lock()
	sending := p.r.sending
	p.r.mu.Unlock()
	if sending != 0 {
		t.Error("it left an Initialize behind")
	}

	p = newOutputPeer(t)
	admit(p.r)
	p.exec(t, "ALTER TABLE box_inputs RENAME TO gone")
	refused(t, "a loop without records", p.m.live(p.r, outputPass{}, nil))
	if !p.r.closedNow() {
		t.Error("the box still takes work")
	}
}

// An agent released by someone else since the pass began needs nothing.
func TestLiveReleasedMeanwhile(t *testing.T) {
	p := newOutputPeer(t)
	x := &liveLoop{router: p.r, m: p.m}
	check(t, x.tend(t.Context(), &liveAgent{child: p.k, input: "closing"}, wire.Process{}, outputPass{}))
}
