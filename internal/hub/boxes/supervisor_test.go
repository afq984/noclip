package boxes

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

// supervised counts the supervisors.
func (m *Manager) supervised() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.wakes)
}

// A box that can't be opened is tried again at once, then ever more slowly, and
// at once after a Start or Stop. The log says a cause only once.
func TestSuperviseRetries(t *testing.T) {
	for _, mode := range []string{"no service manager", "closed", "nobody listens"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, f := manager(t)
				b := f.stopped(t)
				f.install(t, m, b.ID)
				check(t, f.starting(t.Context(), f.want(t, b.ID, "stopped", 1, 0, "")))
				var out bytes.Buffer
				defer log.SetOutput(log.Writer())
				log.SetOutput(&out)
				var tries []time.Duration
				begun := time.Now()
				s := running(m)
				s.Unit = func(context.Context, string, string) (string, error) {
					tries = append(tries, time.Since(begun).Round(time.Second)/time.Second)
					return "", errors.New("no user manager")
				}
				switch mode {
				case "closed":
					f.exec(t, "UPDATE box_settings SET protect='[1]'")
				case "nobody listens":
					check(t, f.running(t.Context(), f.want(t, b.ID, "starting", 1, 1, ""), "one", wire.Version))
					fd, err := launch.Listen(m.runtime, b.ID)
					check(t, errors.Join(err, unix.Close(fd)))
					s.Unit = func(context.Context, string, string) (string, error) {
						more, err := os.Open(os.DevNull) // so that the next socket has another number
						t.Cleanup(func() { more.Close() })
						return "up", err
					}
				}
				check(t, m.Supervise(t.Context(), s))
				time.Sleep(200 * time.Second)
				m.supervise(b.ID, s)
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if want := []time.Duration{0, 0, 1, 3, 7, 15, 31, 63, 123, 183, 200, 200, 201, 203}; mode == "no service manager" && !slices.Equal(tries, want) {
					t.Errorf("tried at %v, want %v", tries, want)
				}
				if n := strings.Count(out.String(), "\n"); n != 1 || !strings.Contains(out.String(), "is closed for now") {
					t.Errorf("logged %d lines:\n%s", n, &out)
				}
				if m.supervised() != 1 {
					t.Error("gave up")
				}
				m.Bar()
				synctest.Wait()
				if !m.Close() {
					t.Error("a supervisor outlived the hub")
				}
			})
		})
	}
}

// A supervisor ends with its box, but not if a wake came since it looked.
func TestSuperviseLeave(t *testing.T) {
	m, f := manager(t)
	b := f.stopped(t)
	check(t, m.Supervise(t.Context(), running(m)))
	if m.supervised() != 0 {
		t.Fatal("supervises a stopped box")
	}
	wake := make(chan struct{}, 1)
	m.wakes[b.ID] = wake
	m.supervise(b.ID, running(m))
	m.supervise(b.ID, running(m))
	if m.leave(b.ID, wake) || m.supervised() != 1 {
		t.Fatal("left with a wake pending")
	}
	<-wake
	if !m.leave(b.ID, wake) || m.supervised() != 0 {
		t.Fatal("stayed")
	}
	// Nothing starts once the hub is ending.
	m.Bar()
	m.supervise(b.ID, running(m))
	if m.supervised() != 0 {
		t.Fatal("started a supervisor at shutdown")
	}
}

// opened waits for the box's open router.
func (f *fleet) opened(t *testing.T, id string) *router {
	t.Helper()
	for until := time.Now().Add(20 * time.Second); !f.m.open(id); time.Sleep(time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("still closed")
		}
	}
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return f.m.routers[id]
}

// A Start of an open box leaves its work alone.
func TestSuperviseStartAgain(t *testing.T) {
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	r := f.opened(t, id)
	call, done, err := r.begin(t.Context(), true)
	check(t, err)
	defer done()
	for range 5 {
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
		time.Sleep(50 * time.Millisecond)
	}
	if call.Err() != nil || f.opened(t, id) != r {
		t.Fatal("a Start cut off work in progress")
	}
}

// A box that stops answering closes at once, also while its unit is unknown.
func TestSuperviseDeath(t *testing.T) {
	f := newFleet(t, 1)
	id, s := f.ids[0], f.s
	var dead atomic.Bool
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	s.Unit = func(_ context.Context, id, op string) (string, error) {
		if dead.CompareAndSwap(true, false) {
			asked <- struct{}{}
			<-answer
		}
		return f.unit(id, op)
	}
	check(t, f.m.SetRunning(t.Context(), id, s, true))
	f.opened(t, id)
	dead.Store(true)
	f.unit(id, "stop")
	receive(t, asked)
	f.mu.Lock()
	b := f.last[id]
	f.mu.Unlock()
	if b.Router != "recovering" || f.m.open(id) {
		t.Errorf("a box that doesn't answer reads %+v", b)
	}
	close(answer)
	f.settle(t, id)
}

// A Stop cuts off an opening, and then its caller leaves before its turn. The box
// still opens.
func TestSuperviseStopLeaves(t *testing.T) {
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.opened(t, id)
	var calls atomic.Int32
	entered, cut, answer := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	f.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		if calls.Add(1) == 1 {
			entered <- struct{}{}
			<-ctx.Done()
			cut <- struct{}{}
			<-answer // it still holds the box's lock
			return "", ctx.Err()
		}
		return f.unit(id, op)
	}
	f.hub(t)
	receive(t, entered)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	stop := attempt(func() error { return f.m.SetRunning(ctx, id, f.s, false) })
	receive(t, cut)
	leave()
	refused(t, "a Stop whose caller left", receive(t, stop))
	close(answer)
	f.opened(t, id)
}

// A Start doesn't wait for an opening that hangs, and doesn't cancel another Start.
func TestSuperviseStartFirst(t *testing.T) {
	f := newFleet(t, 1)
	id, s := f.ids[0], f.s
	check(t, f.m.SetRunning(t.Context(), id, s, true))
	f.opened(t, id)
	var calls atomic.Int32
	entered, answer := make(chan struct{}, 2), make(chan struct{})
	f.s.Unit = func(ctx context.Context, id, op string) (string, error) {
		switch calls.Add(1) {
		case 1: // the opening
			entered <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		case 2: // the first Start
			entered <- struct{}{}
			select {
			case <-answer:
			case <-ctx.Done():
			}
		}
		return f.unit(id, op)
	}
	f.hub(t)
	receive(t, entered)
	start := func() error { return f.m.SetRunning(t.Context(), id, f.s, true) }
	first := attempt(start)
	receive(t, entered)
	second := attempt(start)
	time.Sleep(50 * time.Millisecond) // it queues behind the first
	close(answer)
	check(t, receive(t, first))
	check(t, receive(t, second))
	f.opened(t, id)
}

// A unit that starts just after its box was stopped is shown until it's gone.
func TestSuperviseLateStart(t *testing.T) {
	f := newFleet(t, 1)
	id, s := f.ids[0], f.s
	var stopping, mute atomic.Bool
	asked := make(chan struct{}, 99)
	s.Unit = func(_ context.Context, id, op string) (string, error) {
		if mute.Load() {
			asked <- struct{}{}
			return "", errors.New("no user manager")
		}
		token, err := f.unit(id, op)
		if op == "stop" {
			stopping.Store(true)
		} else if stopping.CompareAndSwap(true, false) {
			f.unit(id, "start") // after the Stop looked
		}
		return token, err
	}
	check(t, f.m.SetRunning(t.Context(), id, s, true))
	f.opened(t, id)
	check(t, f.m.SetRunning(t.Context(), id, s, false))
	f.shows(t, id, "stopped  unit_active")
	// Without an answer it stays so.
	mute.Store(true)
	for range 2 {
		f.m.supervise(id, s)
		receive(t, asked)
	}
	f.shows(t, id, "stopped  unit_active")
	if f.m.supervised() != 1 {
		t.Fatal("gave up")
	}
	mute.Store(false)
	f.unit(id, "stop")
	f.m.supervise(id, s)
	f.shows(t, id, "stopped  ")
	for until := time.Now().Add(time.Minute); f.m.supervised() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("still supervised")
		}
	}
}

// A box that keeps closing soon after it opened is opened ever more slowly. One
// that was open for long is opened again at once.
func TestSuperviseSteady(t *testing.T) {
	before := steady
	t.Cleanup(func() { steady = before }) // after the hub ended
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	for _, steady = range []time.Duration{time.Hour, 0} {
		f.hub(t)
		var took [3]time.Duration
		for i := range took {
			r := f.opened(t, id)
			begun := time.Now()
			r.pause()
			for f.opened(t, id) == r {
				time.Sleep(time.Millisecond)
			}
			took[i] = time.Since(begun)
		}
		// The first is at once. The others wait 1 s and 2 s, or, if each box was
		// open for long, neither: a busy computer may slow one, not both.
		if steady != 0 && (took[1] < time.Second || took[2] < 2*time.Second) || steady == 0 && min(took[1], took[2]) >= time.Second {
			t.Errorf("reopened after %v, if %v counts as long", took, steady)
		}
	}
}
