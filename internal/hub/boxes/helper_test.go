package boxes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// helperBox plays a box for helpers, answering reads, close, signal and
// forget as cmd/noclip-box and internal/box/journal do: bytes given back are
// gone, and a pipe ends only once the helper has. Each start gets the next
// process number from 5, and script says what that run does.
type helperBox struct {
	mu       sync.Mutex
	script   func(client.Command) *helperRun
	runs     map[int]*helperRun
	refuse   string // a start's error
	stop     int    // the request, from 1, during which the hub dies
	acted    bool   // whether the box acts on that one
	die      func()
	requests []wire.Request
	onRead   func() // called at each read, before its reply
	onClose  func() // the same, at each close of an input
}

type helperRun struct {
	out, err  []byte
	pieces    []int // stdout read sizes, in order; the rest in one read
	exit      *int  // nil while running
	unknown   bool
	fail      string // every read's error
	agent     bool   // the box's agent, not a helper
	first     map[string]int64
	forgotten bool
}

// timedOut is a context whose time is up once done is closed.
type timedOut struct {
	context.Context
	done chan struct{}
}

func (c timedOut) Done() <-chan struct{} { return c.done }

func (c timedOut) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// always runs every helper as run.
func always(run helperRun) *helperBox {
	return &helperBox{script: func(client.Command) *helperRun { r := run; return &r }}
}

func (h *helperBox) serve(t *testing.T, l *net.UnixListener, instance string) *helperBox {
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			go func() {
				defer c.Close()
				if wire.Write(c, wire.Hello{Version: wire.Version, Instance: instance}) != nil || wire.Read(c, &wire.Hello{}) != nil {
					return
				}
				for {
					var q wire.Request
					if wire.Read(c, &q) != nil {
						return
					}
					h.mu.Lock()
					last := h.stop == len(h.requests)+1
					h.mu.Unlock()
					if last && !h.acted {
						h.die()
						return
					}
					reply := h.reply(q)
					if last {
						h.die()
						return
					}
					if wire.Write(c, reply) != nil {
						return
					}
				}
			}()
		}
	}()
	return h
}

func (h *helperBox) reply(q wire.Request) wire.Reply {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, q)
	switch {
	case q.Op == "start" && h.refuse != "":
		return wire.Reply{Outcome: "notStarted", Error: h.refuse}
	case q.Op == "start":
		if h.runs == nil {
			h.runs = make(map[int]*helperRun)
		}
		n := 5 + len(h.runs)
		h.runs[n] = h.script(client.Command{Args: q.Args, Env: q.Env, Dir: q.Dir})
		h.runs[n].first = make(map[string]int64)
		return wire.Reply{Outcome: "started", Process: n}
	case q.Op == "list":
		var r wire.Reply
		for _, n := range slices.Sorted(maps.Keys(h.runs)) {
			if p := h.runs[n]; !p.forgotten {
				r.Processes = append(r.Processes, wire.Process{Number: n, Exit: p.exit, ExitUnknown: p.unknown})
			}
		}
		return r
	}
	p := h.runs[q.Process]
	if p == nil || p.forgotten {
		return wire.Reply{Error: "unknown process"}
	}
	ended := p.exit != nil || p.unknown
	switch q.Op {
	case "signal":
		p.exit = new(-q.Signal)
	case "forget":
		if !ended {
			return wire.Reply{Error: "process running"}
		}
		p.forgotten = true
	case "close":
		if h.onClose != nil {
			h.onClose()
		}
	case "read":
		if h.onRead != nil {
			h.onRead()
		}
		if p.fail != "" {
			return wire.Reply{Error: p.fail}
		}
		data := map[string][]byte{"stdout": p.out, "stderr": p.err}[q.Stream]
		if q.Offset < p.first[q.Stream] {
			return wire.Reply{Error: "gap", First: p.first[q.Stream]}
		}
		if q.Offset > int64(len(data)) || q.Consumed > q.Offset {
			return wire.Reply{Error: "invalid offset"}
		}
		p.first[q.Stream] = max(p.first[q.Stream], q.Consumed)
		n := min(len(data)-int(q.Offset), 64<<10)
		if q.Stream == "stdout" && len(p.pieces) > 0 {
			n, p.pieces = min(n, p.pieces[0]), p.pieces[1:]
		}
		return wire.Reply{Data: data[q.Offset : q.Offset+int64(n)], First: p.first[q.Stream], EOF: ended && int(q.Offset) == len(data)}
	}
	return wire.Reply{}
}

// ran checks the starts so far: want, each in full, with a group SIGKILL
// for each process in killed and every one forgotten.
func (h *helperBox) ran(t *testing.T, want []client.Command, killed ...int) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var starts []client.Command
	var signals []int
	for _, q := range h.requests {
		switch q.Op {
		case "start":
			starts = append(starts, client.Command{Args: q.Args, Env: q.Env, Dir: q.Dir})
		case "signal":
			if signals = append(signals, q.Process); q.Signal != int(syscall.SIGKILL) || !q.Group {
				t.Fatalf("signal %+v", q)
			}
		}
	}
	if !reflect.DeepEqual(starts, want) || !slices.Equal(signals, killed) {
		t.Fatalf("starts %+v, killed %v; want %+v, %v", starts, signals, want, killed)
	}
	for n, p := range h.runs {
		if !p.forgotten && !p.agent {
			t.Fatalf("process %d is still held", n)
		}
	}
}

// helperForgotten checks the record of every helper in the box: its ends,
// positions and durable forget, and no event.
func (f *fixture) helperForgotten(t *testing.T, b box, h *helperBox) {
	t.Helper()
	for n, p := range h.runs {
		if p.agent {
			continue
		}
		var state string
		var out, err int64
		var events int
		check(t, f.db.DB.QueryRow(`SELECT forget_state,stdout_consumed,stderr_consumed,(SELECT count(*) FROM box_events e WHERE e.box=p.box AND e.process=p.process)
			FROM box_processes p WHERE box=? AND process=?`, b.ID, n).Scan(&state, &out, &err, &events))
		if state != "forgotten" || out != int64(len(p.out)) || err != int64(len(p.err)) || events != 0 {
			t.Fatalf("helper %d: %s at %d/%d of %d/%d, %d events", n, state, out, err, len(p.out), len(p.err), events)
		}
	}
}

var helperCommand = client.Command{Args: []string{"/bin/helper", "arg"}, Env: []string{"A=b"}, Dir: "/"}

func runTest(string) (client.Command, error) { return helperCommand, nil }

func TestRunHelper(t *testing.T) {
	const secret = "private-output-sentinel"
	out := []byte(secret + strings.Repeat("x", 100<<10))
	diag := []byte(secret + " on stderr")
	limit := len(out)
	for name, c := range map[string]struct {
		run    helperRun
		limit  int
		want   error
		killed bool
	}{
		"split reads, at the limit": {helperRun{out: out, err: diag, pieces: []int{1, 0, 9, 40000}, exit: new(0)}, limit, nil, false},
		"no output":                 {helperRun{exit: new(0)}, limit, nil, false},
		"a byte over":               {helperRun{out: out, err: diag, exit: new(0)}, limit - 1, errHelperFailed, true},
		"a status":                  {helperRun{out: out, err: diag, exit: new(1)}, limit, errHelperFailed, false},
		"a signal":                  {helperRun{out: out, exit: new(-9)}, limit, errHelperFailed, false},
		"an unknown end":            {helperRun{out: out, unknown: true}, limit, errHelperFailed, false},
		"never ending":              {helperRun{out: out, err: diag}, limit, context.DeadlineExceeded, true},
		"cancelled":                 {helperRun{out: out, err: diag}, limit, context.Canceled, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, b, l, r := claudePeer(t)
			h := always(c.run)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			// The caller leaves or runs out of time once the helper runs:
			// by the clock, that could be before it has started.
			switch c.want {
			case context.DeadlineExceeded:
				late := timedOut{ctx, make(chan struct{})}
				ctx, h.onRead = late, sync.OnceFunc(func() { close(late.done) })
			case context.Canceled:
				h.onRead = cancel
			}
			h.serve(t, l, b.Instance)
			got, err := r.runHelper(ctx, "test", c.limit, runTest)
			if !errors.Is(err, c.want) || c.want == nil && !bytes.Equal(got, c.run.out) || c.want != nil && got != nil {
				t.Fatalf("%d bytes, %v; want %v", len(got), err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Fatal("output in the error")
			}
			var killed []int
			if c.killed {
				killed = []int{5}
			}
			h.ran(t, []client.Command{helperCommand}, killed...)
			f.helperForgotten(t, b, h)
			noSecret(t, f, []byte(secret))
			// The box takes new work after any of these.
			h.mu.Lock()
			h.script = func(client.Command) *helperRun { return &helperRun{out: []byte("next"), exit: new(0)} }
			h.mu.Unlock()
			if got, err := r.runHelper(t.Context(), "test", 4, runTest); err != nil || string(got) != "next" {
				t.Fatalf("the next helper: %q, %v", got, err)
			}
		})
	}
}

// A start the box refuses leaves nothing to clean, and its error reply, like
// a read's, is box data.
func TestRunHelperRefused(t *testing.T) {
	_, f, b, l, r := claudePeer(t)
	h := always(helperRun{out: []byte("out"), exit: new(0)}).serve(t, l, b.Instance)
	bad := errors.New("no command")
	if got, err := r.runHelper(t.Context(), "test", 10, func(home string) (client.Command, error) {
		if home != b.Home {
			t.Errorf("home %q, want %q", home, b.Home)
		}
		return helperCommand, bad
	}); err != bad || got != nil || len(h.requests) != 0 {
		t.Fatalf("no command: %q, %v, %d requests", got, err, len(h.requests))
	}
	h.refuse = "no room"
	if got, err := r.runHelper(t.Context(), "test", 10, runTest); err == nil || got != nil || errors.Is(err, errHelperFailed) {
		t.Fatalf("a refused start: %q, %v", got, err)
	}
	h.mu.Lock()
	h.refuse = ""
	h.mu.Unlock()
	// Another reader took a byte: what follows isn't this output.
	f.exec(t, `CREATE TRIGGER skip AFTER UPDATE OF stdout_consumed ON box_processes WHEN new.stdout_consumed=1
		BEGIN UPDATE box_processes SET stdout_consumed=2 WHERE box=new.box AND process=new.process; END`)
	h.script = func(client.Command) *helperRun { return &helperRun{out: []byte("out"), pieces: []int{1}, exit: new(0)} }
	if got, err := r.runHelper(t.Context(), "test", 10, runTest); !errors.Is(err, errHelperFailed) || got != nil {
		t.Fatalf("output with a byte missing: %q, %v", got, err)
	}
	f.exec(t, "DROP TRIGGER skip")
	// A read the box refuses can't be drained either, which closes the box to
	// new work. Once reads work, cleanHelper finishes.
	h.script = func(client.Command) *helperRun {
		return &helperRun{out: []byte("out"), fail: "private-output-sentinel"}
	}
	if got, err := r.runHelper(t.Context(), "test", 10, runTest); !errors.Is(err, errHelperFailed) || got != nil || strings.Contains(err.Error(), "sentinel") {
		t.Fatalf("a refused read: %q, %v", got, err)
	}
	barred(t, r)
	h.runs[6].fail = ""
	k := child{startKey{Box: b.ID}, 6}
	check(t, f.db.DB.QueryRow("SELECT s.instance,job,start_id FROM box_starts s JOIN box_processes USING(box,instance,process) WHERE process=6").Scan(&k.Instance, &k.Job, &k.ID))
	check(t, r.cleanHelper(t.Context(), k, nil))
	admit(r)
	h.script = func(client.Command) *helperRun { return &helperRun{out: []byte("out"), exit: new(0)} }
	if got, err := r.runHelper(t.Context(), "test", 10, runTest); err != nil || string(got) != "out" {
		t.Fatalf("after it: %q, %v", got, err)
	}
	f.helperForgotten(t, b, h)
}

// The hub dies during each request of a run, before or after the box acts
// on it. After a restart cleanHelper finishes from the saved positions, and
// the box takes a new helper.
func TestRunHelperRestart(t *testing.T) {
	const secret = "private-output-sentinel"
	stop := 2 // 1 is the start itself, which recoverStart settles
	for running := true; running; stop++ {
		for _, acted := range []bool{false, true} {
			m, f, b, l, r := claudePeer(t)
			h := always(helperRun{out: []byte(secret + " and more"), err: []byte(secret), pieces: []int{5, 9}, exit: new(0)})
			var died atomic.Bool
			hub, route := m, r // the ones that die
			h.stop, h.acted, h.die = stop, acted, func() {
				died.Store(true)
				go hub.Close()
				<-route.ctx.Done()
			}
			h.serve(t, l, b.Instance)
			got, err := r.runHelper(t.Context(), "test", 100, runTest)
			h.mu.Lock()
			h.stop = 0
			h.mu.Unlock()
			if !died.Load() {
				if err != nil || string(got) != secret+" and more" {
					t.Fatalf("the whole run: %q, %v", got, err)
				}
				running = false
				break
			}
			m.Close()
			f.reopen(t)
			m = lockRoot(t, m.runtime)
			check(t, m.Attach(f.db))
			r = getRouter(t, m, b)
			k := child{startKey{Box: b.ID}, 5}
			check(t, f.db.DB.QueryRow("SELECT instance,job,start_id FROM box_starts WHERE box=? AND kind='test'", b.ID).Scan(&k.Instance, &k.Job, &k.ID))
			if err := whileWaiting(t.Context(), nil, func() error { return r.cleanHelper(t.Context(), k, nil) }); err != nil {
				t.Fatalf("cleaning after request %d, acted on %t: %v", stop, acted, err)
			}
			f.helperForgotten(t, b, h)
			noSecret(t, f, []byte(secret))
			admit(r)
			if got, err := r.runHelper(t.Context(), "test", 100, runTest); err != nil || string(got) != secret+" and more" {
				t.Fatalf("a helper after request %d: %q, %v", stop, got, err)
			}
			f.helperForgotten(t, b, h)
		}
	}
	if stop < 12 {
		t.Fatalf("only %d requests", stop)
	}
}

// enableClaude lets the box start Claude Code and its helpers. The running
// instance keeps its settings.
func (p *outputPeer) enableClaude(t *testing.T) {
	t.Helper()
	p.exec(t, `UPDATE box_settings SET harnesses='["claude"]' WHERE box=?`, p.b.ID)
	check(t, p.configure(t.Context(), p.b, settings("next")))
	admit(p.r)
}

// A restart cuts a scan off during each of its requests, while an agent runs
// in the same box. Neither cleanup stands in for the other: the agent is
// released only by its own drained exit, before or after the helper is
// cleaned up, and Resume then runs its own scan. An exit without a status,
// the helper's or the agent's, releases no session. The cuts take turns
// through the cases, since each needs a box and a restart.
func TestRunHelperRelease(t *testing.T) {
	cases := []struct {
		name                        string
		clean                       string // when, by the agent: "running", "exited" or "released"
		unknownHelper, unknownAgent bool
	}{
		{name: "cleaned beside the agent", clean: "running"},
		{name: "cleaned before release", clean: "exited"},
		{name: "released before cleanup", clean: "released"},
		{name: "no status from the helper", clean: "exited", unknownHelper: true},
		{name: "no status from the agent", clean: "released", unknownAgent: true},
	}
	cuts, left := 0, map[string]bool{}
	for more := true; more; cuts++ {
		c, stop, acted := cases[cuts%len(cases)], 2+cuts/2, cuts%2 == 1 // request 1 is the start, which recoverStart settles
		t.Run(fmt.Sprintf("%s, cut at request %d, acted on %t", c.name, stop, acted), func(t *testing.T) {
			p := cutScan(t, stop, acted, c.unknownHelper)
			if more = p != nil && !t.Failed(); more {
				left[p.releaseAndResume(t, c.clean, c.unknownAgent)] = true
			}
		})
	}
	// Forget is the last request, so no cut comes after its record.
	if cuts < 20 || !left["kept"] || !left["pending"] || len(left) != 2 {
		t.Fatalf("%d cuts left the helper %v", cuts, left)
	}
}

// cutScan starts a scan beside a running agent. The hub dies during request
// stop, and a new one takes over. It returns nil if the scan had no such
// request.
func cutScan(t *testing.T, stop int, acted, unknown bool) *releasePeer {
	t.Helper()
	p := readyPeer(t)
	p.enableClaude(t)
	p.exec(t, "UPDATE box_starts SET mode=?", claude.ModeNoAsk) // one that Resume can start
	var died atomic.Bool
	hub, route := p.m, p.r // the ones that die
	h := &helperBox{runs: map[int]*helperRun{p.k.Process: {agent: true, out: []byte(startedFrame), first: map[string]int64{}}},
		stop: stop, acted: acted, die: func() {
			died.Store(true)
			go hub.Close()
			<-route.ctx.Done()
		}}
	h.script = func(cmd client.Command) *helperRun {
		if cmd.Args[3] != "noclip-registry" {
			return &helperRun{agent: true}
		}
		if unknown {
			unknown = false // the first scan only
			return &helperRun{out: registryReport("ok"), pieces: []int{5, 9}, unknown: true}
		}
		return &helperRun{out: registryReport("ok"), pieces: []int{5, 9}, exit: new(0)}
	}
	p.h = h.serve(t, p.l, p.b.Instance)
	_, err := scanRegistry(t.Context(), p.r)
	h.mu.Lock()
	h.stop = 0
	h.mu.Unlock()
	if !died.Load() {
		if failed := errors.Is(err, errHelperFailed); err != nil && !failed {
			t.Fatal(err)
		}
		return nil
	}
	p.restart(t)
	return p
}

// releaseAndResume returns the state that the cut left the helper in.
func (p *releasePeer) releaseAndResume(t *testing.T, cleanWhen string, unknown bool) (cut string) {
	t.Helper()
	ctx := t.Context()
	helper := child{startKey{Box: p.b.ID}, 6}
	check(t, p.db.DB.QueryRow("SELECT instance,job,start_id FROM box_starts WHERE box=? AND kind='registry'", p.b.ID).Scan(&helper.Instance, &helper.Job, &helper.ID))
	state := func(k child) (s string) {
		t.Helper()
		check(t, p.db.DB.QueryRow(`SELECT coalesce(exit_code,'-')||'/'||exit_unknown||'/'||stdout_consumed||'/'||stderr_consumed||'/'||forget_state
			FROM box_processes WHERE box=? AND process=?`, k.Box, k.Process).Scan(&s))
		return s
	}
	cut = state(helper)
	cut = cut[strings.LastIndexByte(cut, '/')+1:]
	held := func(when string) {
		t.Helper()
		d, err := p.loadDriver(ctx, p.b.ID, firstLine)
		check(t, err)
		if d.Disposition != "live" || d.Session != firstLine || d.startKey != p.k.startKey {
			t.Fatalf("%s: the driver is %+v", when, d)
		}
		s, err := p.planStart(ctx, p.b, resumeIntent(p.origin, "early", secondLine))
		if err == nil {
			err = p.saveStart(ctx, s, s.Pending)
		}
		refused(t, "Resume "+when, err)
	}
	read := func() outputPass {
		t.Helper()
		pass, err := p.r.readBox(ctx, []child{p.k}, outputPass{}, nil, func(child, claude.Live) {})
		check(t, err)
		return pass
	}
	clean := func(when string) {
		t.Helper()
		if when != cleanWhen {
			return
		}
		agent := state(p.k)
		check(t, whileWaiting(ctx, nil, func() error { return p.r.cleanHelper(ctx, helper, nil) }))
		run := p.h.runs[helper.Process]
		want := fmt.Sprintf("0/0/%d/0/forgotten", len(run.out))
		if run.unknown {
			want = fmt.Sprintf("-/1/%d/0/forgotten", len(run.out))
		}
		if got := state(helper); got != want {
			t.Fatalf("the helper is %s, want %s", got, want)
		}
		if got := state(p.k); got != agent {
			t.Fatalf("cleaning the helper made the agent %s, was %s", got, agent)
		}
	}

	// The agent still runs, whatever became of the helper.
	if err := p.r.release(ctx, p.k, read(), false); !errors.Is(err, errReleaseWaiting) {
		t.Fatalf("releasing a running agent: %v", err)
	}
	held("while the agent runs")
	clean("running")
	held("beside the helper")
	p.h.mu.Lock()
	if p.h.runs[p.k.Process].unknown = unknown; !unknown {
		p.h.runs[p.k.Process].exit = new(0)
	}
	p.h.mu.Unlock()
	pass := read()
	clean("exited")
	held("after the exit, before the release")
	left := state(helper)
	check(t, p.r.release(ctx, p.k, pass, false))
	if got := state(helper); got != left {
		t.Fatalf("the release made the helper %s, was %s", got, left)
	}
	if unknown {
		held("after an exit without a status")
	}
	clean("released")
	if unknown {
		held("after both cleanups")
		return cut
	}

	admit(p.r)
	s, err := p.r.startClaude(ctx, resumeIntent(p.origin, "resume", secondLine), scanRegistry, messaging{})
	check(t, err)
	p.wantDriver(t, s, "live", firstLine, s.Process)
	check(t, p.r.release(ctx, p.k, pass, false))
	check(t, p.r.cleanHelper(ctx, helper, nil))
	p.wantDriver(t, s, "live", firstLine, s.Process)
	if run := p.h.runs[s.Process]; s.Process != 8 || !run.agent || run.forgotten || !p.h.runs[p.k.Process].forgotten {
		t.Fatalf("process %d resumed: %+v", s.Process, run)
	}
	p.helperForgotten(t, p.b, p.h)
	return cut
}
