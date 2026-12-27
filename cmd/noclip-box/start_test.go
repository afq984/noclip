package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func queryStart(id uint64) wire.Request {
	return wire.Request{Op: "queryStart", ID: id}
}

func echo(id uint64, name string) wire.Request {
	return wire.Request{Op: "start", ID: id, Args: []string{"/bin/echo", name}}
}

func (c *client) expect(q wire.Request, want wire.Reply) {
	c.t.Helper()
	got := c.call(q)
	if got.Outcome != want.Outcome || got.Process != want.Process || got.Error != want.Error {
		c.t.Fatalf("%s %d: got %+v, want %+v", q.Op, q.ID, got, want)
	}
}

// Close the read half first so the reply fails with EPIPE. Wait for the
// box to close its end before trying to recover on another connection.
func (c *client) drop(q wire.Request) {
	c.t.Helper()
	if err := c.CloseRead(); err != nil {
		c.t.Fatal(err)
	}
	if err := wire.Write(c, q); err != nil {
		c.t.Fatal(err)
	}
	f, err := c.File()
	if err != nil {
		c.t.Fatal(err)
	}
	defer f.Close()
	waitHangup(c.t, int(f.Fd()))
	c.Close()
}

// Check the complete child set and identify each command by its own output.
func (c *client) children(names ...string) {
	c.t.Helper()
	list := c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool {
		for _, p := range r.Processes {
			if p.Exit == nil || !p.Stdout.EOF {
				return false
			}
		}
		return true
	})
	if len(list.Processes) != len(names) {
		c.t.Fatalf("got %d children, want %d", len(list.Processes), len(names))
	}
	for i, name := range names {
		p := list.Processes[i]
		out := c.ok(wire.Request{Op: "read", Process: p.Number, Stream: "stdout"})
		if p.Number != i+1 || *p.Exit != 0 || string(out.Data) != name+"\n" {
			c.t.Fatalf("child %d: %+v, got %q, want %q", i+1, p, out.Data, name)
		}
	}
}

func TestStartQueryFirst(t *testing.T) {
	s := launch(t, 4096)
	late := s.connect(t, "")
	c := s.connect(t, late.instance)
	// Hold the last byte of A on a different connection.
	var frame bytes.Buffer
	if err := wire.Write(&frame, echo(8, "A")); err != nil {
		t.Fatal(err)
	}
	if _, err := wire.WriteAll(late, frame.Next(frame.Len()-1)); err != nil {
		t.Fatal(err)
	}
	c.drop(queryStart(8))
	c = s.connect(t, late.instance)
	if _, err := frame.WriteTo(late); err != nil {
		t.Fatal(err)
	}
	var r wire.Reply
	if err := wire.Read(late, &r); err != nil || r.Error != "start ID reused" || r.Process != 0 {
		t.Fatalf("late start: %+v, %v", r, err)
	}
	c.expect(queryStart(8), wire.Reply{Outcome: "notStarted"})
	c.expect(echo(7, "older"), wire.Reply{Error: "start ID reused"})
	c.expect(queryStart(7), wire.Reply{Outcome: "unknown"})
	c.expect(echo(9, "B"), wire.Reply{Outcome: "started", Process: 1})
	c.expect(queryStart(8), wire.Reply{Outcome: "unknown"})
	c.children("B")
}

// A write lease blocks execve when it opens the script. F_GETLEASE
// reports the requested downgrade while execve waits (F_GETLEASE(2const)).
// The script is in a memfd, as not every filesystem gives leases (bcachefs
// doesn't). The returned function lets the exec go on.
func pauseExec(t *testing.T, first *client) (release func()) {
	t.Helper()
	fd, err := unix.MemfdCreate("command", unix.MFD_CLOEXEC|unix.MFD_EXEC)
	if errors.Is(err, unix.EINVAL) { // before Linux 6.3, every memfd is executable
		fd, err = unix.MemfdCreate("command", unix.MFD_CLOEXEC)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd) // a write lease wants no descriptor that can write
	if _, err := unix.Write(fd, []byte("#!/bin/sh\necho first\n")); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		t.Fatal(err)
	}
	// Open until the end: the shell reads the script by this path.
	t.Cleanup(func() { f.Close() })
	path := fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), f.Fd())
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK); err != nil {
		t.Fatal(err)
	}
	if err := wire.Write(first, wire.Request{Op: "start", ID: 17, Args: []string{path}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		lease, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("waiting for exec: lease %d, %v", lease, err)
		}
		if lease == unix.F_RDLCK {
			break
		}
		time.Sleep(time.Millisecond)
	}
	return func() {
		t.Helper()
		if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartPending(t *testing.T) {
	s := launch(t, 4096)
	first := s.connect(t, "")
	c := s.connect(t, first.instance)
	release := pauseExec(t, first)
	first.Close() // The start outlives its connection.
	pending := wire.Reply{Outcome: "pending"}
	c.expect(queryStart(17), pending)
	c.expect(queryStart(16), wire.Reply{Outcome: "unknown"})
	c.expect(echo(17, "duplicate"), wire.Reply{Error: "start ID reused"})
	c.expect(echo(18, "early"), wire.Reply{Error: "start busy"})
	c.expect(queryStart(17), pending)
	c.expect(queryStart(18), wire.Reply{Error: "start busy"})
	c.expect(queryStart(17), pending)
	c.children()
	release()
	got := c.until(queryStart(17), func(r wire.Reply) bool { return r.Outcome != "pending" })
	if got.Outcome != "started" || got.Process != 1 {
		t.Fatal(got)
	}
	c.expect(echo(18, "second"), wire.Reply{Outcome: "started", Process: 2})
	c.children("first", "second")
}

func TestGroupOpenFailure(t *testing.T) {
	s := launch(t, 4096)
	c := s.connect(t, "")
	release := pauseExec(t, c)
	// Pipes and fork succeeded. Deny the box another descriptor when
	// exec returns. The child itself keeps its original limit.
	limit := unix.Rlimit{Cur: 3, Max: 3}
	if err := unix.Prlimit(s.cmd.Process.Pid, unix.RLIMIT_NOFILE, &limit, nil); err != nil {
		t.Fatal(err)
	}
	release()
	var r wire.Reply
	if err := wire.Read(c, &r); err != nil || r.Error != "" || r.Outcome != "started" || r.Process != 1 {
		t.Fatal(r, err)
	}
	c.children("first")
	c.expect(wire.Request{Op: "signal", Process: 1, Group: true, Signal: int(unix.SIGTERM)},
		wire.Reply{Error: "pidfd_open: " + unix.EMFILE.Error()})
}

func TestLostStartReplies(t *testing.T) {
	s := launch(t, 4096)
	c := s.connect(t, "")
	c.expect(echo(1, "unrelated"), wire.Reply{Outcome: "started", Process: 1})
	// Input IDs neither consume nor advance the box's start sequence.
	c.expect(wire.Request{Op: "query", Process: 1, ID: 1}, wire.Reply{Outcome: "notWritten"})
	c.expect(wire.Request{Op: "query", Process: 1, ID: ^uint64(0)}, wire.Reply{Outcome: "notWritten"})
	calls := filepath.Join(t.TempDir(), "calls")
	wanted := wire.Request{Op: "start", ID: 25, Args: []string{"/bin/sh", "-c", `echo wanted >> "$1"; echo wanted`, "sh", calls}}
	c.drop(wanted)
	s.connect(t, c.instance).drop(queryStart(25))
	c = s.connect(t, c.instance)
	started := wire.Reply{Outcome: "started", Process: 2}
	c.expect(queryStart(25), started)
	c.expect(wanted, wire.Reply{Error: "start ID reused"})
	c.children("unrelated", "wanted")
	c.ok(wire.Request{Op: "forget", Process: 2})
	c.expect(queryStart(25), started)
	c.expect(echo(25, "duplicate"), wire.Reply{Error: "start ID reused"})
	c.drop(wire.Request{Op: "start", ID: 27, Args: []string{"/missing-command"}})
	s.connect(t, c.instance).drop(queryStart(27))
	c = s.connect(t, c.instance)
	failed := c.call(queryStart(27))
	if failed.Outcome != "notStarted" || failed.Process != 0 || !strings.Contains(failed.Error, "/missing-command") {
		t.Fatal(failed)
	}
	c.expect(echo(27, "retry"), wire.Reply{Error: "start ID reused"})
	c.expect(queryStart(27), failed)
	c.expect(queryStart(25), wire.Reply{Outcome: "unknown"})
	c.expect(queryStart(28), wire.Reply{Outcome: "notStarted"})
	c.children("unrelated")
	if got, err := os.ReadFile(calls); err != nil || string(got) != "wanted\n" {
		t.Fatalf("command executions: %q, %v", got, err)
	}
}

func TestStartFailures(t *testing.T) {
	s := launch(t, 4096)
	c := s.connect(t, "")
	c.expect(queryStart(0), wire.Reply{Error: "missing start ID"})
	c.expect(echo(0, "zero"), wire.Reply{Error: "missing start ID"})
	check := func(q wire.Request, diagnostic string) {
		t.Helper()
		r := c.call(q)
		if r.Outcome != "notStarted" || r.Process != 0 || !strings.Contains(r.Error, diagnostic) {
			t.Fatalf("start %d: outcome %q, process %d, error %.100q", q.ID, r.Outcome, r.Process, r.Error)
		}
		c.expect(queryStart(q.ID), r)
		c.expect(echo(q.ID, "retry"), wire.Reply{Error: "start ID reused"})
	}
	check(wire.Request{Op: "start", ID: 1}, "missing command")
	// Force journal setup to fail before exec.
	if err := os.Remove(s.state); err != nil {
		t.Fatal(err)
	}
	check(echo(2, "setup"), s.state)
	if err := os.Mkdir(s.state, 0700); err != nil {
		t.Fatal(err)
	}
	path := "/" + strings.Repeat("a", wire.MaxFrame)
	check(wire.Request{Op: "start", ID: 3, Args: []string{path}}, "fork/exec")
	// This diagnostic fits until JSON turns each '<' into six bytes.
	path = "/" + strings.Repeat("<", wire.MaxFrame/4)
	check(wire.Request{Op: "start", ID: 4, Args: []string{path}}, "fork/exec")
	c.expect(echo(5, "next"), wire.Reply{Outcome: "started", Process: 1})
	c.children("next")
}
