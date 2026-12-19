package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/journal"
	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func TestCloseAndFence(t *testing.T) {
	s := launch(t, 4096)
	c := s.connect(t, "")
	late := s.connect(t, c.instance)
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/cat"}}).Process
	query := wire.Request{Op: "query", Process: p, ID: 8}
	for range 2 {
		if got := c.ok(query); got.Outcome != "notWritten" {
			t.Fatal(got)
		}
	}
	q := wire.Request{Op: "write", Process: p, ID: 8, Data: []byte("fenced")}
	if got := late.call(q); got.Error == "" {
		t.Fatal("late write accepted")
	}
	q.ID++
	q.Data = []byte("ok")
	if got := late.ok(q); got.Outcome != "written" {
		t.Fatal(got)
	}
	for range 2 {
		c.ok(wire.Request{Op: "close", Process: p})
	}
	c.exit(0)
	query.ID = q.ID
	if got := c.ok(query); got.Outcome != "written" {
		t.Fatal(got)
	}
	if got := c.ok(wire.Request{Op: "list"}).Processes[0]; !got.Stopped || got.LastID != 9 {
		t.Fatal(got)
	}
	if got := string(c.read(wire.Request{Op: "read", Process: p, Stream: "stdout"}, 2)); got != "ok" {
		t.Fatal(got)
	}
	q.ID++
	if got := c.call(q); got.Outcome != "notWritten" || got.Error == "" {
		t.Fatal(got)
	}
}

func TestCloseUnblocksWrite(t *testing.T) {
	s := launch(t, 4096)
	c := s.connect(t, "")
	writer := s.connect(t, c.instance)
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/sh", "-c", "head -c 1; exec sleep 15"}}).Process
	q := wire.Request{Op: "write", Process: p, ID: 5, Data: bytes.Repeat([]byte("x"), 200002)}
	if err := wire.Write(writer, q); err != nil {
		t.Fatal(err)
	}
	// Wait for a byte to reach the child, leaving a partial write blocked.
	c.read(wire.Request{Op: "read", Process: p, Stream: "stdout"}, 1)
	query := wire.Request{Op: "query", Process: p, ID: 5}
	if r := c.ok(query); r.Outcome != "pending" {
		t.Fatal(r)
	}
	c.ok(wire.Request{Op: "close", Process: p})
	var r wire.Reply
	if err := wire.Read(writer, &r); err != nil || r.Outcome != "unknown" || r.Error == "" {
		t.Fatal(r, err)
	}
	if got := c.call(query); got.Outcome != r.Outcome || got.Error != r.Error {
		t.Fatal(got)
	}
	c.ok(wire.Request{Op: "signal", Process: p, Signal: int(unix.SIGKILL)})
	c.exit(-int(unix.SIGKILL))
}

func TestZeroByteFailure(t *testing.T) {
	c := launch(t, 4096).connect(t, "")
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/true"}}).Process
	c.exit(0)
	for _, op := range []string{"write", "query", "write"} {
		got := c.call(wire.Request{Op: op, Process: p, ID: 1, Data: []byte("too late")})
		if got.Error == "" || got.Outcome != "notWritten" {
			t.Fatal(op, got)
		}
	}
}

func waitHangup(t *testing.T, fd int) {
	t.Helper()
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLHUP}}
	for {
		_, err := unix.Poll(fds, 3000)
		if err == unix.EINTR {
			continue
		}
		if err != nil || fds[0].Revents&unix.POLLHUP == 0 {
			t.Fatalf("waiting for hangup: %v, %v", fds, err)
		}
		return
	}
}

func TestGroupSignal(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		exit         int
	}{
		{"running", "wait", -int(unix.SIGKILL)},
		{"reaped", "exit 0", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := launch(t, 4096).connect(t, "")
			script := "sleep 15 & echo $!; " + tc.action
			p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/sh", "-c", script}}).Process
			line := c.until(wire.Request{Op: "read", Process: p, Stream: "stdout"}, func(r wire.Reply) bool {
				return bytes.Contains(r.Data, []byte("\n"))
			})
			var pid int
			if _, err := fmt.Sscan(string(line.Data), &pid); err != nil {
				t.Fatal(err)
			}
			descendant, err := unix.PidfdOpen(pid, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(descendant)
			if tc.exit == 0 {
				c.exit(0) // Wait has released the leader's os.Process handle.
				if proc := c.ok(wire.Request{Op: "list"}).Processes[0]; proc.Stdout.EOF || proc.Stderr.EOF {
					t.Fatal("descendant did not hold both pipes open")
				}
			}
			q := wire.Request{Op: "signal", Process: p, Signal: int(unix.SIGKILL), Group: true}
			c.ok(q)
			c.exit(tc.exit)
			c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool {
				return r.Processes[0].Stdout.EOF && r.Processes[0].Stderr.EOF
			})
			// Pipe EOF can precede reaping. pidfd_open(2) specifies HUP at reap.
			waitHangup(t, descendant)
			if r := c.call(q); r.Error != unix.ESRCH.Error() {
				t.Fatalf("signal to empty group: %+v", r)
			}
			c.ok(wire.Request{Op: "forget", Process: p})
			if r := c.call(q); r.Error != "unknown process" {
				t.Fatalf("forgotten group: %+v", r)
			}
		})
	}
}

func TestGroupDescriptorLifetime(t *testing.T) {
	b := box{budget: journal.New(t.TempDir(), 64), children: make(map[int]*child)}
	start := b.handle(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/true"}})
	if start.Error != "" {
		t.Fatal(start.Error)
	}
	deadline := time.Now().Add(5 * time.Second)
	for b.list(wire.Request{}).Processes[0].Exit == nil {
		if time.Now().After(deadline) {
			t.Fatal("child did not exit")
		}
		time.Sleep(time.Millisecond)
	}
	fd := uintptr(b.children[start.Process].group)
	if flags, err := unix.FcntlInt(fd, unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("retained pidfd flags %d, err %v", flags, err)
	}
	if r := b.handle(wire.Request{Op: "forget", Process: start.Process}); r.Error != "" {
		t.Fatal(r.Error)
	}
	if _, err := unix.FcntlInt(fd, unix.F_GETFD, 0); err != unix.EBADF {
		t.Fatalf("pidfd after forget: %v", err)
	}
}

func TestRequestLimit(t *testing.T) {
	s := launch(t, 4096)
	c := s.connect(t, "")
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/usr/bin/sha256sum"}}).Process
	if err := binary.Write(c, binary.BigEndian, uint32(wire.MaxRequest+1)); err != nil {
		t.Fatal(err)
	}
	if err := wire.Read(c, new(wire.Reply)); err != io.EOF {
		t.Fatalf("oversized request: %v", err)
	}
	c = s.connect(t, c.instance)
	if got := c.ok(wire.Request{Op: "list"}).Processes[0]; got.LastID != 0 {
		t.Fatal(got)
	}
	// 14 MiB of input needs more than 16 MiB of encoded JSON.
	data := bytes.Repeat([]byte("0123456789abcd"), 1<<20)
	before := boxRSS(t, s)
	if got := c.ok(wire.Request{Op: "write", Process: p, ID: 1, Data: data}); got.Outcome != "written" {
		t.Fatal(got)
	}
	if after := boxRSS(t, s); after-before >= len(data)/1024 {
		t.Fatalf("box retained a large write: RSS %d -> %d KiB", before, after)
	}
	c.ok(wire.Request{Op: "close", Process: p})
	c.exit(0)
	want := fmt.Sprintf("%x  -\n", sha256.Sum256(data))
	if got := string(c.read(wire.Request{Op: "read", Process: p, Stream: "stdout"}, len(want))); got != want {
		t.Fatal(got)
	}
}

func boxRSS(t *testing.T, s server) int {
	t.Helper()
	if os.Getenv("NOCLIP_BOX_BIN") == "" {
		return 0 // Measure only the standalone binary, excluding race detector overhead.
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", s.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	_, value, _ := strings.Cut(string(data), "VmRSS:")
	var kb int
	if _, err := fmt.Sscan(value, &kb); err != nil {
		t.Fatal(err)
	}
	return kb
}

func TestBlockingList(t *testing.T) {
	s := launch(t, 4)
	c := s.connect(t, "")
	watch := s.connect(t, c.instance)
	q := wire.Request{Op: "list", TimeoutMS: 40}
	start := time.Now()
	if got := watch.ok(q); got.Counter != 0 || time.Since(start) < 35*time.Millisecond {
		t.Fatalf("early return after %v: %+v", time.Since(start), got)
	}
	q.TimeoutMS = 2000
	if err := wire.Write(watch, q); err != nil {
		t.Fatal(err)
	}
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/cat"}}).Process
	var snapshot wire.Reply
	if err := wire.Read(watch, &snapshot); err != nil || snapshot.Counter == 0 || len(snapshot.Processes) != 1 {
		t.Fatal(snapshot, err)
	}
	if got := c.call(wire.Request{Op: "forget", Process: p}); got.Error != "process running" {
		t.Fatal(got)
	}
	until := func(ready func(wire.Reply) bool) {
		t.Helper()
		for !ready(snapshot) {
			q.Since = snapshot.Counter
			snapshot = watch.ok(q)
			if snapshot.Counter <= q.Since {
				t.Fatalf("no change: %+v", snapshot)
			}
		}
	}
	c.ok(wire.Request{Op: "write", Process: p, ID: 1, Data: []byte("abcd")})
	until(func(r wire.Reply) bool { return r.Processes[0].Stdout.End == 4 })
	if !snapshot.Processes[0].Stdout.Full {
		t.Fatal(snapshot)
	}
	c.ok(wire.Request{Op: "read", Process: p, Stream: "stdout", Offset: 4, Consumed: 4})
	until(func(r wire.Reply) bool { return !r.Processes[0].Stdout.Full })
	c.ok(wire.Request{Op: "close", Process: p})
	until(func(r wire.Reply) bool {
		proc := r.Processes[0]
		return proc.Exit != nil && proc.Stdout.EOF && proc.Stderr.EOF
	})
	c.ok(wire.Request{Op: "forget", Process: p})
	until(func(r wire.Reply) bool { return len(r.Processes) == 0 })
}

func TestChurnAndPageChanges(t *testing.T) {
	c := launch(t, 1024).connect(t, "")
	const count = 258
	for i := 1; i <= count; i++ {
		if n := c.ok(wire.Request{Op: "start", ID: uint64(i), Args: []string{"/bin/echo", "x"}}).Process; n != i {
			t.Fatal(n)
		}
	}
	page := c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool {
		for _, p := range r.Processes {
			if p.Exit == nil || !p.Stdout.EOF || !p.Stderr.EOF {
				return false
			}
		}
		return true
	})
	if !page.More || len(page.Processes) != 256 {
		t.Fatal(len(page.Processes))
	}
	// Remove a record from page one, then fetch page two without waiting.
	drop := func(n int) {
		t.Helper()
		read := wire.Request{Op: "read", Process: n, Stream: "stdout"}
		if string(c.ok(read).Data) != "x\n" {
			t.Fatal("missing output", n)
		}
		read.Offset, read.Consumed = 2, 2
		c.ok(read)
		c.ok(wire.Request{Op: "forget", Process: n})
	}
	drop(1)
	next := c.until(wire.Request{Op: "list", After: 256, Since: ^uint64(0), TimeoutMS: 30000}, func(r wire.Reply) bool {
		for _, p := range r.Processes {
			if p.Exit == nil || !p.Stdout.EOF {
				return false
			}
		}
		return true
	})
	if next.More || len(next.Processes) != 2 || next.Processes[0].Number != 257 || next.Processes[1].Number != 258 {
		t.Fatal(next)
	}
	if got := c.ok(wire.Request{Op: "list", Since: page.Counter, TimeoutMS: 2000}); got.Counter <= page.Counter || got.Processes[0].Number != 2 {
		t.Fatal("missed change between pages")
	}
	for n := 2; n <= count; n++ {
		drop(n)
	}
	if got := c.ok(wire.Request{Op: "list"}); len(got.Processes) != 0 {
		t.Fatal(len(got.Processes))
	}
	if n := c.ok(wire.Request{Op: "start", ID: count + 1, Args: []string{"/bin/true"}}).Process; n <= count {
		t.Fatal("number reused", n)
	}
	c.exit(0)
}

func TestForgetHeldPipes(t *testing.T) {
	c := launch(t, 4).connect(t, "")
	marker := filepath.Join(t.TempDir(), "closed")
	script := `printf abcd; (head -c 2000000 /dev/zero || echo closed > "$1") &`
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/sh", "-c", script, "sh", marker}}).Process
	c.exit(0)
	c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool { return r.Processes[0].Stdout.Full })
	second := c.ok(wire.Request{Op: "start", ID: 2, Args: []string{"/bin/echo", "more"}}).Process
	c.ok(wire.Request{Op: "forget", Process: p})
	for _, op := range []string{"forget", "read", "query", "write", "signal", "close"} {
		if r := c.call(wire.Request{Op: op, Process: p}); r.Error != "unknown process" {
			t.Fatal(op, r)
		}
	}
	q := wire.Request{Op: "read", Process: second, Stream: "stdout"}
	if got := c.until(q, func(r wire.Reply) bool { return r.Full }); string(got.Data) != "more" {
		t.Fatalf("incorrect refund %q", got.Data)
	}
	q.Offset, q.Consumed = 4, 4
	if string(c.read(q, 1)) != "\n" {
		t.Fatal("missing last byte")
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if b, _ := os.ReadFile(marker); string(b) == "closed\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant still writing")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestWaitFailure(t *testing.T) {
	b := box{budget: journal.New(t.TempDir(), 1024)}
	p := &child{}
	b.wait(p, new(exec.Cmd)) // An unstarted command has no ProcessState.
	if !p.exitUnknown || p.exit != nil {
		t.Fatal("missing unknown exit")
	}
}
