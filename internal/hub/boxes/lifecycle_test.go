package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
)

// Only the service manager is fake. Each attempt uses the real runtime lock,
// socket, client, store and settings reader.
type unitTest struct {
	*fixture
	m                       *Manager
	s                       Setup
	id                      string
	mu                      sync.Mutex
	active                  string
	fault                   error
	starts, stops, installs int
	unsaved                 bool // a stop may come with nothing saved
}

func testUnit(t *testing.T) *unitTest {
	m, f := manager(t)
	root := m.runtime
	u := &unitTest{m: m, fixture: f}
	s := Setup{Home: root, RuntimeDir: root, ConfigHome: root, DataHome: root,
		Settings: launch.Settings{Program: "v1", State: f.dir, Protect: []string{root + "/admin"}, Picks: []string{}}}
	s.Prepare = func(context.Context, string, []string, SaveFolder) ([]string, error) { return nil, nil }
	s.Republish = func(id string, want launch.Settings, _ SaveFolder) error {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.active != "" {
			t.Error("published to live unit")
		}
		u.installs++
		return publish(root, id, want)
	}
	s.Publish = func(id string, want launch.Settings, first bool) error { return s.Republish(id, want, nil) }
	b, err := m.Create(t.Context(), creation(), s)
	check(t, err)
	u.id = b.ID
	s.Prepare, s.Publish = nil, nil
	s.Unit = func(ctx context.Context, id, op string) (string, error) {
		u.mu.Lock()
		defer u.mu.Unlock()
		if id != b.ID {
			t.Error("wrong unit", id)
		}
		switch op {
		case "show":
			if u.fault != nil {
				return "", u.fault
			}
			return u.active, nil
		case "start", "stop":
			row, err := u.load(ctx, id)
			if err != nil && !u.unsaved {
				return "", err
			}
			if op == "start" {
				if row.Phase != "starting" || row.Launch == 0 || u.active != "" {
					t.Error("start without freeze or already active", row)
				}
				u.starts++
				u.active = "up"
			} else {
				if row.Phase != "stopping" && !u.unsaved {
					t.Error("stop before saving intent", row)
				}
				u.stops++
				if u.fault == nil {
					u.active = ""
				}
			}
		default:
			t.Error("unexpected action", op)
		}
		return "", nil
	}
	u.s = s
	u.alone()
	return u
}

func (u *unitTest) restart(t *testing.T) {
	u.m.Close()
	u.reopen(t)
	u.m = lockRoot(t, u.s.RuntimeDir)
	check(t, u.m.Attach(u.db))
	u.alone()
}

// alone keeps supervisors away from a box that the test answers for: its wakes
// go to a channel that nobody reads.
func (u *unitTest) alone() { u.m.wakes[u.id] = make(chan struct{}, 1) }

func (u *unitTest) state(token string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active, u.fault = token, err
}

func (u *unitTest) set(ctx context.Context, on bool) error {
	return u.m.SetRunning(ctx, u.id, u.s, on)
}

func (u *unitTest) handshake(t *testing.T, instance string) (*net.UnixListener, net.Conn, <-chan error) {
	t.Helper()
	l := listen(t, u.s.RuntimeDir, u.id)
	done := attempt(func() error { return u.set(t.Context(), true) })
	return l, u.accept(t, l, instance), done
}

func (u *unitTest) accept(t *testing.T, l *net.UnixListener, instance string) net.Conn {
	t.Helper()
	until := time.Now().Add(time.Minute)
	check(t, l.SetDeadline(until))
	c, err := l.Accept()
	check(t, err)
	t.Cleanup(func() { c.Close() })
	check(t, c.SetDeadline(until))
	h := wire.Hello{Version: wire.Version, Instance: testInstance(instance)}
	check(t, wire.Write(c, h))
	var hello wire.Hello
	check(t, wire.Read(c, &hello))
	row, err := u.load(t.Context(), u.id)
	check(t, err)
	if hello.Version != wire.Version || hello.Instance != row.Instance {
		t.Fatal(hello)
	}
	wantList(t, c)
	return c
}

func wantList(t *testing.T, c net.Conn) {
	t.Helper()
	var q wire.Request
	check(t, wire.Read(c, &q))
	if q.Op != "list" || q.Since != 0 || q.TimeoutMS != 0 {
		t.Fatal(q)
	}
}

func (u *unitTest) up(t *testing.T, instance string, rev int64) box {
	t.Helper()
	l, c, done := u.handshake(t, instance)
	check(t, wire.Write(c, wire.Reply{Counter: 1}))
	check(t, receive(t, done))
	check(t, l.Close())
	return u.want(t, u.id, "running", rev, rev, testInstance(instance))
}

func TestUnitRace(t *testing.T) {
	for _, mode := range []string{"duplicate", "stop", "close"} {
		t.Run(mode, func(t *testing.T) {
			u := testUnit(t)
			l, c, first := u.handshake(t, "same")
			u.want(t, u.id, "starting", 1, 1, "")
			switch mode {
			case "duplicate":
				second := attempt(func() error { return u.set(t.Context(), true) })
				select {
				case err := <-second:
					t.Fatal("premature start", err)
				case <-time.After(50 * time.Millisecond):
				}
				check(t, wire.Write(c, wire.Reply{Counter: 1}))
				check(t, receive(t, first))
				wantList(t, c)
				check(t, wire.Write(c, wire.Reply{Counter: 1, Processes: []wire.Process{{Number: 1}}}))
				check(t, receive(t, second))
				if u.starts != 1 || u.installs != 2 {
					t.Fatal(u.starts, u.installs)
				}
				check(t, u.set(t.Context(), false))
			case "stop":
				check(t, receive(t, attempt(func() error { return u.set(t.Context(), false) })))
				refused(t, "interrupted start", receive(t, first))
			case "close":
				check(t, receive(t, attempt(func() error { u.m.Close(); return nil })))
				refused(t, "closed start", receive(t, first))
				u.restart(t)
				check(t, u.set(t.Context(), false))
			}
			u.want(t, u.id, "stopped", 1, 0, "")
			check(t, l.Close())
			u.up(t, "next", 1)
			// The old attempt's list reply cannot settle the same revision.
			refused(t, "old watch still open", wire.Write(c, wire.Reply{Counter: 9}))
			u.want(t, u.id, "running", 1, 1, testInstance("next"))
		})
	}
}

func TestUnitLateFailure(t *testing.T) {
	u := testUnit(t)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s := u.s
	s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op != "start" {
			return u.s.Unit(ctx, id, op)
		}
		close(entered)
		<-ctx.Done()
		<-release
		return "", errors.New("late failure")
	}
	first := attempt(func() error { return u.m.SetRunning(t.Context(), u.id, s, true) })
	receive(t, entered)
	stop := attempt(func() error { return u.set(t.Context(), false) })
	select {
	case err := <-stop:
		t.Fatal("did not join", err)
	case <-time.After(70 * time.Millisecond):
	}
	unblock()
	refused(t, "old attempt", receive(t, first))
	check(t, receive(t, stop))
	u.up(t, "new", 1)
}

func TestUnitOrder(t *testing.T) {
	for _, later := range []bool{false, true} {
		name := "start start stop"
		if later {
			name += " start"
		}
		t.Run(name, func(t *testing.T) {
			u := testUnit(t)
			ctx := t.Context()
			entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			s := u.s
			s.Unit = func(ctx context.Context, id, op string) (string, error) {
				token, err := u.s.Unit(ctx, id, op)
				if op == "start" {
					close(entered)
					<-ctx.Done()
					close(cancelled)
					<-release
				}
				return token, err
			}
			first := attempt(func() error { return u.m.SetRunning(ctx, u.id, s, true) })
			receive(t, entered)
			waitDepth := func(n int) {
				t.Helper()
				until := time.Now().Add(time.Minute)
				for {
					u.m.mu.Lock()
					count := len(u.m.requests[u.id])
					u.m.mu.Unlock()
					if count == n {
						return
					}
					if time.Now().After(until) {
						t.Fatalf("got %d requests, want %d", count, n)
					}
					time.Sleep(time.Millisecond)
				}
			}
			start := func() error { return u.set(ctx, true) }
			queued := attempt(start)
			waitDepth(2)
			var extra <-chan error
			if later {
				extra = attempt(start)
				waitDepth(3)
			}
			stop := attempt(func() error { return u.set(ctx, false) })
			receive(t, cancelled)
			// Even while the first callback is stuck, the earlier waiter must leave.
			if err := receive(t, queued); !errors.Is(err, context.Canceled) {
				t.Fatal("queued start", err)
			}
			var next <-chan error
			var l *net.UnixListener
			if later {
				if err := receive(t, extra); !errors.Is(err, context.Canceled) {
					t.Fatal("another queued start", err)
				}
				l = listen(t, u.s.RuntimeDir, u.id)
				next = attempt(start)
				waitDepth(3)
			}
			resume()
			refused(t, "first start", receive(t, first))
			check(t, receive(t, stop))
			if later {
				c := u.accept(t, l, "later")
				check(t, wire.Write(c, wire.Reply{Counter: 1}))
				check(t, receive(t, next))
				check(t, l.Close())
				u.want(t, u.id, "running", 1, 1, testInstance("later"))
				if u.starts != 2 || u.stops != 1 {
					t.Fatal(u.starts, u.stops)
				}
				check(t, u.set(ctx, false))
			}
			u.want(t, u.id, "stopped", 1, 0, "")
			waitDepth(0)
			if u.active != "" || u.starts != u.stops {
				t.Fatal(u.active, u.starts, u.stops)
			}
			u.up(t, "follow", 1)
			check(t, u.set(ctx, false))
		})
	}
}

func TestUnitRecheck(t *testing.T) {
	for _, when := range []string{"list", "show"} {
		t.Run(when, func(t *testing.T) {
			u := testUnit(t)
			l, c, first := u.handshake(t, "live")
			check(t, wire.Write(c, wire.Reply{Counter: 1}))
			check(t, receive(t, first))
			b := u.want(t, u.id, "running", 1, 1, testInstance("live"))
			r := getRouter(t, u.m, b)
			admit(r)
			call, finish, err := r.begin(t.Context(), true)
			check(t, err)
			finish = sync.OnceFunc(finish)
			defer finish()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, shows := u.s, 0
			s.Unit = func(ctx context.Context, id, op string) (string, error) {
				shows++
				if when == "show" && shows == 2 {
					cancel()
					return "", ctx.Err()
				}
				return u.s.Unit(ctx, id, op)
			}
			again := attempt(func() error { return u.m.SetRunning(ctx, u.id, s, true) })
			wantList(t, c)
			if when == "list" {
				cancel()
			} else {
				check(t, wire.Write(c, wire.Reply{Counter: 2}))
			}
			select {
			case <-call.Done():
				t.Fatal("cancelled a live call")
			case err := <-again:
				refused(t, "cancelled start", err)
			case <-time.After(time.Minute):
				t.Fatal("recheck waited for the live call")
			}
			check(t, call.Err())
			finish()
			// A cancelled list closes its connection. The same router redials.
			next := attempt(func() error { return u.set(t.Context(), true) })
			if when == "list" {
				c = u.accept(t, l, "live")
			} else {
				wantList(t, c)
			}
			check(t, wire.Write(c, wire.Reply{Counter: 3}))
			check(t, receive(t, next))
			check(t, l.Close())
			if getRouter(t, u.m, b) != r || u.starts != 1 {
				t.Fatal("replaced a healthy router or unit")
			}
			_, done, err := r.begin(t.Context(), true)
			check(t, err)
			done()
			check(t, u.set(t.Context(), false))
			u.up(t, "follow", 1)
			check(t, u.set(t.Context(), false))
		})
	}
}

func TestUnitProtection(t *testing.T) {
	u := testUnit(t)
	ctx := t.Context()
	l, c, done := u.handshake(t, "live")
	check(t, wire.Write(c, wire.Reply{Counter: 1}))
	check(t, receive(t, done))
	check(t, l.Close())
	// If a repeated start mistakenly runs a live check, let that check succeed.
	check(t, wire.Write(c, wire.Reply{Counter: 2}))
	old, err := u.settings(ctx, u.id, 1)
	check(t, err)
	u.s.Settings.Protect = []string{u.s.Home + "/new.sock"}
	check(t, u.set(ctx, true)) // a stale list leaves a running box in use
	u.want(t, u.id, "running", 1, 1, testInstance("live"))
	if u.installs != 2 || u.starts != 1 {
		t.Fatal("changed an active unit")
	}
	check(t, u.set(ctx, false))
	u.restart(t)
	u.up(t, "moved", 2)
	want := old
	want.Protect = u.s.Settings.Protect
	got, err := u.settings(ctx, u.id, 2)
	check(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got, want)
	}
	check(t, u.set(ctx, false))
	u.up(t, "follow", 2)
	check(t, u.set(ctx, false))
}

func TestUnitBind(t *testing.T) {
	for _, fault := range []string{"lost list", "child", "socket", "invocation", "exit", "commit", "changed file", "new desired"} {
		t.Run(fault, func(t *testing.T) {
			u := testUnit(t)
			l, c, done := u.handshake(t, "first")
			b := u.want(t, u.id, "starting", 1, 1, "")
			snap := wire.Reply{Counter: 1}
			switch fault {
			case "lost list":
				check(t, c.Close())
			case "child":
				snap.Processes = []wire.Process{{Number: 1}}
			case "socket":
				check(t, os.Remove(launch.SocketPath(u.s.RuntimeDir, u.id)))
				swap := listen(t, u.s.RuntimeDir, u.id)
				check(t, swap.Close())
			case "invocation":
				u.state("replacement", nil)
			case "exit":
				u.state("", nil)
			case "commit":
				u.exec(t, "CREATE TRIGGER interrupt BEFORE INSERT ON box_instances BEGIN SELECT RAISE(ABORT,'interrupted'); END")
			case "changed file":
				changed, err := u.settings(t.Context(), u.id, 1)
				check(t, err)
				changed.Program = "replaced"
				data, err := json.Marshal(changed)
				check(t, err)
				check(t, os.WriteFile(filepath.Join(u.s.ConfigHome, "noclip/boxes", u.id+".json"), data, 0600))
			case "new desired":
				next := u.s.Settings
				next.Harnesses = []string{"agy"}
				check(t, u.configure(t.Context(), b, next))
			}
			if fault != "lost list" {
				check(t, wire.Write(c, snap))
			}
			check(t, l.Close())
			if fault == "new desired" {
				wantList(t, c)
				check(t, wire.Write(c, snap))
				check(t, receive(t, done))
				u.want(t, u.id, "running", 2, 1, testInstance("first"))
				check(t, u.set(t.Context(), false))
				u.up(t, "next", 2)
				got, err := launch.ReadSettings(u.s.ConfigHome, u.id)
				check(t, err)
				if len(got.Harnesses) != 1 || got.Harnesses[0] != "agy" {
					t.Fatal(got)
				}
				return
			}
			refused(t, fault, receive(t, done))
			if fault == "exit" {
				u.want(t, u.id, "stopped", 1, 0, "")
			} else {
				u.want(t, u.id, "starting", 1, 1, "")
				if fault == "commit" {
					u.exec(t, "DROP TRIGGER interrupt")
				}
				check(t, u.set(t.Context(), false))
			}
			u.up(t, "second", 1)
		})
	}
}

func TestUnitInterrupted(t *testing.T) {
	for _, cut := range []string{"published", "frozen", "started", "bound", "stopping", "stopped", "retired"} {
		t.Run(cut, func(t *testing.T) {
			u := testUnit(t)
			ctx := t.Context()
			b := u.want(t, u.id, "stopped", 1, 0, "")
			if cut == "frozen" || cut == "started" {
				check(t, u.starting(ctx, b))
				if cut == "started" {
					u.state("up", nil)
				}
			} else if cut != "published" {
				b = u.up(t, "before", 1)
				if cut != "bound" {
					check(t, u.stopping(ctx, b))
				}
				if cut == "stopped" || cut == "retired" {
					u.state("", nil)
				}
				if cut == "retired" {
					check(t, u.ended(ctx, u.want(t, u.id, "stopping", 1, 1, testInstance("before")), "exit", false))
				}
			}
			u.restart(t)
			switch cut {
			case "started", "bound":
				instance := "before"
				if cut == "started" {
					instance = "found"
				}
				u.up(t, instance, 1)
				if u.installs != 1+u.starts {
					t.Fatal("republished active settings")
				}
				check(t, u.set(ctx, false))
			case "stopping":
				refused(t, "revived stopping unit", u.set(ctx, true))
				check(t, u.set(ctx, false))
			}
			u.up(t, "after", 1)
		})
	}
}

func TestUnitUncertain(t *testing.T) {
	for _, fault := range []string{"start failed", "no socket", "watch hung", "bus", "unexpected active", "stop refused", "stop lost reply", "stale socket"} {
		t.Run(fault, func(t *testing.T) {
			u := testUnit(t)
			ctx := t.Context()
			s := u.s
			switch fault {
			case "start failed":
				s.Unit = func(ctx context.Context, id, op string) (string, error) {
					if op == "start" {
						return "", errors.New("failed")
					}
					return u.s.Unit(ctx, id, op)
				}
				refused(t, fault, u.m.SetRunning(ctx, u.id, s, true))
				u.want(t, u.id, "stopped", 1, 0, "")
			case "no socket", "watch hung":
				var l *net.UnixListener
				if fault == "watch hung" {
					l = listen(t, s.RuntimeDir, u.id)
				}
				short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
				err := u.set(short, true)
				refused(t, fault, err)
				if l != nil {
					check(t, l.Close())
				}
				if short.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("gave up before deadline")
				}
				u.want(t, u.id, "starting", 1, 1, "")
				u.restart(t)
				check(t, u.set(ctx, false))
			case "bus", "unexpected active":
				if fault == "bus" {
					u.state("", errors.New("show failed"))
				} else {
					u.state("stray", nil)
				}
				refused(t, "start", u.set(ctx, true))
				u.unsaved = true    // the box is stopped: a Stop has nothing to save
				if fault == "bus" { // it tries all the same, and can't prove it
					refused(t, "stop", u.set(ctx, false))
				} else { // a Stop ends a unit the hub didn't start
					check(t, u.set(ctx, false))
				}
				if u.starts != 0 || u.stops != 1 || u.installs != 1 {
					t.Fatal("side effects on unknown unit", u.starts, u.stops, u.installs)
				}
				u.state("", nil)
			case "stop refused", "stop lost reply":
				b := u.up(t, "same", 1)
				u.withWork(t, b)
				owner := getRouter(t, u.m, b)
				u.state("up", errors.New("pending job or descendants"))
				refused(t, "unproved stop", u.set(ctx, false))
				u.want(t, u.id, "stopping", 1, 1, testInstance("same"))
				u.history(t, b, "")
				if owner.ctx.Err() == nil {
					t.Fatal("router survived stop")
				}
				if _, err := u.m.router(ctx, u.id); err == nil {
					t.Fatal("recreated while stopping")
				}
				u.restart(t)
				if _, err := u.m.router(ctx, u.id); err == nil {
					t.Fatal("recreated after restart")
				}
				u.state("up", nil)
				s.Unit = func(ctx context.Context, id, op string) (string, error) {
					if op == "stop" {
						if fault == "stop lost reply" {
							u.state("", nil)
							return "", errors.New("reply lost")
						}
						return "", nil
					}
					return u.s.Unit(ctx, id, op)
				}
				err := u.m.SetRunning(ctx, u.id, s, false)
				if fault == "stop refused" {
					refused(t, "active after successful command", err)
					u.history(t, b, "")
					check(t, u.set(ctx, false))
				} else {
					check(t, err)
				}
				u.history(t, b, "stopped")
			case "stale socket":
				l := listen(t, s.RuntimeDir, u.id)
				check(t, l.Close())
				checks := 0
				s.Unit = func(ctx context.Context, id, op string) (string, error) {
					if op == "show" {
						checks++
						if checks == 4 {
							u.state("", nil)
						}
					}
					return u.s.Unit(ctx, id, op)
				}
				refused(t, "exited while dialing", u.m.SetRunning(ctx, u.id, s, true))
				if checks < 4 {
					t.Fatal("gave up on the prior socket", checks)
				}
				u.want(t, u.id, "stopped", 1, 0, "")
			}
			u.up(t, "next", 1)
		})
	}
}

func TestUnitBlockedCreation(t *testing.T) {
	u := testUnit(t)
	entered, release := make(chan string, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	s := u.s
	s.Prepare = func(ctx context.Context, id string, _ []string, _ SaveFolder) ([]string, error) {
		entered <- id
		<-release
		return nil, nil
	}
	s.Publish = func(string, launch.Settings, bool) error { return nil }
	q := creation()
	q.Key = "stuck"
	done := attempt(func() error { _, err := u.m.Create(t.Context(), q, s); return err })
	id := receive(t, entered)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if err := u.m.SetRunning(ctx, id, s, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("start bypassed preparation", err)
	}
	u.up(t, "independent", 1)
	check(t, receive(t, attempt(func() error { return u.set(t.Context(), false) })))
	u.up(t, "second", 1)
	resume()
	check(t, receive(t, done))
	u.want(t, id, "stopped", 1, 0, "")
}

func TestUnitStopBeforeStart(t *testing.T) {
	u := testUnit(t)
	ctx := t.Context()
	b := u.up(t, "before", 1)
	owner := getRouter(t, u.m, b)
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	s := u.s
	tryEnter := sync.OnceFunc(func() { close(entered) })
	s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if op == "stop" {
			tryEnter()
			<-release
		}
		return u.s.Unit(ctx, id, op)
	}
	stopping := attempt(func() error { return u.m.SetRunning(ctx, u.id, s, false) })
	receive(t, entered)
	if owner.ctx.Err() == nil {
		t.Fatal("stop issued before detach")
	}
	row := u.want(t, u.id, "stopping", 1, 1, testInstance("before"))
	if _, err := u.m.router(ctx, u.id); err == nil {
		t.Fatal("recreated router during stop")
	}
	check(t, u.rename(ctx, row, "renamed"))
	short, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	if err := u.set(short, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("start passed stop", err)
	}
	resume()
	check(t, receive(t, stopping))
	u.want(t, u.id, "stopped", 1, 0, "")
	u.up(t, "next", 1)
}

func TestUnitCommit(t *testing.T) {
	// "full" lets nothing about the box be saved, as on a full disk.
	for _, phase := range []string{"starting", "stopping", "stopped", "full"} {
		t.Run(phase, func(t *testing.T) {
			u := testUnit(t)
			ctx := t.Context()
			var b box
			if phase != "starting" {
				b = u.up(t, "same", 1)
				u.withWork(t, b)
			}
			when := `WHEN NEW.phase='` + phase + `'`
			if phase == "full" {
				when = ""
			}
			u.exec(t, `CREATE TRIGGER fail BEFORE UPDATE ON boxes `+when+` BEGIN SELECT RAISE(ABORT,'failed'); END`)
			u.unsaved = phase == "stopping" || phase == "full"
			err := u.set(ctx, phase == "starting")
			if phase == "stopping" { // the unit is stopped all the same, and its end could be saved
				check(t, err)
			} else {
				refused(t, "failed "+phase, err)
			}
			switch phase {
			case "starting":
				u.want(t, u.id, "stopped", 1, 0, "")
				if u.starts != 0 {
					t.Fatal("start escaped rollback")
				}
			case "stopping":
				u.want(t, u.id, "stopped", 1, 0, "")
				if u.stops != 1 {
					t.Fatal("stops", u.stops)
				}
			case "full": // the unit is stopped, and the reply doesn't claim the record says so
				powerFailed(t, err, "box_failed", "check_failed")
				u.want(t, u.id, "running", 1, 1, testInstance("same"))
				if u.stops != 1 || u.active != "" {
					t.Fatal("still running", u.stops, u.active)
				}
			case "stopped":
				u.want(t, u.id, "stopping", 1, 1, testInstance("same"))
				u.history(t, b, "")
			}
			u.exec(t, "DROP TRIGGER fail")
			u.restart(t)
			if phase != "starting" {
				check(t, u.set(ctx, false))
				u.history(t, b, "stopped")
			}
			u.up(t, "next", 1)
		})
	}
}

func TestUnitFreshAttempt(t *testing.T) {
	for _, fault := range []string{"reused instance", "changed launch", "read error", "unsolicited exit", "moved roots", "start reply lost"} {
		t.Run(fault, func(t *testing.T) {
			u := testUnit(t)
			ctx := t.Context()
			rev := int64(1)
			switch fault {
			case "reused instance":
				u.up(t, "old", 1)
				check(t, u.set(ctx, false))
				l, c, done := u.handshake(t, "old")
				check(t, wire.Write(c, wire.Reply{Counter: 1}))
				refused(t, "retired instance", receive(t, done))
				check(t, l.Close())
				check(t, u.set(ctx, false))
			case "changed launch", "read error":
				l, c, done := u.handshake(t, "stale")
				if fault == "changed launch" {
					// Simulate a competing lifecycle writer changing the
					// frozen revision to one with identical file contents.
					b := u.want(t, u.id, "starting", 1, 1, "")
					want, err := u.settings(ctx, u.id, 1)
					check(t, err)
					check(t, u.configure(ctx, b, want))
					u.exec(t, "UPDATE boxes SET launch_revision=2 WHERE id=?", u.id)
					rev = 2
				} else {
					u.state("", errors.New("no bus"))
				}
				check(t, wire.Write(c, wire.Reply{Counter: 1}))
				// If a stale retry asks for another list, let it complete.
				// The frozen revision itself must prevent a new binding.
				if fault == "changed launch" {
					_ = wire.Write(c, wire.Reply{Counter: 2})
				}
				refused(t, "stale launch", receive(t, done))
				check(t, l.Close())
				u.want(t, u.id, "starting", rev, rev, "")
				u.state("up", nil)
				check(t, u.set(ctx, false))
			case "unsolicited exit":
				b := u.up(t, "same", 1)
				u.withWork(t, b)
				old := getRouter(t, u.m, b)
				u.state("", nil)
				u.up(t, "new", 1)
				u.history(t, b, "exited")
				if old.ctx.Err() == nil || old == getRouter(t, u.m, b) {
					t.Fatal("kept old client")
				}
				check(t, u.set(ctx, false))
			case "moved roots":
				s := u.s
				s.DataHome = s.Home + "/elsewhere"
				s.Republish = func(string, launch.Settings, SaveFolder) error { t.Fatal("published under changed roots"); return nil }
				why, ok := errors.AsType[Moved](u.m.SetRunning(ctx, u.id, s, true))
				if !ok || why.Was != u.s.DataHome || why.Now != s.DataHome || !strings.Contains(why.Error(), "XDG_DATA_HOME") {
					t.Fatal("moved roots:", why)
				}
				check(t, u.m.SetRunning(ctx, u.id, s, false)) // a Stop needs only the runtime folder
				if u.installs != 1 || u.starts != 0 {
					t.Fatal("wrote despite relocation")
				}
			case "start reply lost":
				unit := u.s.Unit
				u.s.Unit = func(ctx context.Context, id, op string) (string, error) {
					token, err := unit(ctx, id, op)
					if op == "start" {
						return "", errors.New("reply lost")
					}
					return token, err
				}
			}
			u.up(t, "fresh", rev)
		})
	}
}
