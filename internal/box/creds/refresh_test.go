package creds

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

func isolated(command ...string) *exec.Cmd {
	args := []string{"--die-with-parent", "--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--chdir", "/"}
	return exec.Command("/usr/bin/bwrap", append(args, command...)...)
}

// Run the real box server with the listener on fd 3. Give the box home the
// same absolute name inside its mount namespace as the host home outside it.
func launch(t *testing.T, host, box string) net.Conn {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "creds-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "box.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	must(t, err)
	defer l.Close()
	f, err := l.File()
	must(t, err)
	defer f.Close()
	bin := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_BOX_BIN"))
	cmd := isolated("--ro-bind", bin, "/noclip-box", "--bind", t.TempDir(), "/state",
		"--bind", box, host, "/noclip-box", "--state", "/state")
	cmd.Env = []string{"HOME=" + host, "PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{f}
	cmd.Stderr = os.Stderr
	must(t, cmd.Start())
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	c, err := net.Dial("unix", path)
	must(t, err)
	t.Cleanup(func() { c.Close() })
	must(t, c.SetDeadline(time.Now().Add(10*time.Second)))
	return c
}

func TestRefresh(t *testing.T) {
	host, box := homes(t)
	link := filepath.Join(box, firstPath)
	must(t, os.Mkdir(filepath.Dir(link), 0700))
	target := filepath.Join(host, "target")
	put(t, target, "host only")
	must(t, os.Symlink(target, link))
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), "\x00"+secret)
	put(t, filepath.Join(box, secondPath), strings.Repeat("old", 50))
	large := strings.Repeat(secret+"\xff\n", 10000)
	put(t, filepath.Join(host, deepPath), large)
	check := guard(t, target)
	c := launch(t, host, box)
	missing, err := Refresh(host, c)
	must(t, err)
	if len(missing) != 0 {
		t.Fatal("reported missing files")
	}
	check()
	checkFile(t, target, "host only")
	checkFile(t, filepath.Join(box, "target"), secret)
	checkFile(t, filepath.Join(box, secondPath), "\x00"+secret)
	checkFile(t, filepath.Join(box, deepPath), large)
	got, err := os.Readlink(link)
	must(t, err)
	if got != target {
		t.Fatal("destination link changed")
	}
	checkForgotten(t, c)
}

func checkForgotten(t *testing.T, c net.Conn) {
	t.Helper()
	must(t, wire.Write(c, wire.Request{Op: "list"}))
	var r wire.Reply
	must(t, wire.Read(c, &r))
	if r.Error != "" || len(r.Processes) != 0 {
		t.Fatal("expected no remaining children")
	}
}

func TestRefreshFailure(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	must(t, os.MkdirAll(filepath.Join(box, firstPath), 0700))
	c := launch(t, host, box)
	_, err := Refresh(host, c)
	refused(t, err)
	checkForgotten(t, c)
}

type scriptedConn struct {
	net.Conn
	replies, requests bytes.Buffer
}

func (c *scriptedConn) Read(data []byte) (int, error)  { return c.replies.Read(data) }
func (c *scriptedConn) Write(data []byte) (int, error) { return c.requests.Write(data) }

const process = 400

var operations = []string{"start", "write", "close", "list", "forget"}

func script(t *testing.T, copies int, fail string) *scriptedConn {
	t.Helper()
	c := new(scriptedConn)
	must(t, wire.Write(&c.replies, wire.Hello{Version: wire.Version, Instance: "test"}))
	exit := 0
	if fail == "exit" {
		exit = 1
	}
	outcome := "written"
	if fail == "outcome" {
		outcome = "unknown"
	}
	for range copies {
		for _, op := range operations {
			var r wire.Reply
			switch op {
			case "start":
				r.Process = process
			case "write":
				r.Outcome = outcome
			case "list":
				r.Processes = []wire.Process{{Number: process, Exit: &exit}}
			}
			if op == fail {
				r.Error = secret
			}
			must(t, wire.Write(&c.replies, r))
		}
	}
	return c
}

func TestRefreshProtocol(t *testing.T) {
	for _, fail := range []string{"none", "start", "write", "close", "list", "forget", "outcome", "exit"} {
		t.Run(fail, func(t *testing.T) {
			host, _ := homes(t)
			put(t, filepath.Join(host, deepPath), secret)
			c := script(t, 1, fail)
			missing, err := Refresh(host, c)
			if fail != "none" {
				refused(t, err)
				return
			}
			must(t, err)
			if !slices.Equal(missing, []string{firstPath, secondPath}) {
				t.Fatal("wrong missing logins")
			}
			var h wire.Hello
			must(t, wire.Read(&c.requests, &h))
			for _, op := range operations {
				var q wire.Request
				must(t, wire.Read(&c.requests, &q))
				if q.Op != op || strings.Contains(strings.Join(append(q.Args, q.Env...), " ")+q.Dir, secret) {
					t.Fatal("unexpected operation or secret in command")
				}
				if op == "write" {
					if q.Process != process || q.ID != 1 || string(q.Data) != secret {
						t.Fatal("wrong input")
					}
				} else if len(q.Data) != 0 {
					t.Fatal("unexpected input data")
				}
			}
			if c.requests.Len() != 0 {
				t.Fatal("extra requests")
			}
		})
	}
}

// Trace only opens, never reads or writes. strace -y gives the kernel's
// resolved path for each returned fd, including the /proc/self/fd reopens.
func TestHomeOpens(t *testing.T) {
	exe, err := os.Executable()
	must(t, err)
	const home = "/tmp/home"
	if exe == "/probe" {
		c := script(t, 3, "none")
		put(t, home+"/begin", "")
		_, err := First(home, home+"/box")
		must(t, err)
		_, err = Refresh(home, c)
		must(t, err)
		put(t, home+"/end", "")
		return
	}
	host, _ := homes(t)
	for _, path := range []string{firstPath, secondPath, deepPath} {
		put(t, filepath.Join(host, path), secret)
	}
	must(t, os.Mkdir(filepath.Join(host, "box"), 0700))
	cmd := isolated("--ro-bind", exe, "/probe", "--bind", host, home,
		"/usr/bin/strace", "-f", "-qq", "-y", "-z", "-e", "signal=none",
		"-e", "trace=open,openat,openat2,creat", "-o", home+"/trace",
		"/probe", "-test.run=^TestHomeOpens$")
	cmd.Env = []string{"HOME=" + home, "GORACE=atexit_sleep_ms=0"}
	cmd.Stderr = os.Stderr
	must(t, cmd.Run())
	data, err := os.ReadFile(filepath.Join(host, "trace"))
	must(t, err)
	_, trace, start := strings.Cut(string(data), "<"+home+"/begin>\n")
	trace, _, end := strings.Cut(trace, "<"+home+"/end>")
	if !start || !end || !strings.Contains(trace, "\n") || !strings.Contains(trace, "<"+home+"/box/"+deepPath+">") {
		t.Fatal("incomplete trace of login copies")
	}
	// Drop the final marker line. Exclude test runtime startup and teardown.
	for line := range strings.SplitSeq(trace[:strings.LastIndexByte(trace, '\n')], "\n") {
		i := strings.LastIndex(line, "<")
		if i < 0 || (line[i:] != "<"+home+">" && !strings.HasPrefix(line[i:], "<"+home+"/")) {
			t.Fatal("open outside the temporary home")
		}
	}
}
