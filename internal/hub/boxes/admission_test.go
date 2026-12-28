package boxes

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// openOne makes one whole attempt at the only box.
func openOne(ctx context.Context, m *Manager, db records) <-chan recoveryResult {
	ch := make(chan recoveryResult, 1)
	go func() {
		var x recoveryResult
		x.err = db.db.DB.QueryRowContext(ctx, "SELECT id FROM boxes").Scan(&x.id)
		if x.err == nil {
			x.pass, x.err = m.openBox(ctx, x.id, running(m))
		}
		x.b, _ = db.load(context.WithoutCancel(ctx), x.id)
		ch <- x
	}()
	return ch
}

// opens answers for the box during one attempt, which makes a new router.
func (p *outputPeer) opens(t *testing.T, ctx context.Context, frames <-chan recoveryFrame, reply func(recoveryFrame) wire.Reply) recoveryResult {
	t.Helper()
	x := serveOpen(t, frames, openOne(ctx, p.m, p.records), reply)
	p.r = getRouter(t, p.m, p.b)
	return x
}

func serveOpen(t *testing.T, frames <-chan recoveryFrame, opened <-chan recoveryResult, reply func(recoveryFrame) wire.Reply) recoveryResult {
	t.Helper()
	timer := time.After(time.Minute)
	for {
		select {
		case result := <-opened:
			return result
		case q := <-frames:
			check(t, wire.Write(q.c, reply(q)))
		case <-timer:
			t.Fatal("box did not finish recovery")
		}
	}
}

func sendAfterOpen(t *testing.T, r *router, k child, frames <-chan recoveryFrame, name string, id uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	msg := message(name)
	hold, err := r.holdPrompt(ctx, k, msg, blocks())
	check(t, err)
	ch := dispatchAsync(ctx, r, hold, claude.Eligible)
	q := receive(t, frames)
	if q.Process != k.Process || q.Op != "write" || q.ID != id || !bytes.Equal(q.Data, hold.Body) {
		t.Fatalf("unexpected prompt %+v", q.Request)
	}
	check(t, wire.Write(q.c, wire.Reply{Outcome: "written"}))
	wantWrite(t, ch, id, client.Written)
	retry, err := r.holdPrompt(ctx, k, msg, blocks())
	check(t, err)
	if retry.HubID != hold.HubID || retry.InputID != id || retry.Outcome != client.Written {
		t.Fatalf("lost prompt %+v", retry)
	}
}

func refusedPrompt(t *testing.T, r *router, k child) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.holdPrompt(ctx, k, message("refused"), blocks()); err == nil {
		t.Fatal("accepted prompt")
	}
}

func wantReason(t *testing.T, err error, agent, check string) {
	t.Helper()
	e, ok := errors.AsType[*notOpen](err)
	if !ok || e.Agent != agent || e.Check != check || e.Error() != cmp.Or(agent, "box")+": "+check {
		t.Fatalf("got %v, want agent %q and check %q", err, agent, check)
	}
}

func initBytes(t *testing.T, k child) (string, []byte) {
	t.Helper()
	id := claude.LineID(k.Box, "hub", "init:"+k.Job)
	line, err := claude.InitializeLine(id)
	check(t, err)
	return controlFrame(id, "success"), line.Bytes
}

func idleBox(t *testing.T, processes ...wire.Process) func(recoveryFrame) wire.Reply {
	t.Helper()
	return func(q recoveryFrame) wire.Reply {
		switch q.Op {
		case "list":
			return wire.Reply{Processes: processes}
		case "read":
			return wire.Reply{First: q.Consumed}
		}
		t.Fatalf("unexpected action %+v", q.Request)
		return wire.Reply{}
	}
}

func TestAdmissionInitialize(t *testing.T) {
	for _, mode := range []string{"missing", "lost", "late", "written", "unknown", "never", "ended", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx, k := t.Context(), p.k
			reply, line := initBytes(t, k)
			var stdout string
			var last uint64
			if mode != "missing" && mode != "ended" && mode != "stopped" {
				init := initialization(k)
				w, fresh, err := init.saveInit(ctx, p.records)
				check(t, err)
				if !fresh {
					t.Fatal("no reservation")
				}
				if mode != "never" {
					last = 1
				}
				switch mode {
				case "written", "late":
					check(t, p.settleInput(ctx, w, client.Written))
				}
				if mode == "written" || mode == "lost" {
					stdout = reply
				}
			}
			p.restart(t)
			frames := recoveryFrames(t, p.l, p.b)
			var writes, queries, closes, watches int
			var forgotten bool
			answer := func(q recoveryFrame) wire.Reply {
				barred(t, p.r)
				switch q.Op {
				case "list":
					watches++
					if forgotten {
						return wire.Reply{}
					}
					proc := wire.Process{Number: 1, LastID: last, Stopped: mode == "stopped", Stdout: wire.Stream{End: int64(len(stdout))}}
					if mode == "ended" {
						proc = drainedProcess()
						proc.Number = 1
					}
					return wire.Reply{Processes: []wire.Process{proc}}
				case "read":
					if q.Stream == "stdout" && q.Offset < int64(len(stdout)) {
						return wire.Reply{First: q.Consumed, Data: []byte(stdout[q.Offset:])}
					}
					return wire.Reply{First: q.Consumed, EOF: mode == "ended"}
				case "close":
					closes++
					return wire.Reply{}
				case "forget":
					if mode != "ended" || forgotten {
						t.Fatalf("bad Forget %+v", q.Request)
					}
					forgotten = true
					return wire.Reply{}
				case "write":
					if mode != "missing" || q.ID != 1 || q.Process != 1 || !bytes.Equal(q.Data, line) || watches < 3 {
						t.Fatalf("bad Initialize %+v after %d watches", q.Request, watches)
					}
					writes++
					stdout, last = reply, 1
					return wire.Reply{Outcome: "written"}
				case "query":
					if q.ID != 1 || q.Process != 1 {
						t.Fatal("wrong query")
					}
					queries++
					return wire.Reply{Outcome: map[string]string{"lost": "written", "never": "notWritten", "unknown": "unknown"}[mode]}
				}
				t.Fatalf("unexpected frame %+v", q.Request)
				return wire.Reply{}
			}
			result := p.opens(t, ctx, frames, answer)
			check(t, result.err)
			if result.pass.owner != p.r || result.b != p.b {
				t.Fatal("wrong handoff")
			}
			if mode == "late" {
				p.status(t, k, "waiting/open")
				held, err := p.r.holdPrompt(ctx, k, message("early"), blocks())
				check(t, err)
				heads, err := p.holdHeads(ctx, p.b)
				check(t, err)
				old, err := p.oldHolds(ctx, p.b.ID)
				check(t, err)
				if len(heads)+len(old) != 0 {
					t.Fatal("waiting hold appeared in runnable work or history")
				}
				_, err = p.r.dispatchPrompt(ctx, held, claude.Eligible)
				refused(t, "missing control reply", err)
				check(t, p.discardHeld(ctx, held, "cancelled"))
				stdout = reply
				check(t, p.opens(t, ctx, frames, answer).err)
			}
			if writes != map[string]int{"missing": 1}[mode] || queries != map[string]int{"lost": 1, "never": 1, "unknown": 1}[mode] ||
				closes != map[string]int{"ended": 1, "unknown": 1, "never": 1, "stopped": 1}[mode] || forgotten != (mode == "ended") {
				t.Fatalf("writes=%d queries=%d closes=%d forgotten=%v", writes, queries, closes, forgotten)
			}
			switch mode {
			case "never", "unknown", "ended", "stopped":
				p.status(t, k, "failed/closed")
				refusedPrompt(t, p.r, k)
			default:
				p.status(t, k, "ready/open")
				sendAfterOpen(t, p.r, k, frames, "next", 2)
			}
		})
	}
}

// Hello for a new launch must carry no instance from any previous one.
func firstHello(t *testing.T, l *net.UnixListener, instance string) net.Conn {
	t.Helper()
	check(t, l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := l.Accept()
	check(t, err)
	t.Cleanup(func() { c.Close() })
	check(t, l.SetDeadline(time.Time{}))
	check(t, c.SetDeadline(time.Now().Add(time.Minute)))
	check(t, wire.Write(c, wire.Hello{Version: wire.Version, Instance: instance}))
	var h wire.Hello
	check(t, wire.Read(c, &h))
	if h.Instance != "" || h.Version != wire.Version {
		t.Fatalf("first Hello %+v", h)
	}
	return c
}

func firstWatch(t *testing.T, l *net.UnixListener, instance string) {
	t.Helper()
	c := firstHello(t, l, instance)
	for range 4 {
		listed(t, c)
	}
}

func TestAdmissionFirst(t *testing.T) {
	m, f := manager(t)
	b := f.stopped(t)
	f.install(t, m, b.ID)
	b = f.want(t, b.ID, "stopped", 1, 0, "")
	check(t, f.starting(t.Context(), b))
	l := listen(t, m.runtime, b.ID)
	ch := openOne(t.Context(), m, f.records)
	wrong := firstHello(t, l, testInstance("unexpected"))
	listed(t, wrong, wire.Process{Number: 1})
	refused(t, "new instance with an unbound child", receive(t, ch).err)
	f.want(t, b.ID, "starting", 1, 1, "")
	barred(t, getRouter(t, m, b))
	ch = openOne(t.Context(), m, f.records)
	firstWatch(t, l, testInstance("first"))
	x := receive(t, ch)
	check(t, x.err)
	b = f.want(t, b.ID, "running", 1, 1, testInstance("first"))
	if x.b != b || x.pass.owner != getRouter(t, m, b) {
		t.Fatal("first open lost instance")
	}
	k := f.claude(t, b, firstLine, 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	sendAfterOpen(t, x.pass.owner, k, recoveryFrames(t, l, b), "fresh", 1)
}

func TestAdmissionReplacement(t *testing.T) {
	p := readyPeer(t)
	ctx, b, k := t.Context(), p.b, p.k
	h := p.hold(t, k, "old", firstLine)
	w, send, err := p.dispatchHeld(ctx, h)
	check(t, err)
	if !send {
		t.Fatal("no pending input")
	}
	left := p.hold(t, k, "left", secondLine)
	heads, err := p.holdHeads(ctx, b)
	check(t, err)
	if len(heads) != 0 {
		t.Fatal("advanced a hold past a pending input")
	}
	lost := p.fixture.save(t, b, agentIntent("lost", "lost", "uncertain"), 2)
	check(t, p.settleStart(ctx, lost.startKey, "unknown", 0))
	for _, i := range []startIntent{agentIntent("session", "else", "uncertain"), agentIntent("name", "lost", "other")} {
		s := p.plan(t, b, i, 3)
		refused(t, "unknown start still owns its claims", p.saveStart(ctx, s, s.Pending))
	}
	// Loss of the connection alone cannot free either claim.
	failed := openOne(ctx, p.m, p.records)
	check(t, startPeer(t, p.l, b.Instance).Close())
	refused(t, "transport failure", receive(t, failed).err)
	p.wantDriver(t, lost, "unknown", "uncertain", 0)
	p.r = getRouter(t, p.m, b)
	barred(t, p.r)

	// A compatible Hello from the new instance is different evidence.
	result := openOne(ctx, p.m, p.records)
	check(t, p.l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := p.l.Accept()
	check(t, err)
	defer c.Close()
	check(t, c.SetDeadline(time.Now().Add(time.Minute)))
	check(t, wire.Write(c, wire.Hello{Version: wire.Version, Instance: testInstance("next")}))
	startEOF(t, c)
	firstWatch(t, p.l, testInstance("next"))
	x := receive(t, result)
	check(t, x.err)
	if x.b.Instance != testInstance("next") || x.b.retired != 1 || x.pass.owner == p.r {
		t.Fatal("reused old client")
	}
	p.saved(t, b, lost, "unknown", 0)
	p.wantDriver(t, lost, "ended", "uncertain", 0)
	old, err := loadInput(ctx, p.db.DB, k, w.request)
	check(t, err)
	if old.Outcome != client.Unknown || old.Body != nil {
		t.Fatalf("lost in-flight evidence %+v", old)
	}
	refusedPrompt(t, p.r, k)
	s := p.plan(t, x.b, agentIntent("free", "new-agent", "uncertain"), 1)
	check(t, p.saveStart(ctx, s, s.Pending))
	check(t, p.settleStart(ctx, s.startKey, "notStarted", 0))
	s = p.fixture.save(t, x.b, resumeIntent(p.origin, "again", ""), 2)
	check(t, p.settleStart(ctx, s.startKey, "started", 1))
	p.exec(t, "UPDATE box_processes SET startup='ready' WHERE instance=?", x.b.Instance)
	next := child{s.startKey, 1}
	verifyHolds(t, p, x.b, x.pass.owner, left, next, recoveryFrames(t, p.l, x.b))
}

func TestAdmissionReplacedJob(t *testing.T) {
	p := readyPeer(t)
	left := p.hold(t, p.k, "left", firstLine)
	p.exit(t, p.origin, 1)
	s := p.fixture.save(t, p.b, resumeIntent(p.origin, "again", ""), 2)
	check(t, p.settleStart(t.Context(), s.startKey, "started", 2))
	p.exec(t, "UPDATE box_processes SET startup='ready' WHERE process=2")
	frames := recoveryFrames(t, p.l, p.b)
	x := p.opens(t, t.Context(), frames, idleBox(t, wire.Process{Number: 2}))
	check(t, x.err)
	verifyHolds(t, p, x.b, x.pass.owner, left, child{s.startKey, 2}, frames)
}

func verifyHolds(t *testing.T, p *releasePeer, b box, r *router, left input, next child, frames <-chan recoveryFrame) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	one, err := r.holdPrompt(ctx, next, message("first"), blocks())
	check(t, err)
	two, err := r.holdPrompt(ctx, next, message("second"), blocks())
	check(t, err)
	for _, want := range []input{one, two} {
		heads, err := p.holdHeads(ctx, b)
		check(t, err)
		if !reflect.DeepEqual(heads, []input{want}) {
			t.Fatalf("heads %+v", heads)
		}
		old, err := p.oldHolds(ctx, b.ID)
		check(t, err)
		if !reflect.DeepEqual(old, []input{left}) {
			t.Fatalf("obsolete holds %+v", old)
		}
		if want.HubID == one.HubID {
			check(t, p.discardHeld(ctx, one, "cancelled"))
		}
	}
	_, err = r.dispatchPrompt(ctx, left, claude.Eligible)
	refused(t, "dispatch obsolete hold", err)
	forged := left
	forged.child = next
	_, err = r.dispatchPrompt(ctx, forged, claude.Eligible)
	refused(t, "retarget obsolete hold", err)
	check(t, p.discardHeld(ctx, left, "cancelled"))
	old, err := p.oldHolds(ctx, b.ID)
	check(t, err)
	if len(old) != 0 {
		t.Fatal("discard did not remove the old hold")
	}
	ch := dispatchAsync(ctx, r, two, claude.Eligible)
	q := receive(t, frames)
	if q.Op != "write" || q.Process != next.Process || q.ID != 1 || !bytes.Equal(q.Data, two.Body) {
		t.Fatalf("unexpected dispatch %+v", q.Request)
	}
	check(t, wire.Write(q.c, wire.Reply{Outcome: "written"}))
	wantWrite(t, ch, 1, client.Written)
}

func TestAdmissionStall(t *testing.T) {
	for _, capped := range []bool{false, true} {
		t.Run(map[bool]string{false: "discard", true: "cap"}[capped], func(t *testing.T) {
			p := readyPeer(t)
			ctx := t.Context()
			neighbor := p.claude(t, p.b, secondLine, 2)
			p.exec(t, "UPDATE box_processes SET startup='ready'")
			stuck := wire.Process{Number: 1, Exit: new(0), Stdout: wire.Stream{End: 1, Full: true}}
			if capped {
				p.feed(t, "stray\n")
				stuck.Exit = nil
				stuck.Stdout = wire.Stream{End: 6 + 1200*int64(len(resultFrame))}
			}
			p.restart(t)
			frames := recoveryFrames(t, p.l, p.b)
			healthy := wire.Process{Number: 2}
			x := p.opens(t, ctx, frames, func(q recoveryFrame) wire.Reply {
				if capped && q.Op == "close" && q.Process == 1 {
					return wire.Reply{}
				}
				if q.Op == "read" && q.Process == 1 && q.Stream == "stdout" {
					if capped {
						t.Fatal("reread capped stream")
					}
					if q.Offset == 0 {
						return wire.Reply{Data: []byte("{"), Full: true}
					}
					return wire.Reply{Full: true}
				}
				return idleBox(t, stuck, healthy)(q)
			})
			if len(x.pass.Stalled) != 1 || x.pass.Stalled[0] != p.k {
				t.Fatalf("lost stalled child: %v", x.err)
			}
			if capped {
				check(t, x.err)
				refusedPrompt(t, p.r, p.k)
			} else {
				if !errors.Is(x.err, errReleaseWaiting) {
					t.Fatalf("bad stall %v", x.err)
				}
				wantReason(t, x.err, firstLine, "its unread output blocks the box")
				barred(t, p.r)
				refusedPrompt(t, p.r, neighbor)
				ch := attempt(func() error {
					return x.pass.cleanup(ctx, p.k, func(call context.Context, k child) error { return p.r.release(call, k, x.pass, true) })
				})
				q := receive(t, frames)
				for q.Op == "read" && q.Process == 1 { // what is given up is saved first
					check(t, wire.Write(q.c, unread(stuck, q.Request)))
					q = receive(t, frames)
				}
				if q.Op != "forget" || q.Process != 1 {
					t.Fatalf("cleanup %+v", q.Request)
				}
				check(t, wire.Write(q.c, wire.Reply{}))
				check(t, receive(t, ch))
				check(t, p.opens(t, ctx, frames, idleBox(t, healthy)).err)
			}
			sendAfterOpen(t, p.r, neighbor, frames, "after", 1)
		})
	}
}

func TestAdmissionFence(t *testing.T) {
	const process = "its process or output changed since the last read"
	const identity = "its launch, session and Initialize can't be confirmed"
	agent := map[string]string{"stdout": "its saved output or exit changed", "stderr": "its saved output or exit changed", "exit": "its saved output or exit changed",
		"last": "the box took a write that isn't saved", "closing": "its input isn't closed",
		"gap": process, "unknown": process, "session": identity, "job": identity, "waiting": identity}
	whole := map[string]string{"missing": "its processes can't be matched to the saved ones", "extra": "its processes can't be matched to the saved ones",
		"replacement": "its socket moved", "start": "its launch, starts and writes can't be confirmed",
		"write": "its launch, starts and writes can't be confirmed", "retired": "its launch, starts and writes can't be confirmed"}
	for _, mode := range []string{"pause", "cancel", "lost", "replacement", "job", "session", "missing", "start", "write", "stdout", "stderr", "exit", "suffix", "ended", "gap", "last", "unknown", "extra", "stopped", "closing", "retired", "waiting", "retire"} {
		t.Run(mode, func(t *testing.T) {
			p := readyPeer(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			frames := recoveryFrames(t, p.l, p.b)
			proc := wire.Process{Number: 1}
			pass := driveRecovery(t, frames, p.reconnectAsync(ctx, p.m, p.b), idleBox(t, proc))
			if mode == "cancel" {
				cancel()
			}
			ch := attempt(func() error {
				_, _, err := p.records.reopen(ctx, p.m, p.b, pass)
				return err
			})
			if mode != "cancel" {
				q := receive(t, frames)
				if q.Op != "list" {
					t.Fatalf("expected final watch, got %+v", q.Request)
				}
				procs := []wire.Process{proc}
				switch mode {
				case "pause":
					p.r.pause()
				case "lost":
					check(t, errors.Join(p.l.Close(), q.c.Close()))
					err := receive(t, ch)
					if _, named := errors.AsType[*notOpen](err); named {
						t.Fatal(err)
					}
					if now := p.finding(ctx, pass, err); (*now != found{Reason: "check_failed"}) {
						t.Fatalf("told %+v after %v", now, err)
					}
					barred(t, p.r)
					return
				case "replacement":
					path := launch.SocketPath(p.m.runtime, p.b.ID)
					check(t, os.Rename(path, path+".old"))
					p.l = listen(t, p.m.runtime, p.b.ID)
				case "job":
					p.exec(t, "UPDATE box_starts SET start_id=5")
				case "session":
					p.exec(t, "UPDATE box_drivers SET session='changed'")
				case "missing":
					procs = nil
				case "start":
					p.fixture.save(t, p.b, helperIntent("queued"), 2)
				case "write":
					pendingPrompt(t, p, p.k, "new", firstLine)
					p.exec(t, "UPDATE box_requests SET kind='initialize'") // another could wait
				case "stdout", "stderr":
					p.exec(t, "UPDATE box_processes SET "+mode+"_consumed=3")
				case "exit":
					procs[0].Exit = new(1)
				case "suffix", "ended":
					// The next pass reads what came since.
					procs[0].Stdout.End = 1
					procs[0].Stdout.EOF = mode == "ended"
					check(t, wire.Write(q.c, wire.Reply{Processes: procs}))
					check(t, receive(t, ch))
					sendAfterOpen(t, p.r, p.k, frames, "after", 1)
					return
				case "gap":
					procs[0].Stderr.Gap = true
				case "last":
					procs[0].LastID = 1
				case "unknown":
					procs[0].Number = 2
				case "extra":
					procs = append(procs, wire.Process{Number: 2})
				case "stopped":
					// The box can open. This input is closed first.
					proc.Stopped = true
					check(t, wire.Write(q.c, wire.Reply{Processes: []wire.Process{proc}}))
					opened, closes := make(chan recoveryResult, 1), 0
					go func() { opened <- recoveryResult{err: <-ch} }()
					check(t, serveOpen(t, frames, opened, func(q recoveryFrame) wire.Reply {
						if q.Op == "close" && q.Process == 1 {
							closes++
							return wire.Reply{}
						}
						return idleBox(t, proc)(q)
					}).err)
					_, done, err := p.r.begin(ctx, true)
					check(t, err)
					done()
					if closes != 1 {
						t.Fatalf("%d closes", closes)
					}
					p.status(t, p.k, "ready/closed")
					refusedPrompt(t, p.r, p.k)
					return
				case "closing":
					p.exec(t, "UPDATE box_processes SET input_state='closing'")
				case "retired":
					check(t, p.ended(ctx, p.b, "gone", false))
				case "waiting":
					// An unassigned initialization cannot be synthesized when
					// an unrelated write has already spent the first ID.
					p.exec(t, "UPDATE box_processes SET startup='waiting',last_input_id=1")
				case "retire":
					// Hold a second worker through detach. Retirement must
					// join it even after interrupting the final Watch.
					call, done, err := p.r.begin(ctx, false)
					check(t, err)
					finish := sync.OnceFunc(done)
					defer finish()
					retired := attempt(func() error { return p.retire(ctx, p.m, p.b, "unit exited", false) })
					receive(t, call.Done())
					p.want(t, p.b.ID, "running", 1, 1, p.b.Instance)
					refused(t, "detached", receive(t, ch))
					finish()
					check(t, receive(t, retired))
					p.want(t, p.b.ID, "stopped", 1, 0, "")
					refusedPrompt(t, p.r, p.k)
					return
				}
				check(t, wire.Write(q.c, wire.Reply{Processes: procs}))
			}
			err := receive(t, ch)
			refused(t, mode, err)
			now := p.finding(context.WithoutCancel(ctx), pass, err)
			if want := agent[mode]; want != "" {
				if (*now != found{Reason: "recovery_failed", Agent: firstLine}) {
					t.Fatalf("told %+v", now)
				}
				wantReason(t, err, firstLine, want)
			} else if want := whole[mode]; want != "" {
				wantReason(t, err, "", want)
			}
			barred(t, p.r)
			refusedPrompt(t, p.r, p.k)
			if mode == "replacement" {
				old, next := p.r, recoveryFrames(t, p.l, p.b)
				x := p.opens(t, t.Context(), next, idleBox(t, proc))
				check(t, x.err)
				if x.pass.owner == old {
					t.Fatal("reused moved socket")
				}
				sendAfterOpen(t, x.pass.owner, p.k, next, "retry", 1)
			}
			if mode == "pause" || mode == "cancel" {
				// Only a new catch-up may open after the interruption.
				if mode == "pause" {
					_, _, err := p.records.reopen(t.Context(), p.m, p.b, pass)
					refused(t, "stale recovery", err)
				}
				check(t, p.opens(t, t.Context(), frames, idleBox(t, proc)).err)
				sendAfterOpen(t, p.r, p.k, frames, "retry", 1)
			}
		})
	}
}

func TestAdmissionLostInit(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	reply, line := initBytes(t, p.k)
	frames := recoveryFrames(t, p.l, p.b)
	ch := openOne(ctx, p.m, p.records)
	proc := wire.Process{Number: 1}
	for {
		q := receive(t, frames)
		if q.Op == "write" {
			if q.ID != 1 || !bytes.Equal(q.Data, line) {
				t.Fatal("wrong first line")
			}
			check(t, q.c.Close())
			lookup := receive(t, frames)
			if lookup.Op != "query" || lookup.Process != 1 || lookup.ID != 1 {
				t.Fatal("missing immediate query")
			}
			check(t, lookup.c.Close())
			break
		}
		check(t, wire.Write(q.c, idleBox(t, proc)(q)))
	}
	x := receive(t, ch)
	refused(t, "lost initialize", x.err)
	barred(t, p.r)
	refusedPrompt(t, p.r, p.k)
	p.restart(t)
	queried := false
	proc.LastID = 1
	again := p.opens(t, ctx, frames, func(q recoveryFrame) wire.Reply {
		switch q.Op {
		case "query":
			if queried || q.ID != 1 || q.Process != 1 {
				t.Fatal("wrong query")
			}
			queried = true
			proc.Stdout.End = int64(len(reply))
			return wire.Reply{Outcome: "written"}
		case "read":
			if q.Stream == "stdout" && queried && q.Offset == 0 {
				return wire.Reply{Data: []byte(reply)}
			}
		}
		return idleBox(t, proc)(q)
	})
	check(t, again.err)
	if !queried {
		t.Fatal("never settled lost write")
	}
	p.status(t, p.k, "ready/open")
	sendAfterOpen(t, p.r, p.k, frames, "after", 2)
}

func TestAdmissionPartial(t *testing.T) {
	p := readyPeer(t)
	frames := recoveryFrames(t, p.l, p.b)
	partial := string(streamMore[:1])
	proc := wire.Process{Number: 1, Stdout: wire.Stream{End: 1}}
	answer := func(q recoveryFrame) wire.Reply {
		if q.Op == "read" && q.Stream == "stdout" {
			if q.Consumed != 0 && q.Consumed != int64(len(streamMore)) {
				t.Fatalf("confirmed partial line at %d", q.Consumed)
			}
			return wire.Reply{First: q.Consumed, Data: []byte(partial[q.Offset:])}
		}
		return idleBox(t, proc)(q)
	}
	ctx := t.Context()
	x := p.opens(t, ctx, frames, answer)
	check(t, x.err)
	if got := x.pass.seen[p.k]; !got.Partial || got.savedOut != 0 || got.Stdout.End != 1 {
		t.Fatalf("lost partial %+v", got)
	}
	partial = streamMore
	proc.Stdout.End = int64(len(streamMore))
	check(t, p.opens(t, ctx, frames, answer).err)
	if p.point(t, p.k).Stdout != proc.Stdout.End {
		t.Fatal("missed completion")
	}
	sendAfterOpen(t, p.r, p.k, frames, "after", 1)
}

func TestAdmissionInitWait(t *testing.T) {
	for _, mode := range []string{"stop", "pause", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			frames := recoveryFrames(t, p.l, p.b)
			proc := wire.Process{Number: 1}
			pass := driveRecovery(t, frames, p.reconnectAsync(ctx, p.m, p.b), idleBox(t, proc))
			w := initialization(p.k)
			slot, release := p.r.inputSlot(p.r.writers, &w)
			slot.turn <- struct{}{}
			free := sync.OnceFunc(func() { <-slot.turn; release() })
			defer free()
			ch := attempt(func() error {
				_, _, err := p.records.reopen(ctx, p.m, p.b, pass)
				return err
			})
			q := receive(t, frames)
			check(t, wire.Write(q.c, idleBox(t, proc)(q)))
			waitTicket(t, p.r, p.r.writers, p.k, w.Key, 2)
			switch mode {
			case "stop":
				stopping := endAsync(ctx, p.r, p.k, endRequest("stop"))
				q := receive(t, frames)
				if q.Op != "close" || q.Process != 1 {
					t.Fatalf("expected Close, got %+v", q.Request)
				}
				check(t, wire.Write(q.c, wire.Reply{}))
				check(t, receive(t, stopping).err)
			case "pause":
				p.r.pause()
			case "cancel":
				cancel()
			}
			free()
			refused(t, mode, receive(t, ch))
			barred(t, p.r)
			var n int
			check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE kind='initialize'").Scan(&n))
			if n != 0 {
				t.Fatal("reserved Initialize after the gate closed")
			}
			refusedPrompt(t, p.r, p.k)
			if mode == "stop" {
				proc.Stopped = true
				check(t, p.opens(t, t.Context(), frames, idleBox(t, proc)).err)
				p.status(t, p.k, "failed/closed")
				refusedPrompt(t, p.r, p.k)
			}
		})
	}
}
