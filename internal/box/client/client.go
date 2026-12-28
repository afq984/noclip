// Package client drives one box process over its socket. It knows no harness
// and keeps no records: callers persist the instance, consumed offsets, input
// IDs and start IDs.
//
// A Box normally shares one connection for control and reads, one to watch,
// one for starts and one to write each child's input. Every connection checks
// the box's instance, so a replaced box process is reported, never mistaken
// for a reconnect.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/wire"
)

// Box is a client for one box socket and the box's single issuer of starts.
// It is safe for concurrent use.
type Box struct {
	path                string
	ctl, watch, starter *line
	startOpen           Pending // a start with no settled outcome, guarded by starter's turn

	mu        sync.Mutex // guards the fields below
	instance  string
	canAttach bool
	closed    bool
	conns     map[net.Conn]bool // every open socket, from dial on
	writers   map[int]*writer
}

// New returns a client for the box socket at path. Pass the instance recorded
// from an earlier connection, or "" for a box never contacted.
func New(path, instance string) *Box {
	return &Box{path: path, ctl: newLine(), watch: newLine(), starter: newLine(),
		instance: instance, conns: make(map[net.Conn]bool), writers: make(map[int]*writer)}
}

// Instance returns the box's instance once known. Record it for New.
func (b *Box) Instance() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.instance
}

// Close closes every socket, including those still shaking hands, failing
// calls in progress. Later calls fail without connecting.
func (b *Box) Close() error {
	b.mu.Lock()
	b.closed = true
	conns := b.conns
	b.conns = nil
	b.mu.Unlock()
	for c := range conns {
		c.Close()
	}
	return nil
}

// own registers c for Close, or closes it if Close came first.
func (b *Box) own(c net.Conn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		c.Close()
		return false
	}
	b.conns[c] = true
	return true
}

func (b *Box) disown(c net.Conn) {
	b.mu.Lock()
	delete(b.conns, c)
	b.mu.Unlock()
	c.Close()
}

// InstanceError reports a different box process behind the socket. Process
// numbers, request IDs and offsets from the old instance mean nothing to it.
type InstanceError struct{ Want, Got string }

func (e *InstanceError) Error() string {
	return fmt.Sprintf("box instance changed from %s to %s", e.Want, e.Got)
}

// VersionError reports a box that speaks another protocol version. The box
// needs a restart.
type VersionError struct{ Version int }

func (e *VersionError) Error() string {
	return fmt.Sprintf("box speaks protocol version %d, not %d", e.Version, wire.Version)
}

// ReplyError is an error the box returned. Its message is box data.
type ReplyError struct{ Op, Message string }

func (e *ReplyError) Error() string {
	return fmt.Sprintf("box %s: %.300q", e.Op, e.Message)
}

func refused(op string, r wire.Reply) error {
	if r.Error != "" {
		return &ReplyError{op, r.Error}
	}
	return nil
}

func unknownProcess(err error) bool {
	r, ok := errors.AsType[*ReplyError](err)
	return ok && r.Message == "unknown process"
}

// GapError reports output the box can't return from Offset. Either the box
// released it (Reason is empty, and First is the earliest offset it holds),
// or its journal failed with Reason.
type GapError struct {
	Offset, First int64
	Reason        string
}

func (e *GapError) Error() string {
	return fmt.Sprintf("box output gap at %d, first held %d %.300q", e.Offset, e.First, e.Reason)
}

var (
	// ErrProtocol reports a reply that breaks the protocol.
	ErrProtocol = errors.New("box protocol violation")
	// ErrUnresolved reports a request refused because an earlier ID has no
	// settled outcome. Query that ID.
	ErrUnresolved = errors.New("box request outcome unresolved")
)

// line is a connection that carries one request at a time. Whoever holds the
// turn owns conn.
type line struct {
	turn chan struct{}
	conn net.Conn
}

func newLine() *line { return &line{turn: make(chan struct{}, 1)} }

// acquire takes the turn, then checks ctx, so a canceled call starts no I/O.
func acquire(ctx context.Context, turn chan struct{}) error {
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-turn
		return err
	}
	return nil
}

// exchange runs f on c within ctx. A cancellation can't touch c once f has
// returned, and a deadline it set just before is replaced by the next exchange.
func exchange(ctx context.Context, c net.Conn, f func() error) error {
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(deadline); err != nil {
		return err
	}
	var mu sync.Mutex
	finished := false
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if !finished {
			c.SetDeadline(time.Unix(1, 0))
		}
	})
	defer stop()
	err := f()
	mu.Lock()
	finished = true
	mu.Unlock()
	if err == nil {
		return nil
	}
	cause := ctx.Err()
	if d, ok := ctx.Deadline(); cause == nil && ok && !time.Now().Before(d) {
		cause = context.DeadlineExceeded
	}
	if cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

// dial connects and shakes hands: the box's Hello first, then the client's
// with the instance it expects. Close can end it at any point.
func (b *Box) dial(ctx context.Context) (net.Conn, error) {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return nil, net.ErrClosed
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", b.path)
	if err != nil {
		return nil, err
	}
	if !b.own(c) {
		return nil, net.ErrClosed
	}
	err = exchange(ctx, c, func() error {
		var h wire.Hello
		if err := wire.Read(c, &h); err != nil {
			return err
		}
		if h.Version != wire.Version {
			return &VersionError{h.Version}
		}
		if !h.ValidInstance() {
			return fmt.Errorf("%w: invalid instance name (want 26 characters from A-Z and 2-7)", ErrProtocol)
		}
		b.mu.Lock()
		want := b.instance
		if want == "" || want == h.Instance {
			b.canAttach = slices.Contains(h.Can, wire.CanAttach)
		}
		if want == "" {
			b.instance = h.Instance
		}
		b.mu.Unlock()
		if want != "" && want != h.Instance {
			return &InstanceError{Want: want, Got: h.Instance}
		}
		return wire.Write(c, wire.Hello{Version: wire.Version, Instance: want})
	})
	if err != nil {
		b.disown(c)
		return nil, err
	}
	return c, nil
}

// connect dials l if it has no connection. The caller holds l's turn. After
// Close it fails even with a cached connection.
func (b *Box) connect(ctx context.Context, l *line) error {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return net.ErrClosed
	}
	if l.conn != nil {
		return nil
	}
	c, err := b.dial(ctx)
	l.conn = c
	return err
}

// countConn counts the bytes written, to tell a request the box never saw.
type countConn struct {
	net.Conn
	n int
}

func (c *countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.n += n
	return n, err
}

// send sends q on l, whose turn the caller holds, and reads the reply. It
// reports whether any of q left the client. A failure once q is under way
// drops the connection, since its framing is then unknown.
func (b *Box) send(ctx context.Context, l *line, q wire.Request) (r wire.Reply, sent bool, err error) {
	if err := b.connect(ctx, l); err != nil {
		return r, false, err
	}
	if err := ctx.Err(); err != nil {
		return r, false, err
	}
	c, w := l.conn, &countConn{Conn: l.conn}
	err = exchange(ctx, c, func() error {
		if err := wire.Write(w, q); err != nil {
			return err
		}
		return wire.Read(c, &r)
	})
	if err != nil && (w.n > 0 || !errors.Is(err, wire.ErrSize)) {
		b.disown(c)
		l.conn = nil
	}
	return r, w.n > 0, err
}

// call takes a turn on l and sends q. Its error is the transport's; the reply
// may still carry the box's.
func (b *Box) call(ctx context.Context, l *line, q wire.Request) (wire.Reply, error) {
	if q.Op == "close" {
		select {
		case l.turn <- struct{}{}:
		default:
			// A blocked Query must not keep CloseInput from reaching the box.
			var spare line
			r, _, err := b.send(ctx, &spare, q)
			if spare.conn != nil {
				b.disown(spare.conn)
			}
			return r, err
		}
	} else if err := acquire(ctx, l.turn); err != nil {
		return wire.Reply{}, err
	}
	defer func() { <-l.turn }()
	r, _, err := b.send(ctx, l, q)
	return r, err
}

func (b *Box) do(ctx context.Context, q wire.Request) error {
	r, err := b.call(ctx, b.ctl, q)
	if err == nil {
		err = refused(q.Op, r)
	}
	return err
}

func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Snapshot is one full scan of the box's processes, in number order.
type Snapshot struct {
	Counter   uint64 // the first page's change counter
	Processes []wire.Process
}

// Watch waits up to timeout, at most a minute, for the box's change counter to
// pass since, then lists every process, paging by process number. It has a
// connection of its own. Pass the returned counter to the next Watch: the box
// took it before the scan, so a change during the scan wakes that wait.
func (b *Box) Watch(ctx context.Context, since uint64, timeout time.Duration) (Snapshot, error) {
	q := wire.Request{Op: "list", Since: since, TimeoutMS: timeout.Milliseconds()}
	var s Snapshot
	for {
		r, err := b.call(ctx, b.watch, q)
		if err == nil {
			err = refused("list", r)
		}
		if err != nil {
			return Snapshot{}, err
		}
		if q.After == 0 {
			s.Counter = r.Counter
		}
		last := q.After
		for _, p := range r.Processes {
			if p.Number <= last {
				return Snapshot{}, fmt.Errorf("%w: process %d listed after %d", ErrProtocol, p.Number, last)
			}
			last = p.Number
		}
		s.Processes = append(s.Processes, r.Processes...)
		if !r.More {
			return s, nil
		}
		if last == q.After {
			return Snapshot{}, fmt.Errorf("%w: an empty page promised more", ErrProtocol)
		}
		// Later pages never wait, and their counters are newer than the scan.
		q = wire.Request{Op: "list", After: last}
	}
}

// Output is one read of a stream.
type Output struct {
	Data  []byte // up to 64 KiB from the requested offset
	First int64  // the earliest offset the box still holds
	EOF   bool   // the stream ended at the requested offset
	Full  bool   // the box paused reading at its journal cap or for a storage retry
}

// Read returns output of stream ("stdout" or "stderr") from offset, and lets
// the box release the bytes before consumed, which can't pass offset. Record
// consumed before passing it, and after a reconnect or restart read from the
// recorded consumed offset. Output the box no longer holds is a *GapError.
func (b *Box) Read(ctx context.Context, process int, stream string, offset, consumed int64) (Output, error) {
	q := wire.Request{Op: "read", Process: process, Stream: stream, Offset: offset, Consumed: consumed}
	r, err := b.call(ctx, b.ctl, q)
	if err != nil {
		return Output{}, err
	}
	if r.Error == "gap" || strings.HasPrefix(r.Error, "gap: ") {
		return Output{}, &GapError{Offset: offset, First: r.First, Reason: strings.TrimPrefix(r.Error[3:], ": ")}
	}
	if err := refused("read", r); err != nil {
		return Output{}, err
	}
	return Output{Data: r.Data, First: r.First, EOF: r.EOF, Full: r.Full}, nil
}

// Outcome is the box's answer for an input ID.
type Outcome string

const (
	Written    Outcome = "written"    // every byte reached the child's pipe
	NotWritten Outcome = "notWritten" // no byte was written, and none will be under this ID
	Unknown    Outcome = "unknown"    // a partial write, or an outcome the box no longer holds
)

// inputResult reads a write or query reply that isn't pending or busy. An
// unsettled reply leaves the ID's fate open: a refused query says nothing
// about the write, and a malformed reply nothing at all.
func inputResult(op string, r wire.Reply) (o Outcome, settled bool, err error) {
	err = refused(op, r)
	switch o := Outcome(r.Outcome); {
	case o == Written || o == NotWritten || o == Unknown:
		return o, true, err
	case o != "" || err == nil:
		return "", false, fmt.Errorf("%w: %s outcome %q", ErrProtocol, op, r.Outcome)
	}
	// A refused write wrote nothing under its ID. An absent process ends it.
	return "", op == "write" || unknownProcess(err), err
}

// writer carries one child's input. Each write or query that may reserve an
// ID holds its turn throughout. open, guarded by Box.mu, is an ID that may
// have been sent and has no settled outcome.
type writer struct {
	line
	open uint64
}

// writer returns the child's writer, creating it only for a live call.
func (b *Box) writer(ctx context.Context, process int) (*writer, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, net.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w := b.writers[process]
	if w == nil {
		w = &writer{line: line{turn: make(chan struct{}, 1)}}
		b.writers[process] = w
	}
	return w, nil
}

// take returns the child's current writer with its turn held. Every turn
// taken here ends in release.
func (b *Box) take(ctx context.Context, process int) (*writer, error) {
	for {
		w, err := b.writer(ctx, process)
		if err != nil {
			return nil, err
		}
		select {
		case w.turn <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		b.mu.Lock()
		current := b.writers[process] == w
		b.mu.Unlock()
		if current && ctx.Err() == nil {
			return w, nil
		}
		b.release(process, w) // retired while queued, or canceled
		if current {
			return nil, ctx.Err()
		}
	}
}

// release ends a turn on w. Under the same lock as retire, it closes the
// socket of a retired writer, so one of the two always does.
func (b *Box) release(process int, w *writer) {
	b.mu.Lock()
	var c net.Conn
	if b.writers[process] != w {
		c, w.conn = w.conn, nil
	}
	<-w.turn
	b.mu.Unlock()
	if c != nil {
		b.disown(c)
	}
}

// retire drops w unless it was already replaced. If its turn is free, it
// closes the socket now; otherwise the holder's release does.
func (b *Box) retire(process int, w *writer) {
	b.mu.Lock()
	if b.writers[process] == w {
		delete(b.writers, process)
	}
	var c net.Conn
	select {
	case w.turn <- struct{}{}:
		c, w.conn = w.conn, nil
		<-w.turn
	default:
	}
	b.mu.Unlock()
	if c != nil {
		b.disown(c)
	}
}

func (b *Box) settle(process int, w *writer, id uint64, err error) {
	b.mu.Lock()
	if w.open == id {
		w.open = 0
	}
	b.mu.Unlock()
	if unknownProcess(err) {
		b.retire(process, w)
	}
}

// Write sends data as one message to a child's input under id. IDs increase
// for each child; record the ID and the message before calling. Writes to a
// child take turns on a connection of their own.
//
// If the reply is lost or unusable, Write queries the ID on the control
// connection and never sends the data again. Without an outcome, only a
// *ReplyError with Op "write" is the box's refusal, which wrote nothing.
// After any other error, including a refused query (Op "query"), the ID may
// be open: call Query for it. Until a query settles it, writes to the child
// fail with ErrUnresolved.
func (b *Box) Write(ctx context.Context, process int, id uint64, data []byte) (Outcome, error) {
	w, err := b.take(ctx, process)
	if err != nil {
		return "", err
	}
	defer b.release(process, w)
	b.mu.Lock()
	open := w.open
	if open == 0 {
		w.open = id
	}
	b.mu.Unlock()
	if open != 0 {
		return "", fmt.Errorf("%w: input %d", ErrUnresolved, open)
	}
	r, sent, err := b.send(ctx, &w.line, wire.Request{Op: "write", Process: process, ID: id, Data: data})
	if err != nil && !sent {
		b.settle(process, w, id, nil)
		return "", err
	}
	if err == nil && r.Outcome != "pending" {
		if o, settled, err := inputResult("write", r); settled {
			b.settle(process, w, id, err)
			return o, err
		}
	}
	return b.query(ctx, process, w, id, true)
}

// ErrPending is QueryNow's answer for an input whose write is still under way.
var ErrPending = errors.New("box input pending")

// Query returns the outcome of input id, waiting while a write is in
// progress. An ID the box never got is reserved by asking, so a delayed write
// under it can't land later: the answer is NotWritten.
//
// A query for the open ID goes ahead at once, even while its write blocks.
// Any other takes the child's turn and makes id the open one, so after a
// restart a failed query still bars newer IDs until one settles it.
func (b *Box) Query(ctx context.Context, process int, id uint64) (Outcome, error) {
	return b.ask(ctx, process, id, true)
}

// QueryNow is Query without the wait. After ErrPending the ID is still open.
func (b *Box) QueryNow(ctx context.Context, process int, id uint64) (Outcome, error) {
	return b.ask(ctx, process, id, false)
}

func (b *Box) ask(ctx context.Context, process int, id uint64, wait bool) (Outcome, error) {
	w, err := b.writer(ctx, process)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	open := w.open
	b.mu.Unlock()
	if open == 0 || open != id {
		if w, err = b.take(ctx, process); err != nil {
			return "", err
		}
		defer b.release(process, w)
		b.mu.Lock()
		open = w.open
		if open == 0 {
			w.open = id
		}
		b.mu.Unlock()
		if open != 0 && open != id {
			return "", fmt.Errorf("%w: input %d", ErrUnresolved, open)
		}
	}
	return b.query(ctx, process, w, id, wait)
}

func (b *Box) query(ctx context.Context, process int, w *writer, id uint64, wait bool) (Outcome, error) {
	for delay := time.Millisecond; ; delay = min(2*delay, time.Second) {
		r, err := b.call(ctx, b.ctl, wire.Request{Op: "query", Process: process, ID: id})
		if err != nil {
			return "", err
		}
		// "input busy": an earlier write is pending, and this ID isn't reserved yet.
		if !(r.Outcome == "pending" && r.Error == "" || r.Outcome == "" && r.Error == "input busy") {
			o, settled, err := inputResult("query", r)
			if settled {
				b.settle(process, w, id, err)
			}
			return o, err
		}
		if !wait {
			return "", ErrPending
		}
		if err := pause(ctx, delay); err != nil {
			return "", err
		}
	}
}

// CloseInput ends a child's input once the pipe drains. It uses the control
// connection or a temporary one to interrupt a blocked write, which then has
// the outcome Unknown, or NotWritten if no byte got through. Repeating it succeeds.
func (b *Box) CloseInput(ctx context.Context, process int) error {
	return b.do(ctx, wire.Request{Op: "close", Process: process})
}

// Forget discards an exited child's record and unread output, and closes its
// write connection. A child already forgotten is a *ReplyError, "unknown process".
func (b *Box) Forget(ctx context.Context, process int) error {
	err := b.do(ctx, wire.Request{Op: "forget", Process: process})
	if err == nil || unknownProcess(err) {
		b.mu.Lock()
		w := b.writers[process]
		b.mu.Unlock()
		if w != nil {
			b.retire(process, w)
		}
	}
	return err
}

// Left is what the box's ended processes left running, at most 22 pages of it,
// which is over 256 runs.
// A box that doesn't know the question answers with a ReplyError.
func (b *Box) Left(ctx context.Context) (all []wire.Left, err error) {
	q := wire.Request{Op: "left"}
	for range 22 {
		r, err := b.call(ctx, b.ctl, q)
		if err == nil {
			err = refused(q.Op, r)
		}
		if err != nil {
			return nil, err
		}
		all = append(all, r.Left...)
		if !r.More || len(r.Left) == 0 || r.Left[len(r.Left)-1].Process <= q.After {
			break
		}
		q.After = r.Left[len(r.Left)-1].Process
	}
	return all, nil
}

// EndLeft ends one row of what a process left, and all under it. A row that is
// no longer there counts as ended.
func (b *Box) EndLeft(ctx context.Context, process, pid int, start uint64) error {
	q := wire.Request{Op: "endLeft", Process: process, PID: pid, Start: start}
	r, err := b.call(ctx, b.ctl, q)
	if err == nil {
		err = refused(q.Op, r)
	}
	if err == nil && r.Outcome != "signalled" && r.Outcome != "gone" {
		err = fmt.Errorf("%w: endLeft outcome %.100q", ErrProtocol, r.Outcome)
	}
	return err
}

// Signal sends sig to a child, or with group to its process group. A group
// signal reaches members that outlive the leader, until Forget.
func (b *Box) Signal(ctx context.Context, process int, sig syscall.Signal, group bool) error {
	return b.do(ctx, wire.Request{Op: "signal", Process: process, Signal: int(sig), Group: group})
}

// Command is a child to start. The box looks up a bare name on its own PATH.
type Command struct {
	Args []string
	Env  []string // nil inherits the box process's environment; empty clears it
	Dir  string
}

func (cmd Command) validUTF8() bool {
	bad := func(s string) bool { return !utf8.ValidString(s) }
	return utf8.ValidString(cmd.Dir) && !slices.ContainsFunc(cmd.Args, bad) && !slices.ContainsFunc(cmd.Env, bad)
}

// Pending is a start that may have reached the box. Record it, with the job,
// before the start is sent.
type Pending struct {
	Instance string `json:"instance"`
	ID       uint64 `json:"id"`
}

// LostStartError reports a start that may have reached the box but has no
// settled outcome. Call QueryStart with Pending: until it settles, this Box
// starts nothing else.
type LostStartError struct {
	Pending Pending
	Err     error
}

func (e *LostStartError) Error() string {
	return fmt.Sprintf("box start %d outcome unsettled: %v", e.Pending.ID, e.Err)
}

func (e *LostStartError) Unwrap() error { return e.Err }

var (
	// ErrNotStarted means no child ran under the start ID.
	ErrNotStarted = errors.New("box child not started")
	// ErrStartUnknown means the box no longer holds the start's outcome.
	ErrStartUnknown = errors.New("box start outcome unknown")
)

// waiting reports a start or queryStart reply that asks to try later: the ID
// is pending, or for a query, an earlier start is.
func waiting(op string, r wire.Reply) bool {
	return r.Process == 0 && (r.Outcome == "pending" && r.Error == "" ||
		op == "queryStart" && r.Outcome == "" && r.Error == "start busy")
}

// startResult reads a start or queryStart reply that isn't waiting. The
// outcome comes before the error: a recorded failure carries both.
func startResult(op string, r wire.Reply) (n int, settled bool, err error) {
	err = refused(op, r)
	switch {
	case r.Outcome == "started" && r.Process > 0 && err == nil:
		return r.Process, true, nil
	case r.Outcome == "notStarted" && r.Process == 0:
		if err != nil {
			return 0, true, fmt.Errorf("%w: %w", ErrNotStarted, err)
		}
		return 0, true, ErrNotStarted
	case r.Outcome == "unknown" && r.Process == 0 && err == nil:
		return 0, true, ErrStartUnknown
	case r.Outcome == "" && r.Process == 0 && err != nil:
		// A refused start ran nothing under this request. A refused query
		// says nothing about the start.
		if op == "start" {
			return 0, true, fmt.Errorf("%w: %w", ErrNotStarted, err)
		}
		return 0, false, err
	}
	return 0, false, fmt.Errorf("%w: %s reply with outcome %q, process %d", ErrProtocol, op, r.Outcome, r.Process)
}

// Start starts a child under id and returns its process number. Starts take
// turns on a connection of their own. Once connected, Start gives save the
// Pending to record with the job, and if save fails it sends nothing.
//
// The caller must be the box's only issuer of starts: every start in the
// box, helpers included, goes through this Box. It allocates each ID durably,
// nonzero and higher than any used in this instance, never gives an ID to
// another job, and records each outcome before using a higher ID. save may be
// nil only if the caller recorded the ID, the job and the box's instance
// before calling.
//
// If the reply is lost or unusable, Start queries the ID and never sends the
// start again. Check errors in this order:
//   - *LostStartError: the child may be running; call QueryStart. It wraps
//     the transport or query error that left the start unsettled.
//   - ErrStartUnknown: the box no longer holds the outcome, and a child may
//     have run.
//   - Anything else matches ErrNotStarted: nothing ran under this request.
//     That covers a request that never left the client, the box's refusal
//     (a *ReplyError) and a recorded failure with its diagnostic.
func (b *Box) Start(ctx context.Context, id uint64, cmd Command, save func(Pending) error) (int, error) {
	n, p, err := b.start(ctx, id, cmd, save)
	if err != nil && p.ID == 0 && !errors.Is(err, ErrNotStarted) {
		err = fmt.Errorf("%w: %w", ErrNotStarted, err)
	}
	return n, err
}

// start returns the Pending once the request may have left the client.
func (b *Box) start(ctx context.Context, id uint64, cmd Command, save func(Pending) error) (int, Pending, error) {
	var none Pending
	if id == 0 {
		return 0, none, errors.New("box start: ID 0")
	}
	if !cmd.validUTF8() {
		return 0, none, errors.New("box start: invalid UTF-8")
	}
	if err := acquire(ctx, b.starter.turn); err != nil {
		return 0, none, err
	}
	defer func() { <-b.starter.turn }()
	if b.startOpen.ID != 0 {
		return 0, none, fmt.Errorf("%w: start %d", ErrUnresolved, b.startOpen.ID)
	}
	if err := b.connect(ctx, b.starter); err != nil {
		return 0, none, err
	}
	p := Pending{Instance: b.Instance(), ID: id}
	if save != nil {
		if err := save(p); err != nil {
			return 0, none, err
		}
	}
	b.startOpen = p
	q := wire.Request{Op: "start", ID: id, Args: cmd.Args, Env: cmd.Env, Dir: cmd.Dir}
	r, sent, err := b.send(ctx, b.starter, q)
	if err != nil && !sent {
		b.startOpen = none
		return 0, none, err
	}
	if err == nil && !waiting("start", r) {
		if n, settled, err := startResult("start", r); settled {
			b.startOpen = none
			return n, p, err
		}
	}
	n, err := b.queryStart(ctx, id)
	if b.startOpen.ID != 0 {
		return 0, p, &LostStartError{p, err}
	}
	return n, p, err
}

// QueryStart settles a start whose outcome was lost, in this process or
// before a restart. It returns the child's process number, an error matching
// ErrNotStarted, or one matching ErrStartUnknown. A query that reaches the box
// before the start bars it, so the answer is then ErrNotStarted.
//
// QueryStart holds p as the open start before it connects. Once QueryStart
// takes the start turn and installs p, any error other than one matching
// ErrNotStarted or ErrStartUnknown leaves p open. An error before then,
// such as an incomplete record or an already-cancelled context, leaves any
// existing start unchanged and opens no new one. After a restart, settle a
// recorded Pending before starting anything else. A Box with no known
// instance takes p's. A record for another instance fails with
// *InstanceError and sends nothing. The start's outcome under the old
// instance is unknown.
func (b *Box) QueryStart(ctx context.Context, p Pending) (int, error) {
	if p.ID == 0 || p.Instance == "" {
		return 0, errors.New("box queryStart: incomplete record")
	}
	if err := acquire(ctx, b.starter.turn); err != nil {
		return 0, err
	}
	defer func() { <-b.starter.turn }()
	b.mu.Lock()
	known := b.instance
	if known == "" {
		b.instance = p.Instance
	}
	b.mu.Unlock()
	if known != "" && known != p.Instance {
		return 0, &InstanceError{Want: p.Instance, Got: known}
	}
	if b.startOpen.ID != 0 && b.startOpen != p {
		return 0, fmt.Errorf("%w: start %d", ErrUnresolved, b.startOpen.ID)
	}
	b.startOpen = p
	if err := b.connect(ctx, b.starter); err != nil {
		return 0, err
	}
	return b.queryStart(ctx, p.ID)
}

// queryStart asks for start id's outcome, waiting while it is pending, and
// settles startOpen. The caller holds starter's turn.
func (b *Box) queryStart(ctx context.Context, id uint64) (int, error) {
	for delay := time.Millisecond; ; delay = min(2*delay, time.Second) {
		r, _, err := b.send(ctx, b.starter, wire.Request{Op: "queryStart", ID: id})
		if err != nil {
			return 0, err
		}
		if !waiting("queryStart", r) {
			n, settled, err := startResult("queryStart", r)
			if settled {
				b.startOpen = Pending{}
			}
			return n, err
		}
		if err := pause(ctx, delay); err != nil {
			return 0, err
		}
	}
}
