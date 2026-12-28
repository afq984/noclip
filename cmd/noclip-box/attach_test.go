package main

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func (s server) attach(t *testing.T, args ...string) (*client, wire.Reply) {
	t.Helper()
	c := s.connect(t, "")
	return c, c.call(wire.Request{Op: "attach", Args: args})
}

func (s server) sh(t *testing.T, script string, args ...string) *client {
	t.Helper()
	c, r := s.attach(t, append([]string{"/bin/sh", "-c", script, "sh"}, args...)...)
	if r.Error != "" || r.Outcome != "accepted" {
		t.Fatalf("attach: %+v", r)
	}
	return c
}

// all is what the stream still holds, up to its end.
func (c *client) all() string {
	c.t.Helper()
	b, err := io.ReadAll(c)
	if err != nil && !strings.Contains(err.Error(), "reset") {
		c.t.Fatal(err)
	}
	return string(b)
}

func pidIn(t *testing.T, file string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		b, _ := os.ReadFile(file)
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && strings.HasSuffix(string(b), "\n") {
			return n
		}
		if time.Now().After(deadline) {
			t.Fatal("no process noted in", file)
		}
	}
}

func dies(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, ok := readProc(pid); !ok {
			return
		}
		if time.Now().After(deadline) {
			unix.Kill(pid, unix.SIGKILL)
			t.Fatal("still running", pid)
		}
	}
}

func TestAttach(t *testing.T) {
	s := launch(t, 1<<20)
	_, hello := s.hello(t, wire.Hello{Version: wire.Version})
	if len(hello.Can) != 1 || hello.Can[0] != wire.CanAttach {
		t.Fatal("the box doesn't say it attaches:", hello.Can)
	}
	// The exact length is read, so no half-close is needed, and the end says ok.
	c := s.sh(t, `x=$(head -c "$1"); echo "got $x"`, "5")
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if got := c.all(); got != "got hello\n" {
		t.Fatalf("%q", got)
	}
	// Nothing of it is a process of the box's.
	if r := s.connect(t, "").ok(wire.Request{Op: "list"}); len(r.Processes) != 0 {
		t.Fatalf("%+v", r.Processes)
	}
}

func TestAttachEndsWithTheStream(t *testing.T) {
	s := launch(t, 1<<20)
	for name, script := range map[string]string{
		"reads":   `echo $$ >"$1"; exec cat >/dev/null`,
		"ignores": `echo $$ >"$1"; trap "" TERM HUP; exec sleep 600`,
		"child":   `sleep 600 & echo $! >"$1"; wait`,
	} {
		t.Run(name, func(t *testing.T) {
			note := filepath.Join(t.TempDir(), "pid")
			c := s.sh(t, script, note)
			pid := pidIn(t, note)
			c.Close()
			dies(t, pid)
		})
	}
}

// The stream ends with the process, whatever still holds it.
func TestAttachEndsWithTheProcess(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.sh(t, `sleep 600 & echo $!`)
	got := c.all()
	pid, err := strconv.Atoi(strings.TrimSpace(got))
	if err != nil {
		t.Fatalf("%q", got)
	}
	dies(t, pid)
	// One that left the group outlives it, as in a box, and can't use the stream.
	note := filepath.Join(t.TempDir(), "pid")
	c = s.sh(t, `setsid sh -c 'echo $$ >"$1"; exec sleep 600' sh "$1" & while [ ! -s "$1" ]; do :; done; echo ok`, note)
	pid = pidIn(t, note)
	t.Cleanup(func() { unix.Kill(pid, unix.SIGKILL) })
	if got := c.all(); got != "ok\n" {
		t.Fatalf("%q", got)
	}
}

func TestAttachBusy(t *testing.T) {
	s := launch(t, 1<<20)
	open := make([]*client, maxAttached)
	for i := range open {
		open[i] = s.sh(t, `exec cat`)
	}
	if _, r := s.attach(t, "/bin/true"); r.Error != "busy" {
		t.Fatalf("one too many: %+v", r)
	}
	open[0].Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		c, r := s.attach(t, "/bin/true")
		if r.Outcome == "accepted" {
			c.all()
			return
		}
		if r.Error != "busy" || time.Now().After(deadline) {
			t.Fatalf("no place was freed: %+v", r)
		}
	}
}

// The answer is the first thing on the stream, however fast the program writes.
func TestAttachAnswersFirst(t *testing.T) {
	s := launch(t, 1<<20)
	for range 20 {
		var wg sync.WaitGroup
		for range maxAttached / 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := net.Dial("unix", s.path)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(20 * time.Second))
				var h wire.Hello
				var r wire.Reply
				if wire.Read(c, &h) != nil || wire.Write(c, wire.Hello{Version: wire.Version}) != nil ||
					wire.Write(c, wire.Request{Op: "attach", Args: []string{"/bin/echo", "first"}}) != nil {
					t.Error("no handshake")
					return
				}
				if err := wire.Read(c, &r); err != nil || r.Outcome != "accepted" {
					// "busy" only means the last round's places aren't free yet.
					if r.Error != "busy" {
						t.Errorf("answer %+v: %v", r, err)
					}
					return
				}
				if b, err := io.ReadAll(c); err != nil || string(b) != "first\n" {
					t.Errorf("%q: %v", b, err)
				}
			}()
		}
		wg.Wait()
	}
}

// frame sends a request as it is written.
func (c *client) frame(body string) wire.Reply {
	c.t.Helper()
	if _, err := c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...)); err != nil {
		c.t.Fatal(err)
	}
	var r wire.Reply
	if err := wire.Read(c, &r); err != nil {
		c.t.Fatal(err)
	}
	return r
}

func TestAttachRefuses(t *testing.T) {
	s := launch(t, 1<<20)
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		dir  string
		want string
	}{
		{nil, "", wire.AttachInvalid},
		{[]string{"/bin/echo", "a\x00b"}, "", wire.AttachInvalid},
		{[]string{"/no/such/program"}, "", wire.AttachNotFound},
		{[]string{"noclip-no-such-program"}, "", wire.AttachNotFound},
		{[]string{"/usr/bin"}, "", wire.AttachNotFound},
		{[]string{plain}, "", wire.AttachNotFound},
		{[]string{"./plain"}, filepath.Dir(plain), wire.AttachNotFound},
		{[]string{"/bin/true"}, "/no/such/folder", wire.AttachBadFolder},
		{[]string{"/bin/true"}, plain, wire.AttachBadFolder},
	} {
		r := s.connect(t, "").call(wire.Request{Op: "attach", Args: tc.args, Dir: tc.dir})
		if r.Error != tc.want || r.Outcome != "" {
			t.Fatalf("%q in %q: %+v, not %q", tc.args, tc.dir, r, tc.want)
		}
	}
	// A field this box doesn't know, or one that means nothing to attach:
	// nothing starts.
	note := filepath.Join(t.TempDir(), "ran")
	for _, field := range []string{`"newer":true`, `"id":1`, `"id":0`, `"data":""`, `"signal":15`, `"Args":[]`, `"env":1`} {
		c := s.connect(t, "")
		r := c.frame(`{"op":"attach","args":["/bin/touch",` + strconv.Quote(note) + `],` + field + `}`)
		if r.Error != wire.AttachInvalid {
			t.Fatalf("%s: %+v", field, r)
		}
		c.all()
	}
	if _, err := os.Stat(note); !os.IsNotExist(err) {
		t.Fatal("it ran")
	}
}

// The program may leave env and dir out, and they mean what start means.
func TestAttachEnvAndDir(t *testing.T) {
	s := launch(t, 1<<20)
	dir := t.TempDir()
	c := s.connect(t, "")
	if r := c.ok(wire.Request{Op: "attach", Args: []string{"sh", "-c", `echo "$PWD ${PATH:-none} $X"`}, Env: []string{"X=1"}, Dir: dir}); r.Outcome != "accepted" {
		t.Fatalf("%+v", r)
	}
	if got := c.all(); !strings.HasPrefix(got, dir+" ") || !strings.HasSuffix(got, " 1\n") {
		t.Fatalf("%q", got)
	}
}

func TestAttachSocketBlocks(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.sh(t, `grep flags /proc/self/fdinfo/0`)
	got := c.all()
	flags, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(got, "flags:")), 8, 64)
	if err != nil || flags&unix.O_NONBLOCK != 0 {
		t.Fatalf("%q", got)
	}
}

// A copy in small pieces, slower than the program reads.
func TestAttachSlowStream(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.sh(t, `head -c "$1" | wc -c`, "100")
	for range 10 {
		time.Sleep(20 * time.Millisecond)
		if _, err := c.Write([]byte("0123456789")); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.TrimSpace(c.all()); got != "100" {
		t.Fatalf("%q", got)
	}
}

// The hub closing ends the program at once: it can clean up, also with what was
// sent still unread.
func TestAttachTerminates(t *testing.T) {
	old := time.Now()
	s := launch(t, 1<<20)
	dir := t.TempDir()
	note, cleaned := filepath.Join(dir, "pid"), filepath.Join(dir, "cleaned")
	c := s.sh(t, `trap 'echo >"$2"; exit 1' TERM; echo $$ >"$1"; while :; do sleep 0.01; done`, note, cleaned)
	pid := pidIn(t, note)
	if _, err := c.Write(make([]byte, 64<<10)); err != nil {
		t.Fatal(err)
	}
	c.Close()
	dies(t, pid)
	if _, err := os.Stat(cleaned); err != nil {
		t.Fatal("it got no TERM", err, time.Since(old))
	}
}

// stderr is read however much it is, and a descendant that keeps it, or the
// stream, holds up neither the end nor the next one.
func TestAttachStderr(t *testing.T) {
	s := launch(t, 1<<20)
	c := s.sh(t, `head -c 8388608 /dev/zero >&2; echo ok; exit 3`)
	if got := c.all(); got != "ok\n" {
		t.Fatalf("%q", got)
	}
	for _, leave := range []string{"", "setsid "} {
		note := filepath.Join(t.TempDir(), "pid")
		begun := time.Now()
		c := s.sh(t, leave+`sh -c 'echo $$ >"$1"; exec sleep 600 >/dev/null <&2' sh "$1" & while [ ! -s "$1" ]; do :; done; echo ok`, note)
		pid := pidIn(t, note)
		t.Cleanup(func() { unix.Kill(pid, unix.SIGKILL) })
		if got := c.all(); got != "ok\n" {
			t.Fatalf("%q", got)
		}
		if time.Since(begun) > 3*time.Second {
			t.Fatal("stderr held up the end")
		}
		if leave == "" {
			dies(t, pid)
		}
	}
}

// An operation the box doesn't have is told apart from a process it doesn't.
func TestUnknownRequest(t *testing.T) {
	c := launch(t, 1<<20).connect(t, "")
	for _, q := range []wire.Request{{Op: "newer"}, {Op: "newer", Process: 7}} {
		if r := c.call(q); r.Error != "unknown request" {
			t.Fatalf("%+v: %+v", q, r)
		}
	}
	for _, op := range []string{"signal", "forget", "write", "query", "close", "read"} {
		if r := c.call(wire.Request{Op: op, Process: 7}); r.Error != "unknown process" {
			t.Fatalf("%s: %+v", op, r)
		}
	}
}
