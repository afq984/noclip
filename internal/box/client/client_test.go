package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

func socketPath(t *testing.T, name string) string {
	t.Helper()
	// Socket paths must stay short, so avoid the test's temporary folder.
	dir, err := os.MkdirTemp("/tmp", "box-client-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

// launch runs a real noclip-box with a listener at path on fd 3, the way
// cmd/noclip-box's tests do.
func launch(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	os.Remove(path)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	defer l.Close()
	f, err := l.File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	bin := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_BOX_BIN"))
	cmd := exec.Command(bin, "--state", t.TempDir(), "--journal-bytes", "4194304")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{f}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
	})
	return cmd
}

func boxPath(t *testing.T) string {
	path := socketPath(t, "box.sock")
	launch(t, path)
	return path
}

func open(t *testing.T, path, instance string) *Box {
	b := New(path, instance)
	t.Cleanup(func() { b.Close() })
	return b
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// relay forwards connections to the box at target and logs what passes. Set
// its hooks before listen.
type relay struct {
	path, target string
	// hello runs before the box's Hello reaches the client on connection n,
	// counted from 1, and greeted after the client's Hello arrives. Either
	// may block.
	hello, greeted func(n int)
	// cut runs before a request is forwarded (reply false) and before its
	// reply is (reply true). It may block; true drops the connection there.
	cut func(q wire.Request, reply bool) bool
	// replace, if it returns a reply, sends that instead of the box's.
	replace func(q wire.Request) *wire.Reply

	mu       sync.Mutex
	conns    int
	hellos   []wire.Hello // the client's
	requests []request    // every request the client sent
	answers  []request    // every reply the box sent, with its request
	drops    map[point]int
	holds    map[point]*held
	greeting *held // holds the box's Hello on the next connection
}

// holdHello makes the relay keep the box's Hello from the next connection
// until release.
func (r *relay) holdHello() (arrived <-chan struct{}, release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := &held{make(chan struct{}), make(chan struct{})}
	r.greeting = h
	return h.arrived, sync.OnceFunc(func() { close(h.release) })
}

type request struct {
	conn int
	wire.Request
	Reply wire.Reply
}

// point is where the relay can stop: before a request with this operation
// and ID is forwarded, or before its reply is.
type point struct {
	op    string
	id    uint64
	reply bool
}

type held struct{ arrived, release chan struct{} }

// drop makes the relay drop the connection at the next n matching points.
func (r *relay) drop(op string, id uint64, reply bool, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drops == nil {
		r.drops = map[point]int{}
	}
	r.drops[point{op, id, reply}] += n
}

// hold makes the relay wait at the next matching point until release.
func (r *relay) hold(op string, id uint64, reply bool) (arrived <-chan struct{}, release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.holds == nil {
		r.holds = map[point]*held{}
	}
	h := &held{make(chan struct{}), make(chan struct{})}
	r.holds[point{op, id, reply}] = h
	return h.arrived, sync.OnceFunc(func() { close(h.release) })
}

func (r *relay) stop(q wire.Request, reply bool) bool {
	at := point{q.Op, q.ID, reply}
	r.mu.Lock()
	h, n := r.holds[at], r.drops[at]
	delete(r.holds, at)
	if n > 0 {
		r.drops[at]--
	}
	r.mu.Unlock()
	if h != nil {
		close(h.arrived)
		<-h.release
	}
	return n > 0 || r.cut != nil && r.cut(q, reply)
}

// answer waits for the box's reply to op with id.
func (r *relay) answer(t *testing.T, ctx context.Context, op string, id uint64) wire.Reply {
	t.Helper()
	var got []request
	waitFor(t, ctx, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		got = nil
		for _, a := range r.answers {
			if a.Op == op && a.ID == id {
				got = append(got, a)
			}
		}
		return len(got) > 0
	})
	return got[len(got)-1].Reply
}

// recv receives from ch, failing when ctx ends first.
func recv[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal("waiting for an event:", ctx.Err())
		panic("unreachable")
	}
}

// waitFor polls ready until it holds, failing when ctx ends.
func waitFor(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	for !ready() {
		if err := pause(ctx, time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *relay) listen(t *testing.T) *relay {
	t.Helper()
	r.path = socketPath(t, "relay.sock")
	l, err := net.Listen("unix", r.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			r.mu.Lock()
			r.conns++
			n := r.conns
			r.mu.Unlock()
			go r.forward(c, n)
		}
	}()
	return r
}

func (r *relay) log() []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]request(nil), r.requests...)
}

func (r *relay) count(match func(request) bool) int {
	n := 0
	for _, q := range r.log() {
		if match(q) {
			n++
		}
	}
	return n
}

func is(op string, process int, id uint64) func(request) bool {
	return func(q request) bool { return q.Op == op && q.Process == process && q.ID == id }
}

func frame(r io.Reader) ([]byte, error) {
	b := make([]byte, 4)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	b = append(b, make([]byte, binary.BigEndian.Uint32(b))...)
	_, err := io.ReadFull(r, b[4:])
	return b, err
}

func (r *relay) forward(c net.Conn, n int) {
	defer c.Close()
	box, err := net.Dial("unix", r.target)
	if err != nil {
		return
	}
	defer box.Close()
	f, err := frame(box)
	if err != nil {
		return
	}
	if r.hello != nil {
		r.hello(n)
	}
	r.mu.Lock()
	h := r.greeting
	r.greeting = nil
	r.mu.Unlock()
	if h != nil {
		close(h.arrived)
		<-h.release
	}
	var hello wire.Hello
	if _, err := c.Write(f); err != nil {
		return
	}
	if f, err = frame(c); err != nil || json.Unmarshal(f[4:], &hello) != nil {
		return
	}
	r.mu.Lock()
	r.hellos = append(r.hellos, hello)
	r.mu.Unlock()
	if r.greeted != nil {
		r.greeted(n)
	}
	if _, err := box.Write(f); err != nil {
		return
	}
	for {
		var q wire.Request
		if f, err = frame(c); err != nil || json.Unmarshal(f[4:], &q) != nil {
			return
		}
		r.mu.Lock()
		r.requests = append(r.requests, request{conn: n, Request: q})
		r.mu.Unlock()
		if r.stop(q, false) {
			return
		}
		if _, err := box.Write(f); err != nil {
			return
		}
		if f, err = frame(box); err != nil {
			return
		}
		var a wire.Reply
		json.Unmarshal(f[4:], &a)
		r.mu.Lock()
		r.answers = append(r.answers, request{n, q, a})
		r.mu.Unlock()
		if r.stop(q, true) {
			return
		}
		if reply := (*wire.Reply)(nil); r.replace != nil {
			if reply = r.replace(q); reply != nil {
				var b bytes.Buffer
				wire.Write(&b, reply)
				f = b.Bytes()
			}
		}
		if _, err := c.Write(f); err != nil {
			return
		}
	}
}

// fake greets with hello, answers each request with reply, and counts them.
func fake(t *testing.T, hello wire.Hello, reply func(wire.Request) wire.Reply) (string, *atomic.Int32) {
	t.Helper()
	path := socketPath(t, "fake.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var got atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if wire.Write(c, hello) != nil || wire.Read(c, new(wire.Hello)) != nil {
					return
				}
				for {
					var q wire.Request
					if wire.Read(c, &q) != nil {
						return
					}
					got.Add(1)
					if wire.Write(c, reply(q)) != nil {
						return
					}
				}
			}()
		}
	}()
	return path, &got
}

// startIDs increase across all tests, and so within every box instance.
var startIDs atomic.Uint64

func start(t *testing.T, ctx context.Context, b *Box, args ...string) int {
	t.Helper()
	p, err := b.Start(ctx, startIDs.Add(1), Command{Args: args}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// readAll reads a stream from offset to EOF, confirming consumed each time.
func readAll(t *testing.T, ctx context.Context, b *Box, p int, stream string, offset, consumed int64) []byte {
	t.Helper()
	var got []byte
	for {
		o, err := b.Read(ctx, p, stream, offset+int64(len(got)), consumed)
		if err != nil {
			t.Fatal(err)
		}
		if o.EOF {
			return got
		}
		if len(o.Data) == 0 {
			time.Sleep(time.Millisecond)
		}
		got = append(got, o.Data...)
	}
}

// readSome waits for at least one byte of stdout.
func readSome(t *testing.T, ctx context.Context, b *Box, p int) []byte {
	t.Helper()
	for {
		o, err := b.Read(ctx, p, "stdout", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Data) > 0 {
			return o.Data
		}
		time.Sleep(time.Millisecond)
	}
}

// until watches the box until ready accepts a snapshot.
func until(t *testing.T, ctx context.Context, b *Box, ready func(Snapshot) bool) Snapshot {
	t.Helper()
	var since uint64
	for {
		s, err := b.Watch(ctx, since, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if ready(s) {
			return s
		}
		since = s.Counter
	}
}

func process(s Snapshot, n int) *wire.Process {
	for i := range s.Processes {
		if s.Processes[i].Number == n {
			return &s.Processes[i]
		}
	}
	return nil
}

func exited(n int) func(Snapshot) bool {
	return func(s Snapshot) bool {
		p := process(s, n)
		return p != nil && p.Exit != nil && p.Stdout.EOF && p.Stderr.EOF
	}
}

func refusal(err error, message string) bool {
	r, ok := errors.AsType[*ReplyError](err)
	return ok && r.Message == message
}

func TestReplayFromConsumed(t *testing.T) {
	ctx := testContext(t)
	path := boxPath(t)
	data := make([]byte, 300000)
	for i := range data {
		data[i] = byte(i*7 + i>>9)
	}
	file := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	var confirming atomic.Bool
	r := (&relay{target: path, cut: func(q wire.Request, reply bool) bool {
		// Lose the second read's reply and the confirming one.
		return reply && q.Op == "read" && (reads.Add(1) == 2 || confirming.Load())
	}}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat", file)
	until(t, ctx, b, exited(p))

	// A lost read reply changes nothing: the caller reads the same offset again.
	var got []byte
	retried := false
	for len(got) < 100000 {
		o, err := b.Read(ctx, p, "stdout", int64(len(got)), 0)
		if err != nil && !retried {
			retried = true
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, o.Data...)
	}
	if !retried || !bytes.Equal(got, data[:len(got)]) {
		t.Fatalf("read %d bytes, retried %v", len(got), retried)
	}
	// The caller records 100000 bytes as consumed and confirms them. That
	// reply is lost too, and then the caller restarts.
	confirming.Store(true)
	if _, err := b.Read(ctx, p, "stdout", int64(len(got)), 100000); err == nil {
		t.Fatal("the confirming reply arrived")
	}
	instance := b.Instance()
	b.Close()
	b = open(t, path, instance)
	_, err := b.Read(ctx, p, "stdout", 99999, 0)
	if gap, ok := errors.AsType[*GapError](err); !ok || gap.Offset != 99999 || gap.First != 100000 || gap.Reason != "" {
		t.Fatalf("read before the confirmed offset: %v", err)
	}
	if rest := readAll(t, ctx, b, p, "stdout", 100000, 100000); !bytes.Equal(rest, data[100000:]) {
		t.Fatalf("replayed %d bytes, want %d", len(rest), len(data)-100000)
	}
	if rest := readAll(t, ctx, b, p, "stderr", 0, 0); len(rest) != 0 {
		t.Fatalf("stderr %q", rest)
	}
}

func TestGap(t *testing.T) {
	ctx := testContext(t)
	b := open(t, boxPath(t), "")
	p := start(t, ctx, b, "/bin/echo", "0123456789")
	until(t, ctx, b, exited(p))
	if _, err := b.Read(ctx, p, "stdout", 6, 6); err != nil {
		t.Fatal(err)
	}
	_, err := b.Read(ctx, p, "stdout", 4, 0)
	gap, ok := errors.AsType[*GapError](err)
	if !ok || gap.Offset != 4 || gap.First != 6 || gap.Reason != "" {
		t.Fatalf("read before the retained range: %v", err)
	}
	if got := readAll(t, ctx, b, p, "stdout", gap.First, gap.First); string(got) != "6789\n" {
		t.Fatalf("got %q", got)
	}
}

func TestLostWriteReply(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t), cut: func(q wire.Request, reply bool) bool {
		// Lose every reply to ID 1, and the request for ID 2.
		return q.Op == "write" && (q.ID == 1 && reply || q.ID == 2 && !reply)
	}}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")
	// The box wrote ID 1 and the reply was lost: the query says written.
	if o, err := b.Write(ctx, p, 1, []byte("once")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	// The request for ID 2 never reached the box: the query reserves the ID.
	if o, err := b.Write(ctx, p, 2, []byte("lost")); o != NotWritten || err != nil {
		t.Fatal(o, err)
	}
	if o, err := b.Write(ctx, p, 3, []byte("!")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if err := b.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "once!" {
		t.Fatalf("got %q", got)
	}
	for id, want := range []int{0, 1, 1, 0} {
		if n := r.count(is("write", p, uint64(id))); id > 0 && n != 1 {
			t.Errorf("%d writes under ID %d", n, id)
		}
		if n := r.count(is("query", p, uint64(id))); n != want {
			t.Errorf("%d queries for ID %d, want %d", n, id, want)
		}
	}

	// CloseInput interrupts a partial write whose reply is then lost.
	slow := start(t, ctx, b, "/bin/sh", "-c", "head -c 1; exec sleep 30")
	done := make(chan error, 1)
	go func() {
		o, err := b.Write(ctx, slow, 1, bytes.Repeat([]byte("x"), 200002))
		if _, ok := errors.AsType[*ReplyError](err); o != Unknown || !ok {
			done <- fmt.Errorf("outcome %q, error %v", o, err)
		}
		done <- nil
	}()
	readSome(t, ctx, b, slow)
	if err := b.CloseInput(ctx, slow); err != nil {
		t.Fatal(err)
	}
	if err := recv(t, ctx, done); err != nil {
		t.Fatal(err)
	}
	if w, q := r.count(is("write", slow, 1)), r.count(is("query", slow, 1)); w != 1 || q != 1 {
		t.Fatalf("%d writes and %d queries", w, q)
	}
	if err := b.Signal(ctx, slow, syscall.SIGKILL, true); err != nil {
		t.Fatal(err)
	}
}

func TestWriteRecoveryKeepsOrder(t *testing.T) {
	ctx := testContext(t)
	queried, release := make(chan struct{}), make(chan struct{})
	short, giveUp := context.WithCancel(ctx)
	defer giveUp()
	var held, dropped atomic.Bool
	r := (&relay{target: boxPath(t), cut: func(q wire.Request, reply bool) bool {
		switch {
		case reply:
		case q.Op == "write" && (q.ID == 1 || q.ID == 3):
			return true // never delivered
		case q.Op == "query" && q.ID == 1 && held.CompareAndSwap(false, true):
			close(queried)
			<-release
		case q.Op == "query" && q.ID == 3 && dropped.CompareAndSwap(false, true):
			giveUp()
			return true
		}
		return false
	}}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")

	// Write 2 waits while write 1 is recovered, so the query for 1 reaches
	// the box first and reserves it.
	type result struct {
		o   Outcome
		err error
	}
	first, second := make(chan result, 1), make(chan result, 1)
	go func() { o, err := b.Write(ctx, p, 1, []byte("lost")); first <- result{o, err} }()
	recv(t, ctx, queried)
	go func() { o, err := b.Write(ctx, p, 2, []byte("next")); second <- result{o, err} }()
	time.Sleep(100 * time.Millisecond)
	if n := r.count(is("write", p, 2)); n != 0 {
		t.Fatal("write 2 overtook the recovery of write 1")
	}
	close(release)
	if got := recv(t, ctx, first); got.o != NotWritten || got.err != nil {
		t.Fatal(got)
	}
	if got := recv(t, ctx, second); got.o != Written || got.err != nil {
		t.Fatal(got)
	}

	// A recovery that fails leaves the ID unresolved until a query settles it.
	if o, err := b.Write(short, p, 3, []byte("lost")); o != "" || err == nil || errors.Is(err, ErrUnresolved) {
		t.Fatal(o, err)
	}
	if _, err := b.Write(ctx, p, 4, []byte("!")); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if _, err := b.Query(ctx, p, 4); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if o, err := b.Query(ctx, p, 3); o != NotWritten || err != nil {
		t.Fatal(o, err)
	}
	if o, err := b.Write(ctx, p, 4, []byte("!")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if err := b.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "next!" {
		t.Fatalf("got %q", got)
	}
	if n := r.count(is("query", p, 4)); n != 0 {
		t.Fatalf("%d queries reached the box for ID 4", n)
	}
}

func TestNotWrittenForUnknownID(t *testing.T) {
	ctx := testContext(t)
	b := open(t, boxPath(t), "")
	p := start(t, ctx, b, "/bin/cat")
	for range 2 {
		if o, err := b.Query(ctx, p, 5); o != NotWritten || err != nil {
			t.Fatal(o, err)
		}
	}
	// The query reserved ID 5, so a late write under it can't land.
	if o, err := b.Write(ctx, p, 5, []byte("late")); o != "" || !refusal(err, "input ID reused") {
		t.Fatal(o, err)
	}
	if o, err := b.Write(ctx, p, 6, []byte("ok")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if err := b.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "ok" {
		t.Fatalf("got %q", got)
	}
	if o, err := b.Query(ctx, p, 6); o != Written || err != nil {
		t.Fatal(o, err)
	}
}

func TestUnusableWriteReply(t *testing.T) {
	ctx := testContext(t)
	var spoiled atomic.Bool
	r := (&relay{target: boxPath(t), replace: func(q wire.Request) *wire.Reply {
		switch {
		case q.Op == "write" && q.ID == 1:
			return &wire.Reply{}
		case q.Op == "write" && q.ID == 2:
			return &wire.Reply{Outcome: "bogus", Error: "box text"}
		case q.Op == "query" && q.ID == 2 && spoiled.CompareAndSwap(false, true):
			return &wire.Reply{}
		}
		return nil
	}}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")
	// An empty reply isn't a refusal: the query finds the message written.
	if o, err := b.Write(ctx, p, 1, []byte("a")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	// An unusable query reply leaves the ID unresolved.
	if o, err := b.Write(ctx, p, 2, []byte("b")); o != "" || !errors.Is(err, ErrProtocol) {
		t.Fatal(o, err)
	}
	if _, err := b.Write(ctx, p, 3, []byte("c")); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if o, err := b.Query(ctx, p, 2); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if o, err := b.Write(ctx, p, 3, []byte("c")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if err := b.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "abc" {
		t.Fatalf("got %q", got)
	}
	for id, want := range []int{0, 1, 2, 0} {
		if n := r.count(is("query", p, uint64(id))); n != want {
			t.Errorf("%d queries for ID %d, want %d", n, id, want)
		}
	}
}

func TestWritersForAbsentProcesses(t *testing.T) {
	ctx := testContext(t)
	b := open(t, boxPath(t), "")
	sockets := func(writers, conns int) {
		t.Helper()
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.writers) != writers || len(b.conns) != conns {
			t.Fatalf("%d writers and %d sockets, want %d and %d", len(b.writers), len(b.conns), writers, conns)
		}
	}
	start(t, ctx, b, "/bin/true")
	for n := 100; n < 132; n++ {
		if _, err := b.Write(ctx, n, 1, []byte("x")); !refusal(err, "unknown process") {
			t.Fatal(err)
		}
		if _, err := b.Query(ctx, n+100, 1); !refusal(err, "unknown process") {
			t.Fatal(err)
		}
	}
	sockets(0, 2) // starts and control

	// Canceled calls for absent children leave nothing behind either.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for n := 300; n < 332; n++ {
		if _, err := b.Write(canceled, n, 1, []byte("x")); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := b.Query(canceled, n+100, 1); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	sockets(0, 2)

	cat := start(t, ctx, b, "/bin/cat")
	if o, err := b.Write(ctx, cat, 1, []byte("x")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	sockets(1, 3)
	if err := b.CloseInput(ctx, cat); err != nil {
		t.Fatal(err)
	}
	until(t, ctx, b, exited(cat))
	if err := b.Forget(ctx, cat); err != nil {
		t.Fatal(err)
	}
	sockets(0, 3) // starts, control and watch
	if _, err := b.Write(ctx, cat, 2, []byte("late")); !refusal(err, "unknown process") {
		t.Fatal(err)
	}
	sockets(0, 3)
}

// Whichever of release and retire runs second closes the retired writer's socket.
func TestReleaseAndRetireRace(t *testing.T) {
	b := New("/nonexistent", "")
	for range 20000 {
		w, err := b.writer(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		c, peer := net.Pipe()
		b.own(c)
		w.turn <- struct{}{}
		w.conn = c
		var wg sync.WaitGroup
		wg.Go(func() { b.release(1, w) })
		wg.Go(func() { b.retire(1, w) })
		wg.Wait()
		peer.Close()
		if len(b.conns) != 0 || len(b.writers) != 0 {
			t.Fatalf("%d sockets and %d writers left", len(b.conns), len(b.writers))
		}
	}
}

func TestForgetWhileWriting(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/true")
	until(t, ctx, b, exited(p))
	// Write 1 holds the child's turn while its reply waits at the relay.
	arrived, release := r.hold("write", 1, true)
	first := make(chan error, 1)
	go func() {
		o, err := b.Write(ctx, p, 1, []byte("a"))
		if re, ok := errors.AsType[*ReplyError](err); o != NotWritten || !ok || !strings.HasPrefix(re.Message, "input stopped") {
			err = fmt.Errorf("first write: %q, %v", o, err)
		} else {
			err = nil
		}
		first <- err
	}()
	recv(t, ctx, arrived)
	// Write 2 queues behind it; a canceled write gives up while queued.
	second := make(chan error, 1)
	go func() {
		_, err := b.Write(ctx, p, 2, []byte("b"))
		second <- err
	}()
	queued, cancel := context.WithCancel(ctx)
	third := make(chan error, 1)
	go func() {
		_, err := b.Write(queued, p, 3, []byte("c"))
		third <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := recv(t, ctx, third); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := b.Forget(ctx, p); err != nil {
		t.Fatal(err)
	}
	// Write 4 gets a new writer and holds its turn.
	arrived4, release4 := r.hold("write", 4, true)
	fourth := make(chan error, 1)
	go func() {
		_, err := b.Write(ctx, p, 4, []byte("d"))
		fourth <- err
	}()
	recv(t, ctx, arrived4)
	release()
	if err := recv(t, ctx, first); err != nil {
		t.Fatal(err)
	}
	// Write 2 finds its writer retired and waits for the new one's turn.
	time.Sleep(100 * time.Millisecond)
	if n := r.count(is("write", p, 2)); n != 0 {
		t.Fatal("write 2 went out on a retired writer beside write 4")
	}
	release4()
	for _, done := range []chan error{fourth, second} {
		if err := recv(t, ctx, done); !refusal(err, "unknown process") {
			t.Fatal(err)
		}
	}
	var conns []int
	for _, q := range r.log() {
		if q.Op == "write" {
			conns = append(conns, q.conn)
		}
	}
	if len(conns) != 3 || conns[0] == conns[1] || conns[1] == conns[2] || r.count(is("write", p, 3)) != 0 {
		t.Fatalf("writes on connections %v", conns)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.writers) != 0 || len(b.conns) != 3 { // starts, watch and control
		t.Fatalf("%d writers and %d sockets", len(b.writers), len(b.conns))
	}
}

func TestRestartedQueryBarsNewerInput(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")
	// Write 1 and its automatic query never reach the box.
	r.drop("write", 1, false, 1)
	r.drop("query", 1, false, 2)
	if o, err := b.Write(ctx, p, 1, []byte("lost")); o != "" || err == nil {
		t.Fatal(o, err)
	}
	instance := b.Instance()
	b.Close()
	// After a restart, the first recovery query is lost too.
	b = open(t, r.path, instance)
	if o, err := b.Query(ctx, p, 1); o != "" || err == nil {
		t.Fatal(o, err)
	}
	if _, err := b.Write(ctx, p, 2, []byte("two")); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if _, err := b.Query(ctx, p, 2); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if n := r.count(is("write", p, 2)) + r.count(is("query", p, 2)); n != 0 {
		t.Fatalf("%d requests for ID 2 reached the relay", n)
	}
	if o, err := b.Query(ctx, p, 1); o != NotWritten || err != nil {
		t.Fatal(o, err)
	}
	if o, err := b.Write(ctx, p, 2, []byte("two")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if err := b.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "two" {
		t.Fatalf("got %q", got)
	}
}

func TestRefusedQueryKeepsID(t *testing.T) {
	ctx := testContext(t)
	var refuse atomic.Bool
	r := (&relay{target: boxPath(t), replace: func(q wire.Request) *wire.Reply {
		if q.Op == "query" && q.ID == 1 && refuse.CompareAndSwap(true, false) {
			return &wire.Reply{Error: "query failed"}
		}
		return nil
	}}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")
	r.drop("write", 1, true, 1)
	refuse.Store(true)
	// The box wrote ID 1; a refused query says nothing about that.
	if o, err := b.Write(ctx, p, 1, []byte("original")); o != "" || !refusal(err, "query failed") {
		t.Fatal(o, err)
	}
	if _, err := b.Write(ctx, p, 2, []byte("next")); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	// Writing the open ID again, even with other bytes, sends nothing.
	if _, err := b.Write(ctx, p, 1, []byte("replacement")); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if o, err := b.Query(ctx, p, 1); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if err := b.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "original" {
		t.Fatalf("got %q", got)
	}
	if n := r.count(is("write", p, 1)); n != 1 {
		t.Fatalf("%d writes under ID 1", n)
	}
}

func TestQueryWhileWriteBlocks(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	stuck := start(t, ctx, b, "/bin/sleep", "30") // never reads its input
	arrived, release := r.hold("write", 1, true)
	defer release()
	held := make(chan Outcome, 1)
	go func() {
		o, _ := b.Write(ctx, stuck, 1, make([]byte, 1<<20))
		held <- o
	}()
	until(t, ctx, b, func(s Snapshot) bool { return process(s, stuck).LastID == 1 })
	// A query for the open ID reaches the box while the pipe blocks the write.
	queried := make(chan error, 1)
	go func() {
		o, err := b.Query(ctx, stuck, 1)
		if _, ok := errors.AsType[*ReplyError](err); o != Unknown || !ok {
			err = fmt.Errorf("query: %q, %v", o, err)
		} else {
			err = nil
		}
		queried <- err
	}()
	waitFor(t, ctx, func() bool { return r.count(is("query", stuck, 1)) > 0 })
	if err := b.CloseInput(ctx, stuck); err != nil {
		t.Fatal(err)
	}
	// It settles before the write's own reply is released.
	select {
	case err := <-queried:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the query waited for the write's turn")
	}
	recv(t, ctx, arrived)
	release()
	if o := recv(t, ctx, held); o != Unknown {
		t.Fatal(o)
	}
	if err := b.Signal(ctx, stuck, syscall.SIGKILL, false); err != nil {
		t.Fatal(err)
	}
}

func TestNothingAfterClose(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")
	b.Close()
	r.mu.Lock()
	before := r.conns
	r.mu.Unlock()
	if _, err := b.Watch(ctx, 0, 0); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := b.Write(ctx, p, 1, []byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	saves := 0
	if _, err := b.Start(ctx, startIDs.Add(1), Command{Args: []string{"/bin/true"}}, func(Pending) error { saves++; return nil }); !errors.Is(err, net.ErrClosed) || saves != 0 {
		t.Fatal(err, saves)
	}
	if _, err := b.QueryStart(ctx, Pending{b.Instance(), 1}); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conns != before || len(b.writers) != 0 {
		t.Fatalf("%d connections after Close, %d writers", r.conns-before, len(b.writers))
	}
}

func TestStartRecovery(t *testing.T) {
	ctx := testContext(t)
	path := boxPath(t)
	var refuse atomic.Bool
	r := (&relay{target: path, replace: func(q wire.Request) *wire.Reply {
		if q.Op == "queryStart" && refuse.CompareAndSwap(true, false) {
			return &wire.Reply{Error: "query failed"}
		}
		return nil
	}}).listen(t)
	b := open(t, r.path, "")
	var saved []Pending
	save := func(p Pending) error { saved = append(saved, p); return nil }
	echo := func(name string) Command { return Command{Args: []string{"/bin/echo", name}} }
	names := map[int]string{}
	started := func(n int, err error, name string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		until(t, ctx, b, exited(n))
		if got := readAll(t, ctx, b, n, "stdout", 0, 0); string(got) != name+"\n" {
			t.Fatalf("process %d printed %q, want %q", n, got, name)
		}
		names[n] = name
	}
	lostStart := func(err error, id uint64) Pending {
		t.Helper()
		lost, ok := errors.AsType[*LostStartError](err)
		if !ok || lost.Pending != (Pending{b.Instance(), id}) || saved[len(saved)-1] != lost.Pending {
			t.Fatalf("start %d: %v", id, err)
		}
		return lost.Pending
	}

	// A lost success reply: the automatic query finds the exact child.
	r.drop("start", 1, true, 1)
	n, err := b.Start(ctx, 1, echo("one"), save)
	started(n, err, "one")

	// A lost failure reply: the outcome comes with the box's diagnostic.
	r.drop("start", 2, true, 1)
	_, err = b.Start(ctx, 2, Command{Args: []string{"/missing-command"}}, save)
	if re, ok := errors.AsType[*ReplyError](err); !errors.Is(err, ErrNotStarted) || !ok || !strings.Contains(re.Message, "/missing-command") {
		t.Fatal(err)
	}

	// A lost start reply and a refused query leave the start unsettled, and
	// nothing else starts until a query settles it.
	r.drop("start", 3, true, 1)
	refuse.Store(true)
	_, err = b.Start(ctx, 3, echo("three"), save)
	three := lostStart(err, 3)
	if !refusal(err, "query failed") {
		t.Fatal(err)
	}
	if _, err := b.Start(ctx, 4, echo("four"), save); !errors.Is(err, ErrUnresolved) || r.count(is("start", 0, 4)) != 0 {
		t.Fatal(err)
	}
	n, err = b.QueryStart(ctx, three)
	started(n, err, "three")

	// After a restart, a recovery query whose reply is lost still bars newer starts.
	r.drop("start", 4, true, 1)
	r.drop("queryStart", 4, true, 2)
	_, err = b.Start(ctx, 4, echo("four"), save)
	four := lostStart(err, 4)
	b.Close()
	b = open(t, r.path, four.Instance)
	if _, err := b.QueryStart(ctx, four); err == nil || errors.Is(err, ErrNotStarted) || errors.Is(err, ErrStartUnknown) {
		t.Fatal(err)
	}
	if _, err := b.Start(ctx, 5, echo("five"), save); !errors.Is(err, ErrUnresolved) || r.count(is("start", 0, 5)) != 0 {
		t.Fatal(err)
	}
	n, err = b.QueryStart(ctx, four)
	started(n, err, "four")

	// The query reaches the box first: it bars the start, which then never runs.
	short, giveUp := context.WithCancel(ctx)
	arrived, release := r.hold("start", 5, false)
	go func() {
		select {
		case <-arrived:
			giveUp()
		case <-ctx.Done():
		}
	}()
	_, err = b.Start(short, 5, echo("five"), save)
	five := lostStart(err, 5)
	if _, err := b.QueryStart(ctx, five); !errors.Is(err, ErrNotStarted) {
		t.Fatal(err)
	}
	release()
	if a := r.answer(t, ctx, "start", 5); a.Error != "start ID reused" || a.Outcome != "" {
		t.Fatalf("late start: %+v", a)
	}

	// A is held and then barred. B's record is saved, then A arrives and is
	// refused; B never reaches the box. A restarted caller finds B not
	// started, and neither ever runs.
	short, giveUp = context.WithCancel(ctx)
	arrived, release = r.hold("start", 6, false)
	go func() {
		select {
		case <-arrived:
			giveUp()
		case <-ctx.Done():
		}
	}()
	_, err = b.Start(short, 6, echo("A"), save)
	if _, err := b.QueryStart(ctx, lostStart(err, 6)); !errors.Is(err, ErrNotStarted) {
		t.Fatal(err)
	}
	r.drop("start", 7, false, 1)
	r.drop("queryStart", 7, false, 1)
	_, err = b.Start(ctx, 7, echo("B"), func(p Pending) error {
		err := save(p)
		release()
		if a := r.answer(t, ctx, "start", 6); a.Error != "start ID reused" {
			t.Errorf("late A: %+v", a)
		}
		return err
	})
	bRecord := lostStart(err, 7)
	b.Close()
	b = open(t, r.path, bRecord.Instance)
	if n, err := b.QueryStart(ctx, bRecord); !errors.Is(err, ErrNotStarted) {
		t.Fatal(n, err)
	}

	// A request that never left the client is reported at once as not
	// started, and its ID stays free.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	inside, cancelInside := context.WithCancel(ctx)
	huge := Command{Args: []string{"/bin/echo", strings.Repeat("x", wire.MaxRequest)}}
	for _, unsent := range []func() error{
		func() error { _, err := b.Start(canceled, 8, echo("eight"), save); return err },
		func() error {
			_, err := b.Start(ctx, 8, echo("eight"), func(Pending) error { return errors.New("disk full") })
			return err
		},
		func() error {
			_, err := b.Start(inside, 8, echo("eight"), func(Pending) error { cancelInside(); return nil })
			return err
		},
		func() error { _, err := b.Start(ctx, 8, huge, save); return err },
	} {
		if err := unsent(); !errors.Is(err, ErrNotStarted) || errors.As(err, new(*LostStartError)) {
			t.Fatal(err)
		}
	}
	if n := r.count(is("start", 0, 8)); n != 0 {
		t.Fatalf("%d unsent starts reached the relay", n)
	}
	n, err = b.Start(ctx, 8, echo("eight"), save)
	started(n, err, "eight")

	// A record from another instance is never queried here, and leaves the
	// client free to start.
	if _, err := b.QueryStart(ctx, Pending{"replaced", 9}); !errors.As(err, new(*InstanceError)) {
		t.Fatal(err)
	}
	n, err = b.Start(ctx, 9, echo("nine"), save)
	started(n, err, "nine")
	if s8, q9 := r.count(is("start", 0, 8)), r.count(is("queryStart", 0, 9)); s8 != 1 || q9 != 0 {
		t.Fatalf("%d starts for 8, %d queries for 9", s8, q9)
	}

	// Exactly these children ran, each once, each the one its start named.
	s, err := b.Watch(ctx, 0, 0)
	if err != nil || len(s.Processes) != len(names) {
		t.Fatalf("%d children, want %v: %v", len(s.Processes), names, err)
	}
	for _, p := range s.Processes {
		if names[p.Number] == "" {
			t.Fatalf("unexpected child %d", p.Number)
		}
	}
	for _, id := range []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9} {
		if n := r.count(is("start", 0, id)); n > 1 {
			t.Errorf("start %d sent %d times", id, n)
		}
	}
}

func TestStartRecoveryBeforeHandshake(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	var saved Pending
	r.drop("start", 11, true, 1)
	r.drop("queryStart", 11, true, 1)
	_, err := b.Start(ctx, 11, Command{Args: []string{"/bin/echo", "first"}}, func(p Pending) error { saved = p; return nil })
	if !errors.As(err, new(*LostStartError)) {
		t.Fatal(err)
	}
	b.Close()

	// After a restart, the first recovery gives up while the box's Hello is
	// held. The record stays open, so nothing newer goes out.
	b = open(t, r.path, saved.Instance)
	arrived, release := r.holdHello()
	defer release()
	short, giveUp := context.WithCancel(ctx)
	go func() {
		select {
		case <-arrived:
			giveUp()
		case <-ctx.Done():
		}
	}()
	if _, err := b.QueryStart(short, saved); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := b.Start(ctx, 12, Command{Args: []string{"/bin/echo", "second"}}, nil); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	if _, err := b.QueryStart(ctx, Pending{saved.Instance, 12}); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	// A record for another instance fails here and displaces nothing.
	if _, err := b.QueryStart(ctx, Pending{"replaced", 13}); !errors.As(err, new(*InstanceError)) {
		t.Fatal(err)
	}
	if n := r.count(is("start", 0, 12)) + r.count(is("queryStart", 0, 12)) + r.count(is("queryStart", 0, 13)); n != 0 {
		t.Fatalf("%d requests went out", n)
	}
	n, err := b.QueryStart(ctx, saved)
	if err != nil {
		t.Fatal(err)
	}
	until(t, ctx, b, exited(n))
	if got := readAll(t, ctx, b, n, "stdout", 0, 0); string(got) != "first\n" {
		t.Fatalf("got %q", got)
	}
	if n, err := b.Start(ctx, 12, Command{Args: []string{"/bin/echo", "second"}}, nil); n != 2 || err != nil {
		t.Fatal(n, err)
	}

	// A client with no known instance recovers only from the record's.
	fresh := open(t, r.path, "")
	if _, err := fresh.QueryStart(ctx, Pending{"replaced", 13}); !errors.As(err, new(*InstanceError)) || r.count(is("queryStart", 0, 13)) != 0 {
		t.Fatal(err)
	}
}

func TestStartResult(t *testing.T) {
	tests := []struct {
		name         string
		op           string
		reply        wire.Reply
		want         int
		wantSettled  bool
		wantErr      error
		wantNotErr   error
		wantAnyErr   bool
		wantContains string
	}{
		{name: "start started", op: "start", reply: wire.Reply{Outcome: "started", Process: 7}, want: 7, wantSettled: true},
		{name: "queryStart started", op: "queryStart", reply: wire.Reply{Outcome: "started", Process: 7}, want: 7, wantSettled: true},
		{name: "start notStarted with error", op: "start", reply: wire.Reply{Outcome: "notStarted", Error: "child failed"}, wantSettled: true, wantErr: ErrNotStarted, wantContains: "child failed"},
		{name: "queryStart notStarted with error", op: "queryStart", reply: wire.Reply{Outcome: "notStarted", Error: "recorded failure"}, wantSettled: true, wantErr: ErrNotStarted, wantContains: "recorded failure"},
		{name: "start notStarted no error", op: "start", reply: wire.Reply{Outcome: "notStarted"}, wantSettled: true, wantErr: ErrNotStarted},
		{name: "queryStart notStarted no error", op: "queryStart", reply: wire.Reply{Outcome: "notStarted"}, wantSettled: true, wantErr: ErrNotStarted},
		{name: "start unknown", op: "start", reply: wire.Reply{Outcome: "unknown"}, wantSettled: true, wantErr: ErrStartUnknown},
		{name: "queryStart unknown", op: "queryStart", reply: wire.Reply{Outcome: "unknown"}, wantSettled: true, wantErr: ErrStartUnknown},
		{name: "start empty outcome with error", op: "start", reply: wire.Reply{Error: "start ID reused"}, wantSettled: true, wantErr: ErrNotStarted, wantContains: "start ID reused"},
		{name: "queryStart empty outcome with error", op: "queryStart", reply: wire.Reply{Error: "start ID reused"}, wantAnyErr: true, wantNotErr: ErrNotStarted, wantContains: "start ID reused"},
		{name: "start started zero process", op: "start", reply: wire.Reply{Outcome: "started"}, wantErr: ErrProtocol},
		{name: "queryStart started zero process", op: "queryStart", reply: wire.Reply{Outcome: "started"}, wantErr: ErrProtocol},
		{name: "start notStarted nonzero process", op: "start", reply: wire.Reply{Outcome: "notStarted", Process: 3}, wantErr: ErrProtocol},
		{name: "queryStart notStarted nonzero process", op: "queryStart", reply: wire.Reply{Outcome: "notStarted", Process: 3}, wantErr: ErrProtocol},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n, settled, err := startResult(tc.op, tc.reply)
			if n != tc.want || settled != tc.wantSettled {
				t.Fatalf("startResult(%q, %+v) = %d, %v, %v; want %d, %v", tc.op, tc.reply, n, settled, err, tc.want, tc.wantSettled)
			}
			switch {
			case tc.wantAnyErr:
				if err == nil {
					t.Fatalf("startResult(%q, %+v) error is nil; want an error", tc.op, tc.reply)
				}
			case tc.wantErr == nil:
				if err != nil {
					t.Fatalf("startResult(%q, %+v) error = %v; want nil", tc.op, tc.reply, err)
				}
			default:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("startResult(%q, %+v) error = %v; want errors.Is(..., %v)", tc.op, tc.reply, err, tc.wantErr)
				}
			}
			if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
				t.Fatalf("startResult(%q, %+v) error = %v; want not errors.Is(..., %v)", tc.op, tc.reply, err, tc.wantNotErr)
			}
			if tc.wantContains != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantContains) {
					t.Fatalf("startResult(%q, %+v) error = %v; want it to contain %q", tc.op, tc.reply, err, tc.wantContains)
				}
			}
		})
	}
}

func TestMalformedStartReplies(t *testing.T) {
	ctx := testContext(t)
	replies := map[point]*wire.Reply{}
	var mu sync.Mutex
	r := (&relay{target: boxPath(t), replace: func(q wire.Request) *wire.Reply {
		mu.Lock()
		defer mu.Unlock()
		at := point{q.Op, q.ID, true}
		reply := replies[at]
		delete(replies, at)
		return reply
	}}).listen(t)
	set := func(op string, id uint64, reply wire.Reply) {
		mu.Lock()
		defer mu.Unlock()
		replies[point{op, id, true}] = &reply
	}
	b := open(t, r.path, "")
	echo := func(name string) Command { return Command{Args: []string{"/bin/echo", name}} }
	output := func(n int) string {
		t.Helper()
		until(t, ctx, b, exited(n))
		return string(readAll(t, ctx, b, n, "stdout", 0, 0))
	}
	// Contradictory start replies are recovered by ID, never taken as refusals.
	for i, reply := range []wire.Reply{
		{Process: 1, Error: "start busy"},
		{Outcome: "pending", Process: 2},
		{Outcome: "started"},
		{Outcome: "notStarted", Process: 4},
	} {
		id := uint64(i + 1) // start IDs must increase
		set("start", id, reply)
		n, err := b.Start(ctx, id, echo(fmt.Sprint("child ", id)), nil)
		if err != nil || output(n) != fmt.Sprintf("child %d\n", id) || r.count(is("queryStart", 0, id)) != 1 {
			t.Fatal(id, n, err)
		}
	}
	// An unusable query reply keeps the start open.
	r.drop("start", 5, true, 1)
	set("queryStart", 5, wire.Reply{Outcome: "pending", Error: "box text"})
	_, err := b.Start(ctx, 5, echo("child 5"), nil)
	lost, ok := errors.AsType[*LostStartError](err)
	if !ok || !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	if _, err := b.Start(ctx, 6, echo("child 6"), nil); !errors.Is(err, ErrUnresolved) {
		t.Fatal(err)
	}
	set("queryStart", 5, wire.Reply{Outcome: "", Error: "start busy", Process: 3})
	if _, err := b.QueryStart(ctx, lost.Pending); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	n, err := b.QueryStart(ctx, lost.Pending)
	if err != nil || output(n) != "child 5\n" {
		t.Fatal(n, err)
	}
}

func TestStartCopiesCommand(t *testing.T) {
	ctx := testContext(t)
	short, giveUp := context.WithCancel(ctx)
	defer giveUp()
	// Give up once the box has run the start, and lose its reply. (Giving up
	// before forwarding would let the recovery query bar the start instead.)
	r := (&relay{target: boxPath(t), cut: func(q wire.Request, reply bool) bool {
		if q.Op == "start" && reply {
			giveUp()
			return true
		}
		return false
	}}).listen(t)
	b := open(t, r.path, "")
	args := []string{"/bin/sh", "-c", `printf %s "$MARK:$1"`, "sh", "first"}
	for range 100 {
		args = append(args, strings.Repeat("a", 7000))
	}
	cmd := Command{Args: args, Env: []string{"MARK=orig"}}
	_, err := b.Start(short, startIDs.Add(1), cmd, nil)
	cmd.Args[4], cmd.Env[0] = "changed", "MARK=changed"
	lost, ok := errors.AsType[*LostStartError](err)
	if !ok {
		t.Fatal(err)
	}
	n, err := b.QueryStart(ctx, lost.Pending)
	if err != nil {
		t.Fatal(err)
	}
	until(t, ctx, b, exited(n))
	if got := readAll(t, ctx, b, n, "stdout", 0, 0); string(got) != "orig:first" {
		t.Fatalf("got %q", got)
	}
}

func TestCloseDuringHandshake(t *testing.T) {
	ctx := testContext(t)
	path := boxPath(t)
	paused, resume := make(chan int, 1), make(chan struct{})
	defer close(resume)
	r := (&relay{target: path, hello: func(n int) {
		paused <- n
		<-resume
	}}).listen(t)
	b := open(t, r.path, "")
	done := make(chan error, 1)
	go func() { _, err := b.Watch(ctx, 0, 0); done <- err }()
	recv(t, ctx, paused)
	b.Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch still waiting for a Hello after Close")
	}

	// The start connection waits for its Hello until after Close.
	resumeStart := make(chan struct{})
	r = (&relay{target: path, hello: func(n int) {
		if n == 1 {
			paused <- n
			<-resumeStart
		}
	}}).listen(t)
	b = open(t, r.path, "")
	go func() {
		_, err := b.Start(ctx, startIDs.Add(1), Command{Args: []string{"/bin/sh", "-c", "echo after-close"}}, nil)
		done <- err
	}()
	recv(t, ctx, paused)
	b.Close()
	close(resumeStart)
	if err := recv(t, ctx, done); err == nil || errors.As(err, new(*LostStartError)) {
		t.Fatalf("start after Close: %v", err)
	}
	if s, err := open(t, path, "").Watch(ctx, 0, 0); err != nil || len(s.Processes) != 0 {
		t.Fatal(s, err)
	}
}

func TestCanceledCallSendsNothing(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	p := start(t, ctx, b, "/bin/cat")
	if o, err := b.Write(ctx, p, 1, []byte("x")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	before := len(r.log())
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for range 50 {
		if err := b.CloseInput(canceled, p); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := b.Signal(canceled, p, syscall.SIGTERM, false); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := b.Write(canceled, p, 2, []byte("y")); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := b.Query(canceled, p, 3); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := b.Read(canceled, p, "stdout", 0, 1); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err := b.Start(canceled, 1<<62, Command{Args: []string{"/bin/true"}}, nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if sent := r.log()[before:]; len(sent) != 0 {
		t.Fatalf("canceled calls sent %+v", sent[0].Request)
	}
	s, err := b.Watch(ctx, 0, 0)
	if p := process(s, p); err != nil || p.Stopped || p.Exit != nil || p.LastID != 1 {
		t.Fatal(p, err)
	}
	if got := readSome(t, ctx, b, p); string(got) != "x" {
		t.Fatalf("got %q", got)
	}
}

func TestHandshake(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	start(t, ctx, b, "/bin/true")
	if _, err := b.Watch(ctx, 0, 0); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	hellos := append([]wire.Hello(nil), r.hellos...)
	r.mu.Unlock()
	// The first connection meets the box; the rest expect its instance.
	if len(hellos) != 2 || !reflect.DeepEqual(hellos[0], wire.Hello{Version: wire.Version}) {
		t.Fatal(hellos)
	}
	for _, h := range hellos[1:] {
		if !reflect.DeepEqual(h, wire.Hello{Version: wire.Version, Instance: b.Instance()}) {
			t.Fatal(hellos)
		}
	}

	path, got := fake(t, wire.Hello{Version: wire.Version + 1, Instance: "new"}, func(wire.Request) wire.Reply {
		return wire.Reply{}
	})
	_, err := open(t, path, "").Watch(ctx, 0, 0)
	if v, ok := errors.AsType[*VersionError](err); !ok || v.Version != wire.Version+1 || got.Load() != 0 {
		t.Fatal(err, got.Load())
	}
}

func TestHandshakeInstance(t *testing.T) {
	ctx := testContext(t)
	const valid = "ABCDEFGHIJKLMNOPQRST234567"
	for _, instance := range []string{"", "../..", valid[:25], valid + "A", "a" + valid[1:],
		valid[:25] + "1", valid[:25] + "8", valid[:25] + "\n", valid[:24] + "é", "../.." + valid[5:]} {
		path, got := fake(t, wire.Hello{Version: wire.Version, Instance: instance}, func(wire.Request) wire.Reply {
			return wire.Reply{}
		})
		for _, want := range []string{"", valid} {
			b := open(t, path, want)
			_, err := b.Watch(ctx, 0, 0)
			if !errors.Is(err, ErrProtocol) || !strings.Contains(err.Error(), "invalid instance") ||
				b.Instance() != want || got.Load() != 0 {
				t.Errorf("hello %q, want %q: instance %q, requests %d, error %v", instance, want, b.Instance(), got.Load(), err)
			}
		}
	}
	for _, instance := range []string{valid, rand.Text()} {
		path, _ := fake(t, wire.Hello{Version: wire.Version, Instance: instance}, func(wire.Request) wire.Reply {
			return wire.Reply{}
		})
		b := open(t, path, "")
		if _, err := b.Watch(ctx, 0, 0); err != nil || b.Instance() != instance {
			t.Errorf("hello %q: instance %q, error %v", instance, b.Instance(), err)
		}
	}
}

func TestBoxDiagnosticsStayOnOneLine(t *testing.T) {
	const message = "failed\nsecond line\r\x1b"
	for _, err := range []error{&ReplyError{Op: "list", Message: message}, &GapError{Reason: message}} {
		if text := err.Error(); strings.ContainsAny(text, "\n\r\x1b") || !strings.Contains(text, "failed") {
			t.Errorf("diagnostic %q", text)
		}
	}
}

func TestRejectsNonAdvancingPages(t *testing.T) {
	ctx := testContext(t)
	hello := wire.Hello{Version: wire.Version, Instance: rand.Text()}
	for _, page := range []wire.Reply{
		{Processes: []wire.Process{{Number: 1}}, More: true}, // the same page again
		{Processes: []wire.Process{{Number: 2}, {Number: 2}}},
		{Processes: []wire.Process{{Number: 0}}},
		{More: true},
	} {
		path, got := fake(t, hello, func(wire.Request) wire.Reply { return page })
		if _, err := open(t, path, "").Watch(ctx, 0, 0); !errors.Is(err, ErrProtocol) || got.Load() == 0 || got.Load() > 2 {
			t.Fatal(page, err, got.Load())
		}
	}
}

// Left takes the pages of 12 runs that a box answers with up to 256 runs.
func TestLeftPages(t *testing.T) {
	hello := wire.Hello{Version: wire.Version, Instance: rand.Text()}
	path, _ := fake(t, hello, func(q wire.Request) wire.Reply {
		var r wire.Reply
		for n := q.After + 1; n <= 256 && len(r.Left) < 12; n++ {
			r.Left = append(r.Left, wire.Left{Process: n})
		}
		r.More = q.After+12 < 256
		return r
	})
	if all, err := open(t, path, "").Left(testContext(t)); err != nil || len(all) != 256 {
		t.Fatal(len(all), err)
	}
}

func TestInstanceChange(t *testing.T) {
	ctx := testContext(t)
	path := socketPath(t, "box.sock")
	first := launch(t, path)
	b := open(t, path, "")
	start(t, ctx, b, "/bin/cat")
	old := b.Instance()
	if old == "" {
		t.Fatal("no instance")
	}
	syscall.Kill(-first.Process.Pid, syscall.SIGKILL)
	first.Wait()
	launch(t, path)
	// A connection to the old box process may fail first. The next one
	// reports the new instance, on every connection of this client.
	reported := func(call func() error) {
		t.Helper()
		for range 2 {
			if err := call(); err != nil {
				if changed, ok := errors.AsType[*InstanceError](err); ok {
					if changed.Want != old || changed.Got == old {
						t.Fatal(changed)
					}
					return
				}
			}
		}
		t.Fatal("instance change not reported")
	}
	reported(func() error { _, err := b.Watch(ctx, 0, 0); return err })
	reported(func() error { _, err := b.Read(ctx, 1, "stdout", 0, 0); return err })
	reported(func() error { _, err := b.Write(ctx, 1, 1, []byte("x")); return err })
	if _, err := open(t, path, old).Start(ctx, startIDs.Add(1), Command{Args: []string{"/bin/true"}}, nil); !errors.As(err, new(*InstanceError)) {
		t.Fatal(err)
	}
}

func TestWatchSeesChangeDuringScan(t *testing.T) {
	ctx := testContext(t)
	path := boxPath(t)
	direct := open(t, path, "")
	for range 257 {
		start(t, ctx, direct, "/bin/true")
	}
	until(t, ctx, direct, func(s Snapshot) bool {
		for _, p := range s.Processes {
			if p.Exit == nil || !p.Stdout.EOF || !p.Stderr.EOF {
				return false
			}
		}
		return len(s.Processes) == 257
	})
	var armed atomic.Bool
	r := (&relay{target: path, cut: func(q wire.Request, reply bool) bool {
		// Before page two, forget a process that page one listed.
		if q.Op == "list" && q.After != 0 && !reply && armed.CompareAndSwap(true, false) {
			if err := direct.Forget(ctx, 1); err != nil {
				t.Error(err)
			}
		}
		return false
	}}).listen(t)
	b := open(t, r.path, "")
	settled, err := b.Watch(ctx, 0, 0)
	if err != nil || len(settled.Processes) != 257 {
		t.Fatal(len(settled.Processes), err)
	}
	armed.Store(true)
	scan, err := b.Watch(ctx, settled.Counter, 0)
	if err != nil || armed.Load() || process(scan, 1) == nil || len(scan.Processes) != 257 {
		t.Fatal(len(scan.Processes), err)
	}
	began := time.Now()
	next, err := b.Watch(ctx, scan.Counter, 20*time.Second)
	if err != nil || next.Counter <= scan.Counter || process(next, 1) != nil || len(next.Processes) != 256 {
		t.Fatal(next.Counter, scan.Counter, len(next.Processes), err)
	}
	if waited := time.Since(began); waited > 10*time.Second {
		t.Fatalf("the change during the scan didn't wake the wait for %v", waited)
	}
	// Page one waits from the given counter; later pages only page. The
	// last requests are the scan's page two and the final single page.
	sent := r.log()
	two, one := sent[len(sent)-2].Request, sent[len(sent)-1].Request
	if one.Op != "list" || one.Since != scan.Counter || one.TimeoutMS != 20000 || one.After != 0 ||
		two.Op != "list" || two.Since != 0 || two.TimeoutMS != 0 || two.After != 256 {
		t.Fatalf("pages %+v and %+v", two, one)
	}
}

func TestConnectionsAndWaiting(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")
	stuck := start(t, ctx, b, "/bin/sleep", "30") // never reads its input
	echo := start(t, ctx, b, "/bin/cat")
	held := make(chan Outcome, 1)
	go func() {
		o, _ := b.Write(ctx, stuck, 1, make([]byte, 1<<20))
		held <- o
	}()
	// The box is writing, and the pipe is full.
	s := until(t, ctx, b, func(s Snapshot) bool { return process(s, stuck).LastID == 1 })
	woke := make(chan Snapshot, 1)
	go func() {
		s, err := b.Watch(ctx, s.Counter, 20*time.Second)
		if err != nil {
			t.Error(err)
		}
		woke <- s
	}()
	waitFor(t, ctx, func() bool { return r.count(func(q request) bool { return q.TimeoutMS == 20000 }) > 0 })

	// Control and another child's input go on meanwhile.
	quick, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if o, err := b.Write(quick, echo, 1, []byte("x")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	if got := readSome(t, quick, b, echo); string(got) != "x" {
		t.Fatalf("got %q", got)
	}
	select {
	case next := <-woke:
		if next.Counter <= s.Counter {
			t.Fatal(next.Counter, s.Counter)
		}
	case <-quick.Done():
		t.Fatal("the change didn't wake the watch")
	}
	if err := b.CloseInput(quick, stuck); err != nil {
		t.Fatal(err)
	}
	if o := recv(t, ctx, held); o != Unknown {
		t.Fatal(o)
	}
	if err := b.Signal(ctx, stuck, syscall.SIGKILL, false); err != nil {
		t.Fatal(err)
	}

	// Each child's writes, the waiting watch and control had connections of
	// their own.
	kinds := map[int]map[string]bool{}
	for _, q := range r.log() {
		kind := "control"
		switch {
		case q.Op == "write":
			kind = fmt.Sprint("write ", q.Process)
		case q.Op == "start":
			kind = "start"
		case q.TimeoutMS > 0:
			kind = "wait"
		case q.Op == "list":
			continue // both the watch and control list
		}
		if kinds[q.conn] == nil {
			kinds[q.conn] = map[string]bool{}
		}
		kinds[q.conn][kind] = true
	}
	seen := map[string]int{}
	for conn, k := range kinds {
		if len(k) != 1 {
			t.Errorf("connection %d carried %v", conn, k)
		}
		for kind := range k {
			seen[kind]++
		}
	}
	want := map[string]int{"control": 1, "wait": 1, "start": 1, fmt.Sprint("write ", stuck): 1, fmt.Sprint("write ", echo): 1}
	if !maps.Equal(seen, want) {
		t.Fatalf("connections by kind %v, want %v", seen, want)
	}
}

func TestForgetCloseAndSignals(t *testing.T) {
	ctx := testContext(t)
	r := (&relay{target: boxPath(t)}).listen(t)
	b := open(t, r.path, "")

	cat := start(t, ctx, b, "/bin/cat")
	if err := b.Forget(ctx, cat); !refusal(err, "process running") {
		t.Fatal(err)
	}
	if o, err := b.Write(ctx, cat, 1, []byte("x")); o != Written || err != nil {
		t.Fatal(o, err)
	}
	for range 2 {
		if err := b.CloseInput(ctx, cat); err != nil {
			t.Fatal(err)
		}
	}
	s := until(t, ctx, b, exited(cat))
	if p := process(s, cat); *p.Exit != 0 || !p.Stopped || p.LastID != 1 {
		t.Fatal(*p)
	}
	if got := readAll(t, ctx, b, cat, "stdout", 0, 0); string(got) != "x" {
		t.Fatalf("got %q", got)
	}
	if err := b.Forget(ctx, cat); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Read(ctx, cat, "stdout", 0, 0); !refusal(err, "unknown process") {
		t.Fatal(err)
	}
	if s, err := b.Watch(ctx, 0, 0); err != nil || process(s, cat) != nil {
		t.Fatal(s, err)
	}

	// A signal to the leader alone leaves the rest of its group, which holds
	// both pipes open. A group signal then reaches it after the leader is gone.
	group := start(t, ctx, b, "/bin/sh", "-c", "sleep 30 & echo $!; wait")
	readSome(t, ctx, b, group)
	if err := b.Signal(ctx, group, syscall.SIGKILL, false); err != nil {
		t.Fatal(err)
	}
	s = until(t, ctx, b, func(s Snapshot) bool { return process(s, group).Exit != nil })
	if p := process(s, group); *p.Exit != -int(syscall.SIGKILL) || p.Stdout.EOF || p.Stderr.EOF {
		t.Fatal(*p)
	}
	if s, err := b.Watch(ctx, s.Counter, 300*time.Millisecond); err != nil || process(s, group).Stdout.EOF {
		t.Fatal("the group died with its leader", err)
	}
	if err := b.Signal(ctx, group, syscall.SIGKILL, true); err != nil {
		t.Fatal(err)
	}
	until(t, ctx, b, exited(group))
	if err := b.Forget(ctx, group); err != nil {
		t.Fatal(err)
	}
	signals := r.count(func(q request) bool { return q.Op == "signal" && q.Process == group })
	if signals != 2 || r.count(func(q request) bool { return q.Op == "signal" && q.Group }) != 1 {
		t.Fatal(r.log())
	}

	term := start(t, ctx, b, "/bin/cat")
	if err := b.Signal(ctx, term, syscall.SIGTERM, false); err != nil {
		t.Fatal(err)
	}
	if p := process(until(t, ctx, b, exited(term)), term); *p.Exit != -int(syscall.SIGTERM) {
		t.Fatal(*p.Exit)
	}
}

func TestConcurrentUse(t *testing.T) {
	ctx := testContext(t)
	b := open(t, boxPath(t), "")
	var children [3]int
	for i := range children {
		children[i] = start(t, ctx, b, "/bin/cat")
	}
	var wg sync.WaitGroup
	for _, p := range children {
		for range 2 {
			wg.Go(func() {
				for id := uint64(1); id <= 20; id++ {
					// Two writers per child race for each ID: one writes, the other finds it settled.
					o, err := b.Write(ctx, p, id, []byte{'a' + byte(id)})
					if o != Written && !refusal(err, "input ID reused") && !errors.Is(err, ErrUnresolved) {
						t.Error(o, err)
					}
				}
			})
		}
		wg.Go(func() {
			if _, err := b.Watch(ctx, 0, 100*time.Millisecond); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, p := range children {
		if err := b.CloseInput(ctx, p); err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, ctx, b, p, "stdout", 0, 0); string(got) != "bcdefghijklmnopqrstu" {
			t.Fatalf("got %q", got)
		}
	}
}
