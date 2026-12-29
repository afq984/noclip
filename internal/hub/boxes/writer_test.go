package boxes

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/store"
)

type writeResult struct {
	input
	err error
}

func writeAsync(ctx context.Context, r *router, k child, q request, data []byte) <-chan writeResult {
	ch := make(chan writeResult, 1)
	go func() {
		w, err := r.writeInput(ctx, k, q, data)
		ch <- writeResult{w, err}
	}()
	return ch
}

func attempt(fn func() error) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	return ch
}

func inputFrame(t *testing.T, c net.Conn, op string, k child, id uint64, data []byte) {
	t.Helper()
	var q wire.Request
	check(t, wire.Read(c, &q))
	if q.Op != op || q.Process != k.Process || q.ID != id || !bytes.Equal(q.Data, data) {
		t.Fatalf("got %s %d/%d (%d bytes), want %s %d/%d (%d bytes)", q.Op, q.Process, q.ID, len(q.Data), op, k.Process, id, len(data))
	}
}

func waitWrite(t *testing.T, ch <-chan writeResult) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("unexpected completion with id %d, %v", got.InputID, got.err)
	case <-time.After(30 * time.Millisecond):
	}
}

func wantWrite(t *testing.T, ch <-chan writeResult, id uint64, o client.Outcome) input {
	t.Helper()
	got := receive(t, ch)
	check(t, got.err)
	if got.InputID != id || got.Outcome != o || got.Body != nil {
		t.Fatalf("write %d %s (%d bytes), want %d %s", got.InputID, got.Outcome, len(got.Body), id, o)
	}
	return got.input
}

func TestWriteOrder(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k, z := f.worker(t, b, "a", 1, 7), f.worker(t, b, "b", 2, 8)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	data := []byte("one")
	first := writeAsync(ctx, r, k, message("1"), data)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, data)
	open, err := f.openInputs(ctx, b)
	check(t, err)
	if len(open) != 1 || open[0].child != k || open[0].HubID != 1 || !bytes.Equal(open[0].Body, data) {
		t.Fatal("missing reservation before write")
	}
	retry, err := r.writeInput(ctx, k, message("1"), data)
	check(t, err)
	if !reflect.DeepEqual(retry, open[0]) {
		t.Fatal("lost pending request")
	}
	_, err = r.writeInput(ctx, k, message("1"), []byte("changed"))
	if !errors.Is(err, errStale) {
		t.Fatalf("changed payload: %v", err)
	}
	second := writeAsync(ctx, r, k, message("2"), []byte("two"))
	waitWrite(t, second)
	third := writeAsync(ctx, r, k, message("3"), []byte("three"))
	waitWrite(t, third)
	other := writeAsync(ctx, r, z, message("other"), data)
	d := startPeer(t, l, b.Instance)
	inputFrame(t, d, "write", z, 1, data)
	check(t, wire.Write(d, wire.Reply{Outcome: "unknown", Error: "private"}))
	wantWrite(t, other, 1, client.Unknown)
	f.open(t, b, open[0])
	check(t, f.rename(ctx, b, "after requests")) // The request counter is outside lifecycle comparisons.

	conn, err := f.db.DB.Conn(ctx)
	check(t, err)
	defer conn.Close()
	before := f.db.DB.Stats().WaitCount
	check(t, wire.Write(c, wire.Reply{Outcome: "written", Error: "private"}))
	waitForStore(t, f.db.DB, before)
	waitWrite(t, second)
	check(t, conn.Close())
	s := wantWrite(t, first, 1, client.Written)
	inputFrame(t, c, "write", k, 2, []byte("two"))
	check(t, wire.Write(c, wire.Reply{Error: "refused"}))
	next := wantWrite(t, second, 2, client.NotWritten)
	inputFrame(t, c, "write", k, 3, []byte("three"))
	check(t, wire.Write(c, wire.Reply{Outcome: "notWritten", Error: "input stopped"}))
	last := wantWrite(t, third, 3, client.NotWritten)
	if s.HubID >= next.HubID || next.HubID >= last.HubID {
		t.Fatal("requests out of order")
	}
	f.open(t, b)
	r.pause()
	got, err := r.writeInput(ctx, k, message("1"), data)
	check(t, err)
	if !reflect.DeepEqual(got, s) {
		t.Fatal("wrong settled retry")
	}
	m.detach(r)
	startEOF(t, c)
	startEOF(t, d)
}

func TestWriteLost(t *testing.T) {
	for _, outcome := range []client.Outcome{client.Written, client.NotWritten, client.Unknown, ""} {
		t.Run(string(outcome), func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			k := f.worker(t, b, "a", 1, 7)
			ctx, r := t.Context(), getRouter(t, m, b)
			admit(r)
			body := []byte("once")
			ch := writeAsync(ctx, r, k, message("w"), body)
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, "write", k, 1, body)
			check(t, c.Close())
			d := startPeer(t, l, b.Instance)
			inputFrame(t, d, "query", k, 1, nil)
			check(t, wire.Write(d, wire.Reply{Outcome: string(outcome), Error: "private"}))
			if outcome != "" {
				wantWrite(t, ch, 1, outcome)
			} else {
				got := receive(t, ch)
				if got.err == nil || strings.Contains(got.err.Error(), "private") || got.Outcome != "pending" {
					t.Fatal("refused query settled or leaked")
				}
				barred(t, r)
				f.open(t, b, got.input)
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				refused(t, "cancelled recovery", r.recoverInput(cancelled, got.input))
				bad := got.input
				bad.InputID++
				short, stop := context.WithTimeout(ctx, time.Minute)
				defer stop()
				refused(t, "changed input", r.recoverInput(short, bad))
				if short.Err() != nil {
					t.Fatal("queried a different input ID")
				}
				recovering := attempt(func() error { return r.recoverInput(ctx, got.input) })
				inputFrame(t, d, "query", k, 1, nil)
				check(t, wire.Write(d, wire.Reply{Error: "unknown process"}))
				check(t, receive(t, recovering))
				check(t, r.recoverInput(short, got.input))
				f.retry(t, got.input, client.Unknown)
				barred(t, r)
				var lost bool
				check(t, f.db.DB.QueryRow("SELECT exit_unknown AND input_state='closing' FROM box_processes").Scan(&lost))
				if !lost {
					t.Fatal("missing child left writable")
				}
			}
			f.open(t, b)
			m.detach(r)
			startEOF(t, d)
		})
	}
}

func TestWriteCrash(t *testing.T) {
	const env = "NOCLIP_TEST_WRITE_CUT"
	q, data := message("crash"), []byte("once")
	if cut := os.Getenv(env); cut != "" {
		db, err := store.Open(os.Getenv(env + "_DIR"))
		check(t, err)
		m := lockRoot(t, os.Getenv(env+"_ROOT"))
		check(t, m.Attach(db))
		b, err := (records{db}).load(t.Context(), os.Getenv(env+"_ID"))
		check(t, err)
		d, err := (records{db}).loadDriver(t.Context(), b.ID, "a")
		check(t, err)
		k := child{d.startKey, d.Process}
		r := getRouter(t, m, b)
		admit(r)
		if cut == "initialize" {
			_, err = r.initialize(t.Context(), k)
		} else {
			_, err = r.writeInput(t.Context(), k, q, data)
		}
		t.Fatalf("survived %s: %v", cut, err)
	}
	for _, cut := range []string{"saved", "sent", "initialize"} {
		t.Run(cut, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			var k child
			if cut == "initialize" {
				k = f.claude(t, b, "a", 1)
			} else {
				k = f.worker(t, b, "a", 1, 7)
			}
			m.Close()
			check(t, f.db.Close())
			self, err := os.Executable()
			check(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestWriteCrash$")
			cmd.Env = append(os.Environ(), env+"="+cut, env+"_DIR="+f.dir, env+"_ROOT="+m.runtime, env+"_ID="+b.ID)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			check(t, cmd.Start())
			check(t, l.SetDeadline(time.Now().Add(time.Minute)))
			c, err := l.Accept()
			check(t, err)
			check(t, c.SetDeadline(time.Now().Add(time.Minute)))
			out := client.NotWritten
			if cut == "sent" {
				h := wire.Hello{Version: wire.Version, Instance: b.Instance}
				check(t, wire.Write(c, h))
				check(t, wire.Read(c, &h))
				inputFrame(t, c, "write", k, 1, data)
				out = client.Written
			}
			// The first dial follows the save. Withhold Hello or the write reply.
			check(t, cmd.Process.Kill())
			if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != -1 {
				t.Fatalf("wrong cut: %v", err)
			}
			startEOF(t, c)
			check(t, c.Close())
			f.reopen(t)
			m = lockRoot(t, m.runtime)
			check(t, m.Attach(f.db))
			r := getRouter(t, m, b)
			all, err := f.openInputs(ctx, b)
			check(t, err)
			if len(all) != 1 || all[0].child != k || all[0].Outcome != "pending" {
				t.Fatal("lost input")
			}
			if cut == "initialize" {
				done := initAsync(ctx, r, k)
				ctl := startPeer(t, l, b.Instance)
				inputFrame(t, ctl, "query", k, 1, nil)
				check(t, wire.Write(ctl, wire.Reply{Outcome: "notWritten"}))
				w := wantWrite(t, done, 1, client.NotWritten)
				f.status(t, k, "failed/closing")
				admit(r)
				if again := wantWrite(t, initAsync(ctx, r, k), 1, client.NotWritten); again.HubID != w.HubID {
					t.Fatal("reissued Initialize after a crash")
				}
				m.detach(r)
				startEOF(t, ctl)
				return
			}
			done := attempt(func() error { return r.recoverInput(ctx, all[0]) })
			ctl := startPeer(t, l, b.Instance)
			inputFrame(t, ctl, "query", k, 1, nil)
			check(t, wire.Write(ctl, wire.Reply{Outcome: string(out)}))
			check(t, receive(t, done))
			got := wantWrite(t, writeAsync(ctx, r, k, q, data), 1, out)
			if got.HubID != all[0].HubID {
				t.Fatal("new request")
			}
			f.open(t, b)
			m.detach(r)
			startEOF(t, ctl)
		})
	}
}

func TestWriteDetach(t *testing.T) {
	m, f := manager(t)
	b, _ := f.peer(t, m)
	k := f.worker(t, b, "a", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	w, err := rawInput(k, message("first"), []byte("data"), false)
	check(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	ch := attempt(func() error {
		_, err := r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
			close(entered)
			<-release
			return db.recordInput(ctx, w, false)
		})
		return err
	})
	receive(t, entered)
	queued := writeAsync(ctx, r, k, message("second"), nil)
	waitWrite(t, queued)
	done := attempt(func() error { m.detach(r); return nil })
	receive(t, r.ctx.Done())
	refused(t, "queued after detach", receive(t, queued).err)
	runtimeFDs(t, m.runtime, 3)
	select {
	case <-done:
		t.Fatal("detached before input worker joined")
	default:
	}
	unblock()
	refused(t, "cancelled allocation", receive(t, ch))
	check(t, receive(t, done))
	runtimeFDs(t, m.runtime, 2)
	f.open(t, b)
	_, err = r.writeInput(ctx, k, w.request, w.Body)
	refused(t, "new work after detach", err)
}

func TestWriteQueued(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "a", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	w, err := rawInput(k, message("first"), []byte("once"), false)
	check(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	first := attempt(func() error {
		_, err := r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
			close(entered)
			<-release
			return db.recordInput(ctx, w, false)
		})
		return err
	})
	receive(t, entered)
	retry := writeAsync(ctx, r, k, w.request, w.Body)
	waitWrite(t, retry)
	next := writeAsync(ctx, r, k, message("next"), nil)
	waitWrite(t, next)
	// Even a retry behind a fresh waiter must see the saved request
	// while that waiter is still barred by recovery.
	laterRetry := writeAsync(ctx, r, k, w.request, w.Body)
	waitWrite(t, laterRetry)
	unblock()
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, w.Body)
	check(t, c.Close())
	d := startPeer(t, l, b.Instance)
	inputFrame(t, d, "query", k, 1, nil)
	check(t, wire.Write(d, wire.Reply{Error: "refused"}))
	refused(t, "query", receive(t, first))
	got := receive(t, retry)
	check(t, got.err)
	if got.InputID != 1 || got.Outcome != "pending" {
		t.Fatal("lost queued retry")
	}
	later := receive(t, laterRetry)
	check(t, later.err)
	if !reflect.DeepEqual(later.input, got.input) {
		t.Fatal("lost retry behind a fresh waiter")
	}
	waitWrite(t, next)
	f.open(t, b, got.input)
	recovering := attempt(func() error { return r.recoverInput(ctx, got.input) })
	inputFrame(t, d, "query", k, 1, nil)
	check(t, wire.Write(d, wire.Reply{Outcome: "written"}))
	check(t, receive(t, recovering))
	waitWrite(t, next)
	// A saved operation can also appear while admission is closed.
	saved := f.send(t, k, message("next"), nil, 2)
	admit(r)
	again := receive(t, next)
	check(t, again.err)
	if !reflect.DeepEqual(again.input, saved) {
		t.Fatal("did not recheck after waiting")
	}
	m.detach(r)
	startEOF(t, d)
}

func helperRead(t *testing.T, c net.Conn, k child, stream string, pos int64, reply wire.Reply) {
	t.Helper()
	var q wire.Request
	check(t, wire.Read(c, &q))
	if q.Op != "read" || q.Process != k.Process || q.Stream != stream || q.Consumed != pos || q.Offset != pos {
		t.Fatalf("helper read got %s %d %s %d/%d, want %s %d", q.Op, q.Process, q.Stream, q.Offset, q.Consumed, stream, pos)
	}
	check(t, wire.Write(c, reply))
}

func (f *fixture) helperState(t *testing.T, k child, stdin, forget string, out, stderr int64) {
	t.Helper()
	var match bool
	check(t, f.db.DB.QueryRow(`SELECT input_state=? AND forget_state=? AND stdout_consumed=? AND stderr_consumed=?
		AND (forget_state='kept' OR (exit_code IS 9 AND stdout_eof AND stderr_eof))
		FROM box_processes WHERE box=? AND instance=? AND process=?`, stdin, forget, out, stderr, k.Box, k.Instance, k.Process).Scan(&match))
	if !match {
		t.Fatalf("expected %s %s at %d/%d", stdin, forget, out, stderr)
	}
}

func helperStatus(t *testing.T, l *net.UnixListener, k child, status wire.Process) net.Conn {
	t.Helper()
	c := startPeer(t, l, k.Instance)
	inputFrame(t, c, "list", child{}, 0, nil)
	status.Number = k.Process
	check(t, wire.Write(c, wire.Reply{Processes: []wire.Process{status}}))
	return c
}

func TestHelperCleanup(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	a, k := f.worker(t, b, "a", 1, 4), f.worker(t, b, "", 2, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	restart := func() {
		m.Close()
		f.reopen(t)
		m = lockRoot(t, m.runtime)
		check(t, m.Attach(f.db))
		r = getRouter(t, m, b)
	}
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	for _, bad := range []child{a, {a.startKey, k.Process}, {k.startKey, a.Process}} {
		refused(t, "agent or mismatched helper", r.cleanHelper(short, bad, nil))
	}
	if short.Err() != nil {
		t.Fatal("invalid helper reached socket")
	}
	clean := func() <-chan error { return attempt(func() error { return r.cleanHelper(ctx, k, nil) }) }
	q := request{Source: "device", Key: "helper", Kind: "login"}
	w := f.send(t, k, q, nil, 1)
	call, stop := context.WithCancel(ctx)
	ch := attempt(func() error { return r.cleanHelper(call, k, nil) })
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	f.helperState(t, k, "closing", "kept", 0, 0)
	stop()
	refused(t, "cancelled close", receive(t, ch))
	restart()
	startEOF(t, c)
	f.open(t, b, w)
	ch = clean()
	c = startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	inputFrame(t, c, "query", k, 1, nil)
	check(t, wire.Write(c, wire.Reply{Outcome: "notWritten"}))
	secret := []byte("private-output-sentinel")
	helperRead(t, c, k, "stdout", 0, wire.Reply{Data: secret})
	helperRead(t, c, k, "stderr", 0, wire.Reply{Data: []byte("err")})
	n := int64(len(secret))
	helperRead(t, c, k, "stdout", n, wire.Reply{EOF: true})
	f.helperState(t, k, "closed", "kept", n, 3)
	helperRead(t, c, k, "stderr", 3, wire.Reply{Error: string(secret)})
	if err := receive(t, ch); err == nil || strings.Contains(err.Error(), string(secret)) {
		t.Fatal("read error ignored or leaked")
	}
	f.retry(t, w, client.NotWritten)
	restart()
	startEOF(t, c)
	ch = clean()
	c = startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	helperRead(t, c, k, "stdout", n, wire.Reply{EOF: true})
	helperRead(t, c, k, "stderr", 3, wire.Reply{EOF: true})
	exit := 9
	watch := helperStatus(t, l, k, wire.Process{Exit: &exit})
	inputFrame(t, c, "forget", k, 0, nil)
	f.helperState(t, k, "closed", "pending", n, 3)
	check(t, c.Close())
	refused(t, "lost forget", receive(t, ch))
	restart()
	startEOF(t, watch)
	ch = clean()
	c = startPeer(t, l, b.Instance)
	inputFrame(t, c, "forget", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "unknown process"}))
	check(t, receive(t, ch))
	repeat, end := context.WithTimeout(ctx, time.Minute)
	defer end()
	check(t, r.cleanHelper(repeat, k, nil))
	f.helperState(t, k, "closed", "forgotten", n, 3)
	m.detach(r)
	startEOF(t, c)
	noSecret(t, f, secret)
}

func noSecret(t *testing.T, f *fixture, secret []byte) {
	t.Helper()
	files, err := os.ReadDir(f.dir)
	check(t, err)
	for _, file := range files {
		if !file.IsDir() {
			data, err := os.ReadFile(f.dir + "/" + file.Name())
			check(t, err)
			if bytes.Contains(data, secret) {
				t.Fatal("helper data in store")
			}
		}
	}
}

func TestHelperBlocked(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	q := request{Source: "device", Key: "helper", Kind: "login"}
	secret := []byte("login-input-sentinel")
	ch := writeAsync(ctx, r, k, q, secret)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, secret)
	open, err := f.openInputs(ctx, b)
	check(t, err)
	if len(open) != 1 || open[0].Body != nil || open[0].digest != nil {
		t.Fatal("login entered records")
	}
	clean := attempt(func() error { return r.cleanHelper(ctx, k, nil) })
	d := startPeer(t, l, b.Instance)
	inputFrame(t, d, "close", k, 0, nil)
	check(t, wire.Write(d, wire.Reply{}))
	check(t, wire.Write(c, wire.Reply{Outcome: "unknown", Error: string(secret)}))
	wantWrite(t, ch, 1, client.Unknown)
	helperRead(t, d, k, "stdout", 0, wire.Reply{EOF: true})
	helperRead(t, d, k, "stderr", 0, wire.Reply{EOF: true})
	exit := 9
	watch := helperStatus(t, l, k, wire.Process{Exit: &exit})
	inputFrame(t, d, "forget", k, 0, nil)
	check(t, wire.Write(d, wire.Reply{}))
	check(t, receive(t, clean))
	_, done, err := r.begin(ctx, true)
	check(t, err)
	done()
	f.helperState(t, k, "closed", "forgotten", 0, 0)
	noSecret(t, f, secret)
	m.detach(r)
	for _, conn := range []net.Conn{c, d, watch} {
		startEOF(t, conn)
	}
}

func TestWriteCommit(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "a", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	q := message("commit")
	f.exec(t, `CREATE TABLE pending_check (bad TEXT REFERENCES boxes(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER interrupt AFTER INSERT ON box_inputs BEGIN INSERT INTO pending_check VALUES('missing'); END`)
	got, err := r.writeInput(ctx, k, q, nil)
	if !errors.Is(err, errInputCommit) || got.InputID != 0 {
		t.Fatalf("uncertain commit: %v", err)
	}
	barred(t, r)
	f.open(t, b)
	f.exec(t, "DROP TRIGGER interrupt")
	admit(r)
	f.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE ON box_inputs BEGIN SELECT RAISE(IGNORE); END`)
	ch := writeAsync(ctx, r, k, q, nil)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, nil)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	pending := receive(t, ch)
	if pending.err == nil || pending.Outcome != "pending" {
		t.Fatal("acknowledged without settlement")
	}
	barred(t, r)
	f.open(t, b, pending.input)
	f.exec(t, "DROP TRIGGER interrupt")
	f.exec(t, "UPDATE boxes SET runtime_dir='/other'")
	short, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	refused(t, "moved runtime", r.recoverInput(short, pending.input))
	if short.Err() != nil {
		t.Fatal("queried after runtime move")
	}
	f.exec(t, "UPDATE boxes SET runtime_dir=?", m.runtime)
	for _, edit := range []func(*input){
		func(w *input) { w.Job = "different" },
		func(w *input) { w.ID++ },
		func(w *input) { w.Key = "other" },
		func(w *input) { w.Instance = "old" },
		func(w *input) { w.HubID++ },
	} {
		bad := pending.input
		edit(&bad)
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		refused(t, "stale recovery", r.recoverInput(short, bad))
		if short.Err() != nil {
			t.Fatal("stale recovery reached socket")
		}
		cancel()
	}
	done := attempt(func() error { return r.recoverInput(ctx, pending.input) })
	d := startPeer(t, l, b.Instance)
	inputFrame(t, d, "query", k, 1, nil)
	check(t, wire.Write(d, wire.Reply{Outcome: "written", Error: "unknown process"}))
	check(t, receive(t, done))
	f.retry(t, pending.input, client.Written)
	var open bool
	check(t, f.db.DB.QueryRow("SELECT input_state='open' AND NOT exit_unknown FROM box_processes").Scan(&open))
	if !open {
		t.Fatal("diagnostic overrode outcome")
	}
	m.detach(r)
	startEOF(t, c)
	startEOF(t, d)
}

func TestHelperAbandoned(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	clean := func() <-chan error { return attempt(func() error { return r.cleanHelper(ctx, k, nil) }) }
	ch := clean()
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "unknown process"}))
	refused(t, "missing child before forget", receive(t, ch))
	barred(t, r)
	f.helperState(t, k, "closing", "kept", 0, 0)
	for _, stream := range []string{"stdout", "stderr"} {
		ch = clean()
		inputFrame(t, c, "close", k, 0, nil)
		check(t, wire.Write(c, wire.Reply{}))
		helperRead(t, c, k, "stdout", 0, wire.Reply{EOF: stream != "stdout"})
		helperRead(t, c, k, "stderr", 0, wire.Reply{EOF: stream != "stderr"})
		if err := receive(t, ch); !errors.Is(err, errHelperWaiting) {
			t.Fatalf("waiting for %s: %v", stream, err)
		}
		f.helperState(t, k, "closed", "kept", 0, 0)
	}
	drain := func() <-chan error {
		ch := clean()
		inputFrame(t, c, "close", k, 0, nil)
		check(t, wire.Write(c, wire.Reply{}))
		helperRead(t, c, k, "stdout", 0, wire.Reply{EOF: true})
		helperRead(t, c, k, "stderr", 0, wire.Reply{EOF: true})
		return ch
	}
	ch = drain()
	watch := helperStatus(t, l, k, wire.Process{})
	if err := receive(t, ch); !errors.Is(err, errHelperWaiting) {
		t.Fatalf("running helper: %v", err)
	}
	f.helperState(t, k, "closed", "kept", 0, 0)
	ch = drain()
	inputFrame(t, watch, "list", child{}, 0, nil)
	exit := 9
	check(t, wire.Write(watch, wire.Reply{Processes: []wire.Process{{Number: k.Process, Exit: &exit}}}))
	inputFrame(t, c, "forget", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "refused"}))
	refused(t, "forget refused", receive(t, ch))
	f.helperState(t, k, "closed", "pending", 0, 0)
	ch = clean()
	inputFrame(t, c, "forget", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	check(t, receive(t, ch))
	f.helperState(t, k, "closed", "forgotten", 0, 0)
	m.detach(r)
	startEOF(t, c)
	startEOF(t, watch)
}

func TestWriteLine(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.claude(t, b, "a", 1)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	q := request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}
	w := input{child: k, request: q}
	ch := make(chan writeResult, 1)
	go func() {
		s, err := r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
			return db.saveLine(ctx, k, q, nil, func() (inputLine, error) { return encoded(firstLine) })
		})
		ch <- writeResult{s, err}
	}()
	c := startPeer(t, l, b.Instance)
	line, _ := encoded(firstLine)
	inputFrame(t, c, "write", k, 1, line.Body)
	f.control(t, k, "control_ok", firstLine)
	f.status(t, k, "waiting/open")
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, ch, 1, client.Written)
	f.status(t, k, "ready/open")
	held := f.hold(t, k, "held", secondLine)
	want := input{child: k, request: held.request, digest: promptDigest(blocks())}
	noSave := func(context.Context, records) (input, bool, error) {
		t.Fatal("allocated again for a saved key")
		return input{}, false, nil
	}
	s, err := r.issueInput(ctx, want, nil, noSave)
	check(t, err)
	if !reflect.DeepEqual(s, held) {
		t.Fatal("retry promoted hold")
	}
	go func() {
		s, err := r.issueInput(ctx, held, nil, func(ctx context.Context, db records) (input, bool, error) { return db.dispatchHeld(ctx, held) })
		ch <- writeResult{s, err}
	}()
	inputFrame(t, c, "write", k, 2, held.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	got := wantWrite(t, ch, 2, client.Written)
	retry, err := r.issueInput(ctx, want, nil, noSave)
	check(t, err)
	if !reflect.DeepEqual(got, retry) || retry.HubID != held.HubID {
		t.Fatal("retry lost dispatched line")
	}
	m.detach(r)
	startEOF(t, c)
}

func TestWriteQueryDetach(t *testing.T) {
	for _, op := range []string{"query", "close"} {
		t.Run(op, func(t *testing.T) {
			m, f := manager(t)
			b, l := f.peer(t, m)
			k := f.worker(t, b, "", 1, 7)
			r := getRouter(t, m, b)
			ctx := t.Context()
			w := f.send(t, k, request{Source: "device", Key: "cleanup", Kind: "login"}, nil, 1)
			id := uint64(1)
			run := func() error { return r.recoverInput(ctx, w) }
			if op == "close" {
				id = 0
				run = func() error { return r.cleanHelper(ctx, k, nil) }
			}
			done := attempt(run)
			c := startPeer(t, l, b.Instance)
			inputFrame(t, c, op, k, id, nil)
			joined := attempt(func() error { r.workers.Wait(); return nil })
			select {
			case <-joined:
				t.Fatal("unregistered box call")
			case <-time.After(30 * time.Millisecond):
			}
			runtimeFDs(t, m.runtime, 4)
			m.detach(r)
			refused(t, "detached call", receive(t, done))
			check(t, receive(t, joined))
			startEOF(t, c)
			f.open(t, b, w)
			refused(t, "registration after detach", run())
			r.mu.Lock()
			defer r.mu.Unlock()
			if len(r.writers) != 0 {
				t.Fatal("retained input slot")
			}
		})
	}
}

// Observe the actual enqueue before submitting the next request.
func queueWrite(t *testing.T, ctx context.Context, r *router, k child, key string, depth int) <-chan writeResult {
	t.Helper()
	ch := writeAsync(ctx, r, k, message(key), []byte(key))
	until := time.Now().Add(time.Minute)
	for {
		r.mu.Lock()
		s := r.writers[k.Process]
		queued := s != nil && len(s.tickets) == depth && s.tickets[depth-1].Key == key
		r.mu.Unlock()
		if queued {
			return ch
		}
		if time.Now().After(until) {
			t.Fatalf("%q never took ticket %d", key, depth)
		}
		select {
		case got := <-ch:
			t.Fatalf("%q completed before its turn: %v", key, got.err)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestWriteOrderAcrossPause(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "a", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	admit(r)
	first := writeAsync(ctx, r, k, message("a"), []byte("a"))
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, []byte("a"))

	// Queue several distinct requests in a known order behind the lost write.
	var queued []<-chan writeResult
	keys := []string{"b", "cc", "ddd", "eeee", "fffff", "gggggg"}
	for i, key := range keys {
		queued = append(queued, queueWrite(t, ctx, r, k, key, i+2))
	}
	check(t, c.Close())
	ctl := startPeer(t, l, b.Instance)
	inputFrame(t, ctl, "query", k, 1, nil)
	check(t, wire.Write(ctl, wire.Reply{Error: "refused"}))
	lost := receive(t, first)
	refused(t, "lost write", lost.err)
	barred(t, r)
	done := attempt(func() error { return r.recoverInput(ctx, lost.input) })
	inputFrame(t, ctl, "query", k, 1, nil)
	check(t, wire.Write(ctl, wire.Reply{Outcome: "written"}))
	check(t, receive(t, done))
	waitWrite(t, queued[0])
	admit(r)
	c = startPeer(t, l, b.Instance)
	for i, key := range keys {
		id := uint64(i + 2)
		inputFrame(t, c, "write", k, id, []byte(key))
		check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
		if w := wantWrite(t, queued[i], id, client.Written); w.Key != key || w.HubID != id {
			t.Fatalf("request %q got hub ID %d, want %q at %d", w.Key, w.HubID, key, id)
		}
	}
	m.detach(r)
	startEOF(t, c)
	startEOF(t, ctl)
}

func TestWriteTicketCancellation(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "a", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	// Start with admission closed. Remove a middle ticket and the head.
	headCtx, cancelHead := context.WithCancel(ctx)
	defer cancelHead()
	middleCtx, cancelMiddle := context.WithCancel(ctx)
	defer cancelMiddle()
	head := queueWrite(t, headCtx, r, k, "head", 1)
	first := queueWrite(t, ctx, r, k, "first", 2)
	middle := queueWrite(t, middleCtx, r, k, "middle", 3)
	second := queueWrite(t, ctx, r, k, "second", 4)
	cancelMiddle()
	if err := receive(t, middle).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("middle: %v", err)
	}
	cancelHead()
	if err := receive(t, head).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("head: %v", err)
	}
	waitWrite(t, first)
	admit(r)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "write", k, 1, []byte("first"))
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, first, 1, client.Written)
	inputFrame(t, c, "write", k, 2, []byte("second"))
	check(t, wire.Write(c, wire.Reply{Outcome: "written"}))
	wantWrite(t, second, 2, client.Written)
	m.detach(r)
	startEOF(t, c)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.writers) != 0 {
		t.Fatal("leaked tickets")
	}
}

func TestHelperExitUnknown(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "", 1, 7)
	ctx, r := t.Context(), getRouter(t, m, b)
	clean := func() <-chan error { return attempt(func() error { return r.cleanHelper(ctx, k, nil) }) }
	ch := clean()
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	helperRead(t, c, k, "stdout", 0, wire.Reply{EOF: true})
	helperRead(t, c, k, "stderr", 0, wire.Reply{EOF: true})
	watch := helperStatus(t, l, k, wire.Process{ExitUnknown: true})
	select {
	case err := <-ch:
		t.Fatalf("cleanup returned before forget: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	inputFrame(t, c, "forget", k, 0, nil)
	assertUnknown := func(state string) {
		t.Helper()
		var ok bool
		check(t, f.db.DB.QueryRow(`SELECT exit_unknown=1 AND exit_code IS NULL AND input_state='closed'
			AND stdout_eof AND stderr_eof AND forget_state=? FROM box_processes
			WHERE box=? AND instance=? AND process=?`, state, k.Box, k.Instance, k.Process).Scan(&ok))
		if !ok {
			t.Fatalf("missing unknown exit at %s", state)
		}
	}
	assertUnknown("pending")
	check(t, c.Close())
	refused(t, "lost forget", receive(t, ch))
	m.Close()
	startEOF(t, watch)
	f.reopen(t)
	assertUnknown("pending")
	m = lockRoot(t, m.runtime)
	check(t, m.Attach(f.db))
	r = getRouter(t, m, b)
	ch = clean()
	c = startPeer(t, l, b.Instance)
	inputFrame(t, c, "forget", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "unknown process"}))
	check(t, receive(t, ch))
	assertUnknown("forgotten")
	m.detach(r)
	startEOF(t, c)
}

func TestHelperOneCleanup(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	k := f.worker(t, b, "", 1, 7)
	r := getRouter(t, m, b)
	clean := func() error { return r.cleanHelper(t.Context(), k, nil) }
	first := attempt(clean)
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	r.mu.Lock()
	turn := r.readers[k.Process]
	r.mu.Unlock()
	if turn == nil {
		t.Fatal("cleanup didn't take the reader turn")
	}
	second := attempt(clean)
	select {
	case turn <- struct{}{}:
	case <-time.After(time.Minute):
		t.Fatal("second cleanup didn't wait")
	}
	check(t, wire.Write(c, wire.Reply{}))
	helperRead(t, c, k, "stdout", 0, wire.Reply{EOF: true})
	helperRead(t, c, k, "stderr", 0, wire.Reply{EOF: true})
	helperStatus(t, l, k, wire.Process{Exit: new(9)})
	inputFrame(t, c, "forget", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	check(t, receive(t, first))
	check(t, receive(t, second))
	f.helperState(t, k, "closed", "forgotten", 0, 0)
	m.detach(r)
	startEOF(t, c)
}
