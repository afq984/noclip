package boxes

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// flood is a box whose agent has always printed two more lines than were read.
func flood(t *testing.T, other func(recoveryFrame) wire.Reply) func(recoveryFrame) wire.Reply {
	line := int64(len(streamMore))
	var read int64
	return func(q recoveryFrame) wire.Reply {
		switch {
		case q.Op == "list":
			return wire.Reply{Processes: []wire.Process{{Number: 1, LastID: 1, Stdout: wire.Stream{End: read + 2*line}}}}
		case q.Op == "read" && q.Stream == "stdout":
			read = max(read, q.Offset+line)
			return wire.Reply{Data: []byte(streamMore), First: q.Consumed}
		case q.Op == "read":
			return wire.Reply{First: q.Consumed}
		}
		return other(q)
	}
}

// An agent that never pauses holds up neither its box nor a write to be
// settled. The pass says that more is waiting.
func TestOpenBusy(t *testing.T) {
	p := readyPeer(t)
	pendingPrompt(t, p, p.k, "sent", firstLine)
	p.restart(t)
	var queried bool
	x := p.opens(t, t.Context(), recoveryFrames(t, p.l, p.b), flood(t, func(q recoveryFrame) wire.Reply {
		if q.Op != "query" || q.ID != 1 {
			t.Fatalf("unexpected action %+v", q.Request)
		}
		queried = true
		return wire.Reply{Outcome: "written"}
	}))
	check(t, x.err)
	if !queried || !x.pass.More {
		t.Fatalf("queried %v, more %v", queried, x.pass.More)
	}
	_, done, err := p.r.begin(t.Context(), true)
	check(t, err)
	done()
}

// A write that never settles doesn't keep the box closed. Claude Code's Initialize would,
// and then the app is told whose it is, so that the user can stop that agent.
func TestOpenStuckWrite(t *testing.T) {
	if settleTimeout >= 30*time.Second {
		t.Fatalf("%v is no less than a whole catch-up", settleTimeout)
	}
	defer func(d time.Duration) { settleTimeout = d }(settleTimeout)
	settleTimeout = 3 * time.Second // what the catch-up has beyond it is the computer's
	for _, kind := range []string{"message", "interrupt", "handshake", "thread", "initialize"} {
		t.Run(kind, func(t *testing.T) {
			p := readyPeer(t)
			pendingPrompt(t, p, p.k, "stuck", firstLine)
			p.exec(t, "UPDATE box_requests SET kind=?1,turn=CASE ?1 WHEN 'interrupt' THEN 'turn' END", kind)
			p.restart(t)
			var last hub.Box
			p.m.OnChange(func(b hub.Box) { last = b })
			// A second try would run into the end of the catch-up, and name nobody.
			ctx, cancel := context.WithTimeout(t.Context(), 18*settleTimeout/10)
			defer cancel()
			lists, queries := 0, 0
			x := p.opens(t, ctx, recoveryFrames(t, p.l, p.b), func(q recoveryFrame) wire.Reply {
				if q.Op == "list" {
					lists++
				}
				if q.Op == "query" {
					queries++
					return wire.Reply{Outcome: "pending"}
				}
				return idleBox(t, wire.Process{Number: 1, LastID: 1})(q)
			})
			if lists > 60 {
				t.Fatalf("asked %d times while it waited", lists)
			}
			if kind != "initialize" {
				check(t, x.err)
				if queries != 1 {
					t.Fatalf("asked %d times about the write", queries)
				}
				return
			}
			refused(t, "a stuck write", x.err)
			if last.Reason != "recovery_failed" || last.Agent != firstLine {
				t.Fatalf("told %+v", last)
			}
			barred(t, p.r)
		})
	}
}

// A full disk, or a box that dies, is no agent's fault.
func TestOpenBlamesNoAgent(t *testing.T) {
	for _, mode := range []string{"unsaved outcome", "box dies during a close"} {
		t.Run(mode, func(t *testing.T) {
			p := readyPeer(t)
			if mode == "unsaved outcome" {
				pendingPrompt(t, p, p.k, "sent", firstLine)
			} else {
				p.exec(t, "UPDATE box_processes SET input_state='closing'")
			}
			p.restart(t)
			p.exec(t, "CREATE TEMP TRIGGER cut BEFORE UPDATE OF outcome ON box_inputs BEGIN SELECT RAISE(ABORT,'database or disk is full'); END")
			var last hub.Box
			p.m.OnChange(func(b hub.Box) { last = b })
			frames, opened := recoveryFrames(t, p.l, p.b), openOne(t.Context(), p.m, p.records)
			for done := false; !done; {
				select {
				case x := <-opened:
					refused(t, mode, x.err)
					done = true
				case q := <-frames:
					switch q.Op {
					case "query":
						check(t, wire.Write(q.c, wire.Reply{Outcome: "written"}))
					case "close":
						check(t, errors.Join(p.l.Close(), q.c.Close()))
					default:
						check(t, wire.Write(q.c, idleBox(t, wire.Process{Number: 1, LastID: 1})(q)))
					}
				case <-time.After(time.Minute):
					t.Fatal("the opening doesn't end")
				}
			}
			if last.Reason != "check_failed" || last.Agent != "" || last.Router != "recovering" {
				t.Fatalf("told %+v", last)
			}
		})
	}
}

// A box opens once each agent was visited, however much is still unread. The
// live loop reads the rest from where the opening stopped.
func TestOpenBacklog(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			p := readyPeer(t)
			line := []byte(streamMore)
			end := int64(100 * len(line))
			proc := wire.Process{Number: 1}
			if stream == "stdout" {
				proc.Stdout.End = end
			} else {
				proc.Stderr.End = end
			}
			x := p.opens(t, t.Context(), recoveryFrames(t, p.l, p.b), func(q recoveryFrame) wire.Reply {
				if q.Op == "read" && q.Stream == stream && q.Offset < end {
					return wire.Reply{Data: line, First: q.Consumed}
				}
				return idleBox(t, proc)(q)
			})
			check(t, x.err)
			at := p.point(t, p.k)
			if got := at.Stdout + at.Stderr; got == 0 || got == end || !x.pass.More {
				t.Fatalf("read %+v of %d, more %v", at, end, x.pass.More)
			}
		})
	}
}

// Agents that never stop writing keep the journal full, and one has part of a
// line out. Nothing tells then whether the line is stuck, so the box opens after a
// while, and says so in the log.
func TestOpenAnyway(t *testing.T) {
	defer func(d time.Duration) { openAnyway = d }(openAnyway)
	openAnyway = 300 * time.Millisecond
	part, line := []byte(`{"type":"assistant`), []byte(streamMore)
	for name, other := range map[string]bool{"its own stderr": false, "another's stdout": true} {
		t.Run(name, func(t *testing.T) {
			var said logged
			log.SetOutput(&said)
			defer log.SetOutput(os.Stderr)
			p := readyPeer(t)
			procs := []wire.Process{{Number: 1, Stdout: wire.Stream{End: int64(len(part)), Full: true}}}
			more := &procs[0].Stderr
			if other {
				p.claude(t, p.b, secondLine, 2)
				p.exec(t, "UPDATE box_processes SET startup='ready'")
				procs = append(procs, wire.Process{Number: 2})
				more = &procs[1].Stdout
			}
			more.Full = true
			begun := time.Now()
			x := p.opens(t, t.Context(), recoveryFrames(t, p.l, p.b), func(q recoveryFrame) wire.Reply {
				switch {
				case q.Op == "list": // more has come at each look
					more.End += int64(100 * len(line))
					return wire.Reply{Processes: slices.Clone(procs)}
				case q.Op == "read" && q.Process == 1 && q.Stream == "stdout":
					return wire.Reply{Data: part[q.Offset:], First: q.Consumed, Full: true}
				case q.Op == "read" && (q.Stream == "stdout") == other && q.Offset < more.End:
					return wire.Reply{Data: line, First: q.Consumed, Full: true}
				}
				return idleBox(t)(q)
			})
			check(t, x.err)
			if took := time.Since(begun); took < openAnyway {
				t.Error("too early, after", took)
			}
			if text := said.String(); strings.Count(text, "with its journal full") != 1 || !strings.Contains(text, "and "+firstLine+" has part") {
				t.Errorf("logged %s", text)
			}
		})
	}
}

// A real box opens like that too, and still takes messages.
func TestOpenFullJournal(t *testing.T) {
	const part = `printf '{"type":"assistant'; `
	const flood = `long=$(head -c 60000 /dev/zero | tr '\0' x); wait go; while needed; do i=0; while [ $i -lt 50 ]; do i=$((i+1)); printf '{"type":"assistant","n":"%s"}\n' "$long"; done; done`
	for name, scripts := range map[string][2]string{"its own stderr": {part + "( " + flood + " ) >&2", "read -r line"},
		"another's stdout": {part + "read -r line", flood}} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, 1)
			f.flags = []string{"--journal-bytes", "33554432"} // less than one stream may hold
			f.hear()
			id := f.ids[0]
			check(t, f.m.SetRunning(t.Context(), id, f.s, true))
			f.paired(t, "device")
			var dirs []string
			for i, agent := range []string{"a", "b"} {
				dirs = append(dirs, f.agent(t, id, agent, scripts[i]))
				until(t, "the agent", func() bool { return f.run(t, id, agent) == "ready open - kept live" })
			}
			f.agent(t, id, "c", takes(id, "c"))
			until(t, "the third agent", func() bool { return f.run(t, id, "c") == "ready open - kept live" })
			f.m.Bar()
			if !f.m.Close() {
				t.Fatal("a box call is left")
			}
			f.m = nil
			for _, dir := range dirs {
				check(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0600))
			}
			f.fills(t, id)
			f.hub(t)
			within(t, time.Minute, "the box to open", func() bool { return f.m.open(id) })
			rid := f.rid(t, id, f.message(t, "device", id, "c", "1"))
			within(t, time.Minute, "the message", func() bool { return f.appSays(t, "device")[rid].Outcome == "delivered" })
		})
	}
}

// fills waits until a box's journal is full. Without a hub it stays so.
func (f *fleet) fills(t *testing.T, id string) {
	t.Helper()
	box := client.New(launch.SocketPath(f.s.RuntimeDir, id), "")
	defer box.Close()
	within(t, time.Minute, "the journal to fill", func() bool {
		w, err := box.Watch(t.Context(), 0, 0)
		check(t, err)
		return slices.ContainsFunc(w.Processes, func(p wire.Process) bool { return p.Stdout.Full || p.Stderr.Full })
	})
}

// What one visit left unread doesn't keep a box closed. A line that may be stuck
// in a full journal does, until an idle pass has told.
func TestReached(t *testing.T) {
	ahead := wire.Process{Stdout: wire.Stream{End: 9}}
	full := wire.Process{Stdout: wire.Stream{End: 9, Full: true}}
	for _, c := range []struct {
		name string
		read readProgress
		box  wire.Process
		want bool
	}{
		{"read to the end", readProgress{Stdout: streamProgress{End: 9}}, ahead, true},
		{"a part line at the end", readProgress{Stdout: streamProgress{End: 9}, Partial: true}, ahead, true},
		{"not visited", readProgress{}, ahead, false},
		{"a visit's worth", readProgress{Stdout: streamProgress{End: 5}, More: true}, ahead, true},
		{"a visit's worth, the journal full", readProgress{Stdout: streamProgress{End: 5}, More: true}, full, true},
		{"a part line, the journal full", readProgress{Stdout: streamProgress{End: 5}, More: true, Partial: true}, full, false},
		{"stalled, the journal full", readProgress{Stdout: streamProgress{End: 5, Stalled: true}, More: true}, full, false},
		{"given up, the journal full", readProgress{Stdout: streamProgress{End: 5, Stalled: true}, Capped: true}, full, true},
	} {
		k := child{Process: 1}
		p := outputPass{status: map[child]wire.Process{k: c.box}, seen: map[child]readProgress{k: c.read}, More: true}
		if got := p.reached(); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
		p.late = true
		if got := p.reached(); got != (c.want || c.box.Stdout.Full) {
			t.Errorf("%s, late: %v", c.name, got)
		}
	}
}

// The box may have more than was read, but never less.
func TestReaches(t *testing.T) {
	for _, c := range []struct {
		read streamProgress
		box  wire.Stream
		want bool
	}{
		{streamProgress{End: 5}, wire.Stream{End: 5}, true},
		{streamProgress{End: 5}, wire.Stream{End: 9, EOF: true}, true},
		{streamProgress{End: 5}, wire.Stream{End: 4}, false},
		{streamProgress{End: 5, EOF: true}, wire.Stream{End: 5}, false},
		{streamProgress{End: 5}, wire.Stream{End: 9, Gap: true}, false},
		{streamProgress{End: 5, Stalled: true}, wire.Stream{End: 4, Gap: true}, true},
	} {
		if got := c.read.reaches(c.box); got != c.want {
			t.Errorf("read %+v, box %+v: %v", c.read, c.box, got)
		}
	}
}

// An agent that ends just before the box opens only needs another look, at
// once. What stays wrong is told with its agent.
func TestOpenAgentChanges(t *testing.T) {
	for _, mode := range []string{"ends", "closed by the user", "stays wrong"} {
		t.Run(mode, func(t *testing.T) {
			p := readyPeer(t)
			var log told
			p.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
			var lists, closes, forgets int
			var closing <-chan writeResult
			proc := wire.Process{Number: 1}
			x := p.opens(t, t.Context(), recoveryFrames(t, p.l, p.b), func(q recoveryFrame) wire.Reply {
				switch q.Op {
				case "list":
					// The hello, the start of the catch-up, its pass, then the last look.
					if lists++; lists == 4 {
						switch mode {
						case "ends":
							proc.Exit, proc.Stdout.EOF, proc.Stderr.EOF = new(0), true, true
						case "closed by the user":
							closing = endAsync(t.Context(), getRouter(t, p.m, p.b), p.k, endRequest("drain"))
							for state := ""; state != "closing"; time.Sleep(time.Millisecond) {
								check(t, p.db.DB.QueryRow("SELECT input_state FROM box_processes").Scan(&state))
							}
						default:
							proc.LastID = 1 // a write that no record has
						}
					}
					if forgets != 0 {
						return wire.Reply{}
					}
					return wire.Reply{Processes: []wire.Process{proc}}
				case "read":
					return wire.Reply{First: q.Consumed, EOF: proc.Stdout.EOF}
				case "close":
					closes++
					return wire.Reply{}
				case "forget":
					forgets++
					return wire.Reply{}
				}
				t.Fatalf("unexpected action %+v", q.Request)
				return wire.Reply{}
			})
			last := log.boxes[len(log.boxes)-1]
			if mode == "stays wrong" {
				refused(t, mode, x.err)
				if last.Reason != "recovery_failed" || last.Agent != firstLine || last.Router != "recovering" {
					t.Fatalf("told %+v", last)
				}
				return
			}
			check(t, x.err)
			if last.Router != "" || last.Reason != "" || len(log.boxes) != 2 {
				t.Fatalf("told %+v", log.boxes)
			}
			if mode == "ends" {
				if lists == 4 || forgets != 1 {
					t.Fatalf("%d lists, %d releases", lists, forgets)
				}
				return
			}
			receive(t, closing)
			if closes == 0 {
				t.Fatal("input not closed")
			}
			p.status(t, p.k, "ready/closed")
		})
	}
}

// An opening leaves the router that was there before, so a write that hangs on
// it can't hold up the new one. The box may have moved to another socket.
func TestOpenLeavesOldRouter(t *testing.T) {
	p := readyPeer(t)
	admit(p.r)
	old := p.r
	var log told
	p.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	frames := recoveryFrames(t, p.l, p.b)
	hold, err := old.holdPrompt(t.Context(), p.k, message("hangs"), blocks())
	check(t, err)
	sent := dispatchAsync(t.Context(), old, hold, allowPrompt)
	if q := receive(t, frames); q.Op != "write" {
		t.Fatalf("got %+v", q.Request)
	}
	proc := wire.Process{Number: 1, LastID: 1}
	x := p.opens(t, t.Context(), frames, func(q recoveryFrame) wire.Reply {
		if q.Op == "query" {
			return wire.Reply{Outcome: "written"}
		}
		return idleBox(t, proc)(q)
	})
	check(t, x.err)
	if x.pass.owner == old || old.ctx.Err() == nil {
		t.Fatal("kept the old router")
	}
	wantTold(t, &log, "running recovering ", "running  ")
	receive(t, sent)
}

// The log says, once, that opening a box ran into its limit: on a start, and
// where the hub opens it by itself. A stop that runs out says nothing of it.
func TestOpenLimitSaid(t *testing.T) {
	f := newFleet(t, 2)
	id, other := f.ids[0], f.ids[1] // other is never started, so nothing else opens it
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.opened(t, id)
	f.m.openLimit = 200 * time.Millisecond
	s := f.s
	s.Unit = func(ctx context.Context, _, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	said := func(id string, do func()) int {
		t.Helper()
		var out strings.Builder
		log.SetOutput(&out)
		do()
		log.SetOutput(os.Stderr)
		return strings.Count(out.String(), "box "+id+": opening or reconnecting it ran into the 200ms limit")
	}
	if n := said(id, func() { f.m.SetRunning(t.Context(), id, s, true) }); n != 1 {
		t.Fatal("a start", n)
	}
	if n := said(other, func() { f.m.openBox(t.Context(), other, s) }); n != 1 {
		t.Fatal("the hub's own opening", n)
	}
	if n := said(other, func() { f.m.SetRunning(t.Context(), other, s, false) }); n != 0 {
		t.Fatal("a stop", n)
	}
}
