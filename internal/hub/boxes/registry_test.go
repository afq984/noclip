package boxes

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// helperBox plays a box for the registry helper. Each start gets the next
// process number from 5. A read returns the output from its offset, at most
// the next piece's length; then the helper ends with status exit.
type helperBox struct {
	mu       sync.Mutex
	out      []byte
	pieces   []int // read sizes, in order; the rest in one read
	exit     *int
	unknown  bool
	stall    bool   // reads never return data
	refuse   string // a start's error
	next     int
	requests []wire.Request
}

func (h *helperBox) serve(t *testing.T, l *net.UnixListener, instance string) {
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			go func() {
				if wire.Write(c, wire.Hello{Version: wire.Version, Instance: instance}) != nil || wire.Read(c, &wire.Hello{}) != nil {
					return
				}
				for {
					var q wire.Request
					if wire.Read(c, &q) != nil || wire.Write(c, h.reply(q)) != nil {
						return
					}
				}
			}()
		}
	}()
}

func (h *helperBox) reply(q wire.Request) wire.Reply {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, q)
	switch {
	case q.Op == "start" && h.refuse != "":
		return wire.Reply{Outcome: "notStarted", Error: h.refuse}
	case q.Op == "start":
		h.next = max(h.next+1, 5)
		return wire.Reply{Outcome: "started", Process: h.next}
	case q.Op == "read" && h.stall:
		return wire.Reply{}
	case q.Op == "read":
		n := len(h.out) - int(q.Offset)
		if len(h.pieces) > 0 {
			n, h.pieces = min(n, h.pieces[0]), h.pieces[1:]
		}
		return wire.Reply{Data: h.out[q.Offset : q.Offset+int64(n)], EOF: int(q.Offset) == len(h.out)}
	case q.Op == "list":
		return wire.Reply{Counter: 1, Processes: []wire.Process{{Number: h.next, Exit: h.exit, ExitUnknown: h.unknown}}}
	}
	return wire.Reply{} // forget and signal
}

// check confirms the requests: one start of the fixed command, reads of
// standard output only, each from where the last ended and giving back what
// came before, then cleanup: forget, or a group SIGKILL.
func (h *helperBox) check(t *testing.T, home, cleanup string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	want, _ := claude.RegistryCommand(home)
	var starts, reads int
	var offset int64
	for i, q := range h.requests {
		switch q.Op {
		case "start":
			if starts++; q.ID == 0 || !slices.Equal(q.Args, want.Args) || !slices.Equal(q.Env, want.Env) || q.Dir != want.Dir {
				t.Fatalf("start %+v, want %+v", q, want)
			}
		case "read":
			if reads++; q.Stream != "stdout" || q.Offset < offset || q.Consumed != q.Offset || q.Process != h.next {
				t.Fatalf("read %+v after offset %d", q, offset)
			}
			offset = q.Offset
		case "forget", "signal":
			if i != len(h.requests)-1 || q.Op != cleanup || q.Process != h.next || q.Op == "signal" && (q.Signal != int(syscall.SIGKILL) || !q.Group) {
				t.Fatalf("cleanup %+v at %d of %d, want %s", q, i, len(h.requests), cleanup)
			}
		}
	}
	if last := h.requests[len(h.requests)-1].Op; starts != 1 || cleanup != "" && last != cleanup || cleanup != "" && reads == 0 {
		t.Fatalf("%d starts, %d reads, last %s, want one start and %q", starts, reads, last, cleanup)
	}
}

func registryReport(dir string, body ...string) []byte {
	return []byte("noclip-registry 1\ndomain linux::pid:[1]\ndir " + dir + "\n" + strings.Join(append(body, "end"), "\n") + "\n")
}

// heldBy is a report of one live process, PID 7, holding session.
func heldBy(session string) []byte {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return registryReport("ok", "entry 7.json "+b(`{"pid":7,"sessionId":"`+session+`","procStart":"100","pidDomain":"linux::pid:[1]"}`)+" "+
		b("7 (claude) S 2 1 1 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 100 0\n"))
}

var errAny = errors.New("any error but an unusable report")

func TestScanRegistry(t *testing.T) {
	zero, one, killed := 0, 1, -9
	held := heldBy(firstLine)
	for name, c := range map[string]struct {
		box     *helperBox
		want    holderReport
		err     error
		cleanup string
	}{
		"a holder, read in pieces": {&helperBox{out: held, pieces: []int{10, 1, 0, 5}, exit: &zero}, holderReport{[]string{firstLine}, true}, nil, "forget"},
		"an incomplete report":     {&helperBox{out: registryReport("unreadable"), exit: &zero}, holderReport{nil, false}, nil, "forget"},
		"a cut report":             {&helperBox{out: held[:len(held)-4], exit: &zero}, holderReport{}, claude.ErrRegistry, "forget"},
		"data after the end":       {&helperBox{out: append(slices.Clone(held), "odd\n"...), exit: &zero}, holderReport{}, claude.ErrRegistry, "forget"},
		"a failed run":             {&helperBox{out: held, exit: &one}, holderReport{}, errAny, "forget"},
		"a killed run":             {&helperBox{out: held, exit: &killed}, holderReport{}, errAny, "forget"},
		"an unknown end":           {&helperBox{out: held, unknown: true}, holderReport{}, errAny, "forget"},
		"over the bound":           {&helperBox{out: make([]byte, claude.RegistryBound+1), exit: &zero}, holderReport{}, claude.ErrRegistry, "signal"},
		"a refused start":          {&helperBox{refuse: "no room"}, holderReport{}, errAny, ""},
		"no output in time":        {&helperBox{stall: true}, holderReport{}, context.DeadlineExceeded, "signal"},
		"cancelled":                {&helperBox{stall: true}, holderReport{}, context.Canceled, "signal"},
		"past its own deadline":    {&helperBox{stall: true}, holderReport{}, context.DeadlineExceeded, "signal"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, b, l, r := claudePeer(t)
			c.box.serve(t, l, b.Instance)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			switch name {
			case "no output in time":
				ctx, cancel = context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
			case "cancelled":
				time.AfterFunc(300*time.Millisecond, cancel)
			case "past its own deadline":
				if registryTimeout != 30*time.Second {
					t.Fatalf("the default deadline is %v", registryTimeout)
				}
				defer func(d time.Duration) { registryTimeout = d }(registryTimeout)
				registryTimeout = 300 * time.Millisecond
			}
			began := time.Now()
			got, err := scanRegistry(ctx, r)
			matched := errors.Is(err, c.err) || c.err == errAny && err != nil && !errors.Is(err, claude.ErrRegistry)
			if !slices.Equal(got.Holders, c.want.Holders) || got.Complete != c.want.Complete || (c.err == nil) != (err == nil) || c.err != nil && !matched {
				t.Fatalf("got %+v %v, want %+v %v", got, err, c.want, c.err)
			}
			if name == "past its own deadline" && time.Since(began) > 3*time.Second {
				t.Fatalf("ended after %v", time.Since(began))
			}
			c.box.check(t, b.Home, c.cleanup)
		})
	}
}

// Through startClaude: a holder refuses, an incomplete report needs the
// user's acceptance, and a failed run refuses even with it. A scan that
// refuses issues no start but its own.
func TestScanRegistryStarts(t *testing.T) {
	zero, one := 0, 1
	for name, c := range map[string]struct {
		out    []byte
		exit   *int
		accept bool
		want   error
	}{
		"held, though accepted":   {heldBy(firstLine), &zero, true, errSessionHeld},
		"incomplete":              {registryReport("unreadable"), &zero, false, errScanIncomplete},
		"failed, though accepted": {registryReport("missing"), &one, true, errAny},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, b, l, r := claudePeer(t)
			h := &helperBox{out: c.out, exit: c.exit}
			h.serve(t, l, b.Instance)
			i := f.resumeClaude(t, b)
			i.AcceptIncompleteScan = c.accept
			_, err := r.startClaude(t.Context(), i, scanRegistry)
			if c.want == errAny && (err == nil || !strings.Contains(err.Error(), "registry helper ended with 1")) ||
				c.want != errAny && !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			h.check(t, b.Home, "forget")
		})
	}
}
