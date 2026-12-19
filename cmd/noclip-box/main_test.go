package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--state": // Run the instrumented server outside Bazel.
			main()
			return
		case "death-signal":
			var sig int32
			if err := unix.Prctl(unix.PR_GET_PDEATHSIG, uintptr(unsafe.Pointer(&sig)), 0, 0, 0); err != nil {
				panic(err)
			}
			fmt.Print(sig)
			os.Exit(0)
		case "partial":
			// Even a complete JSON value is unsafe until the frame ends.
			var b bytes.Buffer
			if err := wire.Write(&b, wire.Request{Op: "write", Process: 1, ID: 1, Data: []byte("partial")}); err != nil {
				panic(err)
			}
			binary.BigEndian.PutUint32(b.Bytes(), uint32(b.Len()-3))
			if _, err := b.WriteTo(os.NewFile(3, "client")); err != nil {
				panic(err)
			}
			unix.Kill(os.Getpid(), unix.SIGKILL)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

type server struct {
	path, state string
	cmd         *exec.Cmd
}

func launch(t *testing.T, limit int) server {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "box.sock")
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
	bin := os.Args[0]
	if file := os.Getenv("NOCLIP_BOX_BIN"); file != "" {
		bin = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), file)
	}
	state := t.TempDir()
	cmd := exec.Command(bin, "--state", state, "--journal-bytes", strconv.Itoa(limit))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GORACE=atexit_sleep_ms=0"}
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{f, os.Stdin}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
			cmd.Wait()
		}
	})
	return server{path, state, cmd}
}

type client struct {
	*net.UnixConn
	t        *testing.T
	instance string
}

func (s server) hello(t *testing.T, h wire.Hello) (*client, wire.Hello) {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: s.path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var got wire.Hello
	if err := wire.Read(c, &got); err != nil || got.Version != wire.Version || got.Instance == "" {
		t.Fatalf("hello %+v, err %v", got, err)
	}
	if err := wire.Write(c, h); err != nil {
		t.Fatal(err)
	}
	return &client{c, t, got.Instance}, got
}

func (s server) connect(t *testing.T, instance string) *client {
	t.Helper()
	c, h := s.hello(t, wire.Hello{Version: wire.Version, Instance: instance})
	if instance != "" && instance != h.Instance {
		t.Fatal(h)
	}
	return c
}

func (c *client) call(q wire.Request) wire.Reply {
	c.t.Helper()
	if err := wire.Write(c, q); err != nil {
		c.t.Fatal(err)
	}
	var r wire.Reply
	if err := wire.Read(c, &r); err != nil {
		c.t.Fatalf("%s: %v", q.Op, err)
	}
	return r
}

func (c *client) ok(q wire.Request) wire.Reply {
	c.t.Helper()
	r := c.call(q)
	if r.Error != "" {
		c.t.Fatalf("%s: %s", q.Op, r.Error)
	}
	return r
}

func (c *client) until(q wire.Request, ready func(wire.Reply) bool) wire.Reply {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := c.ok(q)
		if ready(r) {
			return r
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("%s timed out, outcome %q, bytes %d", q.Op, r.Outcome, len(r.Data))
		}
		time.Sleep(time.Millisecond)
	}
}

func (c *client) read(q wire.Request, n int) []byte {
	c.t.Helper()
	var data []byte
	for len(data) < n {
		r := c.until(q, func(r wire.Reply) bool { return r.EOF || len(r.Data) > 0 })
		if r.EOF {
			c.t.Fatalf("early EOF at %d", q.Offset)
		}
		data = append(data, r.Data...)
		q.Offset += int64(len(r.Data))
	}
	return data
}

func (c *client) exit(want int) {
	c.t.Helper()
	r := c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool {
		return len(r.Processes) == 1 && r.Processes[0].Exit != nil
	})
	if got := *r.Processes[0].Exit; got != want {
		c.t.Fatalf("exit %d, want %d", got, want)
	}
}

func TestBinaryReplay(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.connect(t, "")
	dir := t.TempDir()
	start := wire.Request{Op: "start", ID: 1, Env: []string{"MARK=ok"}, Dir: dir,
		Args: []string{"/bin/sh", "-c", `printf '%s:%s\000\377' "$MARK" "$PWD" >&2; exec /usr/bin/head -c 200002`}}
	p := c.ok(start).Process
	data := bytes.Repeat([]byte{0xff, 0, 0x80, 10, 0, 1, 2}, 28572)[:200002]
	if r := c.ok(wire.Request{Op: "write", Process: p, ID: 1, Data: data}); r.Outcome != "written" {
		t.Fatal(r)
	}
	c.exit(0)
	stderr := wire.Request{Op: "read", Process: p, Stream: "stderr"}
	if want := "ok:" + dir + "\x00\xff"; string(c.read(stderr, len(want))) != want {
		t.Fatal("wrong stderr, environment or directory")
	}
	q := wire.Request{Op: "read", Process: p, Stream: "stdout"}
	if !bytes.Equal(c.read(q, len(data)), data) {
		t.Fatal("large binary input changed")
	}
	q.Offset, q.Consumed = 3333, 3333
	if r := c.ok(q); r.First != 3333 {
		t.Fatalf("first remaining offset %d", r.First)
	}
	c.Close()
	c = s.connect(t, c.instance)
	q.Consumed = 0
	if r := c.call(wire.Request{Op: "read", Process: p, Stream: "stdout", Offset: 3332}); r.Error != "gap" || r.First != 3333 {
		t.Fatal("released prefix still readable", r.First, r.Error)
	}
	if !bytes.Equal(c.read(q, len(data)-3333), data[3333:]) {
		t.Fatal("replay changed")
	}
	q.Offset = int64(len(data))
	c.until(q, func(r wire.Reply) bool { return r.EOF })
}

func TestDisconnectAndDuplicate(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.connect(t, "")
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/cat"}}).Process
	f, err := c.File()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	killed := exec.Command(os.Args[0], "partial")
	killed.ExtraFiles = []*os.File{f}
	err = killed.Run()
	f.Close()
	if err == nil || killed.ProcessState == nil || killed.ProcessState.Sys().(syscall.WaitStatus).Signal() != unix.SIGKILL {
		t.Fatalf("client exit: %v", err)
	}
	c = s.connect(t, c.instance)
	query := wire.Request{Op: "query", Process: p, ID: 1}
	if got := c.ok(query); got.Outcome != "notWritten" {
		t.Fatal(got)
	}
	q := wire.Request{Op: "write", Process: p, ID: 2, Data: []byte("once")}
	if err := wire.Write(c, q); err != nil {
		t.Fatal(err)
	}
	c.Close() // Lose the acknowledgement.
	c = s.connect(t, c.instance)
	c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool { return r.Processes[0].Stdout.End == 4 })
	query.ID = q.ID
	c.until(query, func(r wire.Reply) bool { return r.Outcome == "written" })
	if got := c.ok(q); got.Outcome != "written" {
		t.Fatal(got)
	}
	q.Data = []byte("again")
	if got := c.call(q); got.Error == "" {
		t.Fatal("accepted conflicting input ID")
	}
	q.ID++
	q.Data = []byte("!")
	c.ok(q)
	if got := string(c.read(wire.Request{Op: "read", Process: p, Stream: "stdout"}, 5)); got != "once!" {
		t.Fatalf("got %q", got)
	}
}

func TestJournalBackpressure(t *testing.T) {
	const limit = 16385
	s := launch(t, limit)
	c := s.connect(t, "")
	data := bytes.Repeat([]byte("abcdefg"), 60000)
	path := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/usr/bin/head", "-c", strconv.Itoa(len(data)), path}}).Process
	q := wire.Request{Op: "read", Process: p, Stream: "stdout"}
	r := c.until(q, func(r wire.Reply) bool { return r.Full })
	if len(r.Data) != limit {
		t.Fatalf("stopped at %d", len(r.Data))
	}
	if got := c.ok(wire.Request{Op: "list"}).Processes[0]; got.Exit != nil {
		t.Fatal("child completed at cap")
	}
	var got []byte
	for !r.EOF {
		got = append(got, r.Data...)
		q.Offset = int64(len(got))
		q.Consumed = q.Offset
		r = c.until(q, func(r wire.Reply) bool { return r.EOF || len(r.Data) > 0 })
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("replayed %d of %d bytes", len(got), len(data))
	}
	c.exit(0)
}

func TestHandshakeAndLifetime(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.connect(t, "")
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/cat"}}).Process
	c.Close()
	bad, h := s.hello(t, wire.Hello{Version: wire.Version + 1})
	var rejection wire.Reply
	if err := wire.Read(bad, &rejection); err != nil || rejection.Error != "version mismatch" || h.Instance != c.instance {
		t.Fatal(h, rejection, err)
	}
	if err := wire.Read(bad, new(wire.Reply)); err != io.EOF {
		t.Fatalf("version mismatch: %v", err)
	}
	c = s.connect(t, c.instance)
	c.ok(wire.Request{Op: "write", Process: p, ID: 1, Data: []byte("live")})
	if got := string(c.read(wire.Request{Op: "read", Process: p, Stream: "stdout"}, 4)); got != "live" {
		t.Fatal(got)
	}
	c.ok(wire.Request{Op: "signal", Process: p, Signal: int(unix.SIGKILL)})
	c.exit(-int(unix.SIGKILL))
	// Lose a successful reply just before replacement. Even if the new
	// box reuses the ID, its process cannot answer for the old instance.
	s.connect(t, c.instance).drop(echo(42, "old"))
	c.until(wire.Request{Op: "list"}, func(r wire.Reply) bool {
		return len(r.Processes) == 2 && r.Processes[1].Exit != nil
	})
	c.ok(wire.Request{Op: "stop"})
	if err := s.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	next := launch(t, 1<<20)
	fresh := next.connect(t, "")
	fresh.expect(echo(42, "replacement"), wire.Reply{Outcome: "started", Process: 1})
	bad, h = next.hello(t, wire.Hello{Version: wire.Version, Instance: c.instance})
	if err := wire.Read(bad, &rejection); err != nil || rejection.Error != "instance changed" || h.Instance == c.instance {
		t.Fatal(h, rejection, err)
	}
	if err := wire.Read(bad, new(wire.Reply)); err != io.EOF {
		t.Fatalf("instance mismatch: %v", err)
	}
	fresh.expect(queryStart(42), wire.Reply{Outcome: "started", Process: 1})
	fresh.children("replacement")
}

func TestChildDescriptorsAndDeathSignal(t *testing.T) {
	c := launch(t, 1<<20).connect(t, "")
	script := `for f in /proc/self/fd/*; do if [ -L "$f" ]; then echo "${f##*/}"; fi; done; exit 7`
	p := c.ok(wire.Request{Op: "start", ID: 1, Args: []string{"/bin/sh", "-c", script}}).Process
	c.exit(7)
	q := wire.Request{Op: "read", Process: p, Stream: "stdout"}
	if got := string(c.read(q, 6)); got != "0\n1\n2\n" {
		t.Fatalf("child fds: %q", got)
	}
	q.Offset = 6
	c.until(q, func(r wire.Reply) bool { return r.EOF })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	q.Process = c.ok(wire.Request{Op: "start", ID: 2, Args: []string{self, "death-signal"}}).Process
	q.Offset = 0
	if got := string(c.read(q, 1)); got != "0" {
		t.Fatalf("parent death signal: %s", got)
	}
}
