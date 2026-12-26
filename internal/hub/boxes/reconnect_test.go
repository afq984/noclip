package boxes

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

type recoveryResult struct {
	id   string
	b    box
	pass outputPass
	err  error
}

func (f *fixture) reconnectAsync(ctx context.Context, m *Manager, b box) <-chan recoveryResult {
	out := make(chan recoveryResult, 1)
	go func() {
		next, pass, err := f.reconnect(ctx, m, b)
		out <- recoveryResult{b.ID, next, pass, err}
	}()
	return out
}

func TestReconnectIsolation(t *testing.T) {
	m, f := manager(t)
	stuck, slow := f.peer(t, m)
	bad, _ := f.peer(t, m)
	ok, l := f.peer(t, m)
	k := f.claude(t, ok, firstLine, 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	check(t, f.configure(t.Context(), bad, settings("edited")))
	f.exec(t, "UPDATE box_instances SET revision=2 WHERE box=?", bad.ID)
	other := f.stopped(t)
	f.install(t, m, other.ID)
	other = f.want(t, other.ID, "stopped", 1, 0, "")
	check(t, f.starting(t.Context(), other))
	other = f.want(t, other.ID, "starting", 1, 1, "")
	results := make(chan recoveryResult, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, b := range []box{stuck, bad, ok, other} {
		go func() {
			pass, err := m.openBox(ctx, b.ID, running(m))
			results <- recoveryResult{b.ID, b, pass, err}
		}()
	}
	check(t, slow.SetDeadline(time.Now().Add(time.Minute)))
	blocked, err := slow.Accept()
	check(t, err)
	defer blocked.Close() // No Hello.
	watch := startPeer(t, l, ok.Instance)
	for range 3 {
		listed(t, watch, wire.Process{Number: k.Process})
	}
	ctl := startPeer(t, l, ok.Instance)
	for _, stream := range []string{"stdout", "stderr"} {
		helperRead(t, ctl, k, stream, 0, wire.Reply{})
	}
	listed(t, watch, wire.Process{Number: k.Process})
	got := map[string]recoveryResult{}
	for range 2 {
		x := receive(t, results)
		got[x.id] = x
	}
	if got[bad.ID].err == nil || got[ok.ID].b != ok {
		t.Fatalf("recovery reports %+v", got)
	}
	check(t, got[ok.ID].err)
	r := getRouter(t, m, ok)
	if got[ok.ID].pass.owner != r {
		t.Fatal("wrong router")
	}
	w, err := r.holdPrompt(ctx, k, message("next"), blocks())
	check(t, err)
	sent := dispatchAsync(ctx, r, w, allowPrompt)
	c := startPeer(t, l, ok.Instance)
	inputFrame(t, c, "write", k, 1, w.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, sent, 1, client.Written)
	cancel()
	for range 2 { // stuck, and other, which has no socket yet
		if x := receive(t, results); x.id != stuck.ID && x.id != other.ID || !errors.Is(x.err, context.Canceled) {
			t.Fatalf("lost cancellation %+v", x)
		}
	}
	startEOF(t, blocked)
}

func TestReconnectSocket(t *testing.T) {
	for _, instance := range []string{testInstance("same"), testInstance("another")} {
		t.Run(instance, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			pending := f.save(t, b, helperIntent("probe"), 1)
			old := getRouter(t, m, b)
			ctx, done, err := old.begin(t.Context(), false)
			check(t, err)
			join := sync.OnceFunc(done)
			defer join()
			result := f.reconnectAsync(t.Context(), m, b)
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, "list", child{}, 0, nil)
			path := launch.SocketPath(m.runtime, b.ID)
			check(t, os.Rename(path, path+".old"))
			next := listen(t, m.runtime, b.ID)
			check(t, c.Close())
			receive(t, ctx.Done())
			if _, finish, err := old.begin(t.Context(), false); err == nil {
				finish()
				t.Fatal("old router still registering")
			}
			var st unix.Stat_t
			check(t, unix.Fstat(old.socket, &st))
			_, err = m.router(t.Context(), b.ID)
			refused(t, "replacement before join", err)
			join()
			if instance != b.Instance {
				check(t, next.SetDeadline(time.Now().Add(time.Minute)))
				wrong, err := next.Accept()
				check(t, err)
				defer wrong.Close()
				check(t, wire.Write(wrong, wire.Hello{Instance: instance, Version: wire.Version}))
				startEOF(t, wrong)
				x := receive(t, result)
				var mismatch *client.InstanceError
				if !errors.As(x.err, &mismatch) || mismatch.Got != instance {
					t.Fatalf("lost instance mismatch %v", x.err)
				}
				f.saved(t, b, pending, "pending", 0)
				f.want(t, b.ID, "running", 1, 1, b.Instance)
				barred(t, getRouter(t, m, b))
				// A new attempt must still ask the recorded instance.
				result = f.reconnectAsync(t.Context(), m, b)
			}
			watch := startPeer(t, next, b.Instance)
			listed(t, watch)
			starter := startPeer(t, next, b.Instance)
			startFrame(t, starter, "queryStart", 1)
			check(t, wire.Write(starter, wire.Reply{Outcome: "notStarted"}))
			listed(t, watch)
			x := receive(t, result)
			check(t, x.err)
			if x.pass.owner == old || x.pass.owner != getRouter(t, m, b) {
				t.Fatal("wrong pin after reconnect")
			}
			f.saved(t, b, pending, "notStarted", 0)
			m.detach(x.pass.owner)
			startEOF(t, starter)
			runtimeFDs(t, m.runtime, 2)
		})
	}
}

func TestReconnectDial(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	check(t, l.Close())
	path := launch.SocketPath(m.runtime, b.ID)
	linkEntry(t, path)
	_, _, err := f.reconnect(t.Context(), m, b)
	if !errors.Is(err, unix.ELOOP) {
		t.Fatalf("didn't walk the private path after dial: %v", err)
	}
	if getRouter(t, m, b) != r {
		t.Fatal("detached without evidence of a different socket")
	}
	check(t, os.Remove(path))
	next := listen(t, m.runtime, b.ID)
	result := f.reconnectAsync(t.Context(), m, b)
	watch := startPeer(t, next, b.Instance)
	listed(t, watch)
	listed(t, watch)
	x := receive(t, result)
	check(t, x.err)
	if x.pass.owner == r {
		t.Fatal("retained dead pin")
	}
	barred(t, x.pass.owner)
}

func TestReconnectBindings(t *testing.T) {
	for _, bad := range []string{"extra", "lastID", "missing", "short", "eof"} {
		t.Run(bad, func(t *testing.T) {
			p := readyPeer(t)
			proc := wire.Process{Number: 1}
			if bad == "short" {
				proc.Stdout.End = 1
			}
			if bad == "eof" {
				proc.Stderr.EOF = true
			}
			if bad == "lastID" {
				proc.LastID = 1
			}
			result := p.reconnectAsync(t.Context(), p.m, p.b)
			watch := startPeer(t, p.l, p.b.Instance)
			for range 2 {
				listed(t, watch, proc)
				if bad == "missing" {
					listed(t, watch)
					continue
				}
				if bad == "extra" {
					inputFrame(t, watch, "list", child{}, 0, nil)
					check(t, wire.Write(watch, wire.Reply{Processes: []wire.Process{proc}, Counter: 17, More: true}))
					var page wire.Request
					check(t, wire.Read(watch, &page))
					if page.Op != "list" || page.After != 1 {
						t.Fatalf("page %+v", page)
					}
					check(t, wire.Write(watch, wire.Reply{Processes: []wire.Process{{Number: 2}}, Counter: 18}))
				} else {
					listed(t, watch, proc)
				}
				if p.c == nil {
					p.c = startPeer(t, p.l, p.b.Instance)
				}
				p.reply(t, "stdout", 0, 0, "", false)
				p.reply(t, "stderr", 0, 0, "", false)
			}
			if x := receive(t, result); !errors.Is(x.err, errStale) {
				t.Fatalf("unverified binding %+v", x)
			}
			barred(t, p.r)
			var n int
			check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_processes").Scan(&n))
			if n != 1 {
				t.Fatal("adopted an unknown child")
			}
			proc = wire.Process{Number: 1}
			result = p.reconnectAsync(t.Context(), p.m, p.b)
			listed(t, watch, proc)
			listed(t, watch, proc)
			if p.c == nil {
				p.c = startPeer(t, p.l, p.b.Instance)
			}
			p.reply(t, "stdout", 0, 0, "", false)
			p.reply(t, "stderr", 0, 0, "", false)
			check(t, receive(t, result).err)
			p.tryResume(t, "", false)
		})
	}
}

func TestReconnectStale(t *testing.T) {
	p := readyPeer(t)
	p.exec(t, `CREATE TRIGGER stale BEFORE UPDATE OF exit_code ON box_processes
		WHEN (SELECT label FROM boxes)<>'renamed' BEGIN SELECT RAISE(IGNORE); END`)
	ch := p.reconnectAsync(t.Context(), p.m, p.b)
	watch := startPeer(t, p.l, p.b.Instance)
	proc := drainedProcess()
	proc.Number = 1
	listed(t, watch, proc)
	listed(t, watch, proc)
	inputFrame(t, watch, "list", child{}, 0, nil)
	check(t, p.rename(t.Context(), p.b, "renamed"))
	check(t, wire.Write(watch, wire.Reply{Processes: []wire.Process{proc}}))
	listed(t, watch, proc)
	p.c = startPeer(t, p.l, p.b.Instance)
	p.reply(t, "stdout", 0, 0, "", true)
	p.reply(t, "stderr", 0, 0, "", true)
	inputFrame(t, p.c, "forget", p.k, 0, nil)
	check(t, wire.Write(p.c, wire.Reply{}))
	listed(t, watch)
	x := receive(t, ch)
	check(t, x.err)
	if x.b.Label != "renamed" || len(x.pass.seen) != 0 {
		t.Fatal("stale recovery")
	}
	p.state(t, "0/0/11/00/forgotten")
	p.tryResume(t, "", true)
	for _, edit := range []func(*box){
		func(b *box) { b.Phase = "starting" }, func(b *box) { b.Launch++ }, func(b *box) { b.Instance = "other" },
		func(b *box) { b.retired++ }, func(b *box) { b.RuntimeDir += "/new" },
	} {
		old := p.b
		edit(&old)
		if _, err := p.refresh(t.Context(), old); !errors.Is(err, errStale) {
			t.Fatalf("accepted %+v", old)
		}
	}
}

func TestReconnectJoin(t *testing.T) {
	m, f, b, l, r := claudePeer(t)
	// A transcript runner can register while paused, then start once
	// admission opens. It must count at the following pause.
	r.pause()
	_, done, err := r.begin(t.Context(), false)
	check(t, err)
	finish := sync.OnceFunc(done)
	defer finish()
	admit(r)
	// Keep a live scan in its callback while recovery pauses admission.
	entered, leave := make(chan struct{}), make(chan struct{})
	last := sync.OnceFunc(func() { close(leave) })
	defer last()
	scan := launchClaude(t.Context(), r, attachIntent(), func(context.Context, *router) (holderReport, error) {
		close(entered)
		<-leave
		return holderReport{Holders: []string{firstLine}, Complete: true}, nil
	})
	receive(t, entered)
	helper := f.save(t, b, startIntent{Source: "hub", Key: "scan", Kind: "registry", Harness: "claude"}, 1)
	check(t, f.settleStart(t.Context(), helper.startKey, "started", 7))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := f.reconnectAsync(ctx, m, b)
	until := time.Now().Add(time.Minute)
	for {
		r.mu.Lock()
		paused := r.recovering != nil
		r.mu.Unlock()
		if paused {
			break
		}
		if time.Now().After(until) {
			t.Fatal("never waited for active workers")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if result := receive(t, stopped); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("wait returned %v", result.err)
	}
	barred(t, r)
	if prior, _ := r.pause(); len(prior) != 2 {
		t.Fatalf("want both runners in the pause, got %d", len(prior))
	}
	ch := f.reconnectAsync(t.Context(), m, b)
	finish()
	check(t, l.SetDeadline(time.Now().Add(100*time.Millisecond)))
	if c, err := l.Accept(); err == nil {
		c.Close()
		t.Fatal("dial before join")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	// The scan finishes its own helper. A second operation was saved
	// after the pause and must appear in recovery's first plan.
	f.exec(t, `UPDATE box_processes SET input_state='closed',exit_code=0,stdout_eof=1,stderr_eof=1,
		forget_state='forgotten' WHERE box=? AND process=7`, b.ID)
	s := f.save(t, b, helperIntent("late"), 2)
	last()
	if got := receive(t, scan); !errors.Is(got.err, errSessionHeld) {
		t.Fatalf("scan lost its result: %v", got.err)
	}
	watch := startPeer(t, l, b.Instance)
	listed(t, watch)
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "queryStart", 2)
	check(t, wire.Write(c, wire.Reply{Outcome: "notStarted"}))
	listed(t, watch)
	check(t, receive(t, ch).err)
	f.saved(t, b, s, "notStarted", 0)
	barred(t, r)
}

func TestReconnectStall(t *testing.T) {
	p := readyPeer(t)
	ch := p.reconnectAsync(t.Context(), p.m, p.b)
	watch := startPeer(t, p.l, p.b.Instance)
	proc := wire.Process{Number: 1, Stdout: wire.Stream{End: 1, Full: true}}
	listed(t, watch, proc)
	listed(t, watch, proc)
	p.c = startPeer(t, p.l, p.b.Instance)
	p.wantRead(t, "stdout", 0, 0)
	check(t, wire.Write(p.c, wire.Reply{Data: []byte("{"), Full: true}))
	p.reply(t, "stderr", 0, 0, "", false)
	p.wantRead(t, "stdout", 1, 0)
	check(t, wire.Write(p.c, wire.Reply{Full: true}))
	p.reply(t, "stderr", 0, 0, "", false)
	listed(t, watch, proc)
	x := receive(t, ch)
	if x.err == nil || len(x.pass.Stalled) != 1 || x.pass.Stalled[0] != p.k {
		t.Fatalf("lost stall %+v", x)
	}
	barred(t, p.r)
	stop := attempt(func() error {
		return x.pass.cleanup(t.Context(), p.k, func(ctx context.Context, k child) error {
			_, err := p.r.stopInput(ctx, k, endRequest("stop"))
			return err
		})
	})
	inputFrame(t, p.c, "close", p.k, 0, nil)
	check(t, wire.Write(p.c, wire.Reply{}))
	check(t, receive(t, stop))
	p.status(t, p.k, "ready/closed")
	p.tryResume(t, "", false)
}
