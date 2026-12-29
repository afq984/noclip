package boxes

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/store"
)

type recoveryFrame struct {
	wire.Request
	c net.Conn
}

// Collect frames from all connections, without assuming an order between
// settlement, read, watch and a close on a spare connection.
func recoveryFrames(t *testing.T, l *net.UnixListener, b box) <-chan recoveryFrame {
	t.Helper()
	out := make(chan recoveryFrame)
	ctx := t.Context()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				h := wire.Hello{Instance: b.Instance, Version: wire.Version}
				var hello wire.Hello
				if wire.Write(c, h) != nil || wire.Read(c, &hello) != nil || !reflect.DeepEqual(hello, h) {
					return
				}
				for {
					var q wire.Request
					if wire.Read(c, &q) != nil {
						return
					}
					select {
					case out <- recoveryFrame{q, c}:
					case <-ctx.Done():
						return
					}
				}
			}()
		}
	}()
	return out
}

func driveRecovery(t *testing.T, frames <-chan recoveryFrame, ch <-chan recoveryResult, respond func(recoveryFrame) wire.Reply) outputPass {
	t.Helper()
	until := time.After(time.Minute)
	for {
		select {
		case x := <-ch:
			check(t, x.err)
			if x.pass.owner == nil {
				t.Fatal("no recovery pass")
			}
			barred(t, x.pass.owner)
			return x.pass
		case q := <-frames:
			check(t, wire.Write(q.c, respond(q)))
		case <-until:
			t.Fatal("recovery never finished")
		}
	}
}

func promptAfter(t *testing.T, frames <-chan recoveryFrame, r *router, k child, id uint64) {
	t.Helper()
	admit(r)
	w, err := r.holdPrompt(t.Context(), k, message("after"), blocks())
	check(t, err)
	done := dispatchAsync(t.Context(), r, w, allowPrompt)
	q := receive(t, frames)
	if q.Op != "write" || q.Process != k.Process || q.ID != id || !bytes.Equal(q.Data, w.Body) {
		t.Fatalf("follow-on frame %+v", q.Request)
	}
	check(t, wire.Write(q.c, wire.Reply{Outcome: "written"}))
	wantWrite(t, done, id, client.Written)
}

const recoverCut = "NOCLIP_TEST_RECONCILE"

func cutWorker(t *testing.T, op, cut string) {
	ctx := t.Context()
	db, err := store.Open(os.Getenv(recoverCut + "_DIR"))
	check(t, err)
	m := lockRoot(t, os.Getenv(recoverCut+"_ROOT"))
	check(t, m.Attach(db))
	f := fixture{records: records{db}}
	b, err := f.load(ctx, os.Getenv(recoverCut+"_ID"))
	check(t, err)
	r := getRouter(t, m, b)
	admit(r)
	signal := func() {
		_, err := os.NewFile(3, "cut").Write([]byte{1})
		check(t, err)
		time.Sleep(time.Minute)
		t.Fatal("survived cut")
	}
	if cut == "before" {
		signal()
	}
	if op == "recover" {
		_, _, err = f.reconnect(ctx, m, b)
		t.Fatalf("survived recovery: %v", err)
	}
	if cut == "reply" {
		target := map[string]string{
			"start": "outcome ON box_starts", "interrupt": "outcome ON box_inputs", "prompt": "outcome ON box_inputs",
			"close":  "input_state ON box_processes WHEN NEW.input_state='closed'",
			"forget": "forget_state ON box_processes WHEN NEW.forget_state='forgotten'",
		}[op]
		f.exec(t, "CREATE TEMP TRIGGER cut BEFORE UPDATE OF "+target+" BEGIN SELECT RAISE(ABORT,'cut'); END")
	}
	if op == "start" {
		i := attachIntent()
		i.Agent, i.RequestedSession = secondLine, secondLine
		if cut == "saved" {
			call, done, err := r.startTurn(ctx, false)
			check(t, err)
			defer done()
			s, err := f.planStart(call, b, i)
			check(t, err)
			cmd, err := claudeCommand(b.Home, &s, messaging{}, "")
			check(t, err)
			_, err = r.client.Start(call, s.ID, cmd, func(p client.Pending) error {
				check(t, f.saveStart(call, s, p))
				signal()
				return nil
			})
			t.Fatalf("survived save %v", err)
		}
		_, err = r.issueStart(ctx, i, func(s *start) (client.Command, error) { return claudeCommand(b.Home, s, messaging{}, "") })
	} else {
		d, e := f.loadDriver(ctx, b.ID, secondLine)
		check(t, e)
		k := child{d.startKey, d.Process}
		switch op {
		case "prompt":
			w, e := r.holdPrompt(ctx, k, message("before"), blocks())
			check(t, e)
			_, err = r.dispatchPrompt(ctx, w, allowPrompt)
		case "interrupt":
			_, err = r.issueInterrupt(ctx, k, request{Source: "device", Key: "before", Kind: "interrupt", Turn: "open"})
		case "close":
			_, err = r.stopInput(ctx, k, endRequest("drain"))
		case "forget":
			// TestReleaseCrash exercises the reads up through confirmation.
			// Start here with both empty streams already confirmed.
			eof := streamProgress{EOF: true}
			pass := outputPass{owner: r, seen: map[child]readProgress{k: {Stdout: eof, Stderr: eof}}}
			err = r.release(ctx, k, pass, false)
		}
	}
	if cut == "reply" {
		refused(t, "settlement interrupted", err)
	} else {
		check(t, err)
	}
	signal()
}

// Kill a process holding the real store and runtime locks. At "reply"
// a trigger aborts the outcome transaction after a successful wire reply.
func (p *releasePeer) killHub(t *testing.T, op, cut string) {
	t.Helper()
	p.m.Close()
	check(t, p.db.Close())
	self, err := os.Executable()
	check(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	signal, notify, err := os.Pipe()
	check(t, err)
	defer signal.Close()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestReconcileCrash$")
	cmd.Env = append(os.Environ(), recoverCut+"="+op, recoverCut+"_CUT="+cut, recoverCut+"_DIR="+p.dir, recoverCut+"_ROOT="+p.m.runtime, recoverCut+"_ID="+p.b.ID)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{notify}
	check(t, cmd.Start())
	check(t, notify.Close())
	var c net.Conn
	if op == "recover" {
		watch := startPeer(t, p.l, p.b.Instance)
		listed(t, watch)
		c = startPeer(t, p.l, p.b.Instance)
		startFrame(t, c, "queryStart", 2)
	} else if cut != "before" {
		if cut == "saved" && op != "start" {
			// The first dial is after reservation. Withhold Hello.
			check(t, p.l.SetDeadline(time.Now().Add(time.Minute)))
			c, err = p.l.Accept()
			check(t, err)
			defer c.Close()
		} else {
			if op == "interrupt" {
				lastLook(t, p.l, p.b.Instance)
			}
			c = startPeer(t, p.l, p.b.Instance)
			if cut != "saved" {
				var q wire.Request
				check(t, wire.Read(c, &q))
				var reply wire.Reply
				switch op {
				case "prompt", "interrupt":
					if q.Op != "write" || q.Process != 2 || q.ID != 1 || len(q.Data) == 0 {
						t.Fatalf("unexpected write %+v", q)
					}
					reply.Outcome = "written"
				case "start":
					if q.Op != "start" || q.ID != 2 {
						t.Fatalf("unexpected start %+v", q)
					}
					reply.Outcome, reply.Process = "started", 2
				default:
					if q.Op != op || q.Process != 2 {
						t.Fatalf("unexpected control %+v", q)
					}
				}
				if cut != "sent" {
					check(t, wire.Write(c, reply))
				}
			}
		}
	}
	if cut == "before" || cut == "committed" || cut == "reply" || op == "start" && cut == "saved" {
		check(t, signal.SetReadDeadline(time.Now().Add(time.Minute)))
		_, err = io.ReadFull(signal, make([]byte, 1))
		check(t, err)
	}
	check(t, cmd.Process.Kill())
	if cmd.Wait() == nil || cmd.ProcessState.ExitCode() != -1 {
		t.Fatal("wrong kill point")
	}
	if c != nil {
		startEOF(t, c)
	}
	p.restart(t)
}

func TestReconcileCrash(t *testing.T) {
	if op := os.Getenv(recoverCut); op != "" {
		cutWorker(t, op, os.Getenv(recoverCut+"_CUT"))
		return
	}
	for _, op := range []string{"start", "prompt", "interrupt", "close", "forget"} {
		for _, cut := range []string{"before", "saved", "sent", "reply", "committed"} {
			t.Run(op+"/"+cut, func(t *testing.T) {
				p := readyPeer(t)
				var k child
				if op != "start" {
					k = p.claude(t, p.b, secondLine, 2)
					p.exec(t, "UPDATE box_processes SET startup='ready'")
				}
				if op == "interrupt" {
					p.exec(t, "UPDATE box_drivers SET turn='open' WHERE agent=?", secondLine)
				}
				if op == "forget" {
					p.exec(t, "UPDATE box_processes SET exit_code=0 WHERE process=2")
				}
				p.killHub(t, op, cut)
				if op == "start" && cut == "sent" {
					p.killHub(t, "recover", "sent")
				}
				sent := cut == "sent" || cut == "reply" || cut == "committed"
				done := cut == "committed"
				missing := op == "forget" && sent || op == "start" && !sent
				second := wire.Process{Number: 2}
				if op == "forget" {
					second = drainedProcess()
					second.Number = 2
				}
				if (op == "prompt" || op == "interrupt") && sent {
					second.LastID = 1
				}
				frames := recoveryFrames(t, p.l, p.b)
				count := map[string]int{}
				pass := driveRecovery(t, frames, p.reconnectAsync(t.Context(), p.m, p.b), func(q recoveryFrame) wire.Reply {
					count[q.Op]++
					switch q.Op {
					case "list":
						procs := []wire.Process{{Number: 1}}
						if !missing {
							procs = append(procs, second)
						}
						return wire.Reply{Processes: procs, Counter: 19}
					case "read":
						if q.Process == 1 {
							return wire.Reply{}
						}
						if q.Process != 2 || missing {
							t.Fatalf("read without a binding %+v", q.Request)
						}
						return wire.Reply{EOF: op == "forget"}
					case "queryStart":
						if op != "start" || q.ID != 2 {
							t.Fatalf("wrong start query %+v", q.Request)
						}
						if sent {
							return wire.Reply{Outcome: "started", Process: 2}
						}
						return wire.Reply{Outcome: "notStarted"}
					case "query":
						if q.Process != 2 || q.ID != 1 {
							t.Fatalf("wrong query %+v", q.Request)
						}
						if sent {
							return wire.Reply{Outcome: "written"}
						}
						return wire.Reply{Outcome: "notWritten"}
					case "close":
						if op != "close" || q.Process != 2 {
							t.Fatalf("wrong close %+v", q.Request)
						}
						return wire.Reply{}
					case "forget":
						if op != "forget" || q.Process != 2 {
							t.Fatalf("wrong forget %+v", q.Request)
						}
						if missing {
							return wire.Reply{Error: "unknown process"}
						}
						missing = true
						return wire.Reply{}
					default:
						t.Fatalf("unexpected replay %+v", q.Request)
						return wire.Reply{}
					}
				})
				want := map[string]string{"start": "queryStart", "prompt": "query", "interrupt": "query", "close": "close", "forget": "forget"}[op]
				for _, name := range []string{"queryStart", "query", "close", "forget"} {
					n := 0
					if name == want && !done && (cut != "before" || op == "forget") {
						n = 1
					}
					if count[name] != n {
						t.Fatalf("frames %v, want %s %d", count, name, n)
					}
				}
				switch op {
				case "start":
					if cut != "before" {
						d, err := p.loadDriver(t.Context(), p.b.ID, secondLine)
						check(t, err)
						if sent && (d.Process != 2 || d.Disposition != "live") || !sent && d.Disposition != "ended" {
							t.Fatalf("wrong driver %+v", d)
						}
					}
				case "prompt", "interrupt":
					if cut != "before" {
						var out string
						check(t, p.db.DB.QueryRow("SELECT coalesce(outcome,state) FROM box_requests LEFT JOIN box_inputs USING(box,source,request_key) WHERE job=? AND kind=?",
							k.Job, map[string]string{"prompt": "message", "interrupt": op}[op]).Scan(&out))
						if sent && out != "written" || !sent && out != map[string]string{"prompt": "held", "interrupt": "notWritten"}[op] {
							t.Fatalf("outcome %q", out)
						}
					}
				case "close":
					if cut != "before" {
						p.status(t, k, "ready/closed")
					}
				case "forget":
					var state string
					check(t, p.db.DB.QueryRow("SELECT forget_state FROM box_processes WHERE process=2").Scan(&state))
					if state != "forgotten" {
						t.Fatalf("forget %s", state)
					}
				}
				if pass.Counter != 19 || len(pass.seen) != 1 && missing {
					t.Fatal("wrong final watch")
				}
				promptAfter(t, frames, p.r, p.k, 1)
			})
		}
	}
}

func pendingPrompt(t *testing.T, p *releasePeer, k child, key, line string) input {
	t.Helper()
	w, send, err := p.dispatchHeld(t.Context(), p.hold(t, k, key, line))
	check(t, err)
	if !send || w.InputID != 1 {
		t.Fatal("missing pending write")
	}
	return w
}

func TestReconcileMixed(t *testing.T) {
	p := readyPeer(t)
	ctx := t.Context()
	p.feed(t, streamMore)
	other := p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	one := pendingPrompt(t, p, p.k, "one", firstLine)
	one.Kind = "initialize" // recovery waits for it, unlike for a prompt's write
	p.exec(t, "UPDATE box_requests SET kind=? WHERE hub_id=?", one.Kind, one.HubID)
	two := pendingPrompt(t, p, other, "two", secondLine)
	held := p.hold(t, other, "held", "6ecd3fae-aa63-562b-8125-2e95cd4f28f4")
	p.exec(t, "UPDATE box_processes SET input_state='closing' WHERE process=2")
	helper := p.worker(t, p.b, "", 3, 3)
	login := p.send(t, helper, request{Source: "device", Key: "login", Kind: "login"}, nil, 1)
	i := attachIntent()
	i.Agent, i.RequestedSession = "new", "6ecd3fae-aa63-562b-8125-2e95cd4f28f5"
	s := p.plan(t, p.b, i, 4)
	s.Starter, s.StockVersion, s.SnapshotPolicy = "owner", 1, "off"
	s.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "default"}
	check(t, p.saveStart(ctx, s, s.Pending))
	p.restart(t)
	frames := recoveryFrames(t, p.l, p.b)
	result := p.reconnectAsync(ctx, p.m, p.b)
	var started, forgotten, closed, settled, visited, partial, diag bool
	var confirmed, queries int
	n := int64(len(streamMore))
	end := n + int64(len(streamText))
	var count uint64
	pass := driveRecovery(t, frames, result, func(q recoveryFrame) wire.Reply {
		switch q.Op {
		case "list":
			count++
			a := wire.Process{Number: 1, Stdout: wire.Stream{End: n + 4}, Stderr: wire.Stream{End: 2}}
			if settled {
				a.Stdout.End = end
			}
			procs := []wire.Process{a, {Number: 2}}
			if !forgotten {
				procs = append(procs, wire.Process{Number: 3, Exit: new(9)})
			}
			if started {
				procs = append(procs, wire.Process{Number: 4})
			}
			return wire.Reply{Processes: procs, Counter: count}
		case "queryStart":
			if started || q.ID != 4 {
				t.Fatalf("bad queryStart %+v", q.Request)
			}
			started = true
			return wire.Reply{Outcome: "started", Process: 4}
		case "query":
			if q.ID != 1 {
				t.Fatal("queried an unassigned ID")
			}
			switch q.Process {
			case 1:
				queries++
				if queries == 1 || !visited || !partial || !diag {
					return wire.Reply{Outcome: "pending"}
				}
				settled = true
				return wire.Reply{Outcome: "written"}
			case 2:
				if !closed {
					return wire.Reply{Outcome: "pending"}
				}
				return wire.Reply{Outcome: "unknown"}
			case 3:
				return wire.Reply{Outcome: "notWritten"}
			}
		case "close":
			switch q.Process {
			case 2:
				closed = true
			case 3:
			default:
				t.Fatal("closed unrelated child")
			}
			return wire.Reply{}
		case "read":
			switch q.Process {
			case 1:
				if q.Stream == "stderr" {
					if q.Offset == 0 {
						return wire.Reply{Data: []byte("hi")}
					}
					if q.Offset != 2 || q.Consumed != 2 {
						t.Fatal("unconfirmed stderr")
					}
					diag = true
					return wire.Reply{First: 2}
				}
				switch q.Offset {
				case n:
					if q.Consumed != n {
						t.Fatal("lost committed position")
					}
					if !settled {
						return wire.Reply{First: n, Data: []byte(streamText[:4])}
					}
					return wire.Reply{First: n, Data: []byte(streamText)}
				case n + 4:
					if q.Consumed != n {
						t.Fatal("acknowledged partial line")
					}
					partial = true
					return wire.Reply{First: n}
				case end:
					if q.Consumed != end {
						t.Fatal("unconfirmed stdout")
					}
					confirmed++
					return wire.Reply{First: end}
				}
			case 2:
				return wire.Reply{}
			case 3:
				return wire.Reply{EOF: true}
			case 4:
				visited = true
				return wire.Reply{}
			}
		case "forget":
			if q.Process != 3 || forgotten {
				t.Fatal("duplicate or unauthorized forget")
			}
			forgotten = true
			return wire.Reply{}
		}
		t.Fatalf("unexpected frame %+v", q.Request)
		return wire.Reply{}
	})
	if !started || !settled || !closed || !forgotten || confirmed == 0 || pass.Counter != count || len(pass.seen) != 3 {
		t.Fatalf("incomplete recovery %+v", pass)
	}
	p.helperState(t, helper, "closed", "forgotten", 0, 0)
	p.status(t, other, "ready/closed")
	p.saved(t, p.b, s, "started", 4)
	p.open(t, p.b, held)
	for _, w := range []input{one, two, login} {
		got, err := loadInput(ctx, p.db.DB, w.child, w.request)
		check(t, err)
		if got.Outcome != map[int]client.Outcome{1: client.Written, 2: client.Unknown, 3: client.NotWritten}[w.Process] || got.HubID != w.HubID {
			t.Fatalf("bad settlement %+v", got)
		}
	}
	if point := p.point(t, p.k); point.Stdout != end || point.Stderr != 2 {
		t.Fatalf("bad checkpoint %+v", point)
	}
	promptAfter(t, frames, p.r, p.k, 2)
}

func TestReconcileCancel(t *testing.T) {
	for _, how := range []string{"cancel", "detach"} {
		for _, step := range []string{"hello", "watch", "queryStart", "query", "close", "forget", "stdout", "stderr", "confirm"} {
			t.Run(how+"/"+step, func(t *testing.T) {
				p := readyPeer(t)
				proc := wire.Process{Number: 1}
				var other child
				switch step {
				case "queryStart":
					p.fixture.save(t, p.b, helperIntent("later"), 2)
				case "query":
					pendingPrompt(t, p, p.k, "before", firstLine)
				case "close", "forget":
					other = p.claude(t, p.b, secondLine, 2)
					if step == "close" {
						p.exec(t, "UPDATE box_processes SET input_state='closing' WHERE process=2")
					} else {
						p.exec(t, "UPDATE box_processes SET exit_code=0,stdout_eof=1,stderr_eof=1,forget_state='pending' WHERE process=2")
						p.exec(t, "UPDATE box_drivers SET disposition='ended' WHERE agent=?", secondLine)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ch := p.reconnectAsync(ctx, p.m, p.b)
				if step == "hello" {
					check(t, p.l.SetDeadline(time.Now().Add(time.Minute)))
					c, err := p.l.Accept()
					check(t, err)
					defer c.Close()
				} else {
					watch := startPeer(t, p.l, p.b.Instance)
					inputFrame(t, watch, "list", child{}, 0, nil)
					if step != "watch" {
						check(t, wire.Write(watch, wire.Reply{Processes: []wire.Process{proc}}))
						switch step {
						case "queryStart", "query", "close", "forget":
							// Hold the reader's list so the next dial belongs
							// to the outstanding operation.
							c := startPeer(t, p.l, p.b.Instance)
							switch step {
							case "queryStart":
								startFrame(t, c, step, 2)
							case "query":
								inputFrame(t, c, step, p.k, 1, nil)
							default:
								inputFrame(t, c, step, other, 0, nil)
							}
						default:
							listed(t, watch, proc)
							p.c = startPeer(t, p.l, p.b.Instance)
							p.wantRead(t, "stdout", 0, 0)
							if step != "stdout" {
								check(t, wire.Write(p.c, wire.Reply{Data: []byte(streamMore)}))
								p.wantRead(t, "stderr", 0, 0)
								if step == "confirm" {
									check(t, wire.Write(p.c, wire.Reply{}))
									at := int64(len(streamMore))
									p.wantRead(t, "stdout", at, at)
								}
							}
						}
					}
				}
				if how == "detach" {
					p.m.detach(p.r)
				} else {
					cancel()
				}
				x := receive(t, ch)
				if x.err == nil || x.pass.owner != nil {
					t.Fatalf("interrupted recovery %+v", x)
				}
				barred(t, p.r)
				p.restart(t)
				check(t, p.l.SetDeadline(time.Time{}))
				frames := recoveryFrames(t, p.l, p.b)
				var retried bool
				next := p.reconnectAsync(t.Context(), p.m, p.b)
				driveRecovery(t, frames, next, func(q recoveryFrame) wire.Reply {
					switch q.Op {
					case "list":
						processes := []wire.Process{proc}
						if step == "close" {
							processes = append(processes, wire.Process{Number: 2})
						}
						return wire.Reply{Processes: processes, Counter: 17}
					case "read":
						if q.Process == 1 && q.Stream == "stdout" && (step == "stderr" || step == "confirm") {
							at := int64(len(streamMore))
							if !retried {
								retried = true
								if step == "stderr" {
									if q.Offset != 0 || q.Consumed != 0 {
										t.Fatal("lost uncommitted frame")
									}
									return wire.Reply{Data: []byte(streamMore)}
								}
							}
							if q.Offset != at || q.Consumed != at {
								t.Fatalf("wrong confirmation %+v", q.Request)
							}
							return wire.Reply{First: at}
						}
						return wire.Reply{}
					case step:
						retried = true
						switch q.Op {
						case "query":
							return wire.Reply{Outcome: "written"}
						case "queryStart":
							return wire.Reply{Outcome: "notStarted"}
						case "close":
							return wire.Reply{}
						case "forget":
							return wire.Reply{Error: "unknown process"}
						}
					}
					t.Fatalf("unexpected replay %+v", q.Request)
					return wire.Reply{}
				})
				if !retried && step != "hello" && step != "watch" && step != "stdout" {
					t.Fatal("lost recovery obligation")
				}
				id := uint64(1)
				if step == "query" {
					id++
				}
				promptAfter(t, frames, p.r, p.k, id)
			})
		}
	}
}

// A local storage limit remains visible for cleanup. It cannot make
// an otherwise healthy box wait for the user to discard a child's output.
func TestReconcileCapped(t *testing.T) {
	p := readyPeer(t)
	healthy := p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.feed(t, "stray\n")
	data := bytes.Repeat([]byte(resultFrame), 1200)
	p.restart(t)
	frames := recoveryFrames(t, p.l, p.b)
	ch := p.reconnectAsync(t.Context(), p.m, p.b)
	pass := driveRecovery(t, frames, ch, func(q recoveryFrame) wire.Reply {
		switch q.Op {
		case "list":
			return wire.Reply{Counter: 17, Processes: []wire.Process{{Number: 1, Stdout: wire.Stream{End: 6 + int64(len(data))}}, {Number: 2}}}
		case "close":
			if q.Process == 1 {
				return wire.Reply{}
			}
		case "read":
			if q.Process == 2 || q.Process == 1 && q.Stream == "stderr" {
				return wire.Reply{}
			}
		}
		t.Fatalf("unexpected frame %+v", q.Request)
		return wire.Reply{}
	})
	if pass.blocked || len(pass.Stalled) != 1 || pass.Stalled[0] != p.k || !pass.seen[p.k].Capped {
		t.Fatalf("wrong stall %+v", pass)
	}
	promptAfter(t, frames, p.r, healthy, 1)
	if _, err := p.r.holdPrompt(t.Context(), p.k, message("blocked"), blocks()); err == nil {
		t.Fatal("sent to suspended child")
	}
}

func TestReconcileRedial(t *testing.T) {
	p := readyPeer(t)
	k := p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	w := pendingPrompt(t, p, k, "write", firstLine)
	ch := p.reconnectAsync(t.Context(), p.m, p.b)
	check(t, p.l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := p.l.Accept()
	check(t, err)
	check(t, c.Close()) // First dial fails during Hello. The pin has not changed.
	check(t, p.l.SetDeadline(time.Time{}))
	frames := recoveryFrames(t, p.l, p.b)
	queried, closed := false, false
	pass := driveRecovery(t, frames, ch, func(q recoveryFrame) wire.Reply {
		switch q.Op {
		case "list":
			return wire.Reply{Counter: 17, Processes: []wire.Process{{Number: 1}, {Number: 2}}}
		case "read":
			return wire.Reply{}
		case "query":
			if queried || q.Process != 2 || q.ID != w.InputID {
				t.Fatal("wrong query")
			}
			queried = true
			return wire.Reply{Outcome: "unknown"}
		case "close":
			if !queried || closed || q.Process != 2 {
				t.Fatal("unexpected close")
			}
			closed = true
			return wire.Reply{}
		}
		t.Fatalf("unexpected frame %+v", q.Request)
		return wire.Reply{}
	})
	if pass.owner != p.r || !closed {
		t.Fatal("missed a newly owed close or changed routers")
	}
	p.status(t, k, "ready/closed")
	promptAfter(t, frames, p.r, p.k, 1)
}

// An abandoned read has no consumer and its timeout died with the
// runner. Only the hub's own registry and transcript helpers qualify.
func TestReconcileOrphan(t *testing.T) {
	for _, tc := range []struct {
		kind, source, harness string
		kill, pending         bool
	}{
		{"registry", "hub", "claude", true, false},
		{"transcript", "hub", "claude", true, false},
		{"login", "hub", "claude", false, false},
		{"registry", "device", "claude", false, false},
		{"transcript", "hub", "other", false, false},
		{"registry", "hub", "claude", false, true},
	} {
		t.Run(tc.kind+"/"+tc.source+"/"+tc.harness, func(t *testing.T) {
			p := readyPeer(t)
			s := p.fixture.save(t, p.b, startIntent{Source: tc.source, Key: "orphan", Kind: tc.kind, Harness: tc.harness}, 2)
			check(t, p.settleStart(t.Context(), s.startKey, "started", 2))
			k := child{s.startKey, 2}
			if tc.pending {
				check(t, p.r.local.saveExit(t.Context(), k, wire.Process{Number: 2, Exit: new(0)}, true))
			}
			p.restart(t)
			frames := recoveryFrames(t, p.l, p.b)
			var killed, forgotten, stdout, stderr bool
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if tc.kill && tc.kind == "transcript" {
				// A refused signal and a still-open pipe must report a
				// cleanup failure, without leaking the box diagnostic.
				ch := attempt(func() error { return p.r.finishHelper(ctx, k, true, nil) })
				for _, op := range []string{"signal", "close", "read", "read"} {
					q := receive(t, frames)
					if q.Op != op || q.Process != 2 {
						t.Fatalf("expected %s, got %+v", op, q.Request)
					}
					var reply wire.Reply
					if op == "signal" {
						reply.Error = "untrusted"
					}
					check(t, wire.Write(q.c, reply))
				}
				if err := receive(t, ch); err == nil || errors.Is(err, errHelperWaiting) || err.Error() != "box helper cleanup incomplete" {
					t.Fatalf("refused signal left a running orphan: %v", err)
				}
				barred(t, p.r)
			}
			driveRecovery(t, frames, p.reconnectAsync(ctx, p.m, p.b), func(q recoveryFrame) wire.Reply {
				switch q.Op {
				case "list":
					ps := []wire.Process{{Number: 1}}
					if !forgotten && !tc.pending {
						h := wire.Process{Number: 2}
						if killed {
							h.Exit = new(-int(syscall.SIGKILL))
						} else if !tc.kill {
							h.Exit = new(0)
						}
						ps = append(ps, h)
					}
					return wire.Reply{Processes: ps}
				case "signal":
					if q.Process != 2 || !tc.kill || killed || q.Signal != int(syscall.SIGKILL) || !q.Group {
						t.Fatalf("unsafe signal %+v", q.Request)
					}
					killed = true
					if tc.kind == "transcript" {
						// This time the group exited just before the signal.
						return wire.Reply{Error: "no such process"}
					}
					return wire.Reply{}
				case "close":
					if q.Process == 2 && !tc.pending {
						return wire.Reply{}
					}
				case "read":
					if q.Process == 1 {
						return wire.Reply{}
					}
					if q.Process == 2 && !tc.pending {
						if tc.kill && !killed {
							return wire.Reply{}
						}
						stdout = stdout || q.Stream == "stdout"
						stderr = stderr || q.Stream == "stderr"
						return wire.Reply{EOF: true}
					}
				case "forget":
					if q.Process != 2 || forgotten || !tc.pending && !(stdout && stderr) {
						t.Fatalf("early forget %+v", q.Request)
					}
					forgotten = true
					if tc.pending {
						return wire.Reply{Error: "unknown process"}
					}
					return wire.Reply{}
				}
				t.Fatalf("unexpected recovery frame %+v", q.Request)
				return wire.Reply{}
			})
			if !forgotten || tc.kill != killed {
				t.Fatalf("forgotten %t, killed %t", forgotten, killed)
			}
			promptAfter(t, frames, p.r, p.k, 1)
		})
	}
}
