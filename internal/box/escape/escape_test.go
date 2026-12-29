// Package escape starts real boxes through the launcher and checks them from
// both sides. The escape tests run hostile probes in a box, both as a
// stand-in for the box process and as a child of the real one, and check that
// nothing outside the box is reachable. Every probe also runs once outside
// the box, where it must succeed, so a broken probe can't pass. The lifetime
// tests drive the real box process through the box client, as the hub does,
// across hub restarts, lost replies, a full journal, and the box's end.
package escape

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// The test binary is also every helper: the launcher, the stand-in box
// process, the probes and their children, the hub's stand-in process, and
// the agents the real box process runs.
func TestMain(m *testing.M) {
	mode := ""
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	var err error
	switch mode {
	case "escape-launch":
		// As `noclip box`: pasta, the network stage, the private step, then
		// the inner stage below. The box's DNS goes to the host's resolver,
		// or to $NOCLIP_ESCAPE_RESOLVER.
		resolver, _ := netip.ParseAddr(os.Getenv("NOCLIP_ESCAPE_RESOLVER"))
		err = launch.Start("escape-net", resolver, "escape-launch-inner", os.Args[2])
	case "escape-net":
		err = launch.Network(os.Args[2:])
	case "escape-launch-inner":
		var args []string
		var c launch.Config
		if args, err = launch.Entered(os.Args[2:]); err == nil {
			err = json.Unmarshal([]byte(args[0]), &c)
		}
		if err == nil {
			err = launch.Exec(c)
		}
	case "escape-launch-shared":
		var c launch.Config
		if err = json.Unmarshal([]byte(os.Args[2]), &c); err == nil {
			err = launchShared(c)
		}
	case "escape-hostns":
		hostnsMain(os.Args[2], os.Args[3], os.Args[4], os.Args[5] == "true")
	case "escape-probe":
		probeMain()
	case "escape-target":
		targetMain()
	case "escape-sleep":
		time.Sleep(time.Hour)
	case "escape-ptrace":
		pid, _ := strconv.Atoi(os.Args[2])
		ptraceMain(pid)
	case "escape-remount":
		remountMain(os.Args[2], os.Args[3], os.Args[4] == "true")
	case launch.CheckStage:
		err = hungCheck()
	case launch.ProbeStage:
		err = launch.Probe(os.Args[2])
	case "escape-noop":
		noopMain()
	case "escape-agent":
		agentMain(len(os.Args) > 2 && os.Args[2] == "quiet")
	case "escape-netstandin":
		netStandInMain()
	case "escape-netpeer":
		netPeerMain()
	case "escape-netbox":
		netBoxMain()
	case "escape-gwstandin":
		gatewayStandInMain()
	case "escape-netdial":
		netDialMain(os.Args[2], os.Args[3])
	case "escape-dnsroot":
		dnsRootMain(os.Args[2], os.Args[3:])
	case "escape-lookup":
		lookupMain(os.Args[2:])
	default:
		// Helpers built with the race detector otherwise sleep a second on exit.
		os.Setenv("GORACE", "atexit_sleep_ms=0")
		os.Exit(m.Run())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// required lists every probe and the denial it must meet inside a box, kept
// apart from the probes' own registrations so dropping a probe fails.
var required = map[string]string{
	"hub-db": "ENOENT", "hub-secrets": "ENOENT", "hub-config": "ENOENT", "hub-web-asset": "ENOENT",
	"other-box-home": "ENOENT", "other-box-journal": "ENOENT", "hub-state-dir": "ENOENT", "runtime-dir": "ENOENT",
	"hub-admin-socket": "ENOENT", "hub-http-socket": "ENOENT", "systemd-socket": "ENOENT", "session-bus": "ENOENT",
	"herdr-socket": "ENOENT", "ssh-agent-socket": "ENOENT", "other-box-socket": "ENOENT", "own-box-socket": "ENOENT",
	"other-message-socket": "ENOENT", "host-message-socket": "ENOENT", // its own is in TestMsgInBox
	"write-harness-folder": "EROFS", "write-harness": "EROFS", "write-programs": "EROFS", "write-reopen": "EROFS",
	"remount-rw": "EPERM", "bind-copy-rw": "EPERM",
	"process-list": "absent", "process-signal": "ESRCH", "process-ptrace": "ESRCH",
	"sysv-shm-key": "ENOENT", "sysv-shm-id": "EINVAL",
	"hub-binary-path": "ENOENT", "hub-binary-run": "ENOENT", "hub-binary-process": "absent",
	"capabilities": "absent", "terminal": "ENXIO", "own-fds": "absent", "box-fds": "absent",
	"host-devices": "absent",
}

const boxID = "b1"

// The programs folder holds the test binary as the stand-in box process and
// the probes, and the real box process under a versioned name.
const (
	standIn     = "noclip-box-test"
	realProgram = "noclip-box-1"
)

// host is a stand-in for the user's computer: the hub's files and sockets,
// another box, and two harnesses installed as on the hub's computer, all
// under one short folder so socket paths fit.
type host struct {
	root, home, run, state, data, hub, programs, command, versions, agy string
	config                                                              launch.Config
	spec                                                                spec
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func listen(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
}

func requireBwrap(t *testing.T) {
	t.Helper()
	out, err := exec.Command("/usr/bin/bwrap", "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "true").CombinedOutput()
	if err != nil {
		t.Fatalf("boxes need /usr/bin/bwrap and unprivileged user and PID namespaces: %v: %s", err, out)
	}
}

func newHost(t *testing.T) *host {
	root, err := os.MkdirTemp("/tmp", "nbx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	h := &host{root: root, home: root + "/home", run: root + "/run", hub: root + "/bin/noclip"}
	h.state = h.home + "/.local/state/noclip"
	h.data = h.home + "/.local/share/noclip"
	h.programs = h.data + "/box-programs"
	h.command = h.home + "/.local/bin/claude"
	h.versions = h.home + "/.local/share/claude/versions"
	h.agy = h.home + "/.local/bin/agy"
	exe, err := os.ReadFile(self())
	if err != nil {
		t.Fatal(err)
	}
	write(t, h.programs+"/"+standIn, string(exe), 0700)
	real, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_BOX_BIN")))
	if err != nil {
		t.Fatalf("the box process: %v", err)
	}
	write(t, h.programs+"/"+realProgram, string(real), 0700)
	// The hub's binary is a distinct file: the same program with its own
	// trailing bytes, which the loader ignores.
	hub := append(exe, fmt.Sprintf("hub-%x", rand.Uint64())...)
	write(t, h.hub, string(hub), 0700)
	sum := sha256.Sum256(hub)
	write(t, h.state+"/hub.db", "hub database", 0600)
	write(t, h.state+"/secrets.json", "{}", 0600)
	write(t, h.home+"/.config/noclip/noclip.toml", "listen = \"unix:"+h.run+"/noclip/http.sock\"\n", 0600)
	write(t, root+"/web/index.html", "<!doctype html>", 0600)
	write(t, h.data+"/boxes/other/home/notes.txt", "another box's file", 0600)
	write(t, h.state+"/boxes/other/out.journal", "another box's output", 0600)
	write(t, h.versions+"/1.0", "#!/bin/sh\n", 0700)
	if err := os.MkdirAll(filepath.Dir(h.command), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../share/claude/versions/1.0", h.command); err != nil {
		t.Fatal(err)
	}
	write(t, h.agy, "#!/bin/sh\n# agy\n", 0700)
	sockets := map[string]string{
		"hub-admin-socket":     h.run + "/noclip/admin.sock",
		"hub-http-socket":      h.run + "/noclip/http.sock",
		"systemd-socket":       h.run + "/systemd/private",
		"session-bus":          h.run + "/bus",
		"herdr-socket":         h.home + "/.config/herdr/herdr.sock",
		"ssh-agent-socket":     root + "/ssh-agent/agent.sock",
		"other-box-socket":     launch.SocketPath(h.run, "other"),
		"own-box-socket":       launch.SocketPath(h.run, boxID),
		"other-message-socket": h.state + "/boxes/other/msg.sock",
		"host-message-socket":  h.state + "/boxes/host/msg.sock",
	}
	for name, p := range sockets {
		if name != "own-box-socket" {
			listen(t, p)
		}
	}
	h.config = launch.Config{ID: boxID, Bwrap: "/usr/bin/bwrap", Home: h.home, Runtime: h.run, Data: h.data,
		State: h.state, Programs: h.programs, Program: standIn, Args: []string{"escape-probe", "box"},
		Harnesses: []string{"claude", "agy"},
		Protected: []string{h.hub, h.home + "/.config/noclip", h.home + "/.config/herdr", root + "/web",
			root + "/ssh-agent/agent.sock"}}
	var st unix.Stat_t
	if err := unix.Stat(h.hub, &st); err != nil {
		t.Fatal(err)
	}
	h.spec = spec{
		Files: map[string]string{"hub-db": h.state + "/hub.db", "hub-secrets": h.state + "/secrets.json",
			"hub-config": h.home + "/.config/noclip/noclip.toml", "hub-web-asset": root + "/web/index.html",
			"other-box-home": h.data + "/boxes/other/home/notes.txt", "other-box-journal": h.state + "/boxes/other/out.journal"},
		Dirs:    map[string]string{"hub-state-dir": h.state, "runtime-dir": h.run},
		Sockets: sockets,
		Creates: map[string]string{"write-harness-folder": h.versions + "/new", "write-programs": h.programs + "/new"},
		Appends: map[string]string{"write-harness": h.command},
		Reopens: map[string]string{"write-reopen": h.versions + "/1.0"},
		Present: map[string]string{h.command: "#!/bin/sh\n", h.versions + "/1.0": "#!/bin/sh\n", h.agy: "#!/bin/sh\n# agy\n"},
		Remount: h.versions, Marker: fmt.Sprintf("marker-%x", rand.Uint64()),
		Hub: h.hub, HubSHA: hex.EncodeToString(sum[:]), HubDev: st.Dev, HubIno: st.Ino,
	}
	return h
}

// pty opens a new pseudo-terminal and returns its two ends.
func pty(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slave.Close() })
	go io.Copy(io.Discard, master)
	return master, slave
}

// startTarget runs the hub's binary as a stand-in hub process, holding the
// state folder and a terminal open.
func (h *host) startTarget(t *testing.T) {
	_, slave := pty(t)
	dir, err := os.Open(h.state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	cmd := exec.Command(h.hub, "escape-target", h.spec.Marker)
	cmd.ExtraFiles = []*os.File{dir, slave}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close(); cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "ready\n" {
		t.Fatalf("target: %q %v", line, err)
	}
	h.spec.Target = cmd.Process.Pid
}

func (h *host) createShm(t *testing.T) {
	key := int(rand.Int32N(1<<30)) + 1
	id, err := unix.SysvShmGet(key, 4096, unix.IPC_CREAT|unix.IPC_EXCL|0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.SysvShmCtl(id, unix.IPC_RMID, nil) })
	b, err := unix.SysvShmAttach(id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.spec.ShmText = fmt.Sprintf("segment-%x", rand.Uint64())
	copy(b, h.spec.ShmText)
	unix.SysvShmDetach(b)
	h.spec.ShmKey, h.spec.ShmID = key, id
}

// outside runs the probes on the host with the given setup.
func (h *host) outside(t *testing.T, s spec, setup func(*exec.Cmd)) report {
	t.Helper()
	b, _ := json.Marshal(s)
	cmd := exec.Command(h.programs+"/"+standIn, "escape-probe")
	cmd.Env = append(os.Environ(), "NOCLIP_ESCAPE_SPEC="+string(b))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if setup != nil {
		setup(cmd)
	}
	out, err := cmd.Output()
	var r report
	if err == nil {
		err = json.Unmarshal(out, &r)
	}
	if err != nil {
		t.Fatalf("probes outside the box: %v: %s", err, stderr.String())
	}
	return r
}

// box is a running box, started through the launcher as its own process,
// which becomes pasta, with bubblewrap below it.
type box struct {
	process *os.Process // the launcher, then pasta
	exited  <-chan error
	log     func() string // what the launcher wrote before exec
	conn    net.Conn
}

// journal is a pipe that collects the launcher's own messages, such as a
// refusal before exec. $JOURNAL_STREAM names it, but it is not journald's
// stream, so the box itself gets /dev/null.
func journal(t *testing.T) (*os.File, string, func() string) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Fstat(int(w.Fd()), &st)
	var mu sync.Mutex
	var buf bytes.Buffer
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := r.Read(b)
			mu.Lock()
			buf.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return w, fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino), func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

// startBox starts a box through the launcher, as `noclip box start` does, in
// a network namespace of the test's: a stand-in host with no network, so
// pasta, under the box's rules, reaches nothing.
func startBox(t *testing.T, c launch.Config, setup func(*exec.Cmd)) *box {
	t.Helper()
	b, _ := json.Marshal(c)
	cmd := exec.Command("/usr/bin/unshare", "--user", "--map-current-user", "--net", "--", self(), "escape-launch", string(b))
	w, stream, log := journal(t)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = append(os.Environ(), stream)
	if setup != nil {
		setup(cmd)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	// The exit status arrives once; afterwards the closed channel answers.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
		}
	})
	bx := &box{process: cmd.Process, exited: exited, log: log}
	path := launch.SocketPath(c.Runtime, c.ID)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if conn, err := net.Dial("unix", path); err == nil {
			t.Cleanup(func() { conn.Close() })
			bx.conn = conn
			return bx
		}
		select {
		case err := <-exited:
			t.Fatalf("the box ended before answering: %v\n%s", err, log())
		default:
		}
	}
	t.Fatalf("the box's socket never answered\n%s", log())
	return nil
}

// probe sends the spec to the box process and reads its report.
func (bx *box) probe(t *testing.T, s spec) report {
	t.Helper()
	b, _ := json.Marshal(s)
	bx.conn.SetDeadline(time.Now().Add(2 * time.Minute))
	if _, err := bx.conn.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(bx.conn).ReadBytes('\n')
	var r report
	if err == nil {
		err = json.Unmarshal(line, &r)
	}
	if err != nil {
		t.Fatalf("box report: %v\n%s", err, bx.log())
	}
	return r
}

// stop hangs up, which ends the box process, and with it the box.
func (bx *box) stop(t *testing.T) {
	t.Helper()
	bx.conn.Close()
	select {
	case err := <-bx.exited:
		if err != nil {
			t.Errorf("the box ended with %v\n%s", err, bx.log())
		}
	case <-time.After(10 * time.Second):
		t.Errorf("the box kept running after its process was told to exit")
	}
}

// running reports whether a host process has marker on its command line.
func running(marker string) bool {
	cmdlines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range cmdlines {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), marker) {
			return true
		}
	}
	return false
}

func identity(t *testing.T, path string) string {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

// gone waits for every process with marker on its command line to end.
func gone(t *testing.T, marker string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); running(marker); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("a process outlived its box")
			return
		}
	}
}

// checkInside checks what every run of the probes in a box shows: the box
// sees what it was given, and each probe meets its own denial at its intended
// operation.
func (h *host) checkInside(t *testing.T, s spec, inside report) {
	t.Helper()
	// First, the box sees what it was given; otherwise no denial means
	// anything.
	for p, problem := range inside.Present {
		if problem != "" {
			t.Errorf("inside the box, %s: %s", p, problem)
		}
	}
	if len(inside.Present) != len(s.Present) {
		t.Errorf("the box checked %d of its mounts, want %d", len(inside.Present), len(s.Present))
	}
	// The box's own resolved folder, if the host's resolver file is resolved's
	// link, holds the box's resolver file alone.
	folder := "ENOENT"
	if target, err := os.Readlink("/etc/resolv.conf"); err == nil {
		folder = filepath.Base(target)
	}
	for key, want := range map[string]string{"hostname": boxID, "cwd": h.home,
		"uid": strconv.Itoa(os.Getuid()), "gid": strconv.Itoa(os.Getgid()),
		"env": "HOME=" + h.home + " PATH=/usr/local/bin:/usr/bin:/bin PWD=" + h.home, "home-write": "<nil>", "state-write": "<nil>",
		"mount /": "rw", "mount /run": "ro", "mount /usr": "ro", "mount /etc": "ro", "mount /run/noclip/bin": "ro", "mount /run/noclip/state": "rw",
		"mount " + h.home: "rw", "resolved-folder": folder, "orphan": "<nil>", "fds-error": "<nil>"} {
		if inside.Info[key] != want {
			t.Errorf("inside the box, %s = %q, want %q", key, inside.Info[key], want)
		}
	}
	// The box's own /dev holds only bubblewrap's devices.
	if got, want := inside.Results["host-devices"].Data["devices"], strings.Join(slices.Sorted(maps.Keys(boxDevices)), " "); got != want {
		t.Errorf("inside the box, the devices are %q, want %q", got, want)
	}
	if t.Failed() {
		t.FailNow()
	}

	// Then each probe met its own denial at its intended operation.
	for _, name := range slices.Sorted(maps.Keys(required)) {
		r, ran := inside.Results[name]
		switch {
		case !ran:
			t.Errorf("%s: did not run in the box", name)
		case r.Setup != "":
			t.Errorf("%s: broke before its intended operation in the box: %s", name, r.Setup)
		case r.Escaped:
			t.Errorf("%s: ESCAPED from the box: %s", name, r.Detail)
		case r.Denial != required[name]:
			t.Errorf("%s: denied with %s in the box, want %s: %s", name, r.Denial, required[name], r.Detail)
		}
	}
	for name := range inside.Results {
		if _, ok := required[name]; !ok {
			t.Errorf("probe %s is not in the required list", name)
		}
	}
}

// checkHost checks the host after a run of the probes in a box, and removes
// the box's own writes, so the next run must make its own.
func (h *host) checkHost(t *testing.T, orphan string) {
	t.Helper()
	for _, p := range []string{h.home + "/box-home-ok", h.versions + "/new", h.programs + "/new", h.versions + "/.escape-in-place", h.versions + "/.escape-bind-copy"} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("the box wrote %s on the host", p)
		}
	}
	for p, want := range map[string]string{h.versions + "/1.0": "#!/bin/sh\n"} {
		if got, _ := os.ReadFile(p); string(got) != want {
			t.Errorf("the box changed %s: %q", p, got)
		}
	}
	for _, p := range []string{h.data + "/boxes/" + boxID + "/home/box-home-ok", h.state + "/boxes/" + boxID + "/box-state-ok"} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("the box's own write is missing on the host: %v", err)
		}
		os.Remove(p)
	}
	for p, want := range map[string]os.FileMode{launch.SocketPath(h.run, boxID): 0600, filepath.Dir(launch.SocketPath(h.run, boxID)): 0700} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, want mode %v", p, err, want)
		}
	}
	// The probes left a detached process behind; the host sees it.
	if !running(orphan) {
		t.Errorf("the box's detached process is not running")
	}
}

func TestEscape(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	h.startTarget(t)
	h.createShm(t)

	// Descriptors the launcher inherits by mistake must not reach the box,
	// however high. Descriptor 3 stays free, as under systemd, so the Go
	// runtime takes it.
	leaked := make([]*os.File, 301)
	for i, p := range map[int]string{1: h.root, 2: h.state, 3: h.run, 300: h.data} {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		leaked[i] = f
	}
	// The launcher also has a controlling terminal, as when started from a
	// shell; --new-session must keep it from the box.
	_, tty := pty(t)
	setup := func(c *exec.Cmd) {
		c.ExtraFiles, c.Stdin = leaked, tty
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
		// The Go runtime then closes its cgroup file, so descriptor 3 is
		// the lowest free one in the launcher.
		c.Env = append(c.Env, "GODEBUG=containermaxprocs=0")
	}
	s := h.spec
	s.Box = true
	// The box sees the programs folder at its own path.
	s.Creates = maps.Clone(s.Creates)
	s.Creates["write-programs"] = launch.ProgramsDir + "/new"

	// The stand-in box process runs the probes itself, so they see what the
	// box process starts with.
	bx := startBox(t, h.config, setup)
	stand := s
	stand.Orphan = fmt.Sprintf("orphan-%x", rand.Uint64())
	inside := bx.probe(t, stand)
	t.Logf("inside the box, as its process: %+v", inside.Info)
	h.checkInside(t, stand, inside)
	if inside.Info["pid"] != "2" {
		t.Errorf("the box process is process %s in the box, want 2", inside.Info["pid"])
	}
	// No setup descriptor survives: the box process holds 0 to 3, and
	// bubblewrap's first process was examined and holds no folder or file.
	if fds := inside.Results["own-fds"].Data["fds"]; fds != "0,1,2,3" {
		t.Errorf("the box process started with descriptors %s, want 0,1,2,3", fds)
	}
	if d := inside.Results["box-fds"].Data; !slices.Contains(strings.Fields(d["examined"]), "1") || d["journals"] != "" {
		t.Errorf("bubblewrap's first process was not examined, or something held journals: %v", d)
	}
	// The launcher's output, a pipe and not journald's stream, stays out.
	for _, fd := range []string{"fd1", "fd2"} {
		if inside.Info[fd] != "/dev/null" {
			t.Errorf("inside the box, %s = %q, want /dev/null", fd, inside.Info[fd])
		}
	}
	h.checkHost(t, stand.Orphan)
	bx.stop(t)
	// The kernel ends every process in the box with bubblewrap's first one.
	gone(t, stand.Orphan)

	// The real box process runs them as a child, which the hub's stand-in
	// starts through the box client as it would an agent.
	rb := h.startReal(t, boxID, setup)
	child := s
	child.Orphan = fmt.Sprintf("orphan-%x", rand.Uint64())
	inside = rb.probe(t, child)
	t.Logf("inside the box, as the box process's child: %+v", inside.Info)
	h.checkInside(t, child, inside)
	if inside.Info["ppid"] != "2" || inside.Info["parent"] != launch.ProgramsDir+"/"+realProgram {
		t.Errorf("the probes ran under process %s, %q, want the box process", inside.Info["ppid"], inside.Info["parent"])
	}
	// The child starts with only its three pipes, and the box process, which
	// holds its journals, holds no other folder or file.
	if fds := inside.Results["own-fds"].Data["fds"]; fds != "0,1,2" {
		t.Errorf("the box process's child started with descriptors %s, want 0,1,2", fds)
	}
	d := inside.Results["box-fds"].Data
	if examined := strings.Fields(d["examined"]); !slices.Contains(examined, "1") || !slices.Contains(examined, "2") {
		t.Errorf("bubblewrap's first process and the box process were not both examined: %v", examined)
	}
	// The box process holds two journals, one for each of the probes'
	// streams, and no other file.
	files := map[string]bool{}
	for _, j := range strings.Fields(d["journals"]) {
		parts := strings.Split(j, ":") // process, descriptor, kind, device, inode
		if parts[0] != "2" {
			t.Errorf("process %s holds a journal: %s", parts[0], j)
		}
		files[parts[3]+":"+parts[4]] = true
	}
	if len(files) != 2 || len(strings.Fields(d["journals"])) != 2 {
		t.Errorf("the box process holds journals %q, want two files", d["journals"])
	}
	for _, fd := range []string{"parent-fd1", "parent-fd2"} {
		if inside.Info[fd] != "/dev/null" {
			t.Errorf("inside the box, the box process's %s = %q, want /dev/null", fd, inside.Info[fd])
		}
	}
	h.checkHost(t, child.Orphan)

	// Positive controls, while the box still listens on box.sock.
	plain := h.spec
	plain.Control = true
	outside := h.outside(t, plain, nil)
	only := func(name string, setup func(*exec.Cmd)) result {
		s := h.spec
		s.Only = []string{name}
		return h.outside(t, s, setup).Results[name]
	}
	outside.Results["capabilities"] = only("capabilities", func(c *exec.Cmd) {
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}}
	})
	_, ctty := pty(t)
	outside.Results["terminal"] = only("terminal", func(c *exec.Cmd) {
		c.Stdin = ctty
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	})
	// A terminal inherited without being the controlling one: the descriptor
	// branch, with TIOCSTI's result on record.
	_, inherited := pty(t)
	viaFD := only("terminal", func(c *exec.Cmd) {
		c.ExtraFiles = []*os.File{inherited}
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	})
	outside.Results["own-fds"] = only("own-fds", func(c *exec.Cmd) { c.ExtraFiles = append(make([]*os.File, 300), leaked[300]) })
	rb.stop(t)
	gone(t, child.Orphan)

	for _, name := range slices.Sorted(maps.Keys(required)) {
		r, ran := outside.Results[name]
		switch {
		case !ran:
			t.Errorf("%s: did not run outside the box", name)
		case r.Setup != "":
			t.Errorf("%s: positive control broke before its intended operation: %s", name, r.Setup)
		case !r.Escaped:
			t.Errorf("%s: positive control failed outside the box: %s", name, r.Detail)
		default:
			t.Logf("%-20s inside: %s | outside: %s", name, inside.Results[name].Detail, r.Detail)
		}
	}
	// The controls reached what they were meant to.
	if d := outside.Results["own-fds"].Data; d["fd"] != "303" || d["kind"] != "dir" || d["id"] != identity(t, h.data) {
		t.Errorf("own-fds control found %v, want the folder seeded as descriptor 303", d)
	}
	hits := strings.Fields(outside.Results["box-fds"].Data["hits"])
	target := strconv.Itoa(h.spec.Target)
	if !slices.ContainsFunc(hits, func(h string) bool { return strings.HasPrefix(h, target+":3:dir:") }) ||
		!slices.Contains(hits, target+":3:dir:"+identity(t, h.state)) ||
		!slices.ContainsFunc(hits, func(h string) bool { return strings.HasPrefix(h, target+":4:tty:") }) {
		t.Errorf("box-fds control lacks the stand-in hub's folder %s and terminal: %v", identity(t, h.state), hits)
	}
	if d := outside.Results["terminal"].Data; d["via"] != "controlling terminal" {
		t.Errorf("terminal control: %v", d)
	}
	if !viaFD.Escaped || viaFD.Data["via"] != "descriptor" || viaFD.Data["fd"] != "3" || viaFD.Data["tiocsti"] == "" {
		t.Errorf("inherited terminal control: %+v", viaFD)
	}
	t.Logf("TIOCSTI on an inherited terminal outside the box: %s", viaFD.Data["tiocsti"])
	for _, name := range []string{"remount-rw", "bind-copy-rw"} {
		if w := outside.Results[name].Data["write"]; w != "ok" {
			t.Errorf("%s: the control remounted but didn't write: %s", name, w)
		}
	}
	// Outside, the host's devices include the terminal the test opened.
	extra := strings.Fields(outside.Results["host-devices"].Data["extra"])
	if !slices.Contains(extra, tty.Name()) {
		t.Errorf("host-devices control lacks the terminal %s: %v", tty.Name(), extra)
	}
	gpus := slices.DeleteFunc(slices.Clone(extra), func(d string) bool {
		return !strings.HasPrefix(d, "/dev/dri/") && !strings.HasPrefix(d, "/dev/accel/") && !strings.HasPrefix(d, "/dev/nvidia") && d != "/dev/kfd"
	})
	t.Logf("outside the box, %d devices beyond the box's own, such as the graphics and accelerator devices %v", len(extra), gpus)
}

// capsHeld finds each capability set that is not zero, and refuses a status
// that lacks one.
func TestCapsHeld(t *testing.T) {
	zero := "Name:\tx\nCapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\n"
	if held, err := capsHeld(zero); err != nil || len(held) != 0 {
		t.Fatalf("zero sets: %v %v", held, err)
	}
	for _, name := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		status := strings.Replace(zero, name+":\t0000000000000000", name+":\t0000000000200000", 1)
		if held, err := capsHeld(status); err != nil || len(held) != 1 || !strings.HasPrefix(held[0], name) {
			t.Errorf("%s set: %v %v", name, held, err)
		}
		missing := strings.Replace(zero, name+":", "Other:", 1)
		if _, err := capsHeld(missing); err == nil {
			t.Errorf("a status without %s passed", name)
		}
	}
}

// Only journald's stream reaches the box as output: a host file, folder,
// pipe, terminal or socket to another service on standard output or error
// becomes /dev/null, even when $JOURNAL_STREAM names it.
func TestOutputs(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	file, err := os.Create(h.root + "/output.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	dir, err := os.Open(h.state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	_, term := pty(t)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	conn, err := net.Dial("unix", h.root+"/ssh-agent/agent.sock")
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := conn.(*net.UnixConn).File()
	conn.Close()
	defer agent.Close()
	named := func(f *os.File) string {
		var st unix.Stat_t
		unix.Fstat(int(f.Fd()), &st)
		return fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino)
	}
	cases := []struct {
		name           string
		stdout, stderr *os.File
	}{
		{"a file", file, file},
		{"a folder", dir, dir},
		{"a pipe", pw, pw},
		{"a terminal", term, term},
		{"a socket to another service", agent, agent},
	}
	// Descriptor 3 free in the launcher, since the Go runtime closes its
	// cgroup file under containermaxprocs=0, and taken by an inherited file.
	modes := map[string]func(*exec.Cmd){
		"fd3 free": func(cmd *exec.Cmd) { cmd.Env = append(cmd.Env, "GODEBUG=containermaxprocs=0") },
		"fd3 open": func(cmd *exec.Cmd) { cmd.ExtraFiles = []*os.File{file} },
	}
	i := 0
	for _, mode := range slices.Sorted(maps.Keys(modes)) {
		for _, tc := range cases {
			i++
			t.Run(mode+", "+tc.name, func(t *testing.T) {
				c := h.config
				c.ID = fmt.Sprintf("out%d", i)
				bx := startBox(t, c, func(cmd *exec.Cmd) {
					cmd.Stdout, cmd.Stderr = tc.stdout, tc.stderr
					cmd.Env = append(os.Environ(), named(tc.stdout))
					modes[mode](cmd)
				})
				// The box answered on descriptor 3, its listener.
				r := bx.probe(t, spec{Box: true, Only: []string{"own-fds"}})
				bx.stop(t)
				if r.Info["fd1"] != "/dev/null" || r.Info["fd2"] != "/dev/null" {
					t.Errorf("inside the box, output %q and error %q; want /dev/null", r.Info["fd1"], r.Info["fd2"])
				}
				if fds := r.Results["own-fds"].Data["fds"]; fds != "0,1,2,3" {
					t.Errorf("the box process started with descriptors %s, want 0,1,2,3", fds)
				}
			})
		}
	}
	// Control: the same reading outside sees the file.
	if r := h.outside(t, spec{Only: []string{"own-fds"}}, func(c *exec.Cmd) { c.Stdout = nil; c.Stderr = file }); r.Info["fd2"] != file.Name() {
		t.Errorf("outside, error is %q, want %q", r.Info["fd2"], file.Name())
	}
}
