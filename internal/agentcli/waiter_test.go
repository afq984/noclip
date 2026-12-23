package agentcli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

// TestWakeHookProcess is not a test: it is the hook the tests below run.
func TestWakeHookProcess(t *testing.T) {
	if os.Getenv("NOCLIP_TEST_WAKE") == "" {
		t.Skip("run by the waiting hooks' tests")
	}
	os.Exit(Run(t.Context(), []string{"hook", "claude", "Stop", "--wake"}, os.Stdin, os.Stdout, os.Stderr))
}

// standIn is a made-up agent: a process that runs a wake hook for each line it
// reads, each with its own child.
type standIn struct {
	t     *testing.T
	cmd   *exec.Cmd
	in    io.Writer
	out   *bufio.Reader
	log   string
	hooks []int
}

func newStandIn(t *testing.T) *standIn {
	t.Helper()
	a := &standIn{t: t, log: filepath.Join(t.TempDir(), "said")}
	a.cmd = exec.Command("/bin/sh", "-c", `while read -r session; do
		printf '{"session_id":"%s"}' "$session" | "$0" -test.run='^TestWakeHookProcess$' >/dev/null 2>>"$1" & echo $!
		done`, os.Args[0], a.log)
	a.cmd.Env = append(os.Environ(), "NOCLIP_TEST_WAKE=1")
	in, err := a.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	a.in, a.out = in, bufio.NewReader(out)
	if err := a.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, pid := range a.hooks {
			if running(pid) {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		a.kill()
	})
	return a
}

func (a *standIn) kill() {
	a.cmd.Process.Kill()
	a.cmd.Wait()
}

// hook starts one, and returns once it waits.
func (a *standIn) hook() int {
	a.t.Helper()
	if _, err := fmt.Fprintln(a.in, "session"); err != nil {
		a.t.Fatal(err)
	}
	line, err := a.out.ReadString('\n')
	if err != nil {
		a.t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		a.t.Fatal(err)
	}
	a.hooks = append(a.hooks, pid)
	said := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "noclip-wake", strconv.Itoa(a.cmd.Process.Pid))
	soon(a.t, "the hook to wait", func() bool {
		b, _ := os.ReadFile(said)
		return strings.HasPrefix(string(b), strconv.Itoa(pid)+" ")
	})
	return pid
}

// running reports a process that hasn't ended. Its parent may not have waited
// for it yet.
func running(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err == nil && !strings.Contains(string(stat), ") Z ")
}

func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waited too long for " + what)
		}
	}
}

func noHub(t *testing.T) (socket string) {
	t.Helper()
	socket = socketFixture(t)
	t.Setenv("HERDR_PANE_ID", "made-up")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	return socket
}

func TestWaitingHookEndsWithItsAgent(t *testing.T) {
	noHub(t)
	a := newStandIn(t)
	hook := a.hook()
	a.kill() // SIGKILL: nothing tells the hook
	soon(t, "the hook to end", func() bool { return !running(hook) })
}

// One hook waits for each agent, and it still rings once a hub is there.
func TestNewerWaitingHookReplacesTheOlder(t *testing.T) {
	socket := noHub(t)
	a, other := newStandIn(t), newStandIn(t)
	first, others := a.hook(), other.hook()
	var last int
	for range 3 {
		before := first
		if last != 0 {
			before = last
		}
		last = a.hook()
		soon(t, "the older hook to end", func() bool { return !running(before) })
		if !running(last) {
			t.Fatal("no hook waits")
		}
	}
	if !running(others) {
		t.Fatal("another agent's hook ended")
	}
	other.kill()
	soon(t, "the other agent's hook to end", func() bool { return !running(others) })

	fakePeer(t, socket, func(_ int, dec *json.Decoder, enc *json.Encoder) {
		var req agentwire.Request
		if peerHello(dec, enc) && dec.Decode(&req) == nil && req.Op == "doorbell.wait" {
			enc.Encode(agentwire.Frame{Push: "ring", Text: "doorbell"})
		}
	})
	soon(t, "the ring", func() bool { return !running(last) })
	if said, err := os.ReadFile(a.log); err != nil || string(said) != "doorbell\n" {
		t.Fatalf("%q %v", said, err)
	}
}

// A newer hook that the hub refuses leaves the place to the one that waits: it is
// still there once that hub has gone.
func TestRefusedHookLeavesThePlace(t *testing.T) {
	socket := noHub(t)
	hubGoes := make(chan struct{})
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for i := 0; ; i++ {
			c, err := l.Accept()
			if err != nil {
				return
			}
			dec, enc := json.NewDecoder(bufio.NewReader(c)), json.NewEncoder(c)
			var req agentwire.Request
			if peerHello(dec, enc) && dec.Decode(&req) == nil && i > 0 {
				enc.Encode(agentwire.Frame{ID: req.ID, Err: agentwire.Refuse("session_mismatch")})
			}
			if i > 0 {
				c.Close()
				continue
			}
			go func() { <-hubGoes; c.Close() }()
		}
	}()
	a := newStandIn(t)
	first := a.hook()
	second := a.hook()
	soon(t, "the refused hook to end", func() bool { return !running(second) })
	l.Close()
	close(hubGoes)
	said := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "noclip-wake", strconv.Itoa(a.cmd.Process.Pid))
	soon(t, "the first hook to take its place again", func() bool {
		b, _ := os.ReadFile(said)
		return strings.HasPrefix(string(b), strconv.Itoa(first)+" ")
	})
	if !running(first) {
		t.Fatal("no hook waits")
	}
}
