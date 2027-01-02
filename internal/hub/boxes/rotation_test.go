package boxes

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/journal"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func TestRotationMemory(t *testing.T) {
	p := newOutputPeer(t)
	pool := p.m.output
	if cap(pool) < 2 || cap(pool)*(adapter.MaxLine+64<<10) > 256<<20 {
		t.Fatalf("unsafe visit count %d", cap(pool))
	}
	// Hold all but one slot at one byte short of the maximum line.
	// Check the backing arrays, including slack and an incoming chunk.
	chunk := bytes.Repeat([]byte{' '}, 64<<10)
	readers := make([]outputReader, cap(pool)-1)
	total := 0
	for i := range readers {
		b, _ := p.peer(t, p.m)
		r := getRouter(t, p.m, b)
		if r.pool != pool || cap(r.waiting) != 1 {
			t.Fatal("separate budgets for two boxes")
		}
		check(t, r.reserveLine(t.Context()))
		x := &readers[i]
		for left := adapter.MaxLine - 1; left > 0; left -= len(chunk) {
			pending := x.feed(client.Output{Data: chunk[:min(len(chunk), left)]})
			if x.in.Stdout != nil || len(pending) == 0 {
				t.Fatal("decoder saw a growing incomplete line")
			}
			x.in.Stdout = pending
		}
		total += cap(x.in.Stdout) + cap(chunk)
	}
	if total+lineSpace+cap(chunk) > 256<<20 {
		t.Fatal("split lines exceed the shared limit")
	}
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamText, false)
	p.reply(t, "stderr", 0, 0, "", true)
	n := int64(len(streamText))
	p.reply(t, "stdout", n, n, "", true)
	drained(t, ch, n, 0)
	if len(pool) != len(readers) || !slices.Equal(p.live, []string{streamText}) {
		t.Fatal("reader failed to progress and release space")
	}
	for i := range readers {
		x := &readers[i]
		if len(x.in.Stdout) != adapter.MaxLine-1 {
			t.Fatal("lost line")
		}
		if i == 0 {
			x.feed(client.Output{Data: []byte{' '}})
			if len(x.in.Stdout) != adapter.MaxLine {
				t.Fatal("oversized line never reached the decoder")
			}
			<-pool
			continue
		}
		// The chunk that ends the line can contain most of the next one.
		x.feed(client.Output{Data: append([]byte{'\n'}, chunk[1:]...)})
		if len(x.in.Stdout) != adapter.MaxLine-1+len(chunk) || cap(x.in.Stdout) > lineSpace {
			t.Fatal("line crossing required another allocation")
		}
		<-pool
	}
}

func TestRotationFairness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := make(chan struct{}, maxVisits)
		for range cap(pool) {
			pool <- struct{}{}
		}
		turns := make(chan int, 8)
		// Put five children of the same box ahead of three quiet boxes.
		for box := range 4 {
			r := &router{pool: pool, waiting: make(chan struct{}, 1)}
			count := 1
			if box == 0 {
				count = 5
			}
			for range count {
				go func() {
					if err := r.reserveLine(t.Context()); err == nil {
						turns <- box
					}
				}()
			}
			synctest.Wait()
		}
		if len(turns) != 0 {
			t.Fatal("entered without line space")
		}
		for _, want := range []int{0, 1, 2, 3, 0, 0, 0, 0} {
			<-pool
			synctest.Wait()
			if got := receive(t, turns); got != want {
				t.Fatalf("box %d took box %d's turn", got, want)
			}
		}
	})
}

func TestRotationDetach(t *testing.T) {
	p := newOutputPeer(t)
	for range cap(p.m.output) {
		p.m.output <- struct{}{}
	}
	visit := attempt(func() error {
		_, err := p.r.readOutput(t.Context(), p.k, 0, p.save, nil)
		return err
	})
	until := time.Now().Add(time.Minute)
	for len(p.r.waiting) == 0 {
		if time.Now().After(until) {
			t.Fatal("reader never queued")
		}
		time.Sleep(time.Millisecond)
	}
	runtimeFDs(t, p.m.runtime, 3)
	check(t, receive(t, attempt(func() error { p.m.detach(p.r); return nil })))
	if err := receive(t, visit); !errors.Is(err, context.Canceled) || len(p.r.waiting) != 0 || len(p.m.output) != cap(p.m.output) {
		t.Fatalf("detach left a waiter or lost space: %v", err)
	}
	runtimeFDs(t, p.m.runtime, 2)
}

type passResult struct {
	outputPass
	err error
}

func (p *outputPeer) pass(t *testing.T, prev outputPass, kids ...child) <-chan passResult {
	t.Helper()
	ch := make(chan passResult, 1)
	go func() {
		next, err := p.r.readBox(t.Context(), kids, prev, p.save, func(k child, item adapter.Live) {
			p.live = append(p.live, string(item.Frame))
		})
		ch <- passResult{next, err}
	}()
	return ch
}

func listed(t *testing.T, c net.Conn, processes ...wire.Process) {
	t.Helper()
	inputFrame(t, c, "list", child{}, 0, nil)
	check(t, wire.Write(c, wire.Reply{Processes: processes, Counter: 17}))
}

func finishPass(t *testing.T, ch <-chan passResult, more bool) outputPass {
	t.Helper()
	got := receive(t, ch)
	check(t, got.err)
	if got.More != more || got.Counter != 17 {
		t.Fatalf("pass %+v, want more=%t and counter 17", got, more)
	}
	return got.outputPass
}

func TestRotationGrowth(t *testing.T) {
	p := newOutputPeer(t)
	n := int64(len(streamMore))
	s := wire.Process{Number: p.k.Process, Stdout: wire.Stream{End: n + 4}}
	ch := p.pass(t, outputPass{}, p.k)
	watch := startPeer(t, p.l, p.b.Instance)
	listed(t, watch, s)
	p.c = startPeer(t, p.l, p.b.Instance)
	p.reply(t, "stdout", 0, 0, streamMore+streamText[:4], false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.reply(t, "stdout", n+4, n, "", false)
	p.reply(t, "stderr", 0, 0, "", false)
	prev := finishPass(t, ch, false)

	// Neither an unrelated wakeup nor stderr growth justifies rereading stdout.
	ch = p.pass(t, prev, p.k)
	listed(t, watch, s)
	prev = finishPass(t, ch, false)
	s.Stderr.End++
	ch = p.pass(t, prev, p.k)
	listed(t, watch, s)
	p.reply(t, "stderr", 0, 0, "x", false)
	p.reply(t, "stderr", 1, 1, "", false)
	prev = finishPass(t, ch, false)

	// Growth requires the whole suffix again, starting at the saved position.
	end := n + int64(len(streamText))
	s.Stdout.End, s.Stderr.EOF = end, true
	ch = p.pass(t, prev, p.k)
	listed(t, watch, s)
	p.reply(t, "stdout", n, n, streamText, false)
	p.reply(t, "stderr", 1, 1, "", true)
	p.reply(t, "stdout", end, end, "", true)
	got := finishPass(t, ch, false)
	if !got.seen[p.k].Stdout.EOF || !slices.Equal(p.live, []string{streamMore, streamText}) {
		t.Fatalf("reread delivered %q, progress %+v", p.live, got)
	}
}

func TestRotationReplacement(t *testing.T) {
	p := newOutputPeer(t)
	var prev outputPass
	for i := range 2 {
		if i == 1 {
			p.restart(t)
		}
		ch := p.pass(t, prev, p.k)
		watch := startPeer(t, p.l, p.b.Instance)
		listed(t, watch, wire.Process{Number: p.k.Process, Stdout: wire.Stream{End: 1}})
		p.c = startPeer(t, p.l, p.b.Instance)
		p.reply(t, "stdout", 0, 0, "{", false)
		p.reply(t, "stderr", 0, 0, "", false)
		p.reply(t, "stdout", 1, 0, "", false)
		p.reply(t, "stderr", 0, 0, "", false)
		prev = finishPass(t, ch, false)
	}
}

func TestRotationTrickle(t *testing.T) {
	p := newOutputPeer(t)
	ch := p.run(t)
	for i := range int64(adapter.MaxLine/(64<<10) + 1) {
		p.reply(t, "stdout", i, 0, " ", false)
		if i == 0 {
			p.reply(t, "stderr", 0, 0, "", true)
		}
	}
	got := receive(t, ch)
	check(t, got.err)
	if !got.More || !got.Partial || p.point(t, p.k).Stdout != 0 {
		t.Fatal("unbounded turn or confirmed a partial line")
	}
}

func TestRotationQuantum(t *testing.T) {
	p := newOutputPeer(t)
	n := int64(len(streamMore))
	s := wire.Process{Number: p.k.Process, Stdout: wire.Stream{End: 8*n + 1}}
	ch := p.pass(t, outputPass{}, p.k)
	watch := startPeer(t, p.l, p.b.Instance)
	listed(t, watch, s)
	p.c = startPeer(t, p.l, p.b.Instance)
	for i := range int64(8) {
		data := streamMore
		if i == 7 {
			data += "{"
		}
		p.reply(t, "stdout", i*n, i*n, data, false)
		p.reply(t, "stderr", 0, 0, "", false)
	}
	prev := finishPass(t, ch, true)
	// A complete prefix at the turn boundary still needs confirmation.
	ch = p.pass(t, prev, p.k)
	listed(t, watch, s)
	p.reply(t, "stdout", 8*n, 8*n, "{", false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.reply(t, "stdout", 8*n+1, 8*n, "", false)
	p.reply(t, "stderr", 0, 0, "", false)
	prev = finishPass(t, ch, false)
	if len(p.live) != 8 || len(p.m.output) != 0 {
		t.Fatal("bad turn boundary")
	}
	// EOF without growth must also revisit the suffix and confirm it.
	s.Stdout.EOF = true
	ch = p.pass(t, prev, p.k)
	listed(t, watch, s)
	p.reply(t, "stdout", 8*n, 8*n, "{", false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.reply(t, "stdout", 8*n+1, 8*n, "", true)
	p.reply(t, "stderr", 0, 0, "", false)
	if !finishPass(t, ch, false).seen[p.k].Capped {
		t.Fatal("missed truncation")
	}
}

func TestRotationScan(t *testing.T) {
	p := newOutputPeer(t)
	p.save = func(ctx context.Context, k child, in adapter.Input, out adapter.Output, spans ...streamRange) error {
		if out.Stdout == 0 && len(in.Stdout) != 0 {
			t.Error("rescanning incomplete stdout to decode stderr")
		}
		return p.commit(ctx, k, in, out, spans...)
	}
	ch := p.run(t)
	part := strings.Repeat(" ", 64<<10)
	n := int64(len(part))
	for i := range int64(12) {
		p.reply(t, "stdout", i*n, 0, part, false)
		p.reply(t, "stderr", i, i, "x", false)
	}
	p.reply(t, "stdout", 12*n, 0, streamMore, false)
	p.reply(t, "stderr", 12, 12, "", false)
	got := receive(t, ch)
	check(t, got.err)
	if !got.More || len(p.live) != 1 || p.live[0] != strings.Repeat(part, 12)+streamMore || p.point(t, p.k).Stderr != 12 {
		t.Fatal("long split line starved stdout or stderr")
	}
}

func journalPipe(t *testing.T, budget *journal.Budget) (*journal.Stream, *os.File) {
	t.Helper()
	s, w, err := budget.Pipe()
	check(t, err)
	t.Cleanup(func() { w.Close(); s.Forget() })
	return s, w
}

func fillPipe(t *testing.T, s *journal.Stream, w *os.File, data string) {
	t.Helper()
	end := s.Status().End + int64(len(data))
	_, err := w.WriteString(data)
	check(t, err)
	until := time.Now().Add(time.Minute)
	for s.Status().End != end {
		if time.Now().After(until) {
			t.Fatalf("journal stuck at %+v, want end %d", s.Status(), end)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRotationFull(t *testing.T) {
	p := newOutputPeer(t)
	k := p.k
	other := p.claude(t, p.b, secondLine, 2)
	n := int64(len(streamMore))
	budget := journal.New(t.TempDir(), 1+n+3)
	part, w := journalPipe(t, budget)
	empty, _ := journalPipe(t, budget)
	out, stdoutWriter := journalPipe(t, budget)
	diag, stderrWriter := journalPipe(t, budget)
	// Fill the shared journal. Another child has two safe prefixes.
	fillPipe(t, part, w, "{")
	fillPipe(t, out, stdoutWriter, streamMore)
	fillPipe(t, diag, stderrWriter, "abc")
	if !part.Status().Full {
		t.Fatal("journal did not fill")
	}
	ch := p.pass(t, outputPass{}, k, other)
	watch := startPeer(t, p.l, p.b.Instance)
	var exit *int
	list := func() {
		t.Helper()
		listed(t, watch, wire.Process{Number: k.Process, Exit: exit, Stdout: part.Status(), Stderr: empty.Status()},
			wire.Process{Number: other.Process, Stdout: out.Status(), Stderr: diag.Status()})
	}
	list()
	p.c = startPeer(t, p.l, p.b.Instance)
	read := func(s *journal.Stream, stream string, offset, consumed int64) {
		t.Helper()
		p.wantRead(t, stream, offset, consumed)
		check(t, wire.Write(p.c, s.Read(offset, consumed)))
	}
	split := func() {
		t.Helper()
		read(part, "stdout", 0, 0)
		read(empty, "stderr", 0, 0)
		read(part, "stdout", part.Status().End, 0)
		read(empty, "stderr", 0, 0)
	}
	split()
	p.k = other
	read(out, "stdout", 0, 0)
	read(diag, "stderr", 0, 0)
	read(out, "stdout", n, n)
	read(diag, "stderr", 3, 3)
	p.k = k
	prev := finishPass(t, ch, true)
	ch = p.pass(t, prev, k, other)
	list()
	prev = finishPass(t, ch, false)
	if len(prev.Stalled) != 0 || part.Status().Full || !slices.Equal(p.live, []string{streamMore}) {
		t.Fatal("declared stall before confirming all safe bytes")
	}

	// The first child looks stuck on the next watch. A later child
	// still has a safe prefix, so defer any stall until after it runs.
	fillPipe(t, diag, stderrWriter, strings.Repeat("x", int(n+3)))
	ch = p.pass(t, prev, k, other)
	list()
	p.k = other
	read(out, "stdout", n, n)
	read(diag, "stderr", 3, 3)
	read(out, "stdout", n, n)
	read(diag, "stderr", n+6, n+6)
	p.k = k
	prev = finishPass(t, ch, true)
	if len(prev.Stalled) != 0 || part.Status().Full {
		t.Fatal("false stall while confirming late data")
	}

	// Refill the freed space with only an incomplete line. Recovery
	// stays closed to ordinary sends but cleanup must still work.
	fillPipe(t, part, w, strings.Repeat(" ", int(n+3)))
	ch = p.pass(t, prev, k, other)
	list()
	split()
	prev = finishPass(t, ch, true)
	if len(prev.Stalled) != 0 {
		t.Fatal("exposed stall before fresh watch")
	}
	ch = p.pass(t, prev, k, other)
	list()
	prev = finishPass(t, ch, false)
	if !slices.Equal(prev.Stalled, []child{k}) || !part.Status().Full {
		t.Fatalf("missing or wrong stalled child: %+v", prev.Stalled)
	}
	barred(t, p.r)
	admit(p.r)
	ch = p.pass(t, prev, k, other)
	list()
	prev = finishPass(t, ch, false)
	barred(t, p.r)
	ctx := t.Context()
	unexpected := func(context.Context, child) error { t.Fatal("unverified cleanup"); return nil }
	if err := prev.cleanup(ctx, other, unexpected); !errors.Is(err, errStale) {
		t.Fatalf("cleanup of unrelated child: %v", err)
	}

	stop := attempt(func() error {
		return prev.cleanup(ctx, k, func(ctx context.Context, k child) error {
			got, send, err := p.saveLine(ctx, k, request{Source: "device", Key: "stop", Kind: "stop"}, nil, nil)
			if err != nil {
				return err
			}
			if send || got.State != "local" {
				return errors.New("stop sent a new interrupt during recovery")
			}
			if err := p.r.client.CloseInput(ctx, k.Process); err != nil {
				return err
			}
			return p.r.client.Signal(ctx, k.Process, syscall.SIGTERM, true)
		})
	})
	for _, op := range []string{"close", "signal"} {
		inputFrame(t, p.c, op, k, 0, nil)
		check(t, wire.Write(p.c, wire.Reply{}))
	}
	check(t, receive(t, stop))
	if !part.Status().Full {
		t.Fatal("stop discarded unread output")
	}
	// A descendant can still have the pipe open after exit.
	exit = new(-15)
	ch = p.pass(t, prev, k, other)
	list()
	prev = finishPass(t, ch, false)
	discard := attempt(func() error {
		return prev.cleanup(ctx, k, func(ctx context.Context, k child) error {
			return p.r.release(ctx, k, prev, true)
		})
	})
	for { // what is given up is saved first
		var q wire.Request
		check(t, wire.Read(p.c, &q))
		if q.Op != "read" || q.Process != k.Process {
			if q.Op != "forget" || q.Process != k.Process {
				t.Fatalf("got %s of process %d", q.Op, q.Process)
			}
			break
		}
		s := part
		if q.Stream == "stderr" {
			s = empty
		}
		check(t, wire.Write(p.c, s.Read(q.Offset, q.Consumed)))
	}
	var recorded bool
	check(t, p.db.DB.QueryRow(`SELECT count(*)=2 FROM box_stream_ranges JOIN box_processes USING(box,instance,process)
		WHERE kind='loss' AND start_offset=0 AND end_offset IS NULL AND forget_state='pending' AND process=?`, k.Process).Scan(&recorded))
	if !recorded {
		t.Fatal("forgot before recording loss and pending forget")
	}
	part.Forget()
	empty.Forget()
	check(t, wire.Write(p.c, wire.Reply{}))
	check(t, receive(t, discard))
	if out.Status().Full {
		t.Fatal("discard did not unblock the journal")
	}
	if err := prev.cleanup(ctx, k, unexpected); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale binding after discard: %v", err)
	}
	barred(t, p.r)
}

func TestRotationWatchGap(t *testing.T) {
	p := newOutputPeer(t)
	n := int64(len(streamMore))
	s := wire.Process{Number: p.k.Process, Stdout: wire.Stream{End: n + 1}}
	ch := p.pass(t, outputPass{}, p.k)
	watch := startPeer(t, p.l, p.b.Instance)
	listed(t, watch, s)
	p.c = startPeer(t, p.l, p.b.Instance)
	p.reply(t, "stdout", 0, 0, streamMore+"{", false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.reply(t, "stdout", n+1, n, "", false)
	p.reply(t, "stderr", 0, 0, "", false)
	prev := finishPass(t, ch, false)

	// Only Gap changes. Revisit the unreadable suffix at the saved position.
	s.Stdout.Gap = true
	ch = p.pass(t, prev, p.k)
	listed(t, watch, s)
	p.wantRead(t, "stdout", n, n)
	check(t, wire.Write(p.c, wire.Reply{Error: "gap: read failed", First: n}))
	p.reply(t, "stderr", 0, 0, "", false)
	got := finishPass(t, ch, false)
	var fault bool
	check(t, p.db.DB.QueryRow(`SELECT kind='fault' AND code='gap' AND stream='stdout'
		AND start_offset=? AND end_offset IS NULL FROM box_stream_ranges`, n).Scan(&fault))
	if !fault || !got.seen[p.k].Stdout.Stalled || p.point(t, p.k).Stdout != n {
		t.Fatal("watch gap did not stall stdout at the committed prefix")
	}
}

func TestUnreadLimit(t *testing.T) {
	p := readyPeer(t)
	p.exec(t, "UPDATE box_processes SET adapter_version=90, adapter_state=x'61'")
	s := wire.Process{Number: p.k.Process, Stdout: wire.Stream{End: 1}}
	ch := p.visit(t, outputPass{}, s)
	p.reply(t, "stdout", 0, 0, "x", false)
	p.reply(t, "stderr", 0, 0, "", false)
	prev := finishPass(t, ch, false)
	for _, n := range []int64{unreadLimit - 2, unreadLimit - 1} {
		s.Stderr.End = n
		ch = p.visit(t, prev, s)
		if n == unreadLimit-1 { // the box is asked first
			p.reply(t, "stdout", 1, 0, "", false)
			p.reply(t, "stderr", n, 0, "", false)
		}
		prev = finishPass(t, ch, false)
		a, err := readAgent(t.Context(), p.db, p.b.ID, firstLine)
		check(t, err)
		if n < unreadLimit-1 {
			if a.Driver.CutOff != "" || a.Driver.Reason != "output_unusable" {
				t.Fatal(a.Driver)
			}
		} else if a.Driver.CutOff != "limit" || a.Driver.State != "stopping" || a.Driver.UserStopped {
			t.Fatal(a.Driver)
		}
	}
}

// suspendedUnconfirmed has the agent suspended by the read that saved its first
// line, so that the box never heard of that line being saved.
func suspendedUnconfirmed(t *testing.T, p *releasePeer) outputPass {
	t.Helper()
	ch := p.visit(t, outputPass{}, wire.Process{Stdout: wire.Stream{End: int64(len(streamMore))}})
	p.reply(t, "stdout", 0, 0, streamMore, false)
	p.wantRead(t, "stderr", 0, 0)
	check(t, wire.Write(p.c, wire.Reply{Error: "gap: read failed"}))
	pass := finishPass(t, ch, false)
	if got := pass.seen[p.k]; !got.Capped || got.savedOut != int64(len(streamMore)) {
		t.Fatalf("not suspended with its first line saved: %+v", got)
	}
	p.status(t, p.k, "ready/open")
	return pass
}

// holds answers the hub's question with where the box's output begins.
func (p *releasePeer) holds(t *testing.T, end, first int64) {
	t.Helper()
	p.wantRead(t, "stdout", end, int64(len(streamMore)))
	check(t, wire.Write(p.c, wire.Reply{First: first}))
}

// The box pauses a stream by what was confirmed, before the hub counts as much
// unread. The hub confirms what it saved, and stops the agent at the limit alone.
func TestUnreadLimitEarlyPause(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "suspended", true: "restored"}[restart], func(t *testing.T) {
			p := readyPeer(t)
			n := int64(len(streamMore))
			prev := suspendedUnconfirmed(t, p)
			if restart {
				p.restart(t)
				p.watch, prev = nil, outputPass{}
			}
			s := wire.Process{Stdout: wire.Stream{End: unreadLimit, Paused: true}}
			ch := p.visit(t, prev, s)
			p.holds(t, unreadLimit, n)
			prev = finishPass(t, ch, true)
			p.status(t, p.k, "ready/open")

			// Now the stream goes on. It is asked about once more, at the limit.
			s.Stdout = wire.Stream{End: unreadLimit + n - 1}
			prev = finishPass(t, p.visit(t, prev, s), false)
			p.status(t, p.k, "ready/open")
			s.Stdout = wire.Stream{End: unreadLimit + n, Paused: true}
			ch = p.visit(t, prev, s)
			p.holds(t, unreadLimit+n, n)
			finishPass(t, ch, false)
			p.status(t, p.k, "ready/closing")
		})
	}
}

// A pause the watch saw may have ended by the time a later read in the same visit
// suspends the agent.
func TestUnreadLimitStalePause(t *testing.T) {
	p := readyPeer(t)
	n := int64(len(streamMore))
	ch := p.visit(t, outputPass{}, wire.Process{Stdout: wire.Stream{End: unreadLimit, Paused: true}})
	p.reply(t, "stdout", 0, 0, streamMore, false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.wantRead(t, "stdout", n, n) // which makes room
	check(t, wire.Write(p.c, wire.Reply{Error: "gap: read failed", First: n}))
	p.reply(t, "stderr", 0, 0, "", false)
	p.holds(t, unreadLimit, n)
	finishPass(t, ch, true)
	p.status(t, p.k, "ready/open")
}

// Discarding for a full box can seem to fail, and still reach the box after the
// next watch. What the hub then counts as unread is gone, and doesn't stop the agent.
func TestUnreadLimitLateDiscard(t *testing.T) {
	p := readyPeer(t)
	n := int64(len(streamMore))
	const dropped = unreadLimit / 2
	prev := suspendedUnconfirmed(t, p)
	ch := p.visit(t, prev, wire.Process{Stdout: wire.Stream{End: dropped, Full: true}})
	var q wire.Request
	check(t, wire.Read(p.c, &q))
	if q.Op != "read" || q.Offset != dropped || q.Consumed != dropped {
		t.Fatalf("got %+v, want all discarded", q)
	}
	check(t, p.c.Close()) // the box has the request, and the hub no answer
	p.c = nil
	prev = finishPass(t, ch, false)

	s := wire.Process{Stdout: wire.Stream{End: unreadLimit + n, Paused: true}}
	failed := func(first int64) {
		t.Helper()
		p.wantRead(t, "stdout", s.Stdout.End, n)
		check(t, wire.Write(p.c, wire.Reply{Error: "gap: read failed", First: first}))
	}
	ch = p.visit(t, prev, s)
	failed(0) // which doesn't say that it's gone
	prev = finishPass(t, ch, false)
	p.status(t, p.k, "ready/open")
	ch = p.visit(t, prev, s)
	p.holds(t, s.Stdout.End, dropped)
	prev = finishPass(t, ch, true)
	p.status(t, p.k, "ready/open")
	// At the limit a journal that failed, but says where the rest begins, will do.
	s.Stdout = wire.Stream{End: dropped + unreadLimit, Paused: true}
	ch = p.visit(t, prev, s)
	failed(dropped)
	finishPass(t, ch, false)
	p.status(t, p.k, "ready/closing")
}

// A suspended agent that writes on is paused by the box at its stream's limit.
// That must let it reach the hub's own limit, even where the last confirmation
// trails the saved offset, and not cost another suspended agent its output.
func TestUnreadLimitAtStreamLimit(t *testing.T) {
	if journal.StreamLimit < unreadLimit {
		t.Fatalf("the box stops a stream at %d, before the hub's limit of %d", journal.StreamLimit, unreadLimit)
	}
	budget := journal.New(t.TempDir(), 256<<20)
	flood, w := journalPipe(t, budget)
	beside, besideWriter := journalPipe(t, budget)
	const diag = "saved, not confirmed"
	fillPipe(t, flood, w, diag)
	fillPipe(t, beside, besideWriter, diag)

	p := readyPeer(t)
	k, other := p.k, p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_processes SET adapter_version=90, adapter_state=x'61'") // suspends both
	ch := p.pass(t, outputPass{}, k, other)
	watch := startPeer(t, p.l, p.b.Instance)
	list := func(full bool) {
		t.Helper()
		a, b := flood.Status(), beside.Status()
		a.Full, b.Full = a.Full || full, b.Full || full
		listed(t, watch, wire.Process{Number: k.Process, Stdout: wire.Stream{End: 1}, Stderr: a},
			wire.Process{Number: other.Process, Stdout: wire.Stream{End: 1}, Stderr: b})
	}
	list(false)
	p.c = startPeer(t, p.l, p.b.Instance)
	for _, k := range []child{k, other} {
		p.k = k
		p.reply(t, "stdout", 0, 0, "x", false)
		p.reply(t, "stderr", 0, 0, diag, false)
	}
	prev := finishPass(t, ch, false)
	for _, k := range []child{k, other} {
		if got := prev.seen[k]; !got.Capped || got.automatic || got.savedErr != int64(len(diag)) {
			t.Fatalf("not suspended with its stderr saved: %+v", got)
		}
	}

	go func() {
		chunk := make([]byte, 1<<20)
		for { // until the pipe is closed
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}()
	until(t, "the stream to pause", func() bool { return flood.Status().Paused })
	if got := flood.Status(); got.Full || got.End != journal.StreamLimit {
		t.Fatalf("paused at %+v", got)
	}
	fillPipe(t, beside, besideWriter, "more")
	if got := beside.Status(); got.Full || got.Paused {
		t.Fatalf("the neighbour is at %+v", got)
	}
	// The box counts what was saved and not confirmed. The hub confirms it, and the
	// stream goes on to the hub's own limit. The neighbour isn't asked for anything.
	n := int64(len(diag))
	confirm := func() {
		t.Helper()
		p.k = k
		p.reply(t, "stdout", 1, 0, "", false)
		end := flood.Status().End
		p.wantRead(t, "stderr", end, n)
		check(t, wire.Write(p.c, flood.Read(end, n)))
	}
	ch = p.pass(t, prev, k, other)
	list(false)
	confirm()
	prev = finishPass(t, ch, true)
	p.status(t, k, "ready/open")
	until(t, "the stream to pause again", func() bool { return flood.Status().End == journal.StreamLimit+n })
	ch = p.pass(t, prev, k, other)
	list(false)
	confirm()
	prev = finishPass(t, ch, false)
	for _, c := range []struct{ agent, cutOff string }{{firstLine, "limit"}, {secondLine, ""}} {
		a, err := readAgent(t.Context(), p.db, p.b.ID, c.agent)
		check(t, err)
		if a.Driver.CutOff != c.cutOff {
			t.Errorf("%s: %+v, want cut off by %q", c.agent, a.Driver, c.cutOff)
		}
	}

	// A full box still has what both hold discarded.
	ch = p.pass(t, prev, k, other)
	list(true)
	for _, want := range []wire.Request{
		{Process: k.Process, Stream: "stdout", Offset: 1},
		{Process: k.Process, Stream: "stderr", Offset: flood.Status().End},
		{Process: other.Process, Stream: "stdout", Offset: 1},
		{Process: other.Process, Stream: "stderr", Offset: beside.Status().End},
	} {
		var q wire.Request
		check(t, wire.Read(p.c, &q))
		if q.Op != "read" || q.Process != want.Process || q.Stream != want.Stream || q.Offset != want.Offset || q.Consumed != want.Offset {
			t.Fatalf("got %+v, want all of %+v confirmed", q, want)
		}
		check(t, wire.Write(p.c, wire.Reply{First: q.Consumed}))
	}
	finishPass(t, ch, true)
}

// A restored database can be many journal lengths behind both pipes.
// Count only retained bytes, even when reopening an existing suspension.
func TestUnreadLimitAfterGap(t *testing.T) {
	p := readyPeer(t)
	const old = 70 << 20
	s := wire.Process{Stdout: wire.Stream{End: old}, Stderr: wire.Stream{End: old}}
	ch := p.visit(t, outputPass{}, s)
	for _, stream := range []string{"stdout", "stderr"} {
		p.wantRead(t, stream, 0, 0)
		check(t, wire.Write(p.c, wire.Reply{Error: "gap", First: old}))
	}
	finishPass(t, ch, false)
	p.status(t, p.k, "ready/open")

	s.Stdout.End += unreadLimit / 2
	s.Stderr.End += unreadLimit/2 - 1
	first := func() {
		t.Helper()
		p.wantRead(t, "stdout", s.Stdout.End, 0)
		check(t, wire.Write(p.c, wire.Reply{First: old}))
		p.wantRead(t, "stderr", s.Stderr.End, 0)
		check(t, wire.Write(p.c, wire.Reply{First: old}))
	}
	ch = p.visit(t, outputPass{}, s)
	first()
	prev := finishPass(t, ch, false)
	p.status(t, p.k, "ready/open")
	s.Stderr.End++
	ch = p.visit(t, prev, s)
	first()
	finishPass(t, ch, false)
	p.status(t, p.k, "ready/closing")
}
