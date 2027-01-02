package boxes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// On a slow disk everything waits for the database, longer than a box may take
// to answer. Each test here makes a job wait at a known point.

// busyDisk takes the store's one connection, as a commit that waits for the disk
// does, and keeps it for d after something else has begun to wait for it. The
// channel says when it's given back.
func (f *fixture) busyDisk(t *testing.T, d time.Duration) <-chan error {
	held, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- f.db.Tx(context.Background(), func(*sql.Conn) error {
			before := f.db.DB.Stats().WaitCount
			close(held)
			for end := time.Now().Add(time.Minute); f.db.DB.Stats().WaitCount == before; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					return errors.New("nothing waited for the database")
				}
			}
			time.Sleep(d)
			return nil
		})
	}()
	select {
	case <-held:
	case <-time.After(time.Minute):
		t.Error("the database wasn't to be had")
	}
	return done
}

func shortCalls(t *testing.T, d time.Duration) {
	old := callTimeout
	t.Cleanup(func() { callTimeout = old })
	callTimeout = d
}

// queued says whether a goroutine that's in fn waits for the database's
// connection.
func queued(fn string) bool {
	buf := make([]byte, 1<<22)
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, fn) && strings.Contains(g, "database/sql.(*DB).conn(") {
			return true
		}
	}
	return false
}

// A message sent while a visit to an agent's output waits for the disk reaches
// its agent once. The box stays open, and nothing printed meanwhile is lost or
// told twice.
func TestSlowDiskDelivery(t *testing.T) {
	shortCalls(t, 3*time.Second)
	var armed atomic.Bool
	reached, goOn := make(chan struct{}), make(chan struct{})
	old := atLiveCommit
	t.Cleanup(func() { atLiveCommit = old }) // after the fleet's, which end the loop
	atLiveCommit = func() {
		if armed.CompareAndSwap(true, false) {
			// The test can give up: the loop must still be able to end.
			select {
			case reached <- struct{}{}:
			case <-t.Context().Done():
				return
			}
			select {
			case <-goOn:
			case <-t.Context().Done():
			}
		}
	}
	f := newFleet(t, 1)
	f.hear()
	closed := make(chan string, 100)
	f.m.OnChange(func(b hub.Box) {
		if b.Router == "recovering" && len(f.told(b.Box, "echo")) > 0 {
			closed <- b.Reason
		}
	})
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.exec(t, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('device','d',x'00','a',1,1)`)
	printer := f.agent(t, id, "printer", `n=0; while needed && [ ! -e "$dir/enough" ]; do n=$((n+1)); say $n; sleep .05; done; echo $n >"$dir/total"; cat >/dev/null`)
	echo := f.agent(t, id, "echo", `say ready; while needed && read -r line; do printf '%s\n' "$line" >>"$dir/in"; done`)
	until(t, "both to be ready", func() bool { return len(f.told(id, "echo")) > 0 && len(f.told(id, "printer")) > 0 })
	var run string
	check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent='echo'", id).Scan(&run))
	for range len(closed) { // while it opened
		<-closed
	}

	// Hold a visit that has read what was printed and is about to save it.
	armed.Store(true)
	receive(t, reached)
	held, free := make(chan struct{}), make(chan struct{})
	slow := attempt(func() error {
		return f.db.Tx(context.Background(), func(*sql.Conn) error {
			close(held)
			select {
			case <-free:
				return nil
			case <-time.After(time.Minute):
				return errors.New("the database was never given back")
			}
		})
	})
	select {
	case <-held:
	case err := <-slow:
		t.Fatal("the database wasn't to be had:", err)
	case <-time.After(time.Minute):
		t.Fatal("the database wasn't to be had")
	}
	close(goOn)
	within(t, time.Minute, "the save to wait", func() bool { return queued("boxes.localRecords.commitOutput(") })
	sent := attempt(func() error {
		_, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: "echo", Run: run, Kind: "text", Text: "only-once"}, 1<<10, 10)
		return err
	})
	within(t, time.Minute, "the message to wait", func() bool { return queued("boxes.(*Manager).Send(") })
	time.Sleep(callTimeout * 3 / 2)
	close(free)
	check(t, receive(t, slow))
	check(t, receive(t, sent))
	within(t, time.Minute, "the message", func() bool { return len(heard(t, echo+"/in", "only-once")) > 0 })

	check(t, os.WriteFile(printer+"/enough", nil, 0600))
	within(t, time.Minute, "all that was printed", func() bool {
		total, err := os.ReadFile(printer + "/total")
		return err == nil && slices.ContainsFunc(f.told(id, "printer"), func(s string) bool {
			return strings.Contains(s, `"n":"`+strings.TrimSpace(string(total))+`"`)
		})
	})
	seen := map[string]int{}
	for _, s := range f.told(id, "printer") {
		if strings.Contains(s, `"assistant"`) {
			seen[s]++
			if seen[s] > 1 {
				t.Fatal("told twice:", s)
			}
		}
	}
	total, err := os.ReadFile(printer + "/total")
	check(t, err)
	if strconv.Itoa(len(seen)) != strings.TrimSpace(string(total)) {
		t.Errorf("told %d frames of %s", len(seen), total)
	}
	if n := len(heard(t, echo+"/in", "only-once")); n != 1 {
		t.Error("the agent was given the message", n, "times")
	}
	select {
	case why := <-closed:
		t.Error("the box was closed:", why)
	default:
	}
}

func heard(t *testing.T, path, word string) (lines []string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, word) {
			lines = append(lines, line)
		}
	}
	return lines
}

// What a visit to an agent's output saves doesn't count against the box.
func TestSlowDiskRead(t *testing.T) {
	shortCalls(t, 3*time.Second)
	p := newOutputPeer(t)
	var once sync.Once
	p.save = func(ctx context.Context, k child, in adapter.Input, out adapter.Output, faults ...streamRange) error {
		once.Do(func() { time.Sleep(callTimeout * 4 / 3) })
		return p.commit(ctx, k, in, out, faults...)
	}
	n := int64(len(streamText))
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamText, false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.reply(t, "stdout", n, n, "", true)
	p.reply(t, "stderr", 0, 0, "", true)
	drained(t, ch, n, 0)
}

// The box's time is for the whole visit, not for each thing asked of it.
func TestReadBudget(t *testing.T) {
	shortCalls(t, 2*time.Second)
	p := newOutputPeer(t)
	ch := p.run(t)
	for _, stream := range []string{"stdout", "stderr"} {
		p.wantRead(t, stream, 0, 0)
		time.Sleep(callTimeout * 3 / 5)
		// The hub may have left by the second, which fails the write.
		wire.Write(p.c, wire.Reply{EOF: true})
	}
	if got := receive(t, ch); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatal("two answers that take over the box's time together:", got.err)
	}
}

// The socket's time can be up before the context's. A release that failed so is
// the box's being late, and isn't held against the agent.
func TestForgetLate(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	err := forgetFailed(ctx, fmt.Errorf("%w: %w", context.DeadlineExceeded, os.ErrDeadlineExceeded))
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatal(err)
	}
	check(t, func() error {
		for _, what := range []string{"", "read"} { // alone, and after another fault
			if what != "" {
				p.r.failing.Store(agentFailure{p.k, what}, failing{since: time.Now(), last: time.Now()})
			}
			if p.r.again(ctx, p.k, "release", err) || p.r.setAside(ctx, p.k, "release", err) {
				return errors.New("taken for the agent's")
			}
		}
		if _, ok := p.r.failing.Load(agentFailure{p.k, "release"}); ok {
			return errors.New("remembered against the agent")
		}
		return nil
	}())
	secret := &client.ReplyError{Message: "secret"}
	if err := forgetFailed(ctx, secret); errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}

// An ended agent is released on a disk that takes longer than the box may.
func TestSlowDiskRelease(t *testing.T) {
	shortCalls(t, 3*time.Second)
	p := readyPeer(t)
	admit(p.r)
	proc := drainedProcess()
	prev := p.confirm(t, proc)
	proc.Number = p.k.Process
	proc.Stdout.End, proc.Stderr.End = prev.seen[p.k].Stdout.End, prev.seen[p.k].Stderr.End
	ch := attempt(func() error { return p.m.live(p.r, prev, nil) })

	listed(t, p.watch, proc)
	inputFrame(t, p.c, "forget", p.k, 0, nil)
	// What's left to save after the box's answer waits for the database.
	slow := p.busyDisk(t, callTimeout*3/2)
	check(t, wire.Write(p.c, wire.Reply{}))
	check(t, receive(t, slow))
	until(t, "the release", func() bool {
		var state string
		check(t, p.db.DB.QueryRow("SELECT forget_state FROM box_processes WHERE process=?", p.k.Process).Scan(&state))
		return state == "forgotten"
	})
	if p.r.closedNow() {
		t.Error("the box was closed")
	}
	p.m.Close()
	receive(t, ch)
}

// Closing an agent's input gives the box its time after the database's.
func TestSlowDiskClose(t *testing.T) {
	_, f, b, l, k, r := stopFixture(t)
	stop := endAsync(t.Context(), r, k, endRequest("drain"))
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "not yet"}))
	receive(t, stop)
	admit(r)

	slow := f.busyDisk(t, 6*time.Second) // longer than the box may take
	result := attempt(func() error { return r.recoverClose(t.Context(), k) })
	check(t, receive(t, slow))
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	check(t, receive(t, result))
	f.status(t, k, "ready/closed")
}

// The second a Stop gives the box to take the interrupt isn't for saving what
// came of it.
func TestSlowDiskStop(t *testing.T) {
	m, f, b, l, k, r := stopFixture(t)
	stop := endAsync(t.Context(), r, k, endRequest("stop"))
	c := startPeer(t, l, b.Instance)
	interruptFrame(t, c, k, endRequest("stop"), 1, false)
	slow := f.busyDisk(t, 1500*time.Millisecond)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	check(t, receive(t, slow))
	ctl := startPeer(t, l, b.Instance)
	inputFrame(t, ctl, "close", k, 0, nil)
	check(t, wire.Write(ctl, wire.Reply{}))
	wantWrite(t, stop, 1, client.Written)
	f.status(t, k, "ready/closed")
	m.detach(r)
	startEOF(t, c)
	startEOF(t, ctl)
}

// Cleaning up after a helper has its time with the box beside the database's.
func TestSlowDiskHelper(t *testing.T) {
	_, f, b, l, r := claudePeer(t)
	h := always(helperRun{out: []byte("out"), exit: new(0)})
	slow := make(chan (<-chan error), 1)
	h.onClose = sync.OnceFunc(func() { slow <- f.busyDisk(t, 6*time.Second) })
	h.serve(t, l, b.Instance)
	got, err := r.runHelper(t.Context(), "test", 10, runTest)
	if err != nil || string(got) != "out" {
		t.Fatalf("%q, %v", got, err)
	}
	check(t, receive(t, receive(t, slow)))
	f.helperForgotten(t, b, h)
}
