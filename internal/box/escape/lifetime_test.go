package escape

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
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
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
)

// realBox is a box running the real box process, started through the
// launcher. The box client stands in for the hub.
type realBox struct {
	*box
	path string // box.sock on the host
}

// startReal starts box id with the real box process and args. The box is
// killed when the test ends.
func (h *host) startReal(t *testing.T, id string, setup func(*exec.Cmd), args ...string) *realBox {
	t.Helper()
	c := h.config
	c.ID, c.Program, c.Args = id, realProgram, args
	bx := startBox(t, c, setup)
	bx.conn.Close()
	t.Cleanup(func() { bx.process.Kill() })
	return &realBox{box: bx, path: launch.SocketPath(c.Runtime, id)}
}

// client returns a hub's connection to the box, expecting instance; "" for
// a box never contacted.
func (rb *realBox) client(t *testing.T, instance string) *client.Box {
	b := client.New(rb.path, instance)
	t.Cleanup(func() { b.Close() })
	return b
}

// stop stops the box as its unit's stop would, signalling only the main
// process: SIGTERM ends pasta, bubblewrap's parent, and with it bubblewrap
// and every process in the box.
func (rb *realBox) stop(t *testing.T) {
	t.Helper()
	rb.process.Signal(syscall.SIGTERM)
	select {
	case <-rb.exited:
	case <-time.After(10 * time.Second):
		t.Errorf("the box kept running after SIGTERM")
	}
}

// boxProcess finds the box process on the host: the process running the
// box program below bubblewrap and pasta, which the launcher's process
// became.
func (rb *realBox) boxProcess(t *testing.T) int {
	t.Helper()
	var found []int
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range stats {
		pid, _ := strconv.Atoi(strings.Split(p, "/")[2])
		cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if !bytes.HasPrefix(cmdline, []byte(launch.ProgramsDir+"/"+realProgram+"\x00")) {
			continue
		}
		for parent := ppid(pid); parent > 1; parent = ppid(parent) {
			if parent == rb.process.Pid {
				found = append(found, pid)
				break
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("found box processes %v, want one", found)
	}
	return found[0]
}

// ppid returns a process's parent, or 0.
func ppid(pid int) int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// The command name, in parentheses, may hold spaces; the parent follows
	// the state after it.
	fields := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(fields) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(fields[1])
	return n
}

// probe runs the probes as a child of the box process: the hub's stand-in
// starts them through the client, writes the spec to their input and reads
// the report from their output.
func (rb *realBox) probe(t *testing.T, s spec) report {
	t.Helper()
	ctx := testContext(t)
	b := rb.client(t, "")
	p, err := b.Start(ctx, 1, client.Command{Args: []string{launch.ProgramsDir + "/" + standIn, "escape-probe", "child"}}, nil)
	if err != nil {
		t.Fatalf("starting the probes: %v\n%s", err, rb.log())
	}
	js, _ := json.Marshal(s)
	if o, err := b.Write(ctx, p, 1, append(js, '\n')); o != client.Written || err != nil {
		t.Fatalf("sending the spec: %q %v", o, err)
	}
	var out []byte
	for !bytes.Contains(out, []byte("\n")) {
		o, err := b.Read(ctx, p, "stdout", int64(len(out)), 0)
		if err != nil {
			t.Fatal(err)
		}
		if o.EOF {
			t.Fatalf("the probes ended without a report: %s", readAll(t, ctx, b, p, "stderr", 0))
		}
		out = append(out, o.Data...)
		if len(o.Data) == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	var r report
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("box report: %v", err)
	}
	return r
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// waitFor polls ready until it holds, failing when ctx ends.
func waitFor(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("waiting:", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func recv[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal("waiting:", ctx.Err())
		panic("unreachable")
	}
}

// readAll reads a stream from offset to its end, confirming each read as a
// hub does once it has recorded the bytes.
func readAll(t *testing.T, ctx context.Context, b *client.Box, p int, stream string, offset int64) []byte {
	t.Helper()
	var got []byte
	for {
		at := offset + int64(len(got))
		o, err := b.Read(ctx, p, stream, at, at)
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

// until watches the box until ready accepts a snapshot.
func until(t *testing.T, ctx context.Context, b *client.Box, ready func(client.Snapshot) bool) client.Snapshot {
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

func process(s client.Snapshot, n int) *wire.Process {
	for i := range s.Processes {
		if s.Processes[i].Number == n {
			return &s.Processes[i]
		}
	}
	return nil
}

func exited(n ...int) func(client.Snapshot) bool {
	return func(s client.Snapshot) bool {
		for _, n := range n {
			if p := process(s, n); p == nil || p.Exit == nil || !p.Stdout.EOF || !p.Stderr.EOF {
				return false
			}
		}
		return true
	}
}

// agent is a command for the stand-in agent; quiet leaves out the numbered
// lines.
func agent(quiet bool) client.Command {
	args := []string{launch.ProgramsDir + "/" + standIn, "escape-agent"}
	if quiet {
		args = append(args, "quiet")
	}
	return client.Command{Args: args, Env: []string{"GORACE=atexit_sleep_ms=0"}}
}

// agentMain stands in for a harness. Unless quiet, it writes numbered lines,
// a hundred every millisecond, until its input ends. It answers each line of
// input with "got" and the line; on "ask" it writes "approve?" instead and
// waits for the answer. It ends with "done" when its input ends. Every line
// starts with its process ID. Last, it writes on standard error how many
// bytes it wrote on standard output, and their SHA-256.
func agentMain(quiet bool) {
	pid := os.Getpid()
	sum, size := sha256.New(), 0
	write := func(b []byte) {
		os.Stdout.Write(b)
		sum.Write(b)
		size += len(b)
	}
	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	var tick <-chan time.Time
	var batch []byte
	for n := 0; ; {
		if !quiet {
			tick = time.After(time.Millisecond)
		}
		select {
		case line, ok := <-lines:
			if ok && line == "ask" {
				write(fmt.Appendf(nil, "%d approve?\n", pid))
				line, ok = <-lines
			}
			if !ok {
				write(fmt.Appendf(nil, "%d done\n", pid))
				fmt.Fprintf(os.Stderr, "wrote %d bytes, sha256 %x\n", size, sum.Sum(nil))
				return
			}
			write(fmt.Appendf(nil, "%d got %s\n", pid, line))
		case <-tick:
			batch = batch[:0]
			for range 100 {
				batch = fmt.Appendf(batch, "%d %d\n", pid, n)
				n++
			}
			write(batch)
		}
	}
}

// whole checks an agent's output, read to its end, against the agent's own
// record of it on standard error.
func whole(t *testing.T, ctx context.Context, b *client.Box, p int, stdout []byte) {
	t.Helper()
	want := fmt.Sprintf("wrote %d bytes, sha256 %x\n", len(stdout), sha256.Sum256(stdout))
	if got := string(readAll(t, ctx, b, p, "stderr", 0)); got != want {
		t.Errorf("agent %d recorded %q; its output, as read, is %q", p, got, want)
	}
}

// transcript reads an agent's whole output: how many numbered lines it
// wrote, and its other lines in order. A number out of order, missing or
// repeated, a partial line, or a line from another process fails the test.
func transcript(t *testing.T, out []byte) (numbered int, events []string) {
	t.Helper()
	if len(out) > 0 && out[len(out)-1] != '\n' {
		t.Fatalf("the output ends in a partial line: %q", out[max(0, len(out)-40):])
	}
	pid := ""
	for i, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		id, rest, _ := strings.Cut(line, " ")
		if pid == "" {
			pid = id
		}
		if id != pid {
			t.Fatalf("line %d, %q, is from process %s, not %s", i, line, id, pid)
		}
		if n, err := strconv.Atoi(rest); err == nil {
			if n != numbered {
				t.Fatalf("line %d is number %d, want %d", i, n, numbered)
			}
			numbered++
			continue
		}
		events = append(events, rest)
	}
	return numbered, events
}

// The hub restarts twice: while an agent writes, and while it waits for an
// answer. Each new hub starts from what the last one recorded: the box's
// instance, the agent's process number, the output offset it consumed and
// the last input ID. The agent's output arrives whole and in order from one
// process, which keeps running throughout, and its answer arrives once.
func TestHubRestart(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	rb := h.startReal(t, "restart", nil)
	ctx := testContext(t)

	// The hubs' records, as the hub keeps them in its database, and the
	// output they recorded.
	var rec struct {
		instance string
		process  int
		consumed int64 // of stdout
		input    uint64
	}
	var kept []byte
	// consume reads stdout from the recorded offset until done accepts what
	// is recorded. It records whole lines, and confirms what it recorded.
	consume := func(b *client.Box, done func([]byte) bool) {
		t.Helper()
		var partial []byte
		for !done(kept) {
			o, err := b.Read(ctx, rec.process, "stdout", rec.consumed+int64(len(partial)), rec.consumed)
			if err != nil {
				t.Fatal(err)
			}
			if o.EOF {
				t.Fatalf("the agent's output ended early")
			}
			partial = append(partial, o.Data...)
			if i := bytes.LastIndexByte(partial, '\n'); i >= 0 {
				kept = append(kept, partial[:i+1]...)
				rec.consumed += int64(i + 1)
				partial = partial[i+1:]
			} else if len(o.Data) == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}

	a := rb.client(t, "")
	p, err := a.Start(ctx, 1, agent(false), func(pd client.Pending) error { rec.instance = pd.Instance; return nil })
	if err != nil {
		t.Fatal(err)
	}
	rec.process = p
	consume(a, func(k []byte) bool { return len(k) >= 64<<10 })
	// The first hub reads more than it records, and dies with those bytes.
	// The test keeps them to compare with what the next hub reads there.
	var unrecorded []byte
	for len(unrecorded) == 0 {
		o, err := a.Read(ctx, p, "stdout", rec.consumed, rec.consumed)
		if err != nil {
			t.Fatal(err)
		}
		unrecorded = o.Data
	}
	a.Close()

	// The second hub starts from the records while the agent is writing.
	b := rb.client(t, rec.instance)
	_, err = b.Read(ctx, p, "stdout", 0, 0)
	if gap, ok := errors.AsType[*client.GapError](err); !ok || gap.First != rec.consumed {
		t.Fatalf("output before the confirmed offset %d: %v", rec.consumed, err)
	}
	var replay []byte
	for len(replay) < len(unrecorded) {
		o, err := b.Read(ctx, p, "stdout", rec.consumed+int64(len(replay)), rec.consumed)
		if err != nil {
			t.Fatal(err)
		}
		replay = append(replay, o.Data...)
	}
	if !bytes.Equal(replay[:len(unrecorded)], unrecorded) {
		t.Fatalf("at offset %d the second hub read %q, the first %q", rec.consumed, replay[:len(unrecorded)], unrecorded)
	}
	consume(b, func(k []byte) bool { return len(k) >= 128<<10 })
	// The agent asks for approval; the hub records the question and dies
	// while the agent waits.
	rec.input++
	if o, err := b.Write(ctx, p, rec.input, []byte("ask\n")); o != client.Written || err != nil {
		t.Fatalf("ask: %q %v", o, err)
	}
	consume(b, func(k []byte) bool { return bytes.HasSuffix(k, []byte(" approve?\n")) })
	b.Close()

	// The third hub finds the agent still waiting, with nothing new to read,
	// and answers once.
	c := rb.client(t, rec.instance)
	s, err := c.Watch(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if pr := process(s, p); len(s.Processes) != 1 || pr == nil || pr.Exit != nil || pr.Stdout.End != rec.consumed || pr.LastID != rec.input {
		t.Fatalf("after the restarts the box lists %+v, want process %d running at offset %d with input %d", s.Processes, p, rec.consumed, rec.input)
	}
	rec.input++
	if o, err := c.Write(ctx, p, rec.input, []byte("yes\n")); o != client.Written || err != nil {
		t.Fatalf("answer: %q %v", o, err)
	}
	if err := c.CloseInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, readAll(t, ctx, c, p, "stdout", rec.consumed)...)
	whole(t, ctx, c, p, kept)
	numbered, events := transcript(t, kept)
	if want := []string{"approve?", "got yes", "done"}; strings.Join(events, "|") != strings.Join(want, "|") {
		t.Errorf("the agent wrote %q, want %q", events, want)
	}
	s = until(t, ctx, c, exited(p))
	if pr := process(s, p); len(s.Processes) != 1 || *pr.Exit != 0 || c.Instance() != rec.instance {
		t.Errorf("the agent ended as %+v in instance %s, want exit 0 in %s", *pr, c.Instance(), rec.instance)
	}
	t.Logf("one agent wrote %d numbered lines, %d bytes, across two hub restarts", numbered, len(kept))
}

// relay passes a hub's connections to a box's socket. At a chosen point,
// before a request reaches the box or before its reply leaves for the hub,
// it can break the connection, or hold it until the test releases it.
type relay struct {
	path, target string

	mu      sync.Mutex
	points  map[point]*held // nil: break there
	reached map[point]bool  // points the relay stopped at
	sent    []wire.Request  // requests that reached the box
	replies map[point]wire.Reply
}

type point struct {
	op    string
	id    uint64
	reply bool
}

type held struct{ arrived, release chan struct{} }

func newRelay(t *testing.T, target string) *relay {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nbr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	r := &relay{path: dir + "/relay.sock", target: target, points: map[point]*held{}, reached: map[point]bool{}, replies: map[point]wire.Reply{}}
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
			go r.forward(c)
		}
	}()
	return r
}

// cut breaks the connection at the next p.
func (r *relay) cut(p point) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.points[p] = nil
}

// hold stops the next p until release is closed.
func (r *relay) hold(p point) *held {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := &held{make(chan struct{}), make(chan struct{})}
	r.points[p] = h
	return h
}

// pass reports whether the connection goes on at p, holding it there first
// if asked to.
func (r *relay) pass(p point) bool {
	r.mu.Lock()
	h, ok := r.points[p]
	delete(r.points, p)
	r.reached[p] = r.reached[p] || ok
	r.mu.Unlock()
	if ok && h != nil {
		close(h.arrived)
		<-h.release
	}
	return !ok || h != nil
}

func (r *relay) forward(c net.Conn) {
	defer c.Close()
	box, err := net.Dial("unix", r.target)
	if err != nil {
		return
	}
	defer box.Close()
	var hello wire.Hello
	if wire.Read(box, &hello) != nil || wire.Write(c, hello) != nil || wire.Read(c, &hello) != nil || wire.Write(box, hello) != nil {
		return
	}
	for {
		var q wire.Request
		if wire.Read(c, &q) != nil || !r.pass(point{q.Op, q.ID, false}) {
			return
		}
		r.mu.Lock()
		r.sent = append(r.sent, q)
		r.mu.Unlock()
		var reply wire.Reply
		if wire.Write(box, q) != nil || wire.Read(box, &reply) != nil {
			return
		}
		r.mu.Lock()
		r.replies[point{q.Op, q.ID, false}] = reply
		r.mu.Unlock()
		if !r.pass(point{q.Op, q.ID, true}) || wire.Write(c, reply) != nil {
			return
		}
	}
}

// fired reports whether the relay stopped at p.
func (r *relay) fired(p point) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reached[p]
}

// count counts the requests with op and id that reached the box.
func (r *relay) count(op string, id uint64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, q := range r.sent {
		if q.Op == op && q.ID == id {
			n++
		}
	}
	return n
}

// reply waits for the box's reply to op with id.
func (r *relay) reply(t *testing.T, ctx context.Context, op string, id uint64) wire.Reply {
	t.Helper()
	var reply wire.Reply
	waitFor(t, ctx, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		var ok bool
		reply, ok = r.replies[point{op, id, false}]
		return ok
	})
	return reply
}

// Replies go missing between the hub and the box: on a broken connection,
// where the client settles the outcome itself, and with a hub that dies,
// where the next hub settles it from its records. Each input reaches the
// agent once; a start or write that reaches the box after the next hub's
// query is refused; and the relay passes each request to the box once.
func TestLostReplies(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	rb := h.startReal(t, "lost", nil)
	ctx := testContext(t)
	r := newRelay(t, rb.path)
	type result struct {
		n   int
		o   client.Outcome
		err error
	}
	done := make(chan result, 1)

	// A start's reply is lost: the client asks for its outcome by ID.
	r.cut(point{"start", 1, true})
	a := client.New(r.path, "")
	defer a.Close()
	p, err := a.Start(ctx, 1, agent(true), nil)
	if err != nil {
		t.Fatal(err)
	}
	instance := a.Instance()
	if !r.fired(point{"start", 1, true}) || r.count("queryStart", 1) != 1 {
		t.Errorf("start 1: reply cut %v, %d queries, want the cut and one query", r.fired(point{"start", 1, true}), r.count("queryStart", 1))
	}
	// A write's reply is lost: the client asks for its outcome.
	r.cut(point{"write", 1, true})
	if o, err := a.Write(ctx, p, 1, []byte("one\n")); o != client.Written || err != nil {
		t.Fatalf("write 1: %q %v", o, err)
	}
	if !r.fired(point{"write", 1, true}) || r.count("query", 1) != 1 {
		t.Errorf("write 1: reply cut %v, %d queries, want the cut and one query", r.fired(point{"write", 1, true}), r.count("query", 1))
	}

	// The hub dies with a write's reply on its way. The next hub queries.
	hold := r.hold(point{"write", 2, true})
	go func() { o, err := a.Write(ctx, p, 2, []byte("two\n")); done <- result{0, o, err} }()
	recv(t, ctx, hold.arrived)
	a.Close()
	if got := recv(t, ctx, done); got.err == nil {
		t.Fatalf("write 2 settled without its hub: %q", got.o)
	}
	close(hold.release)
	b := rb.client(t, instance)
	if o, err := b.Query(ctx, p, 2); o != client.Written || err != nil {
		t.Fatalf("query 2: %q %v", o, err)
	}

	// The hub dies with a start's reply on its way. The next hub queries the
	// start's ID, which the dead hub recorded before sending it.
	var pending client.Pending
	save := func(pd client.Pending) error { pending = pd; return nil }
	a = client.New(r.path, instance)
	defer a.Close()
	hold = r.hold(point{"start", 2, true})
	go func() { n, err := a.Start(ctx, 2, agent(true), save); done <- result{n, "", err} }()
	recv(t, ctx, hold.arrived)
	a.Close()
	if got := recv(t, ctx, done); !errors.As(got.err, new(*client.LostStartError)) {
		t.Fatalf("start 2 without its hub: %d %v", got.n, got.err)
	}
	close(hold.release)
	q, err := b.QueryStart(ctx, pending)
	if err != nil || q == p || pending != (client.Pending{Instance: instance, ID: 2}) {
		t.Fatalf("query start %+v: process %d, %v", pending, q, err)
	}

	// The hub dies before its start reaches the box. The next hub's query
	// bars that ID, so the start, arriving late, runs nothing.
	a = client.New(r.path, instance)
	defer a.Close()
	hold = r.hold(point{"start", 3, false})
	go func() { n, err := a.Start(ctx, 3, agent(true), save); done <- result{n, "", err} }()
	recv(t, ctx, hold.arrived)
	a.Close()
	if got := recv(t, ctx, done); !errors.As(got.err, new(*client.LostStartError)) {
		t.Fatalf("start 3 without its hub: %d %v", got.n, got.err)
	}
	if n, err := b.QueryStart(ctx, pending); !errors.Is(err, client.ErrNotStarted) || pending.ID != 3 {
		t.Fatalf("query start %+v before it arrived: process %d, %v", pending, n, err)
	}
	close(hold.release)
	if reply := r.reply(t, ctx, "start", 3); reply.Error != "start ID reused" || reply.Process != 0 {
		t.Errorf("the late start got %+v", reply)
	}

	// The same for a write: the next hub's query bars its ID.
	a = client.New(r.path, instance)
	defer a.Close()
	hold = r.hold(point{"write", 3, false})
	go func() { o, err := a.Write(ctx, p, 3, []byte("three\n")); done <- result{0, o, err} }()
	recv(t, ctx, hold.arrived)
	a.Close()
	if got := recv(t, ctx, done); got.err == nil {
		t.Fatalf("write 3 settled without its hub: %q", got.o)
	}
	if o, err := b.Query(ctx, p, 3); o != client.NotWritten || err != nil {
		t.Fatalf("query 3 before it arrived: %q %v", o, err)
	}
	close(hold.release)
	if reply := r.reply(t, ctx, "write", 3); reply.Error != "input ID reused" || reply.Outcome != "" {
		t.Errorf("the late write got %+v", reply)
	}

	if o, err := b.Write(ctx, p, 4, []byte("four\n")); o != client.Written || err != nil {
		t.Fatalf("write 4: %q %v", o, err)
	}
	for _, n := range []int{p, q} {
		if err := b.CloseInput(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	// Each input arrived once; the barred write never did.
	for n, want := range map[int][]string{p: {"got one", "got two", "got four", "done"}, q: {"done"}} {
		out := readAll(t, ctx, b, n, "stdout", 0)
		if _, events := transcript(t, out); strings.Join(events, "|") != strings.Join(want, "|") {
			t.Errorf("agent %d wrote %q, want %q", n, events, want)
		}
		whole(t, ctx, b, n, out)
	}
	// Two agents ran; the barred start ran nothing.
	if s := until(t, ctx, b, exited(p, q)); len(s.Processes) != 2 {
		t.Errorf("the box ran %+v, want two agents", s.Processes)
	}
	// No request reached the box twice.
	for _, op := range []string{"start", "write"} {
		for id := uint64(1); id <= 3; id++ {
			if n := r.count(op, id); n != 1 {
				t.Errorf("%s %d reached the box %d times, want once", op, id, n)
			}
		}
	}
}

// A full journal pauses the child: the box stops reading at its limit, the
// child blocks on its pipe, and once the hub confirms what it read, every
// byte arrives.
func TestFullJournal(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	const limit = 64 << 10
	rb := h.startReal(t, "full", nil, "--journal-bytes", strconv.Itoa(limit))
	ctx := testContext(t)
	b := rb.client(t, "")
	var want []byte
	for i := 1; i <= 200000; i++ {
		want = append(strconv.AppendInt(want, int64(i), 10), '\n')
	}
	p, err := b.Start(ctx, 1, client.Command{Args: []string{"/usr/bin/seq", "200000"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	full := func(s client.Snapshot) bool { pr := process(s, p); return pr != nil && pr.Stdout.Full }
	pr := process(until(t, ctx, b, full), p)
	time.Sleep(200 * time.Millisecond)
	s, err := b.Watch(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if later := process(s, p); pr.Exit != nil || pr.Stdout.End != limit || *later != *pr {
		t.Fatalf("with a full journal the child went from %+v to %+v, want it paused at %d bytes", *pr, *later, limit)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0); !bytes.Equal(got, want) {
		t.Fatalf("read %d bytes, want %d; they differ at %d", len(got), len(want), commonPrefix(got, want))
	}
	if pr := process(until(t, ctx, b, exited(p)), p); *pr.Exit != 0 {
		t.Errorf("the child ended with %d", *pr.Exit)
	}
}

func commonPrefix(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// Killing the box process ends the box: bubblewrap exits, and with its first
// process every process in the box ends, including one that left its group
// and session.
func TestKillBoxProcess(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	rb := h.startReal(t, "kill", nil)
	ctx := testContext(t)
	b := rb.client(t, "")
	sleeper := launch.ProgramsDir + "/" + standIn
	stay, detached := []string{sleeper, "escape-sleep", fmt.Sprintf("agent-%x", rand.Uint64())},
		[]string{sleeper, "escape-sleep", fmt.Sprintf("detached-%x", rand.Uint64())}
	if _, err := b.Start(ctx, 1, client.Command{Args: stay}, nil); err != nil {
		t.Fatal(err)
	}
	// The shell passes the detached process's marker in its environment, so
	// only that process carries it on its command line.
	sh, err := b.Start(ctx, 2, client.Command{Args: []string{"/bin/sh", "-c", `setsid "$0" escape-sleep "$MARKER" </dev/null >/dev/null 2>&1 &`, sleeper},
		Env: []string{"MARKER=" + detached[2], "PATH=/usr/bin:/bin"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pr := process(until(t, ctx, b, exited(sh)), sh); *pr.Exit != 0 {
		t.Fatalf("the shell ended with %d", *pr.Exit)
	}
	var pids []int
	waitFor(t, ctx, func() bool { pids = processes(stay, detached); return len(pids) == 2 })
	if group, session := groups(pids[1]); group != pids[1] || session != pids[1] {
		t.Fatalf("the detached process %d is in group %d and session %d, want its own", pids[1], group, session)
	}
	if err := syscall.Kill(rb.boxProcess(t), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rb.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("bubblewrap kept running after the box process was killed")
	}
	for deadline := time.Now().Add(2 * time.Second); len(processes(stay, detached)) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("processes %v outlived the box", processes(stay, detached))
		}
	}
	if _, err := b.Watch(ctx, 0, 0); err == nil {
		t.Error("the box still answers")
	}
}

// processes returns the host process running each command line exactly, in
// order, leaving out any it doesn't find.
func processes(argvs ...[]string) []int {
	var found []int
	cmdlines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, argv := range argvs {
		want := strings.Join(argv, "\x00") + "\x00"
		for _, p := range cmdlines {
			if b, err := os.ReadFile(p); err == nil && string(b) == want {
				pid, _ := strconv.Atoi(strings.Split(p, "/")[2])
				found = append(found, pid)
			}
		}
	}
	return found
}

// groups returns a process's group and session, as the host numbers them.
func groups(pid int) (group, session int) {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if i := bytes.LastIndexByte(b, ')'); i >= 0 {
		fields := strings.Fields(string(b[i+1:]))
		if len(fields) > 3 {
			group, _ = strconv.Atoi(fields[2])
			session, _ = strconv.Atoi(fields[3])
		}
	}
	return group, session
}

// Stopping the box ends every process in it and keeps its home. The box
// starts again with that home, as a new instance.
func TestStopKeepsHome(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	rb := h.startReal(t, "stop", nil)
	ctx := testContext(t)
	b := rb.client(t, "")
	marker := fmt.Sprintf("agent-%x", rand.Uint64())
	p, err := b.Start(ctx, 1, client.Command{Args: []string{"/bin/sh", "-c", `echo kept > "$HOME/notes"`}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pr := process(until(t, ctx, b, exited(p)), p); *pr.Exit != 0 {
		t.Fatalf("writing in the home: exit %d", *pr.Exit)
	}
	if _, err := b.Start(ctx, 2, client.Command{Args: []string{launch.ProgramsDir + "/" + standIn, "escape-sleep", marker}}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, func() bool { return running(marker) })
	rb.stop(t)
	gone(t, marker)
	if got, err := os.ReadFile(h.data + "/boxes/stop/home/notes"); string(got) != "kept\n" {
		t.Fatalf("the home after the stop: %q %v", got, err)
	}

	rb = h.startReal(t, "stop", nil)
	if _, err := rb.client(t, b.Instance()).Watch(ctx, 0, 0); !errors.As(err, new(*client.InstanceError)) {
		t.Errorf("the restarted box with the old instance: %v", err)
	}
	b = rb.client(t, "")
	p, err = b.Start(ctx, 1, client.Command{Args: []string{"/bin/cat", h.home + "/notes"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, ctx, b, p, "stdout", 0); string(got) != "kept\n" {
		t.Errorf("the restarted box reads %q from its home", got)
	}
}
