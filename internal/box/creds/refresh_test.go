package creds

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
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
func launch(t *testing.T, host, box string, extra ...string) net.Conn {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "creds-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "box.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	must(t, err)
	l.SetUnlinkOnClose(false)
	defer l.Close()
	f, err := l.File()
	must(t, err)
	defer f.Close()
	bin := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_BOX_BIN"))
	args := []string{"--ro-bind", bin, "/noclip-box", "--bind", t.TempDir(), "/state",
		"--bind", box, host}
	// Extra binds come after the box-home bind so they overlay it.
	args = append(args, extra...)
	args = append(args, "/noclip-box", "--state", "/state")
	cmd := isolated(args...)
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

// Stand in for the shared issuer on a single test instance. Return raw
// diagnostics so the tests can detect leaks through Refresh.
func startOn(conn net.Conn) StartFunc {
	id := uint64(40)
	return func(ctx context.Context, instance string, args []string) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		id++
		r, err := request(conn, wire.Request{Op: "start", ID: id, Args: args})
		if err != nil {
			return 0, err
		}
		if r.Error != "" || r.Outcome != "started" {
			return 0, errors.New(r.Error)
		}
		return r.Process, nil
	}
}

func TestRefreshSharedStarts(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	c := launch(t, host, box)
	control, err := net.Dial("unix", c.RemoteAddr().String())
	must(t, err)
	defer control.Close()
	must(t, control.SetDeadline(time.Now().Add(10*time.Second)))
	var h wire.Hello
	must(t, wire.Read(control, &h))
	must(t, wire.Write(control, h))
	start := startOn(control)
	check := func(id uint64, process int) {
		t.Helper()
		q := wire.Request{Op: "queryStart", ID: id}
		r, err := request(control, q)
		must(t, err)
		if r.Error != "" || r.Outcome != "started" || r.Process != process {
			t.Fatalf("start %d: outcome %q, process %d, want %d", id, r.Outcome, r.Process, process)
		}
		dup, err := request(control, wire.Request{Op: "start", ID: id, Args: []string{"/bin/true"}})
		must(t, err)
		if dup.Error == "" || dup.Process != 0 {
			t.Fatal("duplicate start accepted", id)
		}
	}
	ordinary := func(id uint64, process int, name string) {
		t.Helper()
		p, err := start(t.Context(), h.Instance, []string{"/bin/echo", name})
		must(t, err)
		check(id, process)
		if p != process {
			t.Fatal("wrong command process", p)
		}
		for {
			r, err := request(control, wire.Request{Op: "read", Process: p, Stream: "stdout"})
			must(t, err)
			if r.Error != "" || r.EOF || len(r.Data) != 0 {
				if r.Error != "" || string(r.Data) != name+"\n" {
					t.Fatal("wrong command output", name)
				}
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	ordinary(41, 1, "before")
	copies := 0
	_, err = Refresh(t.Context(), host, c, allHarnesses, func(ctx context.Context, instance string, args []string) (int, error) {
		if instance != h.Instance || instance == "" {
			t.Fatal("start on a different instance")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > defaultRefreshTimeout {
			t.Fatal("unbounded start")
		}
		if copies == 1 {
			check(42, 2) // The previous copy was already forgotten.
			ordinary(43, 3, "between")
		}
		copies++
		return start(ctx, instance, args)
	})
	must(t, err)
	if copies != 2 {
		t.Fatal("wrong number of copies", copies)
	}
	check(44, 4)
	ordinary(45, 5, "after")
	checkFile(t, filepath.Join(box, firstPath), secret)
	checkFile(t, filepath.Join(box, secondPath), secret)
	r, err := request(control, wire.Request{Op: "list"})
	must(t, err)
	if len(r.Processes) != 3 || r.Processes[0].Number != 1 || r.Processes[1].Number != 3 || r.Processes[2].Number != 5 {
		t.Fatal("unexpected children after refresh")
	}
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
	must(t, os.Chmod(filepath.Join(box, secondPath), 0644))
	large := strings.Repeat(secret+"\xff\n", 10000)
	put(t, filepath.Join(host, deepPath), large)
	check := guard(t, target)
	c := launch(t, host, box)
	missing, err := Refresh(context.Background(), host, c, allHarnesses, startOn(c))
	must(t, err)
	if len(missing) != 0 {
		t.Fatal("reported missing files")
	}
	check()
	// The rename replaces the link itself with a regular 0600 file; the
	// link's old target is untouched and no file appears at its path in
	// the box. A pre-existing wider mode is reset to 0600 as well.
	checkFile(t, link, secret)
	checkFile(t, target, "host only")
	if _, err := os.Lstat(filepath.Join(box, "target")); !os.IsNotExist(err) {
		t.Fatal("created a file at the link target in the box")
	}
	checkFile(t, filepath.Join(box, secondPath), "\x00"+secret)
	checkFile(t, filepath.Join(box, deepPath), large)
	checkForgotten(t, c)

	t.Run("link to directory", func(t *testing.T) {
		host, box := homes(t)
		linked := t.TempDir()
		must(t, os.Chmod(linked, 0700))
		put(t, filepath.Join(host, firstPath), secret)
		must(t, os.Mkdir(filepath.Join(box, ".claude"), 0700))
		must(t, os.Symlink(linked, filepath.Join(box, firstPath)))
		// Bind the directory at the same absolute path inside the
		// namespace, or the link would dangle there (its /tmp is a
		// fresh tmpfs) and plain mv would replace it anyway.
		c := launch(t, host, box, "--bind", linked, linked)
		missing, err := Refresh(context.Background(), host, c, []Harness{harness.ClaudeCode}, startOn(c))
		must(t, err)
		if len(missing) != 0 {
			t.Fatal("reported missing files for link to directory")
		}
		// mv -fT replaces the link itself; with plain mv -f the
		// temporary file would move into the linked directory.
		checkFile(t, filepath.Join(box, firstPath), secret)
		entries, err := os.ReadDir(linked)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("temporary file moved into the linked directory")
		}
		checkForgotten(t, c)
	})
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

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".noclip.") {
			t.Fatal("temporary file left behind")
		}
	}
}

func TestRefreshFailure(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	must(t, os.MkdirAll(filepath.Join(box, firstPath), 0700))
	c := launch(t, host, box)
	_, err := Refresh(context.Background(), host, c, allHarnesses, startOn(c))
	refused(t, err)
	assertNoTemp(t, filepath.Join(box, ".claude"))
	checkForgotten(t, c)
}

func TestRefreshEnabledHarnesses(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	put(t, filepath.Join(host, deepPath), secret)
	check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, deepPath))
	c := launch(t, host, box)
	missing, err := Refresh(context.Background(), host, c, []Harness{harness.Codex}, startOn(c))
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing logins for disabled harnesses")
	}
	checkFile(t, filepath.Join(box, secondPath), secret)
	entries, err := os.ReadDir(box)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != ".codex" {
		t.Fatal("copied a disabled harness")
	}
	checkForgotten(t, c)
}

func TestRefreshEmptyHarnesses(t *testing.T) {
	host, _ := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	put(t, filepath.Join(host, deepPath), secret)
	check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, secondPath), filepath.Join(host, deepPath))
	c := script(t, 0, "none")
	missing, err := Refresh(context.Background(), host, c, nil, startOn(c))
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing logins with no harnesses enabled")
	}
	var h wire.Hello
	must(t, wire.Read(&c.requests, &h))
	if c.requests.Len() != 0 {
		t.Fatal("sent a copy request with no harnesses enabled")
	}
}

func TestRefreshLiteralHarnesses(t *testing.T) {
	cases := []struct{ name, path string }{
		{"claude", firstPath},
		{"codex", secondPath},
		{"agy", deepPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, box := homes(t)
			for _, path := range []string{firstPath, secondPath, deepPath} {
				put(t, filepath.Join(host, path), secret)
			}
			var guarded []string
			for _, path := range []string{firstPath, secondPath, deepPath} {
				if path != tc.path {
					guarded = append(guarded, filepath.Join(host, path))
				}
			}
			check := guard(t, guarded...)
			c := launch(t, host, box)
			missing, err := Refresh(context.Background(), host, c, []Harness{Harness(tc.name)}, startOn(c))
			must(t, err)
			check()
			if len(missing) != 0 {
				t.Fatal("reported missing logins for disabled harnesses")
			}
			checkFile(t, filepath.Join(box, tc.path), secret)
			entries, err := os.ReadDir(box)
			must(t, err)
			if len(entries) != 1 || entries[0].Name() != strings.Split(tc.path, "/")[0] {
				t.Fatal("copied a disabled harness")
			}
			checkForgotten(t, c)
		})
	}
}

func TestRefreshInvalidSelection(t *testing.T) {
	cases := []struct {
		name    string
		enabled []Harness
		bad     string
	}{
		{"unknown old name", []Harness{harness.ClaudeCode, Harness("antigravity")}, "antigravity"},
		{"unknown", []Harness{harness.Codex, Harness("nope")}, "nope"},
		{"duplicate", []Harness{Harness("claude"), Harness("agy"), Harness("claude")}, "claude"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, _ := homes(t)
			for _, path := range []string{firstPath, secondPath, deepPath} {
				put(t, filepath.Join(host, path), secret)
			}
			check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, secondPath), filepath.Join(host, deepPath))
			// No Hello is primed: validation must fail before
			// anything is read from, or written to, the connection.
			c := new(scriptedConn)
			_, err := Refresh(context.Background(), host, c, tc.enabled, startOn(c))
			if err == nil {
				t.Fatal("invalid selection succeeded")
			}
			if !strings.Contains(err.Error(), tc.bad) {
				t.Fatalf("error %q does not name %q", err, tc.bad)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("secret in error")
			}
			check()
			if c.requests.Len() != 0 {
				t.Fatal("wrote to connection with invalid selection")
			}
		})
	}
}

func TestRefreshEmptySelection(t *testing.T) {
	host, _ := homes(t)
	for _, path := range []string{firstPath, secondPath, deepPath} {
		put(t, filepath.Join(host, path), secret)
	}
	check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, secondPath), filepath.Join(host, deepPath))
	c := script(t, 0, "none")
	missing, err := Refresh(context.Background(), host, c, []Harness{}, startOn(c))
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing logins with no harnesses enabled")
	}
	var h wire.Hello
	must(t, wire.Read(&c.requests, &h))
	if c.requests.Len() != 0 {
		t.Fatal("sent a copy request with no harnesses enabled")
	}
}

func TestRefreshDisabledDanglingSymlink(t *testing.T) {
	paths := map[Harness]string{
		harness.ClaudeCode:  firstPath,
		harness.Codex:       secondPath,
		harness.Antigravity: deepPath,
	}
	for _, disabled := range allHarnesses {
		t.Run(string(disabled), func(t *testing.T) {
			host, box := homes(t)
			var enabled []Harness
			for _, h := range allHarnesses {
				if h != disabled {
					enabled = append(enabled, h)
					put(t, filepath.Join(host, paths[h]), secret)
				}
			}
			disabledPath := filepath.Join(host, paths[disabled])
			must(t, os.MkdirAll(filepath.Dir(disabledPath), 0700))
			must(t, os.Symlink(filepath.Join(t.TempDir(), "nowhere"), disabledPath))
			c := launch(t, host, box)
			missing, err := Refresh(context.Background(), host, c, enabled, startOn(c))
			must(t, err)
			if len(missing) != 0 {
				t.Fatal("reported missing logins for enabled harnesses")
			}
			for _, h := range enabled {
				checkFile(t, filepath.Join(box, paths[h]), secret)
			}
			entries, err := os.ReadDir(box)
			must(t, err)
			if len(entries) != len(enabled) {
				t.Fatal("copied a disabled harness")
			}
			checkForgotten(t, c)
		})
	}
}

type scriptedConn struct {
	net.Conn
	replies, requests bytes.Buffer
}

func (c *scriptedConn) Read(data []byte) (int, error)  { return c.replies.Read(data) }
func (c *scriptedConn) Write(data []byte) (int, error) { return c.requests.Write(data) }
func (c *scriptedConn) SetDeadline(time.Time) error    { return nil }

func TestRefreshRejectsInvalidInstance(t *testing.T) {
	c := new(scriptedConn)
	must(t, wire.Write(&c.replies, wire.Hello{Version: wire.Version, Instance: "../.."}))
	if _, err := Refresh(t.Context(), t.TempDir(), c, nil, nil); err == nil || c.requests.Len() != 0 {
		t.Fatalf("invalid hello: %v, wrote %d bytes", err, c.requests.Len())
	}
}

const process = 400

var operations = []string{"start", "write", "close", "list", "forget"}

func script(t *testing.T, copies int, fail string) *scriptedConn {
	t.Helper()
	c := new(scriptedConn)
	must(t, wire.Write(&c.replies, wire.Hello{Version: wire.Version, Instance: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}))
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
				r.Outcome, r.Process = "started", process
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
			missing, err := Refresh(context.Background(), host, c, allHarnesses, startOn(c))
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
				if op == "start" {
					if q.ID != 41 || len(q.Args) != 5 || q.Args[0] != "/bin/sh" || q.Args[1] != "-c" || q.Args[3] != "sh" || q.Args[4] != strconv.Itoa(len(secret)) {
						t.Fatal("wrong start arguments or expected byte count")
					}
					for _, want := range []string{"umask 077", "mkdir -p", "mktemp", ".noclip.XXXXXX", "cat > \"$tmp\"", "wc -c", "\"$1\"", "mv -fT", "trap", "rm -f"} {
						if !strings.Contains(q.Args[2], want) {
							t.Fatal("copy script is missing an atomic-write step")
						}
					}
				} else if op == "write" {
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
		_, err := First(home, home+"/box", allHarnesses)
		must(t, err)
		_, err = Refresh(context.Background(), home, c, allHarnesses, startOn(c))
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

func TestRefreshFIFO(t *testing.T) {
	for _, kind := range []string{"target", "folder"} {
		t.Run(kind, func(t *testing.T) {
			host, box := homes(t)
			put(t, filepath.Join(host, firstPath), secret)
			put(t, filepath.Join(host, secondPath), secret)
			put(t, filepath.Join(box, secondPath), "old-second")
			var fifo string
			if kind == "target" {
				must(t, os.MkdirAll(filepath.Join(box, ".claude"), 0700))
				fifo = filepath.Join(box, firstPath)
			} else {
				fifo = filepath.Join(box, ".claude")
			}
			must(t, unix.Mkfifo(fifo, 0600))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			c := launch(t, host, box)
			_, err := Refresh(ctx, host, c, allHarnesses, startOn(c))
			refused(t, err)
			// The first copy fails, so the next login is untouched.
			checkFile(t, filepath.Join(box, secondPath), "old-second")
			st, err := os.Lstat(fifo)
			must(t, err)
			if st.Mode()&os.ModeNamedPipe == 0 {
				t.Fatal("FIFO was replaced")
			}
			if kind == "target" {
				assertNoTemp(t, filepath.Join(box, ".claude"))
			}
			checkForgotten(t, c)
		})
	}
}

// shortInputConn drops one byte from each write request, simulating input
// that arrives short of the expected count. The box receives the rest.
type shortInputConn struct {
	net.Conn
	pending []byte
}

func (c *shortInputConn) Write(p []byte) (int, error) {
	c.pending = append(c.pending, p...)
	for len(c.pending) >= 4 {
		n := int(binary.BigEndian.Uint32(c.pending[:4]))
		if len(c.pending) < 4+n {
			break
		}
		frame := append([]byte(nil), c.pending[4:4+n]...)
		c.pending = c.pending[4+n:]
		var q wire.Request
		if err := json.Unmarshal(frame, &q); err == nil && q.Op == "write" && len(q.Data) > 0 {
			q.Data = q.Data[:len(q.Data)-1]
			if err := wire.Write(c.Conn, q); err != nil {
				return 0, err
			}
			continue
		}
		if _, err := c.Conn.Write(binary.BigEndian.AppendUint32(nil, uint32(len(frame)))); err != nil {
			return 0, err
		}
		if _, err := c.Conn.Write(frame); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func TestRefreshShortInput(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(box, firstPath), "old-login")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := launch(t, host, box)
	_, err := Refresh(ctx, host, &shortInputConn{Conn: c}, allHarnesses, startOn(c))
	refused(t, err)
	checkFile(t, filepath.Join(box, firstPath), "old-login")
	assertNoTemp(t, filepath.Join(box, ".claude"))
	checkForgotten(t, c)
}

func TestRefreshRenameFailure(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	put(t, filepath.Join(box, secondPath), "old-second")
	// Bind-mount an old login over the destination inside the box.
	// Renaming onto a mount point fails with EBUSY, so the script
	// reaches mv and fails there, after writing the temporary file.
	old := filepath.Join(t.TempDir(), "old-login")
	must(t, os.WriteFile(old, []byte("old-login"), 0644))
	must(t, os.Chmod(old, 0644))
	// A placeholder makes the parent directory and mount point exist
	// before the bind overlays them inside the namespace.
	put(t, filepath.Join(box, firstPath), "placeholder")
	c := launch(t, host, box, "--bind", old, filepath.Join(host, firstPath))
	_, err := Refresh(context.Background(), host, c, allHarnesses, startOn(c))
	refused(t, err)
	st, err := os.Lstat(old)
	must(t, err)
	if st.Mode() != 0644 {
		t.Fatalf("bind-mounted old login mode changed: %v", st.Mode())
	}
	data, err := os.ReadFile(old)
	must(t, err)
	if string(data) != "old-login" {
		t.Fatal("bind-mounted old login was replaced")
	}
	// The first copy failed, so the next login is untouched.
	checkFile(t, filepath.Join(box, secondPath), "old-second")
	assertNoTemp(t, filepath.Join(box, ".claude"))
	checkForgotten(t, c)
}

// stallingConn returns a net.Pipe client whose peer sends Hello, echoes
// it, and then never replies to anything else.
func stallingConn(t *testing.T) net.Conn {
	t.Helper()
	client, peer := net.Pipe()
	t.Cleanup(func() { client.Close(); peer.Close() })
	go func() {
		if wire.Write(peer, wire.Hello{Version: wire.Version, Instance: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}) != nil {
			return
		}
		var h wire.Hello
		if wire.Read(peer, &h) != nil {
			return
		}
		// Stall until cleanup closes peer.
		_, _ = peer.Read(make([]byte, 1))
	}()
	return client
}

// refreshWithLimit runs Refresh in a goroutine and fails the test if it
// has not returned within limit, instead of hanging the whole binary.
func refreshWithLimit(t *testing.T, limit time.Duration, ctx context.Context, host string, c net.Conn, enabled []Harness, start StartFunc) ([]string, error, time.Duration) {
	t.Helper()
	type result struct {
		missing []string
		err     error
	}
	done := make(chan result, 1)
	startTime := time.Now()
	go func() {
		missing, err := Refresh(ctx, host, c, enabled, start)
		done <- result{missing, err}
	}()
	select {
	case r := <-done:
		return r.missing, r.err, time.Since(startTime)
	case <-time.After(limit):
		t.Fatalf("Refresh did not return within %v", limit)
		return nil, nil, 0
	}
}

func TestRefreshStallingPeer(t *testing.T) {
	t.Run("context deadline", func(t *testing.T) {
		host, _ := homes(t)
		put(t, filepath.Join(host, firstPath), secret)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		c := stallingConn(t)
		_, err, elapsed := refreshWithLimit(t, 2*time.Second, ctx, host, c, allHarnesses, startOn(c))
		refused(t, err)
		if elapsed < 100*time.Millisecond || elapsed >= 2*time.Second {
			t.Fatalf("stall returned after %v, want near the 200ms deadline", elapsed)
		}
	})
	t.Run("default timeout", func(t *testing.T) {
		host, _ := homes(t)
		put(t, filepath.Join(host, firstPath), secret)
		old := defaultRefreshTimeout
		defaultRefreshTimeout = 200 * time.Millisecond
		t.Cleanup(func() { defaultRefreshTimeout = old })
		c := stallingConn(t)
		_, err, elapsed := refreshWithLimit(t, 2*time.Second, context.Background(), host, c, allHarnesses, startOn(c))
		refused(t, err)
		if elapsed < 100*time.Millisecond || elapsed >= 2*time.Second {
			t.Fatalf("stall returned after %v, want near the lowered default", elapsed)
		}
	})
}

func TestRefreshContextCancellation(t *testing.T) {
	host, _ := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	// No deadline: only cancellation can end the stall.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)
	c := stallingConn(t)
	_, err, elapsed := refreshWithLimit(t, time.Second, ctx, host, c, allHarnesses, startOn(c))
	refused(t, err)
	if elapsed < 50*time.Millisecond || elapsed >= time.Second {
		t.Fatalf("cancellation returned after %v, want near 100ms", elapsed)
	}
}
