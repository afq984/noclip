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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/store"
)

func startPeer(t *testing.T, l *net.UnixListener, instance string) net.Conn {
	t.Helper()
	until := time.Now().Add(time.Minute)
	check(t, l.SetDeadline(until))
	c, err := l.Accept()
	check(t, err)
	t.Cleanup(func() { c.Close() })
	check(t, c.SetDeadline(until))
	h := wire.Hello{Version: wire.Version, Instance: instance}
	check(t, wire.Write(c, h))
	var hello wire.Hello
	check(t, wire.Read(c, &hello))
	if !reflect.DeepEqual(hello, h) {
		t.Fatalf("start handshake %+v, want %+v", hello, h)
	}
	return c
}

func startFrame(t *testing.T, c net.Conn, op string, id uint64) {
	t.Helper()
	var q wire.Request
	check(t, wire.Read(c, &q))
	var want client.Command
	if op == "start" {
		want, _ = testCommand(&start{})
	}
	if q.Op != op || q.ID != id || !slices.Equal(q.Args, want.Args) || !slices.Equal(q.Env, want.Env) || q.Dir != want.Dir {
		t.Fatalf("unexpected frame %+v, want %s %d", q, op, id)
	}
}

func startEOF(t *testing.T, c net.Conn) {
	t.Helper()
	if n, err := c.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("expected EOF without another frame, got %d, %v", n, err)
	}
}

func testCommand(*start) (client.Command, error) {
	return client.Command{Args: []string{"run", "job"}, Env: []string{"X=y"}, Dir: "/work"}, nil
}

type issued struct {
	start
	err error
}

func issue(ctx context.Context, r *router, i startIntent, prepare func(*start) (client.Command, error)) <-chan issued {
	ch := make(chan issued, 1)
	go func() {
		s, err := r.issueStart(ctx, i, prepare)
		ch <- issued{s, err}
	}()
	return ch
}

func queryStart(ctx context.Context, r *router) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- r.recoverStart(ctx) }()
	return ch
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Minute):
		t.Fatal("timed out waiting for start")
		panic("unreachable")
	}
}

func waitingStart(t *testing.T, ch <-chan issued) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("start didn't wait: %+v", got)
	case <-time.After(30 * time.Millisecond):
	}
}

func waitForStore(t *testing.T, db *sql.DB, before int64) {
	t.Helper()
	until := time.Now().Add(time.Minute)
	for db.Stats().WaitCount == before {
		if time.Now().After(until) {
			t.Fatal("start never reached the store")
		}
		time.Sleep(time.Millisecond)
	}
}

// Wait until this caller has missed the key. The store has one connection.
// Lend it to the queued lookup, then take it back before the first save.
func (f *fixture) queueStart(t *testing.T, r *router, i startIntent, prepare func(*start) (client.Command, error)) <-chan issued {
	t.Helper()
	ctx := t.Context()
	conn, err := f.db.DB.Conn(ctx)
	check(t, err)
	defer conn.Close()
	before := f.db.DB.Stats().WaitCount
	result := issue(ctx, r, i, prepare)
	waitForStore(t, f.db.DB, before)
	check(t, conn.Close())
	conn, err = f.db.DB.Conn(ctx)
	check(t, err)
	check(t, conn.Close())
	return result
}

func barred(t *testing.T, r *router) {
	t.Helper()
	if _, done, err := r.begin(t.Context(), true); err == nil {
		done()
		t.Fatal("admission open during recovery")
	}
}

func TestIssueRace(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	i := agentIntent("k", "alice", "")
	i.Operation, i.Harness = "create", "claude"
	var prepares atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	prepare := func(s *start) (client.Command, error) {
		if prepares.Add(1) == 1 {
			close(entered)
			<-release
		}
		s.Session, s.SnapshotPolicy = "session-"+s.Key, "default"
		s.Starter, s.StockVersion = "owner", 1
		s.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "default"}
		return testCommand(s)
	}
	ctx := t.Context()
	first := issue(ctx, r, i, prepare)
	receive(t, entered)
	// Both requests can miss the first lookup. Only one may resolve
	// defaults or generate the session for this key.
	duplicate := f.queueStart(t, r, i, prepare)
	competing := i
	competing.Key = "different"
	second := f.queueStart(t, r, competing, prepare)
	waitingStart(t, duplicate)
	waitingStart(t, second)
	if prepares.Load() != 1 {
		t.Fatal("two prepare calls held the slot")
	}
	short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if got := receive(t, issue(short, r, helperIntent("cancel"), testCommand)); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("cancel while queued: %+v", got)
	}
	unblock()
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "start", 1)
	s, err := f.pendingStart(ctx, b)
	check(t, err)
	if s.startIntent != i || s.ID != 1 || s.Job == "" || s.Session != "session-k" {
		t.Fatalf("wrong reservation %+v", s)
	}
	f.wantDriver(t, s, "starting", s.Session, 0)
	retry, err := r.issueStart(ctx, i, nil)
	check(t, err)
	if retry != s {
		t.Fatalf("retry lost pending job %+v", retry)
	}
	changed := i
	changed.TaskRef = "different"
	if _, err := r.issueStart(ctx, changed, nil); err == nil {
		t.Fatal("changed intent accepted")
	}
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 7}))
	s.Outcome, s.Process = "started", 7
	if got := receive(t, first); got.err != nil || got.start != s {
		t.Fatalf("first got %+v, want %+v", got, s)
	}
	if got := receive(t, duplicate); got.err != nil || got.start != s {
		t.Fatalf("queued retry got %+v, want settled job %+v", got, s)
	}
	if got := receive(t, second); !errors.Is(got.err, errAgentSpent) || got.start != (start{}) {
		t.Fatalf("competing reservation %+v", got)
	}
	if prepares.Load() != 2 {
		t.Fatal("expected one preparation per distinct request")
	}
	f.saved(t, b, s, "started", 7)
	f.wantDriver(t, s, "live", s.Session, 7)
	// A definite refusal rolls back the ID and leaves admission open.
	_, done, err := r.begin(ctx, true)
	check(t, err)
	done()
	next := issue(ctx, r, helperIntent("next"), testCommand)
	startFrame(t, c, "start", 2)
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 8}))
	helper := receive(t, next)
	check(t, helper.err)
	f.saved(t, b, helper.start, "started", 8)
	m.detach(r)
	startEOF(t, c)
}

func TestIssueLostReply(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reply  wire.Reply
		driver string
	}{
		{"before run", wire.Reply{Outcome: "notStarted"}, "ended"},
		{"after run", wire.Reply{Outcome: "started", Process: 7}, "live"},
		{"exec failure", wire.Reply{Outcome: "notStarted", Error: "diagnostic"}, "ended"},
		{"forgotten", wire.Reply{Outcome: "unknown"}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			r := getRouter(t, m, b)
			admit(r)
			ctx := t.Context()
			first := issue(ctx, r, agentIntent("one", "alice", "s"), testCommand)
			c := startPeer(t, l, b.Instance)
			startFrame(t, c, "start", 1)
			s, err := f.pendingStart(ctx, b)
			check(t, err)
			check(t, c.Close())
			c = startPeer(t, l, b.Instance)
			startFrame(t, c, "queryStart", 1)
			check(t, wire.Write(c, tc.reply))
			got := receive(t, first)
			s.Outcome, s.Process = tc.reply.Outcome, tc.reply.Process
			if got.err != nil || got.start != s {
				t.Fatalf("settled %+v, want %+v", got, s)
			}
			f.saved(t, b, s, s.Outcome, s.Process)
			f.wantDriver(t, s, tc.driver, s.Session, s.Process)
			retry, err := r.issueStart(ctx, s.startIntent, nil)
			check(t, err)
			if retry != s {
				t.Fatalf("wrong retry %+v", retry)
			}
			next := issue(ctx, r, helperIntent("two"), testCommand)
			startFrame(t, c, "start", 2)
			check(t, wire.Write(c, wire.Reply{Error: "refused"}))
			helper := receive(t, next)
			check(t, helper.err)
			if helper.Outcome != "notStarted" || helper.ID != 2 {
				t.Fatalf("refused helper %+v", helper)
			}
			f.saved(t, b, helper.start, "notStarted", 0)
			m.detach(r)
			startEOF(t, c)
		})
	}
}

func TestIssueCrash(t *testing.T) {
	const env = "NOCLIP_TEST_START_CUT"
	i := agentIntent("device-request", "agent", "session")
	if cut := os.Getenv(env); cut != "" {
		db, err := store.Open(os.Getenv(env + "_DIR"))
		check(t, err)
		m := lockRoot(t, os.Getenv(env+"_ROOT"))
		check(t, m.Attach(db))
		ctx := t.Context()
		b, err := (records{db}).load(ctx, os.Getenv(env+"_ID"))
		check(t, err)
		r := getRouter(t, m, b)
		admit(r)
		if cut == "saved" {
			// Stop at the end of the client's save callback, before
			// control returns to the socket writer.
			ctx, done, err := r.startTurn(ctx, false)
			check(t, err)
			defer done()
			s, err := (records{db}).planStart(ctx, b, i)
			check(t, err)
			cmd, _ := testCommand(&s)
			_, err = r.client.Start(ctx, s.ID, cmd, func(p client.Pending) error {
				check(t, (records{db}).saveStart(ctx, s, p))
				os.Exit(71)
				return nil
			})
			t.Fatalf("survived save: %v", err)
		}
		_, err = r.issueStart(ctx, i, testCommand)
		t.Fatalf("survived send: %v", err)
	}
	for _, cut := range []string{"saved", "sent"} {
		t.Run(cut, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			m.Close()
			check(t, f.db.Close())
			self, err := os.Executable()
			check(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestIssueCrash$")
			cmd.Env = append(os.Environ(), env+"="+cut, env+"_DIR="+f.dir, env+"_ROOT="+m.runtime, env+"_ID="+b.ID)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			check(t, cmd.Start())
			c := startPeer(t, l, b.Instance)
			reply := wire.Reply{Outcome: "notStarted"}
			if cut == "sent" {
				startFrame(t, c, "start", 1)
				reply = wire.Reply{Outcome: "started", Process: 12}
				check(t, cmd.Process.Kill())
			}
			startEOF(t, c)
			if err := cmd.Wait(); err == nil || cut == "saved" && cmd.ProcessState.ExitCode() != 71 || cut == "sent" && cmd.ProcessState.ExitCode() != -1 {
				t.Fatalf("wrong interruption: %v", err)
			}
			db, err := store.Open(f.dir)
			check(t, err)
			f.db = db
			m = lockRoot(t, m.runtime)
			check(t, m.Attach(db))
			s, err := f.pendingStart(ctx, b)
			check(t, err)
			if s.ID != 1 || s.startIntent != i {
				t.Fatalf("lost reservation %+v", s)
			}
			r := getRouter(t, m, b)
			done := queryStart(ctx, r)
			c = startPeer(t, l, b.Instance)
			startFrame(t, c, "queryStart", 1)
			check(t, wire.Write(c, reply))
			check(t, receive(t, done))
			f.saved(t, b, s, reply.Outcome, reply.Process)
			check(t, r.recoverStart(ctx)) // no pending row, no more queries
			admit(r)
			got, err := r.issueStart(ctx, i, nil)
			check(t, err)
			if got.Job != s.Job || got.Outcome != reply.Outcome || got.Process != reply.Process {
				t.Fatalf("wrong retry %+v", got)
			}
			m.detach(r)
			startEOF(t, c)
		})
	}
}

func TestIssueRecovery(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	s := f.save(t, b, agentIntent("one", "agent", "s"), 1)
	r := getRouter(t, m, b)
	// Enter recovery from a previously open router, with no startOpen
	// in this client. The pending row is the only evidence of the start.
	admit(r)
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.recoverStart(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("early cancellation: %v", err)
	}
	barred(t, r)
	short, expire := context.WithTimeout(ctx, 30*time.Millisecond)
	defer expire()
	if got := receive(t, issue(short, r, helperIntent("cancel"), testCommand)); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("cancel during recovery: %+v", got)
	}
	helper := issue(ctx, r, helperIntent("two"), testCommand)
	waitingStart(t, helper)
	f.saved(t, b, s, "pending", 0)
	during, stop := context.WithCancel(ctx)
	defer stop()
	done := queryStart(during, r)
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "queryStart", 1)
	stop()
	if err := receive(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("query cancellation: %v", err)
	}
	startEOF(t, c)
	waitingStart(t, helper)
	done = queryStart(ctx, r)
	c = startPeer(t, l, b.Instance)
	startFrame(t, c, "queryStart", 1)
	check(t, wire.Write(c, wire.Reply{Error: "private diagnostic"}))
	if err := receive(t, done); err == nil || strings.Contains(err.Error(), "private diagnostic") {
		t.Fatal("refused query settled or disclosed its diagnostic")
	}
	f.saved(t, b, s, "pending", 0)

	// The client's own turn has finished but the store still owes a query.
	f.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE ON box_starts BEGIN SELECT RAISE(IGNORE); END`)
	done = queryStart(ctx, r)
	startFrame(t, c, "queryStart", 1)
	check(t, wire.Write(c, wire.Reply{Outcome: "notStarted", Error: "exec failed"}))
	refused(t, "settlement without commit", receive(t, done))
	f.saved(t, b, s, "pending", 0)
	barred(t, r)
	waitingStart(t, helper)
	f.exec(t, "DROP TRIGGER interrupt")
	done = queryStart(ctx, r)
	startFrame(t, c, "queryStart", 1)
	check(t, wire.Write(c, wire.Reply{Outcome: "notStarted", Error: "exec failed"}))
	check(t, receive(t, done))
	f.saved(t, b, s, "notStarted", 0)
	f.wantDriver(t, s, "ended", "s", 0)
	barred(t, r)
	waitingStart(t, helper)
	admit(r)
	startFrame(t, c, "start", 2)
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 9}))
	got := receive(t, helper)
	check(t, got.err)
	if got.ID != 2 || got.Kind != "login" || got.Process != 9 {
		t.Fatalf("wrong helper %+v", got)
	}
	f.saved(t, b, got.start, "started", 9)
	m.detach(r)
	startEOF(t, c)
}

func TestIssueRecoveryWait(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	r := getRouter(t, m, b)
	i := helperIntent("waiting")
	helper := f.queueStart(t, r, i, testCommand)
	// Observe the first acquisition even if the helper immediately
	// releases the slot and tries again. No other issuer is running.
	select {
	case <-r.startSlot:
		r.startSlot <- struct{}{}
		t.Fatal("waiting helper took the start slot during recovery")
	case got := <-helper:
		t.Fatalf("helper didn't wait: %+v", got)
	case <-time.After(30 * time.Millisecond):
	}

	// Another request saved this job during the wait. A retry can now
	// return it even if a different start occupies the slot on wake.
	s := f.save(t, b, i, 1)
	check(t, f.settleStart(t.Context(), s.startKey, "started", 7))
	s.Outcome, s.Process = "started", 7
	r.startSlot <- struct{}{}
	defer func() { <-r.startSlot }()
	admit(r)
	if got := receive(t, helper); got.err != nil || got.start != s {
		t.Fatalf("retry after recovery got %+v, want %+v", got, s)
	}
}

func TestIssueFailedSave(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	ctx := t.Context()
	i := agentIntent("k", "agent", "s")
	// Fail only at COMMIT, after the counter, start and driver all changed.
	f.exec(t, `CREATE TABLE pending_check (bad TEXT REFERENCES boxes(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER interrupt AFTER INSERT ON box_drivers BEGIN INSERT INTO pending_check VALUES('missing'); END`)
	result := issue(ctx, r, i, testCommand)
	c := startPeer(t, l, b.Instance)
	got := receive(t, result)
	if !errors.Is(got.err, errStartCommit) || got.start != (start{}) {
		t.Fatalf("uncertain commit %+v", got)
	}
	barred(t, r)
	if _, err := f.pendingStart(ctx, b); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unexpected pending row: %v", err)
	}
	f.exec(t, "DROP TRIGGER interrupt")
	check(t, r.recoverStart(ctx))
	admit(r)
	f.plan(t, b, i, 1)
	m.detach(r)
	startEOF(t, c)
}

func TestIssueDetach(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	result := issue(t.Context(), r, helperIntent("held"), func(s *start) (client.Command, error) {
		close(entered)
		<-release
		return testCommand(s)
	})
	receive(t, entered)
	queued := issue(t.Context(), r, helperIntent("queued"), testCommand)
	waitingStart(t, queued)
	joined := make(chan struct{})
	go func() { m.detach(r); close(joined) }()
	receive(t, r.ctx.Done())
	refused(t, "queued after detach", receive(t, queued).err)
	select {
	case <-joined:
		t.Fatal("detached before start returned")
	case <-time.After(30 * time.Millisecond):
	}
	runtimeFDs(t, m.runtime, 3) // manager and pin through the last registered start
	unblock()
	refused(t, "issued after detach", receive(t, result).err)
	receive(t, joined)
	runtimeFDs(t, m.runtime, 2)
	if _, done, err := r.begin(t.Context(), false); err == nil {
		done()
		t.Fatal("registered after detach")
	}
	f.plan(t, b, helperIntent("held"), 1)
}

func TestIssueUnsettled(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	ctx := t.Context()
	intent := agentIntent("k", "agent", "s")
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	result := issue(ctx, r, intent, func(s *start) (client.Command, error) {
		close(entered)
		<-release
		return testCommand(s)
	})
	receive(t, entered)
	duplicate := f.queueStart(t, r, intent, testCommand)
	waitingStart(t, duplicate)
	unblock()
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "start", 1)
	s, err := f.pendingStart(ctx, b)
	check(t, err)
	helper := issue(ctx, r, helperIntent("copy"), testCommand)
	waitingStart(t, helper)
	check(t, c.Close())
	c = startPeer(t, l, b.Instance)
	startFrame(t, c, "queryStart", 1)
	check(t, wire.Write(c, wire.Reply{Error: "private diagnostic"}))
	got := receive(t, result)
	lost, ok := errors.AsType[*client.LostStartError](got.err)
	if got.start != s || !ok || lost.Pending != s.Pending || strings.Contains(got.err.Error(), "private diagnostic") {
		t.Fatal("lost reply settled or exposed diagnostic")
	}
	if queued := receive(t, duplicate); queued.err != nil || queued.start != s {
		t.Fatalf("queued retry got %+v, want pending job %+v", queued, s)
	}
	barred(t, r)
	waitingStart(t, helper)
	f.saved(t, b, s, "pending", 0)
	// A failed automatic query can wrap a cause that by itself would
	// appear definitive. Only the outer lost-start classification applies.
	for _, cause := range []error{client.ErrNotStarted, client.ErrStartUnknown} {
		_, err := r.finishStart(ctx, s, 0, &client.LostStartError{Pending: s.Pending, Err: cause})
		refused(t, "lost reply", err)
		f.saved(t, b, s, "pending", 0)
	}
	if retry, err := r.issueStart(ctx, intent, nil); err != nil || retry != s {
		t.Fatalf("lost retry %+v, %v", retry, err)
	}

	done := queryStart(ctx, r)
	startFrame(t, c, "queryStart", 1)
	// A different box can start with identical IDs during this query.
	other, listener := f.peer(t, m)
	independent := getRouter(t, m, other)
	admit(independent)
	second := issue(ctx, independent, intent, testCommand)
	peer := startPeer(t, listener, other.Instance)
	startFrame(t, peer, "start", 1)
	check(t, wire.Write(peer, wire.Reply{Outcome: "started", Process: 8}))
	foreign := receive(t, second)
	check(t, foreign.err)
	if foreign.Box != other.ID || foreign.Job == s.Job || foreign.Process != 8 {
		t.Fatalf("foreign start %+v", foreign)
	}
	f.saved(t, b, s, "pending", 0)
	waitingStart(t, helper)
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 8}))
	check(t, receive(t, done))
	f.saved(t, b, s, "started", 8)
	f.wantDriver(t, s, "live", "s", 8)
	barred(t, r)
	admit(r)
	startFrame(t, c, "start", 2)
	check(t, wire.Write(c, wire.Reply{Outcome: "notStarted"}))
	check(t, receive(t, helper).err)
	m.Close()
	startEOF(t, c)
	startEOF(t, peer)
}

func TestIssueSettlement(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	ctx := t.Context()
	result := issue(ctx, r, helperIntent("first"), testCommand)
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "start", 1)
	s, err := f.pendingStart(ctx, b)
	check(t, err)
	f.exec(t, `CREATE TRIGGER interrupt BEFORE INSERT ON box_processes BEGIN SELECT RAISE(IGNORE); END`)
	conn, err := f.db.DB.Conn(ctx)
	check(t, err)
	defer conn.Close()
	before := f.db.DB.Stats().WaitCount
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 9}))
	waitForStore(t, f.db.DB, before)
	if len(r.startSlot) != 1 {
		t.Fatal("released start slot before commit")
	}
	check(t, conn.Close())
	got := receive(t, result)
	if got.err == nil || got.start != s {
		t.Fatalf("failed settlement %+v", got)
	}
	barred(t, r)
	f.saved(t, b, s, "pending", 0)
	f.exec(t, "DROP TRIGGER interrupt")
	done := queryStart(ctx, r)
	startFrame(t, c, "queryStart", 1)
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 9}))
	check(t, receive(t, done))
	f.saved(t, b, s, "started", 9)
	m.detach(r)
	startEOF(t, c)
}

func TestIssuePreparation(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	ctx := t.Context()
	i := agentIntent("k", "agent", "s")
	for _, change := range []func(*start){
		func(s *start) { s.Box = "other" },
		func(s *start) { s.Key = "other" },
		func(s *start) { s.Revision++ },
		func(s *start) { s.Outcome = "started" },
		func(s *start) { s.Process = 7 },
	} {
		got := receive(t, issue(ctx, r, i, func(s *start) (client.Command, error) {
			change(s)
			return testCommand(s)
		}))
		if !errors.Is(got.err, errStale) {
			t.Fatalf("changed proposal: %v", got.err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	got := receive(t, issue(cancelled, r, i, func(s *start) (client.Command, error) {
		cancel()
		return testCommand(s)
	}))
	if got.err != context.Canceled {
		t.Fatalf("cancelled before dial: %v", got.err)
	}
	_, err := r.issueStart(ctx, i, func(*start) (client.Command, error) { return client.Command{}, errors.New("cannot build") })
	refused(t, "command preparation", err)
	f.plan(t, b, i, 1)
	result := issue(ctx, r, i, testCommand)
	check(t, l.SetDeadline(time.Now().Add(time.Minute)))
	c, err := l.Accept()
	check(t, err)
	defer c.Close()
	check(t, wire.Write(c, wire.Hello{Version: wire.Version, Instance: testInstance("replacement")}))
	got = receive(t, result)
	if e, ok := errors.AsType[*client.InstanceError](got.err); !ok || e.Want != b.Instance || got.start != (start{}) {
		t.Fatalf("wrong handshake failure %+v", got)
	}
	barred(t, r)
	f.plan(t, b, i, 1)
	f.exec(t, "UPDATE boxes SET runtime_dir='/other' WHERE id=?", b.ID)
	if err := r.recoverStart(ctx); !errors.Is(err, errStale) {
		t.Fatalf("recovered from another runtime directory: %v", err)
	}
	f.exec(t, "UPDATE boxes SET runtime_dir=? WHERE id=?", m.runtime, b.ID)
	check(t, f.ended(ctx, b, "replaced", true))
	check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), testInstance("replacement"), 1))
	next := f.want(t, b.ID, "running", 1, 1, testInstance("replacement"))
	s := f.save(t, next, i, 1)
	if err := r.recoverStart(ctx); !errors.Is(err, errStale) {
		t.Fatalf("recovered wrong instance: %v", err)
	}
	f.saved(t, next, s, "pending", 0)
}

func TestIssueQueryDetach(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	s := f.save(t, b, helperIntent("copy"), 1)
	r := getRouter(t, m, b)
	ctx := t.Context()
	done := queryStart(ctx, r)
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "queryStart", 1)
	// The peer has the request. No other worker has registered.
	joined := make(chan struct{})
	go func() { r.workers.Wait(); close(joined) }()
	select {
	case <-joined:
		t.Fatal("query reached box without registration")
	case <-time.After(30 * time.Millisecond):
	}
	waiter := issue(ctx, r, helperIntent("waiting"), testCommand)
	waitingStart(t, waiter)
	m.detach(r)
	refused(t, "waiter during detach", receive(t, waiter).err)
	receive(t, joined)
	refused(t, "detached query", receive(t, done))
	startEOF(t, c)
	f.saved(t, b, s, "pending", 0)
	if err := r.recoverStart(ctx); !errors.Is(err, errStale) {
		t.Fatalf("query after detach: %v", err)
	}
}

func TestIssueNoBytesSent(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	s := f.save(t, b, helperIntent("copy"), 1)
	s.Outcome = "pending"
	r := getRouter(t, m, b)
	admit(r)
	// A zero-byte socket write failed after the reservation committed.
	cause := &net.OpError{Op: "write", Err: net.ErrClosed}
	got, err := r.finishStart(t.Context(), s, 0, errors.Join(client.ErrNotStarted, cause))
	check(t, err)
	if got.Outcome != "notStarted" {
		t.Fatalf("unsettled failure %+v", got)
	}
	barred(t, r)
	f.saved(t, b, s, "notStarted", 0)
}

func TestIssueRetryDuringPause(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	r := getRouter(t, m, b)
	admit(r)
	ctx := t.Context()
	i := helperIntent("retry")
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	first := issue(ctx, r, i, func(s *start) (client.Command, error) {
		close(entered)
		<-resume
		return testCommand(s)
	})
	receive(t, entered)
	r.pause()
	recovery := queryStart(ctx, r)
	retry := f.queueStart(t, r, i, nil)
	waitingStart(t, retry)
	unblock()
	c := startPeer(t, l, b.Instance)
	startFrame(t, c, "start", 1)
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: 1}))
	want := receive(t, first)
	check(t, want.err)
	check(t, receive(t, recovery))
	if got := receive(t, retry); got != want {
		t.Fatalf("retry %+v, want %+v", got, want)
	}
	barred(t, r)
	m.detach(r)
	startEOF(t, c)
}
