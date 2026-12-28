package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"golang.org/x/sys/unix"
)

func runtimeRoot(t *testing.T) string {
	t.Helper()
	// Keep the full socket path within sockaddr_un.
	root, err := os.MkdirTemp("/tmp", "router-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	return root
}

func lockRoot(t *testing.T, root string) *Manager {
	t.Helper()
	m, err := LockRuntime(root)
	check(t, err)
	t.Cleanup(func() { m.Close() })
	return m
}

func manager(t *testing.T) (*Manager, *fixture) {
	t.Helper()
	f := newFixture(t)
	m := lockRoot(t, runtimeRoot(t))
	check(t, m.Attach(f.db))
	m.OnChange(func(hub.Box) {}) // so that a call inside a transaction locks up its test
	return m, f
}

func listen(t *testing.T, root, id string) *net.UnixListener {
	t.Helper()
	fd, err := launch.Listen(root, id)
	check(t, err)
	file := os.NewFile(uintptr(fd), "box.sock")
	l, err := net.FileListener(file)
	check(t, file.Close())
	check(t, err)
	t.Cleanup(func() { l.Close() })
	return l.(*net.UnixListener)
}

// testInstance gives a fake box a repeatable name for each launch.
func testInstance(label string) string {
	label = strings.ToUpper(strings.ReplaceAll(label, " ", ""))
	return label + strings.Repeat("2", 26-len(label))
}

func (f *fixture) peer(t *testing.T, m *Manager) (box, *net.UnixListener) {
	t.Helper()
	b := f.live(t, testInstance("same"))
	f.install(t, m, b.ID)
	return f.want(t, b.ID, "running", 1, 1, b.Instance), listen(t, m.runtime, b.ID)
}

// install puts the box under the manager's folder, with its settings where the
// unit reads them.
func (f *fixture) install(t *testing.T, m *Manager, id string) {
	t.Helper()
	f.exec(t, "UPDATE boxes SET runtime_dir=?1,config_home=?1 WHERE id=?2", m.runtime, id)
	b, err := f.load(t.Context(), id)
	check(t, err)
	want, err := f.records.settings(t.Context(), id, b.Desired)
	check(t, err)
	check(t, publish(m.runtime, id, want))
}

// publish writes the settings that the unit reads.
func publish(root, id string, want launch.Settings) error {
	data, err := json.Marshal(want)
	dir := filepath.Join(root, "noclip/boxes")
	return errors.Join(err, os.MkdirAll(dir, 0700), os.WriteFile(filepath.Join(dir, id+".json"), data, 0600))
}

// running is a service manager that says every unit runs.
func running(m *Manager) Setup {
	return Setup{RuntimeDir: m.runtime, Unit: func(ctx context.Context, id, op string) (string, error) {
		if op != "show" {
			return "", errors.New("unexpected " + op)
		}
		return "up", ctx.Err()
	}}
}

func getRouter(t *testing.T, m *Manager, b box) *router {
	t.Helper()
	r, err := m.router(t.Context(), b.ID)
	check(t, err)
	return r
}

// Drive a real client from the peer end, including its first Hello.
func watchPeer(t *testing.T, r *router, l *net.UnixListener, instance string, counter uint64) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	until, _ := ctx.Deadline()
	check(t, l.SetDeadline(until))
	done := make(chan error, 1)
	var got client.Snapshot
	go func() {
		var err error
		got, err = r.watch(ctx, 0, 0)
		done <- err
	}()
	c, err := l.Accept()
	check(t, err)
	t.Cleanup(func() { c.Close() })
	check(t, c.SetDeadline(until))
	h := wire.Hello{Version: wire.Version, Instance: instance}
	check(t, wire.Write(c, h))
	var hello wire.Hello
	check(t, wire.Read(c, &hello))
	var req wire.Request
	check(t, wire.Read(c, &req))
	if !reflect.DeepEqual(hello, h) || req.Op != "list" {
		t.Fatalf("wrong watch hello or request: %+v, %+v", hello, req)
	}
	check(t, wire.Write(c, wire.Reply{Counter: counter, Processes: []wire.Process{{Number: 7}}}))
	check(t, <-done)
	if got.Counter != counter || len(got.Processes) != 1 || got.Processes[0].Number != 7 {
		t.Fatalf("wrong watch snapshot %+v", got)
	}
	return c
}

// Count both path descriptors (including the pin) and connected clients.
// The test's own listener and accepted sockets have no peer at this path.
func runtimeFDs(t *testing.T, root string, want int) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	check(t, err)
	var got []string
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		check(t, err)
		path, _ := os.Readlink("/proc/self/fd/" + e.Name())
		if strings.HasPrefix(path, "socket:[") {
			if addr, _ := unix.Getpeername(n); addr != nil {
				if u, ok := addr.(*unix.SockaddrUnix); ok {
					path = u.Name
				}
			}
		}
		if path != root && !strings.HasPrefix(path, root+"/") {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(n), unix.F_GETFD, 0)
		check(t, err)
		if flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("inheritable descriptor for %s", path)
		}
		got = append(got, path)
	}
	if len(got) != want {
		t.Fatalf("runtime descriptors %q, want %d", got, want)
	}
}

func contested(t *testing.T, root string) {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		other, err := LockRuntime(root)
		if other != nil {
			other.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("expected lock contention, got %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("second manager blocked")
	}
}

func TestRuntimeOwnership(t *testing.T) {
	const child = "NOCLIP_TEST_ROUTER_CHILD"
	if root := os.Getenv(child); root != "" {
		runtimeFDs(t, root, 0)
		contested(t, root)
		return
	}
	f, g := newFixture(t), newFixture(t)
	root := runtimeRoot(t)
	m := lockRoot(t, root)
	contested(t, root)
	runtimeFDs(t, root, 2)
	if _, err := m.router(t.Context(), "test"); !errors.Is(err, errStale) {
		t.Fatalf("router without store: %v", err)
	}
	refused(t, "nil store", m.Attach(nil))
	check(t, m.Attach(f.db))
	refused(t, "changed store", m.Attach(g.db))
	contested(t, root)
	independent := lockRoot(t, runtimeRoot(t))
	check(t, independent.Attach(g.db))
	independent.Close()
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	peer := watchPeer(t, r, l, b.Instance, 5)
	runtimeFDs(t, root, 4)
	contested(t, root)
	self, err := os.Executable()
	check(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestRuntimeOwnership$")
	cmd.Env = append(os.Environ(), child+"="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("exec: %v, %s", err, out)
	}
	check(t, peer.SetReadDeadline(time.Now().Add(time.Minute)))

	// Hold an admitted worker past cancellation. Neither concurrent Close
	// may return or drop the lock until the worker has finished.
	call, done, err := r.begin(t.Context(), false)
	check(t, err)
	finish := sync.OnceFunc(done)
	defer finish()
	closed := make(chan struct{}, 2)
	for range 2 {
		go func() { m.Close(); closed <- struct{}{} }()
	}
	select {
	case <-call.Done():
	case <-time.After(time.Minute):
		t.Fatal("worker not cancelled")
	}
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("client socket left open or extra frame: %v", err)
	}
	select {
	case <-closed:
		t.Fatal("returned before joining worker")
	case <-time.After(20 * time.Millisecond):
	}
	contested(t, root)
	finish()
	for range 2 {
		<-closed
	}
	runtimeFDs(t, root, 0)
	refused(t, "attach after close", m.Attach(g.db))
	_, err = m.router(t.Context(), b.ID)
	refused(t, "router after close", err)
	_, err = r.watch(t.Context(), 0, 0)
	refused(t, "watch after close", err)
	check(t, lockRoot(t, root).Attach(g.db))
	f.want(t, b.ID, "running", 1, 1, b.Instance) // the store is borrowed
}

func TestRouterSocketPin(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	path := launch.SocketPath(m.runtime, b.ID)
	check(t, os.Rename(path, path+".old"))
	replacement := listen(t, m.runtime, b.ID)
	c := watchPeer(t, r, l, b.Instance, 1)
	check(t, c.Close())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, err := r.watch(ctx, 0, 0)
	refused(t, "dead connection", err)
	watchPeer(t, r, l, b.Instance, 2)
	m.detach(r)
	runtimeFDs(t, m.runtime, 2)
	next := getRouter(t, m, b)
	m.detach(r)
	if next == r || getRouter(t, m, b) != next {
		t.Fatal("stale detach displaced replacement")
	}
	watchPeer(t, next, replacement, b.Instance, 3)
}

// Put a link in place of a valid entry, still pointing at that entry.
func linkEntry(t *testing.T, path string) {
	t.Helper()
	check(t, os.Rename(path, path+".real"))
	check(t, os.Symlink(filepath.Base(path)+".real", path))
}

func TestRuntimeFailures(t *testing.T) {
	for _, which := range []string{"unclean", "root link", "public root", "dir link", "public dir", "lock link", "shared lock", "public lock", "fifo"} {
		t.Run(which, func(t *testing.T) {
			root := runtimeRoot(t)
			lockRoot(t, root).Close()
			dir := root + "/noclip"
			lock := dir + "/hub.lock"
			path := root
			switch which {
			case "unclean":
				path += "/."
			case "root link":
				path = runtimeRoot(t) + "/link"
				check(t, os.Symlink(root, path))
			case "public root":
				check(t, os.Chmod(root, 0755))
			case "dir link":
				linkEntry(t, dir)
			case "public dir":
				check(t, os.Chmod(dir, 0755))
			case "lock link":
				linkEntry(t, lock)
			case "shared lock":
				check(t, os.Link(lock, lock+".alias"))
			case "public lock":
				check(t, os.Chmod(lock, 0644))
			case "fifo":
				check(t, os.Remove(lock))
				check(t, unix.Mkfifo(lock, 0600))
			}
			m, err := LockRuntime(path)
			if m != nil {
				m.Close()
				t.Fatal("accepted unsafe runtime", which)
			}
			refused(t, which, err)
			runtimeFDs(t, root, 0)
		})
	}
}

func TestRouterPath(t *testing.T) {
	m, f := manager(t)
	ctx := t.Context()
	a, _ := f.peer(t, m)
	b, _ := f.peer(t, m)
	path, other := launch.SocketPath(m.runtime, a.ID), launch.SocketPath(m.runtime, b.ID)
	dir := filepath.Dir(path)
	reject := func(id string) {
		t.Helper()
		r, err := m.router(ctx, id)
		if err == nil || r != nil {
			t.Fatalf("accepted unsafe box socket for %q", id)
		}
		runtimeFDs(t, m.runtime, 2)
	}
	if _, err := m.router(ctx, "../"+a.ID); !errors.Is(err, errStale) {
		t.Fatalf("invalid ID reached store: %v", err)
	}
	reject(f.live(t, "same").ID)
	stopped := f.stopped(t)
	f.exec(t, "UPDATE boxes SET runtime_dir=? WHERE id=?", m.runtime, stopped.ID)
	listen(t, m.runtime, stopped.ID)
	reject(stopped.ID)
	f.exec(t, "UPDATE boxes SET runtime_dir=? WHERE id=?", paths.RuntimeDir, a.ID)
	reject(a.ID)
	f.exec(t, "UPDATE boxes SET runtime_dir=? WHERE id=?", m.runtime, a.ID)
	for _, p := range []string{filepath.Dir(dir), dir, path} {
		linkEntry(t, p)
		reject(a.ID)
		check(t, os.Remove(p))
		check(t, os.Rename(p+".real", p))
		info, err := os.Stat(p)
		check(t, err)
		check(t, os.Chmod(p, 0777))
		reject(a.ID)
		check(t, os.Chmod(p, info.Mode().Perm()))
	}
	check(t, os.Remove(path))
	reject(a.ID)
	check(t, os.WriteFile(path, nil, 0600))
	reject(a.ID)
	check(t, os.Remove(path))
	check(t, os.Link(other, path))
	reject(a.ID)
	reject(b.ID)
	check(t, os.Remove(path))
	getRouter(t, m, b)
}

// Stand in for successful recovery. Protocol 1 carries no agent requests.
func admit(r *router) {
	r.mu.Lock()
	close(r.recovering)
	r.recovering = nil
	r.mu.Unlock()
}

func noRoute(t *testing.T, r *router, p int, name string) {
	t.Helper()
	ref, err := r.lookup(t.Context(), p, name)
	if err == nil || ref != (route{}) {
		t.Fatalf("accepted route %d -> %q: %+v, %v", p, name, ref, err)
	}
}

func lookup(t *testing.T, r *router, p int, name string) route {
	t.Helper()
	ref, err := r.lookup(t.Context(), p, name)
	check(t, err)
	check(t, r.recheck(t.Context(), ref))
	return ref
}

// Give both boxes the same job IDs as well as the same agents and processes.
func (f *fixture) pair(t *testing.T, b box) [2]agent {
	t.Helper()
	var pair [2]agent
	for j, name := range []string{"alice", "bob"} {
		s := f.plan(t, b, agentIntent(name, name, ""), uint64(j+1))
		s.Job = "job-" + name
		check(t, f.saveStart(t.Context(), s, s.Pending))
		check(t, f.settleStart(t.Context(), s.startKey, "started", 7+j))
		pair[j] = agent{child{s.startKey, 7 + j}, name}
	}
	return pair
}

func TestInvalidInstanceIsLocal(t *testing.T) {
	m, f := manager(t)
	bad, l := f.peer(t, m)
	good, other := f.peer(t, m)
	r := getRouter(t, m, bad)
	done := make(chan error, 1)
	go func() {
		_, err := r.watch(t.Context(), 0, 0)
		done <- err
	}()
	until := time.Now().Add(time.Minute)
	check(t, l.SetDeadline(until))
	c, err := l.Accept()
	check(t, err)
	defer c.Close()
	check(t, c.SetDeadline(until))
	check(t, wire.Write(c, wire.Hello{Version: wire.Version, Instance: "../.."}))
	startEOF(t, c)
	if err := receive(t, done); !errors.Is(err, client.ErrProtocol) {
		t.Fatalf("invalid instance: %v", err)
	}
	watchPeer(t, getRouter(t, m, good), other, good.Instance, 1)
	watchPeer(t, r, l, bad.Instance, 2)
}

func TestRouterIsolation(t *testing.T) {
	m, f := manager(t)
	ctx := t.Context()
	var refs [2]route
	var peers [2]net.Conn
	for i, only := range []string{"east", "west"} {
		b, listener := f.peer(t, m)
		pair := f.pair(t, b)
		f.worker(t, b, only, 3, 10+i)
		f.worker(t, b, "", 4, 20)
		// Corrupt both sides of an otherwise valid binding. The save path
		// rejects these names, but lookup must check existing records too.
		for j, bad := range []string{"owner", "other:bob", "other/bob"} {
			k := f.worker(t, b, "valid"+strconv.Itoa(j), uint64(5+j), 21+j)
			for _, table := range []string{"box_starts", "box_drivers"} {
				f.exec(t, "UPDATE "+table+" SET agent=? WHERE box=? AND job=?", bad, b.ID, k.Job)
			}
		}
		w := f.send(t, pair[1].child, message("key"), []byte(only), 1)
		check(t, f.settleInput(ctx, w, client.Written))
		r := getRouter(t, m, b)
		noRoute(t, r, 7, "bob")
		peers[i] = watchPeer(t, r, listener, b.Instance, uint64(i+1))
		noRoute(t, r, 7, "bob")
		admit(r)
		refs[i] = lookup(t, r, 7, "bob")
		if refs[i] != (route{r, pair[0], pair[1]}) || lookup(t, r, 7, only).to.Process != 10+i {
			t.Fatalf("wrong local bindings %+v", refs[i])
		}
	}
	changes := func() int {
		var n int
		check(t, f.db.DB.QueryRow("SELECT total_changes()").Scan(&n))
		return n
	}
	before := changes()
	for i, foreign := range []string{"west", "east"} {
		local, other := refs[i], refs[1-i]
		r := local.owner
		if r == other.owner || r.client == other.owner.client {
			t.Fatal("shared router or client")
		}
		for _, name := range []string{"", "Bob", "owner", "other:bob", "other/bob", foreign, other.from.Box + "/bob"} {
			noRoute(t, r, 7, name)
		}
		for _, p := range []int{0, 20, 21, 22, 23, 11 - i} {
			noRoute(t, r, p, "bob")
		}
		refused(t, "foreign callback", r.recheck(ctx, other))
		for _, change := range []func(*route){
			func(ref *route) { ref.owner = other.owner },
			func(ref *route) { ref.from = other.from },
			func(ref *route) { ref.to = other.to },
			func(ref *route) { ref.from.Job = "different" },
			func(ref *route) { ref.to.Job = "different" },
			func(ref *route) { ref.to.Instance = "different" },
		} {
			forged := local
			change(&forged)
			refused(t, "changed callback", r.recheck(ctx, forged))
		}
		check(t, r.recheck(ctx, local))
	}
	if changes() != before {
		t.Fatal("lookup changed records")
	}
	m.Close()
	for _, c := range peers {
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("unexpected traffic: %v", err)
		}
	}
}

func TestRouterCorruptRecord(t *testing.T) {
	m, f := manager(t)
	ctx := t.Context()
	a, _ := f.peer(t, m)
	b, _ := f.peer(t, m)
	f.pair(t, a)
	f.pair(t, b)
	helper := f.worker(t, a, "", 3, 9)
	check(t, f.configure(ctx, a, settings("later")))
	f.exec(t, "UPDATE box_instances SET revision=2 WHERE box=?", a.ID)
	_, err := m.router(ctx, a.ID)
	refused(t, "inconsistent instance on startup", err)
	healthy := getRouter(t, m, b)
	admit(healthy)
	ref := lookup(t, healthy, 7, "bob")
	f.exec(t, "UPDATE box_instances SET revision=1 WHERE box=?", a.ID)
	r := getRouter(t, m, a)
	admit(r)
	for _, tc := range []struct{ table, set, undo, where string }{
		{"boxes", "phase='stopping'", "phase='running'", "id=?"},
		{"boxes", "runtime_dir='/other'", "runtime_dir='" + m.runtime + "'", "id=?"},
		{"boxes", "launch_revision=2", "launch_revision=1", "id=?"},
		{"box_instances", "retired_at=1,retired_reason='old'", "retired_at=NULL,retired_reason=NULL", "box=?"},
		{"box_starts", "revision=2", "revision=1", "box=? AND process=7"},
		{"box_starts", "kind='login'", "kind='agent'", "box=? AND process=7"},
		{"box_drivers", "disposition='unknown'", "disposition='live'", "box=? AND agent='bob'"},
		{"box_drivers", "agent='renamed'", "agent='alice'", "box=? AND job='job-alice'"},
		{"box_drivers", "job='" + helper.Job + "'", "job='job-bob'", "box=? AND agent='bob'"},
		{"box_drivers", "harness='other'", "harness='future'", "box=? AND agent='alice'"},
		{"box_processes", "exit_code=0", "exit_code=NULL", "box=? AND process=8"},
		{"box_processes", "exit_unknown=1", "exit_unknown=0", "box=? AND process=7"},
		{"box_processes", "forget_state='pending'", "forget_state='kept'", "box=? AND process=8"},
	} {
		t.Run(tc.set, func(t *testing.T) {
			update := func(set string) { f.exec(t, "UPDATE "+tc.table+" SET "+set+" WHERE "+tc.where, a.ID) }
			lookup(t, r, 7, "bob")
			update(tc.set)
			defer update(tc.undo)
			noRoute(t, r, 7, "bob")
			check(t, healthy.recheck(ctx, ref))
		})
	}
}

func TestRouterRetirement(t *testing.T) {
	m, f := manager(t)
	ctx := t.Context()
	b, _ := f.peer(t, m)
	alice := f.original(t, b, "alice", "create", 1, 7)
	bob := f.original(t, b, "bob", "create", 2, 8)
	r := getRouter(t, m, b)
	admit(r)
	old := lookup(t, r, 7, "bob")

	// Queue both operations behind the store's one connection. Whichever
	// gets it first, lookup may only see the complete old pair or neither.
	conn, err := f.db.DB.Conn(ctx)
	check(t, err)
	defer conn.Close()
	before := f.db.DB.Stats().WaitCount
	ended := make(chan error, 1)
	go func() { ended <- f.ended(ctx, b, "replacement", true) }()
	result := make(chan error, 1)
	var got route
	go func() {
		var err error
		got, err = r.lookup(ctx, 7, "bob")
		result <- err
	}()
	until := time.Now().Add(time.Minute)
	for f.db.DB.Stats().WaitCount < before+2 {
		if time.Now().After(until) {
			t.Fatal("lookup and retirement did not both queue")
		}
		time.Sleep(time.Millisecond)
	}
	check(t, conn.Close())
	check(t, <-ended)
	if err := <-result; err == nil && got != old || err != nil && (got != (route{}) || !errors.Is(err, errStale)) {
		t.Fatalf("mixed lookup %+v, %v", got, err)
	}
	refused(t, "retired callback", r.recheck(ctx, old))
	check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), "next", 1))
	next := f.want(t, b.ID, "running", 1, 1, "next")
	// Both ready drivers retired idle. Reuse their names and process numbers.
	f.exec(t, "UPDATE box_drivers SET resume_job=job WHERE box=?", b.ID)
	for i, oldStart := range []start{alice, bob} {
		s := f.save(t, next, resumeIntent(oldStart, "new-"+oldStart.Agent, ""), uint64(1+i))
		check(t, f.settleStart(ctx, s.startKey, "started", 7+i))
	}
	noRoute(t, r, 7, "bob")
	m.detach(r)
	fresh := getRouter(t, m, next)
	admit(fresh)
	refused(t, "callback after process reuse", fresh.recheck(ctx, old))
	if current := lookup(t, fresh, 7, "bob"); current.from.Instance != "next" || current.to.Job == old.to.Job {
		t.Fatalf("wrong replacement jobs %+v", current)
	}
}

func TestRouterOwnership(t *testing.T) {
	m, f := manager(t)
	ctx := t.Context()
	b, _ := f.peer(t, m)
	f.worker(t, b, "alice", 1, 7)
	const n = 12
	results := make(chan *router, n)
	for range n {
		go func() {
			r, err := m.router(ctx, b.ID)
			if err != nil {
				t.Error(err)
			}
			results <- r
		}()
	}
	r := getRouter(t, m, b)
	for range n {
		if <-results != r {
			t.Fatal("more than one router for a box")
		}
	}
	runtimeFDs(t, m.runtime, 3)
	admit(r)
	ref := lookup(t, r, 7, "alice")
	other, _ := manager(t)
	other.detach(r)
	check(t, r.recheck(ctx, ref))
	call, done, err := r.begin(ctx, true)
	check(t, err)
	finish := sync.OnceFunc(done)
	defer finish()
	joined := make(chan struct{})
	go func() { m.detach(r); close(joined) }()
	select {
	case <-call.Done():
	case <-time.After(time.Minute):
		t.Fatal("detach didn't stop worker")
	}
	_, err = m.router(ctx, b.ID)
	refused(t, "router while draining", err)
	if _, release, err := r.begin(ctx, false); err == nil {
		release()
		t.Fatal("registered recovery on a detached router")
	}
	noRoute(t, r, 7, "alice")
	another, _ := f.peer(t, m)
	getRouter(t, m, another)
	finish()
	<-joined
	runtimeFDs(t, m.runtime, 3) // manager and the other router
	next := getRouter(t, m, b)
	admit(next)
	lookup(t, next, 7, "alice")
	refused(t, "callback across client change", next.recheck(ctx, ref))
}

// One box is waiting for Hello while another waits to read its record.
func TestRouterShutdown(t *testing.T) {
	m, f := manager(t)
	a, l := f.peer(t, m)
	b, _ := f.peer(t, m)
	r := getRouter(t, m, a)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	until, _ := ctx.Deadline()
	check(t, l.SetDeadline(until))
	connect := func() (net.Conn, chan error) {
		t.Helper()
		result := make(chan error, 1)
		go func() { _, err := r.watch(ctx, 0, 0); result <- err }()
		c, err := l.Accept()
		check(t, err)
		t.Cleanup(func() { c.Close() })
		check(t, c.SetDeadline(until))
		return c, result
	}
	c, result := connect()
	check(t, wire.Write(c, wire.Hello{Version: wire.Version, Instance: testInstance("wrong")}))
	var mismatch *client.InstanceError
	if err := <-result; !errors.As(err, &mismatch) || mismatch.Want != a.Instance {
		t.Fatalf("lost recorded instance: %v", err)
	}
	c, result = connect()
	conn, err := f.db.DB.Conn(ctx)
	check(t, err)
	defer conn.Close()
	before := f.db.DB.Stats().WaitCount
	open := make(chan error, 1)
	go func() { _, err := m.router(ctx, b.ID); open <- err }()
	for f.db.DB.Stats().WaitCount == before {
		check(t, ctx.Err())
		time.Sleep(time.Millisecond)
	}
	m.Close()
	if err := <-open; !errors.Is(err, context.Canceled) {
		t.Fatalf("record load not cancelled at shutdown: %v", err)
	}
	refused(t, "handshake at shutdown", <-result)
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("pending handshake left open: %v", err)
	}
	runtimeFDs(t, m.runtime, 0)
}
