package boxes

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

const (
	streamText = `{"type":"stream_event","text":"字"}` + "\n"
	streamMore = `{"type":"assistant"}` + "\n"
)

type outputPeer struct {
	*fixture
	m *Manager
	r *router
	b box
	k child
	l *net.UnixListener
	c net.Conn

	save commitOutput
	live []string
}

func newOutputPeer(t *testing.T) *outputPeer {
	t.Helper()
	m, f := manager(t)
	b, l := f.peer(t, m)
	p := &outputPeer{fixture: f, m: m, r: getRouter(t, m, b), b: b, k: f.claude(t, b, firstLine, 1), l: l}
	p.save = p.commit
	return p
}

// Stand in for Observe. Use the real decoder result and atomically save
// both prefixes, the checkpoint and the facts needed by these tests.
func (p *outputPeer) commit(ctx context.Context, k child, in claude.Input, out claude.Output, faults ...streamRange) error {
	c := in.Checkpoint
	old := checkpoint{c.Stdout, c.Stderr, decoder{c.Version, c.State}}
	stdout := prefix{Bytes: in.Stdout[:out.Stdout]}
	for _, o := range out.Observations {
		stdout.Events = append(stdout.Events, event{End: o.End, Kind: o.Kind, Turn: o.Turn, Question: o.Question, Version: 1, Payload: o.Payload})
		if code, ok := claude.Suspends(o); ok {
			faults = append(faults, streamRange{Stream: "stdout", Code: code, Start: c.Stdout, End: &o.End})
		}
	}
	for _, f := range out.Faults {
		faults = append(faults, streamRange{Stream: f.Stream, Start: f.Offset, Code: f.Code})
	}
	return p.observe(ctx, k, old, stdout, prefix{Bytes: in.Stderr[:out.Stderr]}, decoder{out.Version, out.State}, faults...)
}

func (p *outputPeer) restart(t *testing.T) {
	t.Helper()
	p.m.Close()
	p.reopen(t)
	p.m = lockRoot(t, p.m.runtime)
	check(t, p.m.Attach(p.db))
	p.r, p.c = getRouter(t, p.m, p.b), nil
}

type readResult struct {
	readProgress
	err error
}

func (p *outputPeer) run(t *testing.T) <-chan readResult {
	t.Helper()
	ch := make(chan readResult, 1)
	go func() {
		progress, err := p.r.readOutput(t.Context(), p.k, 0, p.save, func(item claude.Live) {
			point, err := position(t.Context(), p.db.DB, p.k)
			if err != nil || item.End > point.Stdout {
				t.Errorf("live at %d before commit at %d (%v)", item.End, point.Stdout, err)
			}
			p.live = append(p.live, string(item.Frame))
		})
		ch <- readResult{progress, err}
	}()
	if p.c == nil {
		p.c = startPeer(t, p.l, p.b.Instance)
	}
	return ch
}

// Compare each confirmation on the wire to both the expected boundary
// and the SQLite record while the reader is waiting for this reply.
func (p *outputPeer) wantRead(t *testing.T, stream string, offset, consumed int64) {
	t.Helper()
	var q wire.Request
	check(t, wire.Read(p.c, &q))
	c := p.point(t, p.k)
	saved := c.Stdout
	if stream == "stderr" {
		saved = c.Stderr
	}
	if q.Op != "read" || q.Process != p.k.Process || q.Stream != stream || q.Offset != offset || q.Consumed != consumed || q.Consumed != saved {
		t.Fatalf("got %s %d %s %d/%d, want %s %d/%d, saved %d", q.Op, q.Process, q.Stream, q.Offset, q.Consumed, stream, offset, consumed, saved)
	}
}

func (p *outputPeer) reply(t *testing.T, stream string, offset, consumed int64, data string, eof bool) {
	t.Helper()
	p.wantRead(t, stream, offset, consumed)
	check(t, wire.Write(p.c, wire.Reply{Data: []byte(data), First: consumed, EOF: eof}))
}

func drained(t *testing.T, ch <-chan readResult, out, stderr int64) {
	t.Helper()
	got := receive(t, ch)
	check(t, got.err)
	want := readProgress{Stdout: streamProgress{End: out, EOF: true}, Stderr: streamProgress{End: stderr, EOF: true}}
	if got.readProgress != want {
		t.Fatalf("got %+v, want %+v", got.readProgress, want)
	}
}

func TestReadRestart(t *testing.T) {
	p := newOutputPeer(t)
	// Split a multi-byte character. Let stderr advance and lose the
	// confirmation reply after both positions and the state changed.
	n, m := int64(len(streamText)), int64(len(streamMore))
	cut := strings.Index(streamText, "字") + 1
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamMore+streamText[:cut], false)
	p.reply(t, "stderr", 0, 0, "\xff\x00", false)
	p.reply(t, "stdout", m+int64(cut), m, streamText[cut:], false)
	p.wantRead(t, "stderr", 2, 2)
	check(t, p.c.Close())
	refused(t, "lost confirmation", receive(t, ch).err)
	barred(t, p.r)
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", m, m, streamText[:cut], false)
	p.reply(t, "stderr", 2, 2, "x", false)
	p.reply(t, "stdout", m+int64(cut), m, streamText[cut:], false)
	p.reply(t, "stderr", 3, 3, "", false)
	// Each confirmation can also be the next read.
	p.reply(t, "stdout", m+n, m+n, streamMore, false)
	p.reply(t, "stderr", 3, 3, "y", false)
	p.reply(t, "stdout", 2*m+n, 2*m+n, "", false)
	p.reply(t, "stderr", 4, 4, "", false)
	idle := receive(t, ch)
	check(t, idle.err)
	if idle.Stdout.EOF || idle.Stderr.EOF {
		t.Fatal("idle became EOF")
	}
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", 2*m+n, 2*m+n, "", true)
	p.reply(t, "stderr", 4, 4, "", true)
	drained(t, ch, 2*m+n, 4)
	all, err := claude.Decode(claude.Input{Session: firstLine, Stdout: []byte(streamMore + streamText + streamMore), Stderr: []byte("\xff\x00xy")})
	check(t, err)
	p.progress(t, p.k, checkpoint{all.Stdout, all.Stderr, decoder{all.Version, all.State}}, 0)
	if !reflect.DeepEqual(p.live, []string{streamMore, streamText, streamMore}) {
		t.Fatalf("live frames %q", p.live)
	}
}

func TestReadExit(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET exit_code=9")
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, "{", false)
	p.reply(t, "stderr", 0, 0, "", false)
	p.wantRead(t, "stdout", 1, 0)
	check(t, wire.Write(p.c, wire.Reply{Full: true}))
	p.reply(t, "stderr", 0, 0, "", false)
	got := receive(t, ch)
	check(t, got.err)
	if got.Stdout.End != 1 || !got.Stdout.Full || got.Stdout.EOF || got.Stderr.EOF {
		t.Fatalf("split frame after exit: %+v", got)
	}
	p.progress(t, p.k, checkpoint{}, 0)
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", 0, 0, "{", false)
	p.reply(t, "stderr", 0, 0, "1", false)
	p.reply(t, "stdout", 1, 0, "", true)
	p.reply(t, "stderr", 1, 1, "2", false)
	p.reply(t, "stdout", 1, 1, "", true)
	p.reply(t, "stderr", 2, 2, "3", false)
	p.reply(t, "stderr", 3, 3, "", true)
	drained(t, ch, 1, 3)
	var fault bool
	check(t, p.db.DB.QueryRow(`SELECT code='truncated' AND start_offset=0 AND end_offset=1 AND stream='stdout'
		FROM box_stream_ranges WHERE kind='fault'`).Scan(&fault))
	p.decisions(t, p.k, "refused0")
	if !fault || len(p.live) != 0 {
		t.Fatal("missing truncated frame or published partial data")
	}
}

func TestReadRace(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	n := int64(len(streamText))
	// Block the first commit with both streams ahead of their durable
	// positions. No competing visit can start a read yet.
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	p.save = func(ctx context.Context, k child, in claude.Input, out claude.Output, spans ...streamRange) error {
		if in.Checkpoint.Stdout == 0 {
			close(entered)
			<-resume
		}
		return p.commit(ctx, k, in, out, spans...)
	}
	first := p.run(t)
	p.reply(t, "stdout", 0, 0, streamText, false)
	p.reply(t, "stderr", 0, 0, "ab", false)
	receive(t, entered)
	p.progress(t, p.k, checkpoint{}, 0)
	short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	_, err := p.r.readOutput(short, p.k, 0, p.commit, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued cancellation: %v", err)
	}
	second := p.run(t)
	release()
	p.reply(t, "stdout", n, n, streamText, false)
	p.reply(t, "stderr", 2, 2, "c", false)
	p.reply(t, "stdout", 2*n, 2*n, "", true)
	p.reply(t, "stderr", 3, 3, "", true)
	drained(t, first, 2*n, 3)
	p.reply(t, "stdout", 2*n, 2*n, "", true)
	p.reply(t, "stderr", 3, 3, "", true)
	drained(t, second, 2*n, 3)
	if !reflect.DeepEqual(p.live, []string{streamText, streamText}) {
		t.Fatal("duplicated or missing output")
	}
}

func TestReadDetach(t *testing.T) {
	p := newOutputPeer(t)
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamText, false)
	p.wantRead(t, "stderr", 0, 0)
	joined := attempt(func() error { p.r.workers.Wait(); return nil })
	select {
	case <-joined:
		t.Fatal("unregistered read")
	case <-time.After(30 * time.Millisecond):
	}
	runtimeFDs(t, p.m.runtime, 4)
	p.m.detach(p.r)
	startEOF(t, p.c)
	refused(t, "detached read", receive(t, ch).err)
	check(t, receive(t, joined))
	runtimeFDs(t, p.m.runtime, 2)
	p.progress(t, p.k, checkpoint{}, 0)
	_, err := p.r.readOutput(t.Context(), p.k, 0, p.commit, nil)
	if !errors.Is(err, errStale) {
		t.Fatalf("registration after detach: %v", err)
	}
}

func TestReadPin(t *testing.T) {
	p := newOutputPeer(t)
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	p.save = func(ctx context.Context, _ child, _ claude.Input, _ claude.Output, _ ...streamRange) error {
		close(entered)
		<-resume
		return ctx.Err()
	}
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamText, false)
	p.reply(t, "stderr", 0, 0, "a", false)
	receive(t, entered)
	detach := attempt(func() error { p.m.detach(p.r); return nil })
	startEOF(t, p.c)
	runtimeFDs(t, p.m.runtime, 3)
	barred(t, p.r)
	_, err := p.r.readOutput(t.Context(), p.k, 0, p.commit, nil)
	if !errors.Is(err, errStale) {
		t.Fatalf("reader joined after stop: %v", err)
	}
	release()
	refused(t, "cancelled commit", receive(t, ch).err)
	check(t, receive(t, detach))
	runtimeFDs(t, p.m.runtime, 2)
}

func TestReadFailure(t *testing.T) {
	for _, cause := range []string{"rollback", "lost commit", "stdout", "stderr"} {
		t.Run(cause, func(t *testing.T) {
			p := newOutputPeer(t)
			admit(p.r)
			n := int64(len(streamText))
			if cause == "rollback" {
				p.exec(t, `CREATE TRIGGER fail BEFORE UPDATE ON box_processes BEGIN SELECT RAISE(ABORT,'stop'); END`)
			}
			if cause == "lost commit" {
				p.save = func(ctx context.Context, k child, in claude.Input, out claude.Output, spans ...streamRange) error {
					if err := p.commit(ctx, k, in, out, spans...); err != nil {
						return err
					}
					return errors.New("lost commit reply")
				}
			}
			ch := p.run(t)
			p.reply(t, "stdout", 0, 0, streamText, false)
			p.reply(t, "stderr", 0, 0, "x", false)
			switch cause {
			case "stdout":
				p.wantRead(t, "stdout", n, n)
				check(t, p.c.Close())
			case "stderr":
				p.reply(t, "stdout", n, n, "", true)
				p.wantRead(t, "stderr", 1, 1)
				check(t, p.c.Close())
			}
			got := receive(t, ch)
			if got.err == nil || got.readProgress != (readProgress{}) {
				t.Fatalf("failure returned progress: %+v", got)
			}
			barred(t, p.r)
			if cause == "rollback" {
				p.progress(t, p.k, checkpoint{}, 0)
				p.exec(t, "DROP TRIGGER fail")
			}
			p.restart(t)
			p.save = p.commit
			ch = p.run(t)
			if cause == "rollback" {
				p.reply(t, "stdout", 0, 0, streamText, false)
				p.reply(t, "stderr", 0, 0, "x", false)
			}
			p.reply(t, "stdout", n, n, "", true)
			p.reply(t, "stderr", 1, 1, "", true)
			drained(t, ch, n, 1)
			if cause == "lost commit" && len(p.live) != 0 || cause != "lost commit" && !reflect.DeepEqual(p.live, []string{streamText}) {
				t.Fatalf("unexpected live frames %q", p.live)
			}
		})
	}
}

func TestReadProtocol(t *testing.T) {
	for _, tc := range []struct {
		name  string
		at    int64
		reply wire.Reply
	}{
		{"private error", 0, wire.Reply{Error: "private"}},
		{"too long", 0, wire.Reply{Data: make([]byte, 65537)}},
		{"overflow", math.MaxInt64, wire.Reply{First: math.MaxInt64, Data: []byte("x")}},
		{"invalid confirmation", 1, wire.Reply{EOF: true}},
		{"data at EOF", 0, wire.Reply{Data: []byte("x"), EOF: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newOutputPeer(t)
			admit(p.r)
			p.exec(t, "UPDATE box_processes SET stdout_consumed=?", tc.at)
			ch := p.run(t)
			p.wantRead(t, "stdout", tc.at, tc.at)
			check(t, wire.Write(p.c, tc.reply))
			got := receive(t, ch)
			if got.err == nil || strings.Contains(got.err.Error(), "private") {
				t.Fatal("read error ignored or leaked")
			}
			barred(t, p.r)
			p.progress(t, p.k, checkpoint{Stdout: tc.at}, 0)
		})
	}
}

// Observe can stop at a refused effect even when Decode read farther.
// Frame two must be decoded again with the state saved for frame one.
func TestReadShortCommit(t *testing.T) {
	p := newOutputPeer(t)
	const reset = `{"type":"conversation_reset"}` + "\n"
	n := int64(len(reset))
	end := n + int64(len(streamText))
	calls := 0
	p.save = func(ctx context.Context, k child, in claude.Input, d claude.Output, spans ...streamRange) error {
		calls++
		if !in.StderrEOF || in.StdoutEOF {
			return errors.New("wrong stream ended")
		}
		switch calls {
		case 1:
			if len(d.Live) != 1 || d.Stdout != end {
				return errors.New("missing read-ahead")
			}
			in.Stdout = in.Stdout[:n]
			var err error
			d, err = claude.Decode(in)
			if err != nil {
				return err
			}
		case 2:
			if in.Checkpoint.Stdout != n || in.Version == 0 || string(in.Stdout) != streamText || len(p.live) != 0 {
				return errors.New("crossed the committed boundary")
			}
		}
		return p.commit(ctx, k, in, d, spans...)
	}
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, reset+streamText, false)
	p.reply(t, "stderr", 0, 0, "", true)
	p.reply(t, "stdout", end, end, streamMore, false)
	end += int64(len(streamMore))
	p.reply(t, "stdout", end, end, "", true)
	drained(t, ch, end, 0)
	if calls != 3 || !reflect.DeepEqual(p.live, []string{streamText, streamMore}) {
		t.Fatalf("commits %d, live %q", calls, p.live)
	}
	p.decisions(t, p.k, "refused0")
}

func TestReadGap(t *testing.T) {
	for _, tc := range []struct {
		stream string
		reply  wire.Reply
		end    int
	}{
		{"stdout", wire.Reply{Error: "gap", First: 12}, 12},
		{"stdout", wire.Reply{Error: "gap: private"}, -1},
		{"stderr", wire.Reply{Error: "invalid offset"}, -1},
	} {
		t.Run(tc.reply.Error, func(t *testing.T) {
			p := newOutputPeer(t)
			ch := p.run(t)
			failed, safe := "stdout", "stderr"
			data := "x"
			if tc.stream == "stderr" {
				failed, safe, data = "stderr", "stdout", streamMore
				p.reply(t, safe, 0, 0, data, false)
			}
			p.wantRead(t, failed, 0, 0)
			check(t, wire.Write(p.c, tc.reply))
			if failed == "stdout" {
				p.reply(t, safe, 0, 0, data, false)
			}
			n := int64(len(data))
			p.reply(t, safe, n, n, data, false)
			p.reply(t, safe, 2*n, 2*n, "", true)
			got := receive(t, ch)
			check(t, got.err)
			bad, good := got.Stdout, got.Stderr
			if failed == "stderr" {
				bad, good = good, bad
			}
			if bad != (streamProgress{Stalled: true}) || good != (streamProgress{End: 2 * n, EOF: true}) {
				t.Fatalf("gap result %+v", got)
			}
			var fault bool
			check(t, p.db.DB.QueryRow(`SELECT stream=? AND kind='fault' AND start_offset=0 AND code='gap'
				AND coalesce(end_offset,-1)=? AND reason='' FROM box_stream_ranges`, failed, tc.end).Scan(&fault))
			if !fault {
				t.Fatal("incorrect gap")
			}
		})
	}
}

func TestReadState(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET adapter_version=90, adapter_state=x'61'")
	p.save = func(ctx context.Context, k child, in claude.Input, d claude.Output, spans ...streamRange) error {
		if in.Checkpoint.Stderr > 0 && len(in.Stdout) > 0 {
			return errors.New("repeated stalled stdout while draining stderr")
		}
		return p.commit(ctx, k, in, d, spans...)
	}
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamText, false)
	p.reply(t, "stderr", 0, 0, "x", false)
	p.reply(t, "stderr", 1, 1, "y", false)
	p.reply(t, "stderr", 2, 2, "", true)
	got := receive(t, ch)
	check(t, got.err)
	if !got.Stdout.Stalled || got.Stdout.EOF || !got.Stderr.EOF || len(p.live) != 0 {
		t.Fatalf("bad state %+v", got)
	}
	p.progress(t, p.k, checkpoint{0, 2, decoder{90, []byte("a")}}, 0)
	var code string
	check(t, p.db.DB.QueryRow("SELECT code FROM box_stream_ranges WHERE stream='stdout' AND start_offset=0").Scan(&code))
	if code != "state" {
		t.Fatalf("state fault %q", code)
	}
}

func TestReadBinding(t *testing.T) {
	p := newOutputPeer(t)
	other := p.claude(t, p.b, secondLine, 2)
	foreign, _ := p.peer(t, p.m)
	another := p.claude(t, foreign, firstLine, 1)
	refuse := func(k child) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := p.r.readOutput(ctx, k, 0, p.commit, nil)
		if err == nil || ctx.Err() != nil {
			t.Fatalf("invalid binding reached the socket: %+v, %v", k, err)
		}
	}
	refuse(another)
	refuse(p.worker(t, p.b, "", 3, 3))
	s := p.fixture.save(t, p.b, agentIntent("other", "other", firstLine), 4)
	check(t, p.settleStart(t.Context(), s.startKey, "started", 4))
	refuse(child{s.startKey, 4})
	wrong := p.k
	wrong.Instance = "replacement"
	if _, err := p.r.readOutput(t.Context(), wrong, 0, p.commit, nil); !errors.Is(err, errStale) {
		t.Fatalf("wrong instance: %v", err)
	}
	for _, alter := range []func(*child){
		func(k *child) { k.Process = other.Process },
		func(k *child) { k.ID = other.ID },
		func(k *child) { k.Job = other.Job },
	} {
		k := p.k
		alter(&k)
		refuse(k)
	}
	p.exec(t, "UPDATE box_drivers SET disposition='ended' WHERE box=? AND job=?", p.k.Box, p.k.Job)
	refuse(p.k)
	p.r.local.runtime += "/elsewhere"
	refuse(other)

	for _, state := range []string{"pending", "forgotten"} {
		t.Run("forget/"+state, func(t *testing.T) {
			p := newOutputPeer(t)
			admit(p.r)
			p.exec(t, "UPDATE box_processes SET forget_state=?", state)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, err := p.r.readOutput(ctx, p.k, 0, p.commit, nil); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("expected to skip child before dialing: %v", err)
			}
			// Skipping a stale visit must leave admission open.
			_, done, err := p.r.begin(t.Context(), true)
			check(t, err)
			done()
		})
	}
}

func TestReadQuestion(t *testing.T) {
	p := newOutputPeer(t)
	const start = `{"type":"command_lifecycle","state":"started","command_uuid":"` + secondLine + `"}` + "\n"
	const ask = `{"type":"control_request","request_id":"` + firstLine + `","request":{"subtype":"can_use_tool","tool_use_id":"use"}}` + "\n"
	n, end := int64(len(start)), int64(len(start)+len(ask))
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, start+ask[:4], false)
	p.reply(t, "stderr", 0, 0, "x", false)
	p.reply(t, "stdout", n+4, n, "", false)
	p.reply(t, "stderr", 1, 1, "", false)
	check(t, receive(t, ch).err)
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", n, n, ask, false)
	p.reply(t, "stderr", 1, 1, "y", false)
	p.wantRead(t, "stdout", end, end)
	check(t, p.c.Close())
	refused(t, "lost question confirmation", receive(t, ch).err)
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", end, end, "", true)
	p.reply(t, "stderr", 2, 2, "", true)
	drained(t, ch, end, 2)
	var once bool
	check(t, p.db.DB.QueryRow(`SELECT count(*)=1 AND question=? AND turn=? AND end_offset=?
		FROM box_events WHERE kind='question'`, firstLine, secondLine, end).Scan(&once))
	if !once {
		t.Fatal("lost, repeated or misattributed question")
	}
}

func TestReadFinalSuffix(t *testing.T) {
	p := newOutputPeer(t)
	// The last read is empty on both pipes. Only the following read
	// can confirm the newly committed truncated frame.
	ch := p.run(t)
	part := strings.Repeat("x", 64<<10)
	n := int64(len(part))
	p.reply(t, "stdout", 0, 0, part, false)
	p.reply(t, "stderr", 0, 0, "", true)
	p.reply(t, "stdout", n, 0, "", true)
	p.reply(t, "stdout", n, n, "", true)
	drained(t, ch, n, 0)
	p.decisions(t, p.k, "refused0")
}

func TestReadIndependent(t *testing.T) {
	p := newOutputPeer(t)
	other := p.claude(t, p.b, secondLine, 2)
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	p.save = func(ctx context.Context, k child, in claude.Input, d claude.Output, spans ...streamRange) error {
		close(entered)
		<-resume
		return p.commit(ctx, k, in, d, spans...)
	}
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, streamMore, false)
	p.reply(t, "stderr", 0, 0, "", true)
	receive(t, entered)
	q := &outputPeer{fixture: p.fixture, r: p.r, k: other, c: p.c, save: p.commit}
	second := q.run(t)
	q.reply(t, "stdout", 0, 0, "", true)
	q.reply(t, "stderr", 0, 0, "x", false)
	q.reply(t, "stderr", 1, 1, "", true)
	drained(t, second, 0, 1)
	release()
	n := int64(len(streamMore))
	p.reply(t, "stdout", n, n, "", true)
	drained(t, ch, n, 0)
}

func TestReadCommitMismatch(t *testing.T) {
	for _, edit := range []string{"stdout_consumed=1", "stdout_consumed=0", "stdout_consumed=99", "stderr_consumed=0"} {
		t.Run(edit, func(t *testing.T) {
			p := newOutputPeer(t)
			calls := 0
			p.save = func(ctx context.Context, k child, in claude.Input, d claude.Output, spans ...streamRange) error {
				calls++
				if calls != 1 {
					return errors.New("decoded past a bad checkpoint")
				}
				if err := p.commit(ctx, k, in, d, spans...); err != nil {
					return err
				}
				_, err := p.db.DB.ExecContext(ctx, "UPDATE box_processes SET "+edit)
				return err
			}
			ch := p.run(t)
			p.reply(t, "stdout", 0, 0, streamText, false)
			p.reply(t, "stderr", 0, 0, "x", false)
			if got := receive(t, ch); !errors.Is(got.err, errStale) || len(p.live) != 0 {
				t.Fatalf("unexpected publication or confirmation: %+v", got)
			}
		})
	}
}

func TestReadIdleGap(t *testing.T) {
	p := newOutputPeer(t)
	ch := p.run(t)
	p.wantRead(t, "stdout", 0, 0)
	check(t, wire.Write(p.c, wire.Reply{Error: "gap", First: 7}))
	p.reply(t, "stderr", 0, 0, "", true)
	got := receive(t, ch)
	check(t, got.err)
	if !got.Stdout.Stalled || got.Stdout.EOF || !got.Stderr.EOF {
		t.Fatalf("gap with no progress %+v", got)
	}
	p.progress(t, p.k, checkpoint{}, 0)
	var code string
	check(t, p.db.DB.QueryRow("SELECT code FROM box_stream_ranges WHERE stream='stdout' AND end_offset=7").Scan(&code))
	if code != "gap" {
		t.Fatalf("idle gap fault %q", code)
	}
}
