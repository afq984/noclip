package boxes

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/testbin"
)

// fleet is a hub with many boxes. The box program is real, and the test stands
// in for the service manager.
type fleet struct {
	*fixture
	m       *Manager
	s       Setup
	ids     []string
	program string
	flags   []string // more of the box program's
	state   string

	mu    sync.Mutex
	units map[string]*exec.Cmd // the ones that run
	count int
	last  map[string]hub.Box // what the app was told
	heard []string           // and of agents
	// events are who is told of agents, for a test to set while boxes run too.
	events atomic.Pointer[AgentEvents]
	// The live loop tells of other programs, and waits for that: under mu, a test
	// that stands for a slow listener of boxes would stop its agents being read.
	wentMu sync.Mutex
	went   map[string]string // and of other programs in their sessions
	filed  map[string]string // by session, the last row that a test put into its file
	agents string            // the box that the helpers for Antigravity mean, or the host
}

func newFleet(t *testing.T, n int) *fleet {
	t.Helper()
	u := testUnit(t)
	delete(u.m.wakes, u.id)
	f := &fleet{fixture: u.fixture, m: u.m, s: u.s, ids: []string{u.id}, units: map[string]*exec.Cmd{}, last: map[string]hub.Box{},
		program: testbin.RequireBinary(t, "NOCLIP_BOX_BIN"), state: t.TempDir()}
	opsAre(t, testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	f.m.OnChange(f.tell)
	f.onAgents()
	check(t, os.MkdirAll(filepath.Join(f.s.Home, ".codex"), 0700))
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".codex/auth.json"), []byte("{}"), 0600)) // the boxes' home too
	codex := filepath.Join(f.s.Home, ".local/bin/codex")
	check(t, os.MkdirAll(filepath.Dir(codex), 0700))
	check(t, os.WriteFile(codex, []byte(fakeCodex), 0700))
	f.s.Unit = func(_ context.Context, id, op string) (string, error) { return f.unit(id, op) }
	f.s.Prepare = func(context.Context, string, []string, SaveFolder) ([]string, error) { return nil, nil }
	f.s.Publish = func(id string, want launch.Settings, _ bool) error { return f.s.Republish(id, want, nil) }
	for i := range n - 1 {
		q := creation()
		q.Key += strconv.Itoa(i)
		b, err := f.m.Create(t.Context(), q, f.s)
		check(t, err)
		f.ids = append(f.ids, b.ID)
	}
	t.Cleanup(func() {
		for _, id := range f.ids {
			f.unit(id, "stop")
		}
	})
	return f
}

func (f *fleet) tell(b hub.Box) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last[b.Box] = b
}

// unit is the service manager. A stop kills the box, as a fault would.
func (f *fleet) unit(id, op string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := f.units[id]
	switch {
	case op == "stop" && cmd != nil:
		delete(f.units, id)
		cmd.Process.Kill()
		cmd.Wait()
	case op == "show" && cmd != nil:
		return "run " + strconv.Itoa(cmd.Process.Pid), nil
	case op == "start" && cmd != nil:
		return "", errors.New("started twice")
	case op == "start":
		fd, err := launch.Listen(f.s.RuntimeDir, id)
		if err != nil {
			return "", err
		}
		l := os.NewFile(uintptr(fd), "box.sock")
		defer l.Close()
		f.count++
		cmd := mortal(exec.Command(f.program, append(f.flags, "--state", filepath.Join(f.state, strconv.Itoa(f.count)))...))
		cmd.Env, cmd.Stderr, cmd.ExtraFiles = []string{"PATH=/usr/bin:/bin"}, os.Stderr, []*os.File{l}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		f.units[id] = cmd
	}
	return "", nil
}

// onAgents has a new manager tell f.events, which its own can't be set to once
// it runs boxes.
func (f *fleet) onAgents() {
	f.events.Store(&AgentEvents{})
	f.m.OnAgents(AgentEvents{
		Elsewhere: f.tellElsewhere,
		Ended: func(a AgentRun) {
			if tell := f.events.Load().Ended; tell != nil {
				tell(a)
			}
		},
		Changed: func(a AgentRun) {
			if tell := f.events.Load().Changed; tell != nil {
				tell(a)
			}
		},
		Live: func(a AgentRun, l adapter.Live) {
			if tell := f.events.Load().Live; tell != nil {
				tell(a, l)
			}
		},
		Activity: func(a AgentRun, now adapter.Activity) {
			if tell := f.events.Load().Activity; tell != nil {
				tell(a, now)
			}
		},
	})
}

// deaf makes a box that runs, takes connections and never answers.
func (f *fleet) deaf(t *testing.T, id string) {
	t.Helper()
	b, err := f.load(t.Context(), id)
	check(t, err)
	check(t, f.starting(t.Context(), b))
	b, err = f.load(t.Context(), id)
	check(t, err)
	check(t, f.running(t.Context(), b, "deaf", wire.Version))
	listen(t, f.s.RuntimeDir, id)
	cmd := mortal(exec.Command("/bin/sleep", "1000"))
	check(t, cmd.Start())
	f.units[id] = cmd
}

// hub ends the hub, if there is one, and starts the next.
func (f *fleet) hub(t *testing.T) {
	t.Helper()
	if f.m != nil {
		f.m.Bar()
		if begun := time.Now(); !f.m.Close() {
			t.Fatal("shutdown left a box call behind after", time.Since(begun))
		}
	}
	f.reopen(t)
	all, err := Listed(t.Context(), f.db)
	check(t, err)
	for _, b := range all {
		f.tell(b)
	}
	f.m = lockRoot(t, f.s.RuntimeDir)
	check(t, f.m.Attach(f.db))
	f.m.OnChange(f.tell)
	f.onAgents()
	check(t, f.m.Supervise(t.Context(), f.s))
}

// shows waits until the app reads a box in this state.
func (f *fleet) shows(t *testing.T, id, want string) {
	t.Helper()
	for until := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		f.mu.Lock()
		b := f.last[id]
		f.mu.Unlock()
		if got := fmt.Sprintf("%s %s %s", b.Phase, b.Router, b.Reason); got == want {
			return
		} else if time.Now().After(until) {
			t.Fatalf("the app reads %q, want %q", got, want)
		}
	}
}

// settle waits until the app shows each box as it is, and each one that runs is
// open. A box whose stop was cut off keeps its phase.
func (f *fleet) settle(t *testing.T, ids ...string) {
	t.Helper()
	for until := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var wrong []string
		f.mu.Lock()
		for _, id := range ids {
			b := f.last[id]
			got := fmt.Sprintf("%s,%s,%s", b.Phase, b.Router, b.Reason)
			want := []string{"stopped,,", "stopped,,exited", "stopped,,start_failed"}
			if f.units[id] != nil {
				want = []string{"running,,", "stopping,,stop_unconfirmed"}
			}
			if !strings.Contains(strings.Join(want, ";")+";", got+";") {
				wrong = append(wrong, fmt.Sprintf("%s reads %s, unit %v", id, got, f.units[id] != nil))
			}
		}
		f.mu.Unlock()
		if wrong == nil {
			return
		}
		if time.Now().After(until) {
			t.Fatal(strings.Join(wrong, "\n"))
		}
	}
}

// Many boxes start, stop and die at random, in a hub that restarts at random.
// One box never answers, and holds up nothing.
func TestSuperviseMany(t *testing.T) {
	seed := rand.Uint64()
	t.Log("seed", seed)
	random := rand.New(rand.NewPCG(seed, 0))
	f := newFleet(t, 9)
	f.deaf(t, f.ids[0])
	well := f.ids[1:]
	var calls sync.WaitGroup
	for range 12 {
		f.hub(t)
		for range 25 {
			id, on := well[random.IntN(len(well))], random.IntN(5) < 3
			if random.IntN(4) == 0 {
				f.unit(id, "stop") // it dies
				continue
			}
			calls.Go(func() { f.m.SetRunning(t.Context(), id, f.s, on) }) // a later one may cancel it
			time.Sleep(time.Duration(random.IntN(20)) * time.Millisecond)
		}
		if random.IntN(3) > 0 {
			calls.Wait()
			f.settle(t, well...)
			for until := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
				f.mu.Lock()
				up := len(f.units)
				f.mu.Unlock()
				if n := f.m.supervised(); n == up {
					break
				} else if time.Now().After(until) {
					t.Fatalf("%d supervisors for %d boxes", n, up)
				}
			}
		}
		f.m.Bar()
		calls.Wait()
	}
}

const superviseCut = "NOCLIP_TEST_SUPERVISE"

// superviseWorker is one life of a hub, which does act again and again. The
// test's process keeps the units.
func superviseWorker(t *testing.T, act func(m *Manager, id string, s Setup)) {
	root := os.Getenv(superviseCut + "_ROOT")
	s := Setup{Home: root, RuntimeDir: root, ConfigHome: root, DataHome: root}
	check(t, json.Unmarshal([]byte(os.Getenv(superviseCut)), &s.Settings))
	s.Republish = func(id string, want launch.Settings, _ SaveFolder) error { return publish(root, id, want) }
	s.Unit = func(ctx context.Context, id, op string) (string, error) {
		c, err := net.Dial("unix", os.Getenv(superviseCut+"_UNITS"))
		if err != nil {
			return "", err
		}
		defer c.Close()
		fmt.Fprintln(c, id, op)
		reply, err := bufio.NewReader(c).ReadString('\n')
		token, fault, _ := strings.Cut(strings.TrimSpace(reply), "!")
		if fault != "" {
			err = errors.New(fault)
		}
		return token, err
	}
	db, err := store.Open(os.Getenv(superviseCut + "_DIR"))
	check(t, err)
	m := lockRoot(t, s.RuntimeDir)
	check(t, m.Attach(db))
	fmt.Println("supervise")
	check(t, m.Supervise(t.Context(), s))
	for {
		var id string
		check(t, db.DB.QueryRow("SELECT id FROM boxes WHERE id<>? ORDER BY random()", os.Getenv(superviseCut+"_DEAF")).Scan(&id))
		go act(m, id, s)
		time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
	}
}

// Kill the hub at random moments while it opens, starts and stops boxes. The next
// one settles each box, and starts none twice.
func TestSuperviseKilledHub(t *testing.T) {
	if os.Getenv(superviseCut) != "" {
		superviseWorker(t, func(m *Manager, id string, s Setup) { m.SetRunning(t.Context(), id, s, rand.IntN(5) < 3) })
		return
	}
	f := newFleet(t, 7)
	f.deaf(t, f.ids[0])
	well := f.ids[1:]
	cut := 0
	f.killed(t, func(hubs int) time.Duration {
		var n int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM boxes WHERE phase IN ('starting','stopping')").Scan(&n))
		cut += n
		if hubs == 30 {
			return 0
		}
		return 200 * time.Millisecond
	})
	if t.Logf("%d boxes started, %d starts or stops cut off", f.count, cut); cut == 0 {
		t.Error("killed no hub during a start or stop")
	}
	f.hub(t)
	f.settle(t, well...)
	for _, id := range well { // each one still starts and stops
		check(t, f.m.SetRunning(t.Context(), id, f.s, false))
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	}
	f.settle(t, well...)
}

// killed runs this test's worker as the hub and kills it, again and again. The
// first box is left to itself. After each hub next looks at the store, and says
// how long the next one may live at most. Zero ends it.
func (f *fleet) killed(t *testing.T, next func(hubs int) time.Duration) {
	t.Helper()
	f.m.Close()
	f.m = nil
	check(t, f.db.Close())
	f.db = nil
	path := filepath.Join(f.s.RuntimeDir, "units")
	l, err := net.Listen("unix", path)
	check(t, err)
	defer l.Close()
	go func() { // one call at a time, so that a call of this test comes after a killed hub's
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			var id, op string
			if fmt.Fscanln(c, &id, &op); op != "" {
				time.Sleep(time.Duration(rand.IntN(15)) * time.Millisecond) // systemctl isn't faster
				token, err := f.unit(id, op)
				fault := ""
				if err != nil {
					fault = err.Error()
					t.Errorf("%s %s: %v", op, id, err)
				}
				fmt.Fprintf(c, "%s!%s\n", token, fault)
			}
			c.Close()
		}
	}()
	set, err := json.Marshal(f.s.Settings)
	check(t, err)
	self, err := os.Executable()
	check(t, err)
	for hubs, life := 1, 200*time.Millisecond; life > 0; hubs++ {
		cmd := mortal(exec.Command(self, "-test.run=^"+t.Name()+"$"))
		cmd.Env = append(os.Environ(), superviseCut+"="+string(set), superviseCut+"_ROOT="+f.s.RuntimeDir, superviseCut+"_DIR="+f.dir, superviseCut+"_UNITS="+path, superviseCut+"_DEAF="+f.ids[0])
		cmd.Stderr = os.Stderr
		out, err := cmd.StdoutPipe()
		check(t, err)
		check(t, cmd.Start())
		_, err = bufio.NewReader(out).ReadString('\n')
		check(t, err)
		time.Sleep(rand.N(life))
		check(t, cmd.Process.Kill())
		if cmd.Wait(); cmd.ProcessState.Exited() {
			t.Fatal("a hub ended by itself")
		}
		c, err := net.Dial("unix", path) // wait for what it asked last
		check(t, err)
		fmt.Fprintln(c, f.ids[1], "show")
		bufio.NewReader(c).ReadString('\n')
		c.Close()
		f.reopen(t)
		life = next(hubs)
		check(t, f.db.Close())
		f.db = nil
	}
}
