package boxes

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

type releasePeer struct {
	*outputPeer
	origin start
	watch  net.Conn
	h      *helperBox
}

func readyPeer(t *testing.T) *releasePeer {
	t.Helper()
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	s, err := scanStart(p.db.DB.QueryRow(selectStart+" WHERE box=? AND job=?", p.k.Box, p.k.Job))
	check(t, err)
	return &releasePeer{outputPeer: p, origin: s}
}

func (p *releasePeer) visit(t *testing.T, prev outputPass, proc wire.Process) <-chan passResult {
	t.Helper()
	proc.Number = p.k.Process
	ch := p.pass(t, prev, p.k)
	if p.watch == nil {
		p.watch = startPeer(t, p.l, p.b.Instance)
	}
	listed(t, p.watch, proc)
	if p.c == nil {
		p.c = startPeer(t, p.l, p.b.Instance)
	}
	return ch
}

func (p *releasePeer) confirm(t *testing.T, proc wire.Process) outputPass {
	t.Helper()
	c := p.point(t, p.k)
	proc.Stdout.End, proc.Stderr.End = c.Stdout, c.Stderr
	if count(t, p.db, "box_stream_ranges WHERE kind='fault'") > 0 {
		proc.Number = p.k.Process
		ch := p.pass(t, outputPass{}, p.k)
		if p.watch == nil {
			p.watch = startPeer(t, p.l, p.b.Instance)
		}
		listed(t, p.watch, proc)
		return finishPass(t, ch, false)
	}
	ch := p.visit(t, outputPass{}, proc)
	p.reply(t, "stdout", c.Stdout, c.Stdout, "", proc.Stdout.EOF)
	p.reply(t, "stderr", c.Stderr, c.Stderr, "", proc.Stderr.EOF)
	return finishPass(t, ch, false)
}

func drainedProcess() wire.Process {
	return wire.Process{Exit: new(0), Stdout: wire.Stream{EOF: true}, Stderr: wire.Stream{EOF: true}}
}

func (p *releasePeer) tryResume(t *testing.T, turn string, allowed bool) start {
	t.Helper()
	i := resumeIntent(p.origin, "resume-"+p.k.Job, turn)
	i.ExpectedJob = p.k.Job
	id := p.k.ID + 1
	if p.k.Instance != p.b.Instance {
		id = 1
	}
	s := p.plan(t, p.b, i, id)
	err := p.saveStart(t.Context(), s, s.Pending)
	if !allowed {
		refused(t, "early Resume", err)
		return start{}
	}
	check(t, err)
	p.wantDriver(t, s, "starting", p.origin.Session, 0)
	check(t, p.settleStart(t.Context(), s.startKey, "started", p.k.Process+1))
	p.wantDriver(t, s, "live", p.origin.Session, p.k.Process+1)
	return s
}

func (p *releasePeer) state(t *testing.T, want string) {
	t.Helper()
	var got string
	check(t, p.db.DB.QueryRow(`SELECT coalesce(exit_code,'-')||'/'||exit_unknown||'/'||
		stdout_eof||stderr_eof||'/'||stdout_gap||stderr_gap||'/'||forget_state
		FROM box_processes WHERE box=? AND instance=? AND process=?`, p.k.Box, p.k.Instance, p.k.Process).Scan(&got))
	if got != want {
		t.Fatalf("process %s, want %s", got, want)
	}
}

func (p *releasePeer) releaseRequest(t *testing.T, pass outputPass, discard bool) <-chan error {
	t.Helper()
	ch := attempt(func() error { return p.r.release(t.Context(), p.k, pass, discard) })
	if p.c == nil {
		p.c = startPeer(t, p.l, p.b.Instance)
	}
	for {
		var q wire.Request
		check(t, wire.Read(p.c, &q))
		if q.Op == "read" && q.Process == p.k.Process { // what is given up is saved first
			check(t, wire.Write(p.c, unread(pass.status[p.k], q)))
			continue
		}
		if q.Op != "forget" || q.Process != p.k.Process {
			t.Fatalf("got %s of process %d, want it forgotten", q.Op, q.Process)
		}
		return ch
	}
}

// unread answers a read with the rest of what the process's stream held.
func unread(p wire.Process, q wire.Request) wire.Reply {
	s := p.Stdout
	if q.Stream == "stderr" {
		s = p.Stderr
	}
	return wire.Reply{Data: bytes.Repeat([]byte{'x'}, int(s.End-q.Offset)), First: q.Offset}
}

func (p *releasePeer) forgotten(t *testing.T, ch <-chan error, reply wire.Reply) {
	t.Helper()
	check(t, wire.Write(p.c, reply))
	check(t, receive(t, ch))
}

func TestReleaseDrain(t *testing.T) {
	p := readyPeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	p.feed(t, startedFrame)
	proc := drainedProcess()
	proc.Exit = new(-15)
	proc.Stdout.EOF = false
	first := p.confirm(t, proc)
	p.state(t, "-15/0/00/00/kept")
	if !errors.Is(p.r.release(ctx, p.k, first, false), errReleaseWaiting) {
		t.Fatal("released before trailing stdout")
	}
	p.tryResume(t, secondLine, false)
	p.driverTurn(t, secondLine)

	// The result arrives after exit. The old turn must be gone before
	// the Resume target is fixed, even if Forget is still in flight.
	n := int64(len(startedFrame))
	end := n + int64(len(resultFrame))
	proc.Stdout = wire.Stream{End: end, EOF: true}
	ch := p.visit(t, first, proc)
	p.reply(t, "stdout", n, n, resultFrame, false)
	p.reply(t, "stderr", 0, 0, "", true)
	p.reply(t, "stdout", end, end, "", true)
	last := finishPass(t, ch, false)
	p.driverTurn(t, "")
	p.state(t, "-15/0/00/00/kept")
	forget := p.releaseRequest(t, last, false)
	p.state(t, "-15/0/11/00/pending")
	p.tryResume(t, secondLine, false)
	next := p.tryResume(t, "", true)
	p.forgotten(t, forget, wire.Reply{})
	p.state(t, "-15/0/11/00/forgotten")
	check(t, p.r.release(ctx, p.k, last, false))
	refused(t, "late end", p.end(t, p.k.startKey))
	p.wantDriver(t, next, "live", firstLine, 2)
}

func TestReleaseUnknownExit(t *testing.T) {
	for _, mode := range []string{"drained", "discard"} {
		t.Run(mode, func(t *testing.T) {
			p := readyPeer(t)
			ctx := t.Context()
			p.feed(t, startedFrame)
			proc := drainedProcess()
			proc.Exit, proc.ExitUnknown = nil, true
			proc.Stderr.EOF = mode == "drained"
			pass := p.confirm(t, proc)
			p.state(t, "-/1/00/00/kept")
			refused(t, "replace unknown exit", p.r.local.saveExit(ctx, p.k, wire.Process{Number: p.k.Process, Exit: new(0)}, false))
			forget := p.releaseRequest(t, pass, mode == "discard")
			p.forgotten(t, forget, wire.Reply{})
			if mode == "discard" {
				p.state(t, "-/1/10/01/forgotten")
			} else {
				p.state(t, "-/1/11/00/forgotten")
			}
			refused(t, "forget proves exit", p.end(t, p.k.startKey))
			p.tryResume(t, secondLine, false)
			d, err := p.loadDriver(ctx, p.b.ID, firstLine)
			check(t, err)
			if d.Disposition != "live" || d.ResumeJob != "" {
				t.Fatalf("lost uncertain claim %+v", d)
			}
			p.m.detach(p.r)
			check(t, p.ended(ctx, p.b, "replacement", true))
			check(t, p.running(ctx, p.want(t, p.b.ID, "starting", 1, 1, ""), "next", 1))
			p.b = p.want(t, p.b.ID, "running", 1, 1, "next")
			p.tryResume(t, secondLine, true)
		})
	}
}

func TestReleaseInput(t *testing.T) {
	for _, mode := range []string{"drained", "discard"} {
		t.Run(mode, func(t *testing.T) {
			p := readyPeer(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			w, send, err := p.dispatchHeld(ctx, p.hold(t, p.k, "sent", firstLine))
			check(t, err)
			if !send {
				t.Fatal("no pending input")
			}
			held := p.hold(t, p.k, "held", secondLine)
			proc := drainedProcess()
			proc.Stdout.EOF = mode == "drained"
			pass := p.confirm(t, proc)
			if !errors.Is(p.r.release(ctx, p.k, pass, true), errReleaseWaiting) {
				t.Fatal("forgot with unresolved input")
			}
			p.state(t, "0/0/00/00/kept")
			p.tryResume(t, "", false)
			query := attempt(func() error { return p.r.recoverInput(ctx, w) })
			inputFrame(t, p.c, "query", p.k, w.InputID, nil)
			check(t, wire.Write(p.c, wire.Reply{Outcome: "unknown"}))
			check(t, receive(t, query))
			forget := p.releaseRequest(t, pass, mode == "discard")
			p.forgotten(t, forget, wire.Reply{})
			p.tryResume(t, "", true)
			got, err := loadInput(ctx, p.db.DB, p.k, w.request)
			check(t, err)
			if got.Outcome != client.Unknown {
				t.Fatal("lost unknown outcome")
			}
			p.open(t, p.b, held)
		})
	}
}

func TestReleaseLoss(t *testing.T) {
	p := readyPeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	p.feed(t, startedFrame)
	start := int64(len(startedFrame))
	p.feed(t, "bad\n"+streamMore)
	end := p.point(t, p.k).Stdout
	proc := drainedProcess()
	proc.Stderr.EOF = false
	pass := p.confirm(t, proc)
	if !errors.Is(p.r.release(ctx, p.k, pass, false), errReleaseWaiting) {
		t.Fatal("unapproved loss")
	}
	p.state(t, "0/0/00/00/kept")
	p.tryResume(t, secondLine, false)
	forget := p.releaseRequest(t, pass, true)
	p.state(t, "0/0/10/11/pending")
	p.faultAt(t, start, start+4, "malformed")
	var exact bool
	check(t, p.db.DB.QueryRow(`SELECT count(*)=2 AND sum(stream='stdout' AND start_offset=? AND end_offset=?)=1
		AND sum(stream='stderr' AND start_offset=0 AND end_offset IS NULL)=1
		FROM box_stream_ranges WHERE kind='loss' AND code='discard'`, start, end).Scan(&exact))
	if !exact {
		t.Fatal("lost the first affected byte or abandoned tail")
	}
	p.tryResume(t, secondLine, false)
	refused(t, "end before forget", p.end(t, p.k.startKey))
	retry := attempt(func() error { return p.r.release(ctx, p.k, pass, true) })
	p.forgotten(t, forget, wire.Reply{})
	check(t, receive(t, retry))
	p.state(t, "0/0/10/11/forgotten")
	next := p.tryResume(t, secondLine, true)
	check(t, p.r.release(ctx, p.k, pass, true))
	p.wantDriver(t, next, "live", firstLine, 2)
}

// Kill the reader at a wire boundary or at a signalled commit. The
// journal can acknowledge the same positions again on a new connection.
func TestReleaseCrash(t *testing.T) {
	const env = "NOCLIP_TEST_RELEASE_CUT"
	if cut := os.Getenv(env); cut != "" {
		db, err := store.Open(os.Getenv(env + "_DIR"))
		check(t, err)
		m := lockRoot(t, os.Getenv(env+"_ROOT"))
		check(t, m.Attach(db))
		ctx := t.Context()
		recs := records{db}
		b, err := recs.load(ctx, os.Getenv(env+"_ID"))
		check(t, err)
		d, err := recs.loadDriver(ctx, b.ID, firstLine)
		check(t, err)
		k := child{d.startKey, d.Process}
		r := getRouter(t, m, b)
		pass, err := r.readBox(ctx, []child{k}, outputPass{}, r.local.commitOutput, func(child, claude.Live) {})
		check(t, err)
		if cut != "confirmed" {
			err = r.release(ctx, k, pass, cut != "clean")
			if cut == "lost" {
				refused(t, "lost forget reply", err)
			} else {
				check(t, err)
			}
		}
		_, err = os.NewFile(3, "cut").Write([]byte{1})
		check(t, err)
		time.Sleep(time.Minute)
		t.Fatal("survived crash")
	}
	for _, cut := range []string{"exit", "stdout", "stderr", "confirmed", "clean", "forget", "lost", "released"} {
		t.Run(cut, func(t *testing.T) {
			p := readyPeer(t)
			p.m.Close()
			check(t, p.db.Close())
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			self, err := os.Executable()
			check(t, err)
			signal, notify, err := os.Pipe()
			check(t, err)
			defer signal.Close()
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestReleaseCrash$")
			cmd.Env = append(os.Environ(), env+"="+cut, env+"_DIR="+p.dir, env+"_ROOT="+p.m.runtime, env+"_ID="+p.b.ID)
			cmd.ExtraFiles = []*os.File{notify}
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			check(t, cmd.Start())
			check(t, notify.Close())
			proc := drainedProcess()
			proc.Number = p.k.Process
			proc.Stdout.End, proc.Stderr.End = int64(len(streamMore)), 1
			loss := cut == "forget" || cut == "lost" || cut == "released"
			proc.Stderr.EOF = !loss
			watch := startPeer(t, p.l, p.b.Instance)
			listed(t, watch, proc)
			c := startPeer(t, p.l, p.b.Instance)
			read := func(stream string, at int64) {
				t.Helper()
				var q wire.Request
				check(t, wire.Read(c, &q))
				if q.Op != "read" || q.Process != p.k.Process || q.Stream != stream || q.Offset != at || q.Consumed != at {
					t.Fatalf("unexpected read %+v", q)
				}
			}
			n := proc.Stdout.End
			read("stdout", 0)
			if cut != "exit" {
				check(t, wire.Write(c, wire.Reply{Data: []byte(streamMore)}))
				read("stderr", 0)
				check(t, wire.Write(c, wire.Reply{Data: []byte("x")}))
				read("stdout", n)
				if cut != "stdout" {
					check(t, wire.Write(c, wire.Reply{First: n, EOF: true}))
					read("stderr", 1)
					if cut != "stderr" {
						check(t, wire.Write(c, wire.Reply{First: 1, EOF: !loss}))
						if cut != "confirmed" {
							inputFrame(t, c, "forget", p.k, 0, nil)
							if cut == "lost" {
								check(t, c.Close())
							} else if cut == "released" {
								check(t, wire.Write(c, wire.Reply{}))
							}
						}
					}
				}
			}
			if cut == "confirmed" || cut == "lost" || cut == "released" {
				check(t, signal.SetReadDeadline(time.Now().Add(time.Minute)))
				_, err = io.ReadFull(signal, make([]byte, 1))
				check(t, err)
			}
			check(t, cmd.Process.Kill())
			if cmd.Wait() == nil || cmd.ProcessState.ExitCode() != -1 {
				t.Fatal("worker did not die at cut")
			}
			startEOF(t, watch)
			if cut != "lost" {
				startEOF(t, c)
			}
			p.restart(t)
			var pass outputPass
			switch cut {
			case "exit", "stdout", "stderr", "confirmed":
				p.state(t, "0/0/00/00/kept")
				p.tryResume(t, "", false)
				refused(t, "forget without evidence", p.r.release(ctx, p.k, pass, false))
				ch := p.visit(t, pass, proc)
				if cut == "exit" {
					p.reply(t, "stdout", 0, 0, streamMore, false)
					p.reply(t, "stderr", 0, 0, "x", false)
				}
				p.reply(t, "stdout", n, n, "", true)
				p.reply(t, "stderr", 1, 1, "", true)
				pass = finishPass(t, ch, false)
			case "clean":
				p.state(t, "0/0/11/00/pending")
				next := p.tryResume(t, "", true)
				p.forgotten(t, p.releaseRequest(t, pass, false), wire.Reply{Error: "unknown process"})
				p.state(t, "0/0/11/00/forgotten")
				p.wantDriver(t, next, "live", firstLine, 2)
				return
			case "forget", "lost":
				p.state(t, "0/0/10/01/pending")
				p.tryResume(t, "", false)
			case "released":
				p.state(t, "0/0/10/01/forgotten")
				check(t, p.r.release(ctx, p.k, pass, true))
				p.tryResume(t, "", true)
				return
			}
			reply := wire.Reply{}
			if cut == "lost" {
				reply.Error = "unknown process"
			}
			p.forgotten(t, p.releaseRequest(t, pass, false), reply)
			if loss {
				p.state(t, "0/0/10/01/forgotten")
			} else {
				p.state(t, "0/0/11/00/forgotten")
			}
			p.tryResume(t, "", true)
		})
	}
}

func TestReleaseEvidence(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			p := readyPeer(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			pass := p.confirm(t, drainedProcess())
			p.exec(t, "UPDATE box_processes SET "+stream+"_consumed=1")
			for _, discard := range []bool{false, true} {
				if err := p.r.release(ctx, p.k, pass, discard); !errors.Is(err, errStale) {
					t.Fatalf("used old %s proof: %v", stream, err)
				}
			}
			p.state(t, "0/0/00/00/kept")
			p.tryResume(t, "", false)
			pass = p.confirm(t, drainedProcess())
			p.exec(t, "UPDATE box_processes SET "+stream+"_consumed=0")
			if err := p.r.release(ctx, p.k, pass, false); !errors.Is(err, errStale) {
				t.Fatalf("accepted proof beyond saved %s: %v", stream, err)
			}
			p.exec(t, "UPDATE box_processes SET "+stream+"_consumed=1")
			p.restart(t)
			p.watch = nil
			if err := p.r.release(ctx, p.k, pass, false); !errors.Is(err, errStale) {
				t.Fatalf("proof from previous router: %v", err)
			}
			pass = p.confirm(t, drainedProcess())
			p.forgotten(t, p.releaseRequest(t, pass, false), wire.Reply{})
			p.tryResume(t, "", true)
		})
	}
}

func TestReleaseExit(t *testing.T) {
	p := readyPeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	proc := drainedProcess()
	proc.Exit = nil
	pass := p.confirm(t, proc)
	if err := p.r.release(ctx, p.k, pass, true); !errors.Is(err, errReleaseWaiting) {
		t.Fatalf("EOF before exit: %v", err)
	}
	admit(p.r)
	missing := p.pass(t, pass, p.k)
	listed(t, p.watch)
	refused(t, "early disappearance", receive(t, missing).err)
	barred(t, p.r)
	p.state(t, "-/0/00/00/kept")
	p.tryResume(t, "", false)

	// The streams have not changed. Only Watch has news.
	last := finishPass(t, p.visit(t, pass, drainedProcess()), false)
	p.state(t, "0/0/00/00/kept")
	p.exec(t, "CREATE TRIGGER immutable BEFORE UPDATE ON box_processes BEGIN SELECT RAISE(ABORT,'rewritten'); END")
	last = finishPass(t, p.visit(t, last, drainedProcess()), false)
	p.exec(t, "DROP TRIGGER immutable")
	for _, edit := range []func(*child){
		func(k *child) { k.Box += "x" }, func(k *child) { k.Instance += "x" }, func(k *child) { k.ID++ },
		func(k *child) { k.Job += "x" }, func(k *child) { k.Process++ },
	} {
		bad := p.k
		edit(&bad)
		refused(t, "stale exit", p.r.local.saveExit(ctx, bad, wire.Process{Number: bad.Process, Exit: new(0)}, false))
		refused(t, "stale release", p.r.release(ctx, bad, last, true))
	}
	p.forgotten(t, p.releaseRequest(t, last, false), wire.Reply{})
	p.tryResume(t, "", true)
}

func TestReleaseFailedResume(t *testing.T) {
	p := readyPeer(t)
	p.feed(t, startedFrame)
	pass := p.confirm(t, drainedProcess())
	p.forgotten(t, p.releaseRequest(t, pass, false), wire.Reply{})
	b := p.tryResume(t, secondLine, true)
	p.k = child{b.startKey, 2}
	p.status(t, p.k, "waiting/open")
	pass = p.confirm(t, drainedProcess())
	p.status(t, p.k, "failed/closing")
	p.forgotten(t, p.releaseRequest(t, pass, false), wire.Reply{})
	p.tryResume(t, "", false)
	p.tryResume(t, secondLine, true)
}

func TestReleaseFault(t *testing.T) {
	p := readyPeer(t)
	p.feed(t, "bad\n"+streamMore)
	pass := p.confirm(t, drainedProcess())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := p.r.release(ctx, p.k, pass, false); !errors.Is(err, errReleaseWaiting) {
		t.Fatalf("drained but damaged: %v", err)
	}
	p.tryResume(t, "", false)
	ch := p.releaseRequest(t, pass, true)
	p.state(t, "0/0/11/10/pending")
	p.tryResume(t, "", false)
	p.forgotten(t, ch, wire.Reply{})
	p.tryResume(t, "", true)
}

// A failed file sync loses the data but leaves the length intact. The
// next sync succeeds even if the hub didn't get the bytes from the box again.
func TestReleaseRetriesSync(t *testing.T) {
	for _, fail := range []string{"file", "folder"} {
		t.Run(fail, func(t *testing.T) {
			p := readyPeer(t)
			proc := drainedProcess()
			proc.Stdout = wire.Stream{End: 1}
			read := p.visit(t, outputPass{}, proc)
			p.reply(t, "stdout", 0, 0, "x", false)
			p.reply(t, "stderr", 0, 0, "", true)
			p.reply(t, "stdout", 1, 0, "", false)
			pass := finishPass(t, read, false)

			path := piecePath(p.r.local.keptPrefix(p.k, "stdout"), 0)
			target := path
			if fail == "folder" {
				target = p.db.LostDir()
			}
			sync := syncKept
			t.Cleanup(func() { syncKept = sync })
			var failed bool
			var synced atomic.Bool
			syncKept = func(f *os.File) error {
				if f.Name() != target {
					return sync(f)
				}
				if !failed {
					failed = true
					if fail == "file" {
						if err := os.WriteFile(path, []byte{0}, 0600); err != nil {
							t.Error(err)
						}
					}
					return errors.New("sync failed")
				}
				err := sync(f)
				data, readErr := os.ReadFile(path)
				synced.Store(err == nil && readErr == nil && string(data) == "x")
				return err
			}
			first := attempt(func() error { return p.r.release(t.Context(), p.k, pass, true) })
			p.reply(t, "stdout", 0, 0, "x", false)
			if err := receive(t, first); !errors.Is(err, errReleaseWaiting) || !failed {
				t.Fatalf("release on failed sync: %v", err)
			}
			p.state(t, "0/0/00/00/kept")
			data, err := os.ReadFile(path)
			check(t, err)
			want := "x"
			if fail == "file" {
				want = ""
			}
			if string(data) != want {
				t.Errorf("output after failed sync: %q, want %q", data, want)
			}
			forget := p.releaseRequest(t, pass, true)
			if !synced.Load() {
				t.Errorf("asked to forget output without a successful %s sync with the original bytes", fail)
			}
			p.forgotten(t, forget, wire.Reply{})
		})
	}
}

// Making room confirms each part. The first must be on disk, including
// its name, before the next read, and survive a failed append.
func TestKeepConfirmsSyncedOutput(t *testing.T) {
	p := newOutputPeer(t)
	sync := syncKept
	t.Cleanup(func() { syncKept = sync })
	var folder atomic.Bool
	var parts int
	syncKept = func(f *os.File) error {
		if f.Name() == p.db.LostDir() {
			err := sync(f)
			folder.Store(err == nil)
			return err
		}
		parts++
		if parts == 2 {
			return errors.New("sync failed")
		}
		return sync(f)
	}
	save := attempt(func() error {
		_, err := p.r.keep(t.Context(), p.k, "stdout", 0, 2, true)
		return err
	})
	p.c = startPeer(t, p.l, p.b.Instance)
	p.reply(t, "stdout", 0, 0, "a", false)
	var q wire.Request
	check(t, wire.Read(p.c, &q))
	if q.Op != "read" || q.Offset != 1 || q.Consumed != 1 || !folder.Load() {
		t.Errorf("second read %+v, folder synced: %v", q, folder.Load())
	}
	check(t, wire.Write(p.c, wire.Reply{Data: []byte("b"), First: 1}))
	if err := receive(t, save); err == nil || parts != 2 {
		t.Fatalf("saving two parts: %v, %d syncs", err, parts)
	}
	data, err := os.ReadFile(piecePath(p.r.local.keptPrefix(p.k, "stdout"), 0))
	check(t, err)
	if string(data) != "a" {
		t.Fatalf("output after failed append: %q, want a", data)
	}
}

func TestReleaseGap(t *testing.T) {
	p := readyPeer(t)
	proc := drainedProcess()
	proc.Stdout.End = 42
	ch := p.visit(t, outputPass{}, proc)
	p.wantRead(t, "stdout", 0, 0)
	check(t, wire.Write(p.c, wire.Reply{Error: "gap", First: 7}))
	p.reply(t, "stderr", 0, 0, "", true)
	pass := finishPass(t, ch, false)
	p.faultAt(t, 0, 7, "gap")
	forget := p.releaseRequest(t, pass, true)
	p.state(t, "0/0/01/10/pending")
	var start, end int64
	check(t, p.db.DB.QueryRow("SELECT start_offset,end_offset FROM box_stream_ranges WHERE kind='loss' AND stream='stdout'").Scan(&start, &end))
	if start != 0 || end != 42 {
		t.Fatalf("discarded %d..%d, want 0..42", start, end)
	}
	p.tryResume(t, "", false)
	p.forgotten(t, forget, wire.Reply{})
	p.tryResume(t, "", true)
}

func TestReleaseDetach(t *testing.T) {
	p := readyPeer(t)
	proc := drainedProcess()
	proc.Stdout.EOF = false
	pass := p.confirm(t, proc)
	ch := p.releaseRequest(t, pass, true)
	joined := attempt(func() error { p.r.workers.Wait(); return nil })
	select {
	case <-joined:
		t.Fatal("unregistered Forget")
	case <-time.After(30 * time.Millisecond):
	}
	runtimeFDs(t, p.m.runtime, 5)
	p.m.detach(p.r)
	startEOF(t, p.watch)
	startEOF(t, p.c)
	refused(t, "cancelled Forget", receive(t, ch))
	check(t, receive(t, joined))
	runtimeFDs(t, p.m.runtime, 2)
	if err := p.r.release(t.Context(), p.k, outputPass{}, true); !errors.Is(err, errStale) {
		t.Fatalf("registration after detach: %v", err)
	}
	p.state(t, "0/0/01/10/pending")
	p.tryResume(t, "", false)
	p.restart(t)
	p.forgotten(t, p.releaseRequest(t, outputPass{}, false), wire.Reply{Error: "unknown process"})
	p.tryResume(t, "", true)
}

func TestReleaseRollback(t *testing.T) {
	for _, cause := range []string{"clean", "loss", "forget", "settlement"} {
		t.Run(cause, func(t *testing.T) {
			p := readyPeer(t)
			proc := drainedProcess()
			discard := cause != "clean"
			proc.Stdout.EOF, proc.Stderr.EOF = !discard, !discard
			pass := p.confirm(t, proc)
			admit(p.r)
			if cause == "clean" || cause == "loss" {
				op := "UPDATE ON box_drivers"
				if discard {
					op = "INSERT ON box_stream_ranges WHEN NEW.stream='stderr'"
				}
				p.exec(t, "CREATE TRIGGER fail BEFORE "+op+" BEGIN SELECT RAISE(ABORT,'storage'); END")
				refused(t, "partial release", p.r.release(t.Context(), p.k, pass, discard))
				p.exec(t, "DROP TRIGGER fail")
				p.state(t, "0/0/00/00/kept")
				var n int
				check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges WHERE kind='loss'").Scan(&n))
				if n != 0 {
					t.Fatalf("partial loss: %d rows", n)
				}
			} else {
				ch := p.releaseRequest(t, pass, true)
				if cause == "forget" {
					check(t, wire.Write(p.c, wire.Reply{Error: "private"}))
					if err := receive(t, ch); err == nil || err.Error() != "box forget incomplete" {
						t.Fatalf("unexpected Forget error: %v", err)
					}
				} else {
					p.exec(t, "CREATE TRIGGER fail BEFORE UPDATE ON box_drivers BEGIN SELECT RAISE(IGNORE); END")
					check(t, wire.Write(p.c, wire.Reply{}))
					refused(t, "partial settlement", receive(t, ch))
					p.exec(t, "DROP TRIGGER fail")
				}
				p.state(t, "0/0/00/11/pending")
				pass = outputPass{}
			}
			barred(t, p.r)
			p.tryResume(t, "", false)
			reply := wire.Reply{}
			if cause == "settlement" {
				reply.Error = "unknown process"
			}
			p.forgotten(t, p.releaseRequest(t, pass, discard), reply)
			p.tryResume(t, "", true)
		})
	}
}

func TestReleaseGuard(t *testing.T) {
	p := readyPeer(t)
	p.feed(t, "bad\n")
	pass := p.confirm(t, drainedProcess())
	for _, incomplete := range []string{
		"stdout_eof=1,stderr_eof=1",
		"stdout_gap=1,stderr_eof=1",
		"stdout_eof=1,stderr_gap=1",
	} {
		p.exec(t, "UPDATE box_processes SET forget_state='forgotten',"+incomplete)
		refused(t, "no loss record", p.end(t, p.k.startKey))
		p.exec(t, "UPDATE box_processes SET forget_state='kept',stdout_eof=0,stderr_eof=0,stdout_gap=0,stderr_gap=0")
	}
	p.tryResume(t, "", false)
	p.forgotten(t, p.releaseRequest(t, pass, true), wire.Reply{})
	p.tryResume(t, "", true)
}

func TestReleaseRace(t *testing.T) {
	p := readyPeer(t)
	ctx := t.Context()
	pass := p.confirm(t, drainedProcess())
	next := p.plan(t, p.b, resumeIntent(p.origin, "race", ""), 2)
	gate := make(chan struct{})
	save := func() error { return p.saveStart(ctx, next, next.Pending) }
	resume := attempt(func() error { <-gate; return save() })
	release := attempt(func() error { <-gate; return p.r.release(ctx, p.k, pass, false) })
	close(gate)
	inputFrame(t, p.c, "forget", p.k, 0, nil)
	if err := receive(t, resume); errors.Is(err, errStale) {
		check(t, save())
	} else {
		check(t, err)
	}
	check(t, p.settleStart(ctx, next.startKey, "started", 2))
	p.forgotten(t, release, wire.Reply{})
	refused(t, "late end", p.end(t, p.k.startKey))
	p.wantDriver(t, next, "live", firstLine, 2)
}

func TestReleaseWatch(t *testing.T) {
	p := readyPeer(t)
	ch := p.visit(t, outputPass{}, drainedProcess())
	p.reply(t, "stdout", 0, 0, "", true)
	p.reply(t, "stderr", 0, 0, "", false)
	first := finishPass(t, ch, false)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := p.r.release(ctx, p.k, first, false); !errors.Is(err, errReleaseWaiting) {
		t.Fatalf("used Watch as stderr confirmation: %v", err)
	}
	p.state(t, "0/0/00/00/kept")
	p.tryResume(t, "", false)
	ch = p.visit(t, first, drainedProcess())
	p.reply(t, "stdout", 0, 0, "", true)
	p.reply(t, "stderr", 0, 0, "", true)
	last := finishPass(t, ch, false)
	p.forgotten(t, p.releaseRequest(t, last, false), wire.Reply{})
	p.tryResume(t, "", true)
}

func TestReleaseWaitsForTurn(t *testing.T) {
	p := readyPeer(t)
	p.feed(t, "bad\n")
	pass := p.confirm(t, drainedProcess())
	// Hold the owner's socket reply. Only a contender waiting in
	// readTurn can receive on this unbuffered channel. Wake it twice
	// to check that it sees the turn is still taken and waits again.
	contend := func() <-chan error {
		t.Helper()
		p.r.mu.Lock()
		wait := p.r.readers[p.k.Process]
		p.r.mu.Unlock()
		if wait == nil {
			t.Fatal("no owner of the reader turn")
		}
		result := attempt(func() error { return p.r.release(t.Context(), p.k, pass, true) })
		for range 2 {
			select {
			case wait <- struct{}{}:
			case err := <-result:
				t.Fatalf("release returned while the turn was taken: %v", err)
			case <-time.After(time.Minute):
				t.Fatal("release never waited for the reader turn")
			}
		}
		return result
	}

	unlock, err := p.r.readTurn(t.Context(), p.k.Process)
	check(t, err)
	first := contend()
	p.state(t, "0/0/00/00/kept")
	unlock()
	p.c = startPeer(t, p.l, p.b.Instance)
	inputFrame(t, p.c, "forget", p.k, 0, nil)
	second := contend()
	p.state(t, "0/0/11/10/pending")
	p.tryResume(t, "", false)
	p.forgotten(t, first, wire.Reply{})
	check(t, receive(t, second))
	p.state(t, "0/0/11/10/forgotten")
	p.tryResume(t, "", true)
}

func TestReleaseDuringPass(t *testing.T) {
	p := readyPeer(t)
	admit(p.r)
	proc := drainedProcess()
	proc.Number = p.k.Process
	first := p.confirm(t, proc)
	// Hold the watch across the commit, then use a snapshot from
	// before Forget, a cached exit and finally an empty list.
	ch := p.pass(t, outputPass{}, p.k)
	inputFrame(t, p.watch, "list", child{}, 0, nil)
	forget := p.releaseRequest(t, first, false)
	p.state(t, "0/0/11/00/pending")
	check(t, wire.Write(p.watch, wire.Reply{Processes: []wire.Process{proc}, Counter: 17}))
	skipped := func(ch <-chan passResult) {
		t.Helper()
		pass := finishPass(t, ch, false)
		if len(pass.seen)+len(pass.status) != 0 {
			t.Fatal("kept a released child")
		}
	}
	skipped(ch)
	p.forgotten(t, forget, wire.Reply{})
	ch = p.pass(t, first, p.k)
	proc.Stdout.End++
	listed(t, p.watch, proc)
	skipped(ch)
	ch = p.pass(t, outputPass{}, p.k)
	listed(t, p.watch)
	skipped(ch)
	_, done, err := p.r.begin(t.Context(), true)
	check(t, err)
	done()
	p.tryResume(t, "", true)
}
