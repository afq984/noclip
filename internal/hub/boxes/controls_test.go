package boxes

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

func endRequest(kind string) request {
	return request{Source: "device", Key: "end", Kind: kind}
}

func endAsync(ctx context.Context, r *router, k child, q request) <-chan writeResult {
	return promptAsync(func() (input, error) { return r.stopInput(ctx, k, q) })
}

func interruptAsync(ctx context.Context, r *router, k child, q request) <-chan writeResult {
	return promptAsync(func() (input, error) { return r.issueInterrupt(ctx, k, q) })
}

func interruptFrame(t *testing.T, c net.Conn, k child, q request, id uint64, cancel bool) string {
	t.Helper()
	l, err := claude.InterruptLine(claude.LineID(k.Box, q.Source, q.Key), cancel)
	check(t, err)
	inputFrame(t, c, "write", k, id, l.Bytes)
	return l.ID
}

// lastLook answers the look at the agent's output that comes before an
// Interrupt's write, on a connection of its own.
func lastLook(t *testing.T, l *net.UnixListener, instance string) {
	t.Helper()
	c := startPeer(t, l, instance)
	var q wire.Request
	check(t, wire.Read(c, &q))
	if q.Op != "read" || q.Stream != "stdout" {
		t.Fatalf("got %+v", q)
	}
	check(t, wire.Write(c, wire.Reply{}))
}

func stopFixture(t *testing.T) (*Manager, *fixture, box, *net.UnixListener, child, *router) {
	t.Helper()
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.claude(t, b, firstLine, 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	r := getRouter(t, m, b)
	admit(r)
	return m, f, b, l, k, r
}

func localStop(t *testing.T, ch <-chan writeResult, k child, q request) input {
	t.Helper()
	got := receive(t, ch)
	check(t, got.err)
	if got.child != k || got.request != q || got.State != "local" || got.InputID != 0 || got.HubID == 0 || got.Outcome != "" || got.CancelQueued || got.LineID != "" || got.Body != nil {
		t.Fatalf("local stop %+v", got)
	}
	return got.input
}

// issueInterrupt is an Interrupt without the app's record of it.
func (r *router) issueInterrupt(ctx context.Context, k child, q request) (input, error) {
	if q.Kind != "interrupt" || q.Turn == "" {
		return input{}, errStale
	}
	return r.issueInput(ctx, input{child: k, request: q}, nil, func(ctx context.Context, db records) (input, bool, error) {
		return db.saveLine(ctx, k, q, nil, func() (inputLine, error) { return interruptLine(k, q, false) })
	})
}

func TestStopBusy(t *testing.T) {
	for _, blocked := range []string{"write", "query"} {
		t.Run(blocked, func(t *testing.T) {
			m, f, b, l, k, r := stopFixture(t)
			ctx := t.Context()
			f.event(t, k, "turn", "t", "")
			first := f.hold(t, k, "one", firstLine)
			later := f.hold(t, k, "two", secondLine)
			running := dispatchAsync(ctx, r, first, allowPrompt)
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, "write", k, 1, first.Body)
			if blocked == "query" {
				check(t, c.Close())
				c = startPeer(t, l, b.Instance)
				inputFrame(t, c, "query", k, 1, nil)
			}
			// Neither the occupied slot nor a withheld reply can delay close.
			next := dispatchAsync(ctx, r, later, allowPrompt)
			waitTicket(t, r, r.writers, k, later.Key, 2)
			q := endRequest("stop")
			stop := endAsync(ctx, r, k, q)
			closeConn := startPeer(t, l, b.Instance)
			inputFrame(t, closeConn, "close", k, 0, nil)
			f.status(t, k, "ready/closing")
			_, err := r.holdPrompt(ctx, k, message("fresh"), blocks())
			refused(t, "hold after Stop", err)
			check(t, wire.Write(closeConn, wire.Reply{}))
			local := localStop(t, stop, k, q)
			if blocked == "query" {
				startEOF(t, closeConn)
			}
			f.status(t, k, "ready/closed")
			if again := localStop(t, endAsync(ctx, r, k, q), k, q); !reflect.DeepEqual(again, local) {
				t.Fatal("changed Stop")
			}
			check(t, wire.Write(c, wire.Reply{Outcome: "unknown"}))
			wantWrite(t, running, 1, client.Unknown)
			refused(t, "waiting dispatch after Stop", receive(t, next).err)
			_, err = r.issueInterrupt(ctx, k, request{Source: "device", Key: "interrupt", Kind: "interrupt", Turn: "t"})
			refused(t, "interrupt after Stop", err)
			f.open(t, b, later)
			f.status(t, k, "ready/closed")
			m.detach(r)
			startEOF(t, c)
			if blocked == "write" {
				startEOF(t, closeConn)
			}
		})
	}
}

func TestInterruptPriority(t *testing.T) {
	m, f, b, l, k, r := stopFixture(t)
	ctx := t.Context()
	advertise(t, f, k, cancelFlag)
	first := f.hold(t, k, "first", firstLine)
	second := f.hold(t, k, "second", secondLine)
	ongoing := dispatchAsync(ctx, r, first, allowPrompt)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, first.Body)
	queued := dispatchAsync(ctx, r, second, allowPrompt)
	waitTicket(t, r, r.writers, k, second.Key, 2)
	q := request{Source: "device", Key: "urgent", Kind: "interrupt", Turn: "at:0"}
	interrupt := interruptAsync(ctx, r, k, q)
	waitWrite(t, interrupt)
	// Advance the queue only when both requests are waiting.
	waitTicket(t, r, r.writers, k, second.Key, 3)
	r.mu.Lock()
	tickets := r.writers[k.Process].tickets
	ordered := tickets[0].Key == first.Key && tickets[1].Key == q.Key
	r.mu.Unlock()
	if !ordered {
		t.Fatal("Interrupt should pass only the waiting prompt")
	}
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, ongoing, 1, client.Written)
	lastLook(t, l, b.Instance)
	id := interruptFrame(t, c, k, q, 2, false)
	saved, err := loadInput(ctx, f.db.DB, k, q)
	check(t, err)
	if saved.Outcome != "pending" || saved.LineID != id || saved.InputID != 2 || saved.Turn != q.Turn {
		t.Fatalf("intent %+v", saved)
	}
	if retry := receive(t, interruptAsync(ctx, r, k, q)); retry.err != nil || !reflect.DeepEqual(saved, retry.input) {
		t.Fatal("lost pending interrupt retry")
	}
	// The receipt doesn't end T or U. The CLI can abort U in transit.
	saveControlFrame(t, f, k, `{"type":"result","subtype":"success"}`)
	saveControlFrame(t, f, k, `{"type":"command_lifecycle","command_uuid":"`+firstLine+`","state":"started"}`)
	f.control(t, k, "control_ok", id)
	d, err := f.loadDriver(ctx, k.Box, firstLine)
	check(t, err)
	if d.Turn != firstLine {
		t.Fatalf("receipt ended %q", d.Turn)
	}
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	w := wantWrite(t, interrupt, 2, client.Written)
	if w.Turn != q.Turn || w.CancelQueued {
		t.Fatal("target changed in flight")
	}
	inputFrame(t, c, "write", k, 3, second.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, queued, 3, client.Written)
	saveControlFrame(t, f, k, `{"type":"result","subtype":"error_during_execution","is_error":true}`)
	var turns string
	check(t, f.db.DB.QueryRow(`SELECT group_concat(turn || '=' || json_extract(CAST(payload AS TEXT), '$.subtype') ORDER BY end_offset)
		FROM box_events WHERE kind='result' AND decision='applied'`).Scan(&turns))
	if turns != "at:0=success,"+firstLine+"=error_during_execution" {
		t.Fatalf("results %q", turns)
	}
	r.pause()
	if retry := wantWrite(t, interruptAsync(ctx, r, k, q), 2, client.Written); !reflect.DeepEqual(retry, w) {
		t.Fatal("changed settled interrupt")
	}
	q.Turn = firstLine
	_, err = r.issueInterrupt(ctx, k, q)
	if !errors.Is(err, errStale) {
		t.Fatalf("accepted changed intent: %v", err)
	}
	m.detach(r)
	startEOF(t, c)
}

func TestInterruptStale(t *testing.T) {
	_, f, _, _, k, r := stopFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	f.event(t, k, "turn", "t", "")
	q := request{Source: "device", Key: "missed", Kind: "interrupt", Turn: "t"}
	_, release := r.inputSlot(r.writers, &input{child: k})
	waiting := interruptAsync(ctx, r, k, q)
	waitTicket(t, r, r.writers, k, q.Key, 2)
	f.event(t, k, "result", "t", "")
	f.event(t, k, "turn", "u", "")
	release()
	if err := receive(t, waiting).err; !errors.Is(err, errStale) {
		t.Fatalf("stale Turn: %v", err)
	}
	q.Turn, q.Source = "u", "hub"
	_, err := r.issueInterrupt(ctx, k, q)
	refused(t, "hub interrupt", err)
	var n int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests").Scan(&n))
	if n != 0 {
		t.Fatal("spent a key for an invalid Interrupt")
	}
}

func advertise(t *testing.T, f *fixture, k child, flags string) {
	t.Helper()
	saveControlFrame(t, f, k, `{"type":"system","subtype":"init","session_id":"`+firstLine+`","capabilities":[`+flags+`]}`)
}

// Save the real decoder state and its projected turn in one transaction.
func saveControlFrame(t *testing.T, f *fixture, k child, frame string) {
	t.Helper()
	p := f.point(t, k)
	data := []byte(frame + "\n")
	out, err := claude.Decode(claude.Input{Checkpoint: claude.Checkpoint{Stdout: p.Stdout, Stderr: p.Stderr, Version: p.Version, State: p.State}, Session: firstLine, Stdout: data})
	check(t, err)
	if len(out.Faults) != 0 || out.Stdout != int64(len(data)) {
		t.Fatal("decoder failed")
	}
	var events []event
	for _, o := range out.Observations {
		events = append(events, event{End: o.End, Kind: o.Kind, Turn: o.Turn, Correlation: o.Correlation, Version: 1, Payload: o.Payload})
	}
	check(t, f.observe(t.Context(), k, p, prefix{data, events}, prefix{}, decoder{out.Version, out.State}))
}

const cancelFlag = `"interrupt_cancel_queued_v1"`

func TestStopFinal(t *testing.T) {
	for _, mode := range []string{"before", "started", "latest", "removed", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			m, f, b, l, k, r := stopFixture(t)
			ctx, q := t.Context(), endRequest("stop")
			switch mode {
			case "started":
				saveControlFrame(t, f, k, `{"type":"command_lifecycle","command_uuid":"`+firstLine+`","state":"started"}`)
			case "latest":
				advertise(t, f, k, `"msg_lifecycle_v1"`)
				advertise(t, f, k, cancelFlag)
			case "removed":
				advertise(t, f, k, cancelFlag)
				advertise(t, f, k, "")
			case "unrelated":
				advertise(t, f, k, `"msg_lifecycle_v1"`)
			}
			f.exec(t, `CREATE TRIGGER ordered BEFORE INSERT ON box_inputs
       WHEN (SELECT input_state FROM box_processes)<>'open' BEGIN SELECT RAISE(ABORT,'already closing'); END`)
			held := f.hold(t, k, "held", firstLine)
			stop := endAsync(ctx, r, k, q)
			c := startPeer(t, l, b.Instance)
			cancel := mode == "latest"
			id := interruptFrame(t, c, k, q, 1, cancel)
			f.status(t, k, "ready/closing")
			saved, err := loadInput(ctx, f.db.DB, k, q)
			check(t, err)
			if saved.State != "dispatched" || saved.Outcome != "pending" || saved.CancelQueued != cancel || saved.LineID != id || saved.InputID != 1 ||
				saved.LineBytes != len(saved.Body) || saved.LineVersion != claude.LineVersion {
				t.Fatalf("saved %+v", saved)
			}
			f.open(t, b, held, saved)
			// An identical Stop can read the operation before the pipe reply.
			retry := receive(t, endAsync(ctx, r, k, q))
			check(t, retry.err)
			if !reflect.DeepEqual(saved, retry.input) {
				t.Fatal("pending retry changed")
			}
			_, err = r.stopInput(ctx, k, endRequest("drain"))
			refused(t, "changed Stop kind", err)
			check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
			ctl := startPeer(t, l, b.Instance)
			inputFrame(t, ctl, "close", k, 0, nil)
			f.status(t, k, "ready/closing")
			f.open(t, b, held)
			check(t, wire.Write(ctl, wire.Reply{}))
			got := wantWrite(t, stop, 1, client.Written)
			f.status(t, k, "ready/closed")
			another := q
			another.Key = "another"
			_, err = r.stopInput(ctx, k, another)
			refused(t, "new Stop after close", err)
			_, err = r.dispatchPrompt(ctx, held, allowPrompt)
			refused(t, "held after final line", err)
			r.pause()
			if again := wantWrite(t, endAsync(ctx, r, k, q), 1, client.Written); !reflect.DeepEqual(again, got) {
				t.Fatal("settled retry changed")
			}
			check(t, r.recoverClose(ctx, k))
			m.detach(r)
			startEOF(t, ctl)
			startEOF(t, c)
		})
	}
}

func TestStopLocal(t *testing.T) {
	for _, mode := range []string{"drain", "recovery", "suspended", "pending", "startup", "unsupported", "malformed", "session", "turn", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			m, f, b, l, k, r := stopFixture(t)
			ctx, q := t.Context(), endRequest("stop")
			status := "ready"
			var open []input
			if mode != "startup" && mode != "pending" {
				advertise(t, f, k, cancelFlag)
			}
			switch mode {
			case "drain":
				q.Kind = "drain"
			case "recovery":
				r.pause()
			case "suspended":
				p := f.point(t, k)
				check(t, f.observe(ctx, k, p, prefix{}, prefix{}, p.decoder, streamRange{Stream: "stdout", Start: p.Stdout, Code: "session_change"}))
			case "pending":
				// A crash left no owner of the in-memory slot.
				w, _, err := f.dispatchHeld(ctx, f.hold(t, k, "held", firstLine))
				check(t, err)
				open = []input{w}
			case "startup":
				f.exec(t, "UPDATE box_processes SET startup='waiting'")
				status = "failed"
			case "unsupported":
				f.exec(t, "UPDATE box_processes SET adapter_version=42")
			case "malformed":
				f.exec(t, "UPDATE box_processes SET adapter_state=x'7B'")
			case "session":
				f.exec(t, "UPDATE box_starts SET session=?", secondLine)
				f.exec(t, "UPDATE box_drivers SET session=?", secondLine)
			case "turn":
				f.exec(t, "UPDATE box_drivers SET turn='other'")
			case "exhausted":
				f.exec(t, "UPDATE box_processes SET last_input_id=9223372036854775807")
			}
			stop := endAsync(ctx, r, k, q)
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, "close", k, 0, nil)
			f.status(t, k, status+"/closing")
			check(t, wire.Write(c, wire.Reply{}))
			localStop(t, stop, k, q)
			f.status(t, k, status+"/closed")
			f.open(t, b, open...)
			if mode == "recovery" {
				barred(t, r)
			} else {
				_, err := r.initialize(ctx, k)
				refused(t, "Initialize after Stop", err)
			}
			m.detach(r)
			startEOF(t, c)
		})
	}
}

func TestStopDeadline(t *testing.T) {
	for _, mode := range []string{"timeout", "cancel", "refusal"} {
		t.Run(mode, func(t *testing.T) {
			m, f, b, l, k, r := stopFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := endAsync(ctx, r, k, endRequest("stop"))
			c := startPeer(t, l, b.Instance)
			interruptFrame(t, c, k, endRequest("stop"), 1, false)
			switch mode {
			case "cancel":
				cancel()
			case "refusal":
				check(t, wire.Write(c, wire.Reply{Error: "refused"}))
			}
			ctl := startPeer(t, l, b.Instance)
			inputFrame(t, ctl, "close", k, 0, nil)
			check(t, wire.Write(ctl, wire.Reply{}))
			if mode == "refusal" {
				wantWrite(t, stop, 1, client.NotWritten)
			} else {
				got := receive(t, stop)
				refused(t, mode, got.err)
				barred(t, r)
				f.open(t, b, got.input)
				done := attempt(func() error { return r.recoverInput(t.Context(), got.input) })
				inputFrame(t, ctl, "query", k, 1, nil)
				check(t, wire.Write(ctl, wire.Reply{Outcome: "written"}))
				check(t, receive(t, done))
				f.open(t, b)
			}
			f.status(t, k, "ready/closed")
			m.detach(r)
			startEOF(t, c)
			startEOF(t, ctl)
		})
	}
}

func TestStopCrash(t *testing.T) {
	const env = "NOCLIP_TEST_STOP_CUT"
	q := endRequest("stop")
	if cut := os.Getenv(env); cut != "" {
		db, err := store.Open(os.Getenv(env + "_DIR"))
		check(t, err)
		m := lockRoot(t, os.Getenv(env+"_ROOT"))
		check(t, m.Attach(db))
		ctx := t.Context()
		b, err := (records{db}).load(ctx, os.Getenv(env+"_ID"))
		check(t, err)
		d, err := (records{db}).loadDriver(ctx, b.ID, firstLine)
		check(t, err)
		r := getRouter(t, m, b)
		admit(r)
		if cut != "before" {
			_, err = r.stopInput(ctx, child{d.startKey, d.Process}, q)
			check(t, err)
		}
		_, err = os.NewFile(3, "cut").Write([]byte{1})
		check(t, err)
		time.Sleep(time.Minute)
		t.Fatal("worker survived")
	}
	for _, cut := range []string{"before", "reserved", "sent", "settled", "close", "closed"} {
		t.Run(cut, func(t *testing.T) {
			m, f, b, l, k, _ := stopFixture(t)
			advertise(t, f, k, cancelFlag)
			m.Close()
			check(t, f.db.Close())
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			self, err := os.Executable()
			check(t, err)
			signal, notify, err := os.Pipe()
			check(t, err)
			defer signal.Close()
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestStopCrash$")
			cmd.Env = append(os.Environ(), env+"="+cut, env+"_DIR="+f.dir, env+"_ROOT="+m.runtime, env+"_ID="+b.ID)
			cmd.ExtraFiles = []*os.File{notify}
			cmd.Stderr, cmd.Stdout = os.Stderr, os.Stdout
			check(t, cmd.Start())
			check(t, notify.Close())
			dial := func() net.Conn {
				t.Helper()
				until := time.Now().Add(5 * time.Second)
				check(t, l.SetDeadline(until))
				c, err := l.Accept()
				check(t, err)
				check(t, c.SetDeadline(until))
				t.Cleanup(func() { c.Close() })
				return c
			}
			var sockets []net.Conn
			switch cut {
			case "before":
			case "reserved":
				sockets = append(sockets, dial()) // withhold Hello before the write
			default:
				c := startPeer(t, l, b.Instance)
				sockets = append(sockets, c)
				interruptFrame(t, c, k, q, 1, true)
				if cut != "sent" {
					check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
					if cut == "settled" {
						sockets = append(sockets, dial()) // withhold Hello before close
					} else {
						ctl := startPeer(t, l, b.Instance)
						sockets = append(sockets, ctl)
						inputFrame(t, ctl, "close", k, 0, nil)
						if cut == "closed" {
							check(t, wire.Write(ctl, wire.Reply{}))
						}
					}
				}
			}
			if cut == "before" || cut == "closed" {
				check(t, signal.SetReadDeadline(time.Now().Add(5*time.Second)))
				_, err = io.ReadFull(signal, make([]byte, 1))
				check(t, err)
			}
			check(t, cmd.Process.Kill())
			if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != -1 {
				t.Fatalf("kill failed: %v", err)
			}
			for _, c := range sockets {
				startEOF(t, c)
			}
			f.reopen(t)
			m = lockRoot(t, m.runtime)
			check(t, m.Attach(f.db))
			r := getRouter(t, m, b)
			if cut == "before" {
				if _, err := loadInput(ctx, f.db.DB, k, q); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("premature stop: %v", err)
				}
				f.status(t, k, "ready/open")
				admit(r)
				ch := endAsync(ctx, r, k, q)
				c := startPeer(t, l, b.Instance)
				interruptFrame(t, c, k, q, 1, true)
				check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
				ctl := startPeer(t, l, b.Instance)
				inputFrame(t, ctl, "close", k, 0, nil)
				check(t, wire.Write(ctl, wire.Reply{}))
				wantWrite(t, ch, 1, client.Written)
				m.detach(r)
				startEOF(t, c)
				startEOF(t, ctl)
				return
			}
			// There is one immutable decision even before any wire bytes.
			saved, err := loadInput(ctx, f.db.DB, k, q)
			check(t, err)
			pending := cut == "reserved" || cut == "sent"
			if saved.HubID != 1 || saved.InputID != 1 || !saved.CancelQueued || pending != (saved.Outcome == "pending") {
				t.Fatalf("saved %+v", saved)
			}
			got, err := r.stopInput(ctx, k, q)
			check(t, err)
			if !reflect.DeepEqual(got, saved) {
				t.Fatal("changed retry")
			}
			out := client.Written
			if cut == "closed" {
				f.status(t, k, "ready/closed")
				check(t, r.recoverClose(ctx, k))
			} else {
				f.status(t, k, "ready/closing")
				// Recovery can close while the final input is still pending.
				closing := attempt(func() error { return r.recoverClose(ctx, k) })
				ctl := startPeer(t, l, b.Instance)
				inputFrame(t, ctl, "close", k, 0, nil)
				check(t, wire.Write(ctl, wire.Reply{}))
				check(t, receive(t, closing))
				if pending {
					if cut == "reserved" {
						out = client.NotWritten
					}
					query := attempt(func() error { return r.recoverInput(ctx, saved) })
					inputFrame(t, ctl, "query", k, 1, nil)
					check(t, wire.Write(ctl, wire.Reply{Outcome: string(out)}))
					check(t, receive(t, query))
				}
				defer startEOF(t, ctl)
			}
			f.status(t, k, "ready/closed")
			f.open(t, b)
			barred(t, r)
			admit(r)
			final := wantWrite(t, endAsync(ctx, r, k, q), 1, out)
			if final.HubID != saved.HubID || final.LineID != saved.LineID || !final.CancelQueued {
				t.Fatal("lost original Stop")
			}
			m.detach(r)
		})
	}
}

func TestStopCommit(t *testing.T) {
	for _, kind := range []string{"stop", "drain"} {
		t.Run(kind, func(t *testing.T) {
			_, f, b, _, k, r := stopFixture(t)
			q := endRequest(kind)
			f.exec(t, `CREATE TABLE late (bad TEXT REFERENCES boxes(id) DEFERRABLE INITIALLY DEFERRED);
        CREATE TRIGGER interrupt AFTER UPDATE OF input_state ON box_processes BEGIN INSERT INTO late VALUES('unknown'); END`)
			got, err := r.stopInput(t.Context(), k, q)
			if !errors.Is(err, errInputCommit) || got.HubID != 0 {
				t.Fatalf("uncertain Stop %+v %v", got, err)
			}
			barred(t, r)
			f.status(t, k, "ready/open")
			f.open(t, b)
			if _, err := loadInput(t.Context(), f.db.DB, k, q); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("partial Stop %v", err)
			}
		})
	}
}

func TestStopDuringFinalInterrupt(t *testing.T) {
	_, f, b, l, k, r := stopFixture(t)
	ctx, q := t.Context(), endRequest("stop")
	first := endAsync(ctx, r, k, q)
	c := startPeer(t, l, b.Instance)
	interruptFrame(t, c, k, q, 1, false)
	// A different request can close while the first Stop awaits its write.
	q.Key = "another"
	second := endAsync(ctx, r, k, q)
	ctl := startPeer(t, l, b.Instance)
	inputFrame(t, ctl, "close", k, 0, nil)
	check(t, wire.Write(ctl, wire.Reply{}))
	localStop(t, second, k, q)
	f.status(t, k, "ready/closed")
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, first, 1, client.Written)
	f.open(t, b)
}

func TestStopCloseDue(t *testing.T) {
	for _, tc := range []struct{ cause, kind, startup string }{
		{"unknown", "stop", "ready"},
		{"control_error", "stop", "failed"},
		{"unknown", "drain", "ready"},
	} {
		t.Run(tc.cause+"/"+tc.kind, func(t *testing.T) {
			_, f, b, l, k, r := stopFixture(t)
			ctx := t.Context()
			if tc.cause == "unknown" {
				w := f.hold(t, k, "prompt", firstLine)
				write := dispatchAsync(ctx, r, w, allowPrompt)
				c := startPeer(t, l, b.Instance)
				inputFrame(t, c, "write", k, 1, w.Body)
				check(t, wire.Write(c, wire.Reply{Outcome: "unknown"}))
				wantWrite(t, write, 1, client.Unknown)
			} else {
				f.exec(t, "UPDATE box_processes SET startup='waiting'")
				init := initAsync(ctx, r, k)
				c, id := initFrame(t, l, k)
				check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
				wantWrite(t, init, 1, client.Written)
				f.control(t, k, "control_error", id)
			}
			f.status(t, k, tc.startup+"/closing")
			_, done, err := r.begin(ctx, true)
			check(t, err)
			done()

			// The close is due even though no recovery or writer owns it.
			q := endRequest(tc.kind)
			stop := endAsync(ctx, r, k, q)
			waitWrite(t, stop)
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, "close", k, 0, nil)
			check(t, wire.Write(c, wire.Reply{}))
			localStop(t, stop, k, q)
			f.status(t, k, tc.startup+"/closed")
			f.open(t, b)
		})
	}
}

func TestStopCloseRetry(t *testing.T) {
	m, f, b, l, k, r := stopFixture(t)
	ctx := t.Context()
	stop := endAsync(ctx, r, k, endRequest("drain"))
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "private peer detail"}))
	failed := receive(t, stop)
	if failed.err == nil || strings.Contains(failed.err.Error(), "private") || failed.State != "local" {
		t.Fatalf("bad close refusal %+v", failed)
	}
	barred(t, r)
	f.status(t, k, "ready/closing")
	f.exec(t, `CREATE TRIGGER refuse BEFORE UPDATE ON box_processes BEGIN SELECT RAISE(IGNORE); END`)
	admit(r)
	retry := func() <-chan error { return attempt(func() error { return r.recoverClose(ctx, k) }) }
	result := retry()
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	refused(t, "lost close commit", receive(t, result))
	barred(t, r)
	f.status(t, k, "ready/closing")
	f.exec(t, "DROP TRIGGER refuse")
	result = retry()
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	check(t, receive(t, result))
	f.status(t, k, "ready/closed")
	check(t, r.recoverClose(ctx, k))
	m.detach(r)
	startEOF(t, c)
}

// The live loop can release an agent that ends by itself while its input is
// being closed. That is no fault of the box.
func TestStopReleased(t *testing.T) {
	for name, reply := range map[string]wire.Reply{"saved": {}, "forgotten": {Error: "unknown process"}} {
		t.Run(name, func(t *testing.T) {
			m, f, b, l, k, r := stopFixture(t)
			ctx := t.Context()
			stop := endAsync(ctx, r, k, endRequest("drain"))
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, "close", k, 0, nil)
			// The box forgets it between the release's two saves.
			state := map[string]string{"saved": "forgotten", "forgotten": "pending"}[name]
			f.exec(t, "UPDATE box_processes SET forget_state=?", state)
			check(t, wire.Write(c, reply))
			check(t, receive(t, stop).err)
			if _, done, err := r.begin(ctx, true); err != nil {
				t.Fatal("the box was closed: ", err)
			} else {
				done()
			}
			m.detach(r)
			startEOF(t, c)
		})
	}
}

func TestStopDetach(t *testing.T) {
	for _, op := range []string{"interrupt", "stop", "close"} {
		t.Run(op, func(t *testing.T) {
			m, f, b, l, k, r := stopFixture(t)
			ctx, q := t.Context(), endRequest("stop")
			call := func() error { _, err := r.stopInput(ctx, k, q); return err }
			switch op {
			case "close":
				_, _, err := f.saveLine(ctx, k, endRequest("drain"), nil, nil)
				check(t, err)
				call = func() error { return r.recoverClose(ctx, k) }
			case "interrupt":
				advertise(t, f, k, cancelFlag)
				q.Kind, q.Turn = op, "at:0"
				call = func() error { _, err := r.issueInterrupt(ctx, k, q); return err }
			}
			done, open := attempt(call), 4
			if op == "interrupt" {
				lastLook(t, l, b.Instance)
				open++ // the connection it looks on
			}
			c := startPeer(t, l, b.Instance)
			if op == "close" {
				inputFrame(t, c, "close", k, 0, nil)
			} else {
				interruptFrame(t, c, k, q, 1, false)
			}
			joined := attempt(func() error { r.workers.Wait(); return nil })
			select {
			case <-joined:
				t.Fatal("unregistered call")
			case <-time.After(30 * time.Millisecond):
			}
			runtimeFDs(t, m.runtime, open)
			m.detach(r)
			refused(t, "detached call", receive(t, done))
			check(t, receive(t, joined))
			startEOF(t, c)
			runtimeFDs(t, m.runtime, 2)
			refused(t, "after detach", call())
			if op == "interrupt" {
				f.status(t, k, "ready/open")
			} else {
				f.status(t, k, "ready/closing")
			}
			if op != "close" {
				w, err := loadInput(ctx, f.db.DB, k, q)
				check(t, err)
				f.open(t, b, w)
			}
		})
	}
}

// An Interrupt or an answer can arrive after the old head checked the queue but
// before that head finishes checking for a saved operation.
func TestInterruptLookup(t *testing.T) {
	for _, kind := range []string{"interrupt", "answer"} {
		t.Run(kind, func(t *testing.T) {
			_, _, _, _, k, r := stopFixture(t)
			held := &input{child: k, State: "held"}
			slot, release := r.inputSlot(r.writers, held)
			defer release()
			var urgent func()
			checked := false
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, done, err := r.admitTurn(ctx, slot, held, func(context.Context) error {
				if urgent == nil {
					_, urgent = r.inputSlot(r.writers, &input{child: k, request: request{Kind: kind}})
				} else if !checked {
					checked = true
					urgent()
				}
				return sql.ErrNoRows
			})
			check(t, err)
			done()
			if !checked {
				t.Fatal("a prompt barged ahead")
			}
		})
	}
}

func TestStopBinding(t *testing.T) {
	m, f, b, l, k, r := stopFixture(t)
	q := endRequest("drain")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	refused(t, "open input", r.recoverClose(ctx, k))
	for _, edit := range []func(*request){
		func(q *request) { q.Source = "hub" },
		func(q *request) { q.Source = "" },
		func(q *request) { q.Key = "" },
		func(q *request) { q.Kind = "message" },
		func(q *request) { q.Question = "q" },
		func(q *request) { q.Turn = "t" },
	} {
		bad := q
		edit(&bad)
		_, err := r.stopInput(ctx, k, bad)
		if !errors.Is(err, errStale) {
			t.Fatalf("bad request %+v: %v", bad, err)
		}
	}
	f.exec(t, "UPDATE boxes SET runtime_dir='/other'")
	_, err := r.stopInput(ctx, k, q)
	refused(t, "moved Stop", err)
	f.status(t, k, "ready/open")
	f.exec(t, "UPDATE boxes SET runtime_dir=?", m.runtime)
	_, _, err = f.saveLine(ctx, k, q, nil, nil)
	check(t, err)
	for _, edit := range []func(*child){
		func(k *child) { k.Job = "other" },
		func(k *child) { k.ID++ },
		func(k *child) { k.Process++ },
		func(k *child) { k.Box = "other" },
		func(k *child) { k.Instance = "old" },
	} {
		bad := k
		edit(&bad)
		refused(t, "wrong child", r.recoverClose(ctx, bad))
		_, err := r.stopInput(ctx, bad, q)
		refused(t, "wrong retry", err)
	}
	f.exec(t, "UPDATE box_drivers SET disposition='ended'")
	refused(t, "ended driver", r.recoverClose(ctx, k))
	f.exec(t, "UPDATE box_drivers SET disposition='live'")
	f.exec(t, "UPDATE box_drivers SET session=?", secondLine)
	refused(t, "wrong session", r.recoverClose(ctx, k))
	f.exec(t, "UPDATE box_drivers SET session=?", firstLine)
	f.exec(t, "UPDATE box_instances SET retired_at=1, retired_reason='replaced'")
	refused(t, "retired instance", r.recoverClose(ctx, k))
	f.exec(t, "UPDATE box_instances SET retired_at=NULL, retired_reason=NULL")
	f.exec(t, "UPDATE boxes SET runtime_dir='/other'")
	refused(t, "moved recovery", r.recoverClose(ctx, k))
	f.exec(t, "UPDATE boxes SET runtime_dir=?", m.runtime)
	check(t, ctx.Err())
	// Success on the socket still has to settle against the same binding.
	result := attempt(func() error { return r.recoverClose(ctx, k) })
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	f.exec(t, "UPDATE boxes SET runtime_dir='/other'")
	check(t, wire.Write(c, wire.Reply{}))
	refused(t, "moved after close", receive(t, result))
	barred(t, r)
	f.status(t, k, "ready/closing")
	m.detach(r)
	startEOF(t, c)
}

func TestStopReservedSlot(t *testing.T) {
	_, f, b, l, k, r := stopFixture(t)
	// The previous writer has the slot but hasn't reserved its ID yet.
	// Looking for pending input in the store cannot see this owner.
	slot, release := r.inputSlot(r.writers, &input{child: k})
	defer release()
	_, done, err := r.turn(t.Context(), slot.turn, false)
	check(t, err)
	defer done()
	q := endRequest("stop")
	stop := endAsync(t.Context(), r, k, q)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	localStop(t, stop, k, q)
	f.status(t, k, "ready/closed")
	f.open(t, b)
}
