package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/testherdr"
	"golang.org/x/sys/unix"
)

// A copy of this test binary under this name stands in for the box process.
const standIn = "noclip-box-stand-in"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == standIn {
		boxStandIn()
		return
	}
	os.Exit(m.Run())
}

// boxStandIn accepts the hub's connection on descriptor 3, reads a path, and
// answers with the box's host name, that file's contents, and the
// descriptors it started with.
func boxStandIn() {
	// The listing reads through a descriptor of its own, held open, which it
	// leaves out; the wrapper alone closes it. os.NewFile adds no descriptor
	// of the runtime's poller.
	dir, err := unix.Open("/proc/self/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	d := os.NewFile(uintptr(dir), "fd")
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var fds []string
	for _, name := range names {
		if name != strconv.Itoa(dir) {
			fds = append(fds, name)
		}
	}
	f := os.NewFile(3, "box.sock")
	ln, err := net.FileListener(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f.Close()
	// Collect what the program dropped before the listener serves, so a
	// finalizer that closes a reused descriptor, such as the listener's,
	// shows here rather than by chance.
	runtime.GC()
	runtime.GC()
	time.Sleep(25 * time.Millisecond)
	conn, err := ln.Accept()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var path string
	json.NewDecoder(conn).Decode(&path)
	b, err := os.ReadFile(path)
	host, _ := os.Hostname()
	json.NewEncoder(conn).Encode(map[string]string{"host": host, "read": string(b), "error": fmt.Sprint(err),
		"fds": strings.Join(fds, ",")})
	conn.Close()
	ln.Close()
}

func writeBoxSettings(t *testing.T, configHome, id string, s launch.Settings) {
	t.Helper()
	b, _ := json.Marshal(s)
	if err := os.MkdirAll(configHome+"/noclip/boxes", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configHome+"/noclip/boxes/"+id+".json", b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBoxConfig(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home, "XDG_RUNTIME_DIR": "/run/user/7", "XDG_STATE_HOME": "/s", "SSH_AUTH_SOCK": "/tmp/ssh-x/agent.1"}
	getenv := func(k string) string { return env[k] }
	writeBoxSettings(t, home+"/.config", "b1", launch.Settings{Program: "noclip-box-1", Harnesses: []string{"claude"},
		Picks: []string{}, State: "/s/noclip", Protect: []string{home + "/hub.sock"}})
	c, err := boxConfig([]string{"start", "b1"}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "b1" || c.Home != home || c.Runtime != "/run/user/7" || c.State != "/s/noclip" ||
		c.Data != home+"/.local/share/noclip" || c.Programs != home+"/.local/share/noclip/box-programs" ||
		c.Program != "noclip-box-1" || c.Bwrap != "/usr/bin/bwrap" || len(c.Args) != 0 ||
		!slices.Equal(c.Harnesses, []string{"claude"}) ||
		!slices.Equal(c.Protected, []string{home + "/.config/noclip", home + "/.config/herdr", home + "/.gnupg", "/tmp/ssh-x/agent.1", home + "/hub.sock"}) {
		t.Errorf("config = %+v", c)
	}
	for _, args := range [][]string{nil, {"stop", "b1"}, {"start"}, {"start", "b1", "b2"}, {"start", "--program", "p", "b1"}, {"start", "../b1"}} {
		if _, err := boxConfig(args, getenv); err == nil {
			t.Errorf("boxConfig(%q) accepted", args)
		}
	}
	if _, err := boxConfig([]string{"start", "b2"}, getenv); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("boxConfig without settings = %v", err)
	}
	writeBoxSettings(t, home+"/.config", "b3", launch.Settings{Program: "p", Harnesses: []string{}, Picks: []string{home + "/src"},
		State: "/s/noclip", Protect: []string{}})
	if _, err := boxConfig([]string{"start", "b3"}, getenv); err == nil || !strings.Contains(err.Error(), "not yet implemented") {
		t.Errorf("boxConfig with a picked folder = %v", err)
	}
	delete(env, "XDG_RUNTIME_DIR")
	if _, err := boxConfig([]string{"start", "b1"}, getenv); err == nil {
		t.Error("boxConfig accepted a missing runtime folder")
	}
}

// unitBox is box u1, configured and installed below root as the unit
// expects, with the unit's own command for it.
type unitBox struct {
	root, home, versions string
	argv                 []string
}

func newUnitBox(t *testing.T) *unitBox {
	t.Helper()
	if out, err := exec.Command("/usr/bin/bwrap", "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Fatalf("boxes need /usr/bin/bwrap and unprivileged user and PID namespaces: %v: %s", err, out)
	}
	noclip, err := os.ReadFile(testherdr.RequireBinary(t, "NOCLIP_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(testherdr.Binary("NOCLIP_BOX_UNIT"))
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("/tmp", "nbu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	home := root + "/home dir %i %h\nline"
	versions := home + "/.local/share/claude/versions"
	for path, content := range map[string][]byte{home + "/.local/bin/noclip": noclip,
		home + "/.local/share/noclip/box-programs/" + standIn: self, versions + "/1.0": []byte("harness\n")} {
		os.MkdirAll(filepath.Dir(path), 0700)
		if err := os.WriteFile(path, content, 0700); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(root+"/run", 0700)
	if err := os.Symlink("../share/claude/versions/1.0", home+"/.local/bin/claude"); err != nil {
		t.Fatal(err)
	}
	writeBoxSettings(t, home+"/.config", "u1", launch.Settings{Program: standIn, Harnesses: []string{"claude"}, Picks: []string{},
		State: home + "/.local/state/noclip", Protect: []string{}})

	// The unit's command, split into words, then with its specifiers filled
	// in, as systemd does.
	var argv []string
	for _, line := range strings.Split(string(unit), "\n") {
		if cmd, ok := strings.CutPrefix(line, "ExecStart="); ok {
			for _, word := range strings.Fields(cmd) {
				if strings.Contains(strings.NewReplacer("%h", "", "%i", "").Replace(word), "%") {
					t.Fatalf("unexpected specifier in %q", cmd)
				}
				argv = append(argv, strings.NewReplacer("%h", home, "%i", "u1").Replace(word))
			}
		}
	}
	return &unitBox{root, home, versions, argv}
}

// start runs argv, the unit's command or one that ends in it, with the
// unit's environment and env, and requires the box process's handshake.
// answered runs with argv's process once the box's socket answers.
func (u *unitBox) start(t *testing.T, argv, env []string, answered func(pid int)) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Fstat(int(w.Fd()), &st)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = append([]string{"HOME=" + u.home, "XDG_RUNTIME_DIR=" + u.root + "/run", "PATH=/usr/bin:/bin",
		fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino)}, env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var log strings.Builder
	logged := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			log.WriteString(sc.Text() + "\n")
		}
		close(logged)
	}()
	var conn net.Conn
	for deadline := time.Now().Add(20 * time.Second); conn == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		conn, _ = net.Dial("unix", launch.SocketPath(u.root+"/run", "u1"))
	}
	if conn == nil {
		cmd.Process.Kill()
		cmd.Wait()
		<-logged
		t.Fatalf("box.sock never answered: %s", log.String())
	}
	defer conn.Close()
	if answered != nil {
		answered(cmd.Process.Pid)
	}
	conn.SetDeadline(time.Now().Add(time.Minute))
	json.NewEncoder(conn).Encode(u.versions + "/1.0")
	var reply map[string]string
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	err = cmd.Wait()
	<-logged
	if err != nil || reply["host"] != "u1" || reply["read"] != "harness\n" {
		t.Fatalf("box: %v %v\n%s", err, reply, log.String())
	}
}

// A configured instance, started with the unit's own command, reaches the
// box process's handshake on descriptor 3, with a harness from the table.
// Paths with spaces, % and newlines, here in the home, pass through
// untouched.
func TestBoxStartUnit(t *testing.T) {
	u := newUnitBox(t)
	u.start(t, u.argv, nil, nil)
}

// A slow start through the real command, in a network of the test's own,
// whatever holds descriptor 3 when the launcher's inner stage starts:
// thousands of harness versions to check keep the launcher busy while the Go
// runtime polls. Each time the box process's handshake completes on
// descriptor 3, and it starts with descriptors 0 to 3 alone.
//
// Through pasta, under GODEBUG=containermaxprocs=0, which keeps the runtime's
// cgroup file off 3, the inner stage starts with 3 holding the mount
// namespace's descriptor from the private step, which it closes. With a
// nonblocking input, the Go runtime makes its poller during its start, before
// main, on the lowest free descriptor: in the inner stage, 3 holds the network
// stage's poller instead, kept open across the exec. With the default
// runtime, 3 holds a cgroup file, where the system has one. Run by hand after
// a namespace step that passes its descriptors on 8 and 9, the stage starts
// with 3 free, or held by an inherited file, with another on 7 that must not
// reach the box. Where 3 comes free, the runtime's poller would take it when
// the stage reads its settings, unless the stage holds it first.
func TestBoxStartSlow(t *testing.T) {
	pasta := func(u *unitBox) []string { return u.argv }
	byHand := func(first string) func(*unitBox) []string {
		return func(u *unitBox) []string {
			return []string{"/bin/sh", "-c", first + `exec 8</proc/self/ns/mnt 9</proc/self/ns/net; ` +
				`exec /usr/bin/unshare --user --map-current-user --mount --propagation private -- "$0" box-launch 8 9 start u1`,
				u.argv[0]}
		}
	}
	for _, c := range []struct {
		name        string
		godebug     string
		argv        func(*unitBox) []string
		nonblocking bool // the command's input
	}{
		{"through pasta", "GODEBUG=containermaxprocs=0", pasta, false},
		{"through pasta, nonblocking input", "GODEBUG=containermaxprocs=0", pasta, true},
		{"through pasta, default runtime", "", pasta, false},
		{"by hand, 3 free", "GODEBUG=containermaxprocs=0", byHand(""), false},
		{"by hand, 3 an inherited file", "GODEBUG=containermaxprocs=0", byHand("exec 3</etc/hostname 7</proc/uptime; "), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := newUnitBox(t)
			for i := range 16000 {
				if err := os.WriteFile(fmt.Sprintf("%s/0.%d", u.versions, i), nil, 0700); err != nil {
					t.Fatal(err)
				}
			}
			// The launcher's output, a file, so it holds no descriptor of
			// the runtime's.
			w, err := os.Create(u.root + "/out")
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			var st unix.Stat_t
			unix.Fstat(int(w.Fd()), &st)
			argv := append([]string{"/usr/bin/unshare", "--user", "--map-current-user", "--net", "--"}, c.argv(u)...)
			cmd := exec.Command(argv[0], argv[1:]...)
			if c.nonblocking {
				var p [2]int
				if err := unix.Pipe2(p[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
					t.Fatal(err)
				}
				in := os.NewFile(uintptr(p[0]), "nonblocking input")
				defer in.Close()
				defer unix.Close(p[1])
				cmd.Stdin = in
			}
			cmd.Stdout, cmd.Stderr = w, w
			cmd.Env = []string{"HOME=" + u.home, "XDG_RUNTIME_DIR=" + u.root + "/run", "PATH=/usr/bin:/bin",
				fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino), c.godebug}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			output := func() string {
				b, _ := os.ReadFile(u.root + "/out")
				return string(b)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			defer func() { cmd.Process.Kill(); <-exited }()
			var conn net.Conn
		dial:
			for deadline := time.Now().Add(time.Minute); conn == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				conn, _ = net.Dial("unix", launch.SocketPath(u.root+"/run", "u1"))
				select {
				case err := <-exited:
					exited <- err
					break dial
				default:
				}
			}
			if conn == nil {
				t.Fatalf("box.sock never answered: %s", output())
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(time.Minute))
			json.NewEncoder(conn).Encode(u.versions + "/1.0")
			var reply map[string]string
			if err := json.NewDecoder(conn).Decode(&reply); err != nil {
				t.Fatalf("handshake: %v", err)
			}
			err = <-exited
			exited <- err
			if err != nil || reply["host"] != "u1" || reply["read"] != "harness\n" || reply["fds"] != "0,1,2,3" {
				t.Fatalf("box: %v %v\n%s", err, reply, output())
			}
		})
	}
}

// `noclip box start` always takes the namespace step, whatever it inherits:
// here NOCLIP_BOX_PRIVATE_MOUNTS (which once marked the step), empty or set,
// in a stand-in host whose mounts are already private, where the launcher's
// own check would pass without the step. Once the box's socket answers, the
// launcher's process is in a mount namespace other than the host's. The
// positive control: a process left in the stand-in host shows the host's
// namespace, which differs from the test's.
func TestBoxStartNamespace(t *testing.T) {
	ns := func(pid string) string {
		link, err := os.Readlink("/proc/" + pid + "/ns/mnt")
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	for name, env := range map[string][]string{"nothing inherited": nil,
		"inherited empty marker": {"NOCLIP_BOX_PRIVATE_MOUNTS="}, "inherited marker": {"NOCLIP_BOX_PRIVATE_MOUNTS=1"}} {
		t.Run(name, func(t *testing.T) {
			u := newUnitBox(t)
			// The stand-in host: a shell that leaves a sleeper behind, says
			// its process ID, and becomes the unit's command.
			sleeper := u.root + "/sleeper"
			argv := slices.Concat([]string{"/usr/bin/unshare", "--user", "--map-current-user", "--mount", "--propagation", "private",
				"--", "/bin/sh", "-c", `(sleep 60 </dev/null >/dev/null 2>&1 & echo $! > "$0"); exec "$@"`, sleeper}, u.argv)
			u.start(t, argv, env, func(pid int) {
				b, err := os.ReadFile(sleeper)
				if err != nil {
					t.Fatal(err)
				}
				other, err := strconv.Atoi(strings.TrimSpace(string(b)))
				if err != nil {
					t.Fatal(err)
				}
				defer unix.Kill(other, unix.SIGKILL)
				// The launcher's process is pasta, which has a mount namespace
				// of its own whatever the launcher does, and whose /proc entry
				// the user may not read: the box's namespace is its child's,
				// bubblewrap's.
				bwrap := childRunning(t, pid, "/usr/bin/bwrap")
				hostNS, boxNS := ns(fmt.Sprint(other)), ns(fmt.Sprint(bwrap))
				if hostNS == ns("self") || boxNS == hostNS {
					t.Errorf("mount namespaces: the test's %s, the stand-in host's %s, bubblewrap's %s", ns("self"), hostNS, boxNS)
				}
			})
		})
	}
}

// childRunning is a process's only child that runs program, once it has one.
// Other children don't count: pasta starts helpers that share its memory, and
// each is its child until reaped.
func childRunning(t *testing.T, parent int, program string) int {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		var all, found []int
		stats, _ := filepath.Glob("/proc/[0-9]*/stat")
		for _, p := range stats {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			// The command, in parentheses, may hold spaces; the parent follows
			// the state after it.
			f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
			if len(f) > 1 && f[1] == strconv.Itoa(parent) {
				n, _ := strconv.Atoi(strings.Split(p, "/")[2])
				all = append(all, n)
				if exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", n)); exe == program {
					found = append(found, n)
				}
			}
		}
		if len(found) == 1 {
			return found[0]
		}
		if len(found) > 1 || time.Now().After(deadline) {
			t.Fatalf("process %d's children: %v, of which %v run %s; want one", parent, all, found, program)
		}
	}
}

// The launcher's inner stage run by hand, without the namespace step, on a
// host whose mounts are already private, refuses before it reads the box's
// settings (here missing) or creates anything: with no descriptors, and with
// two for the namespaces it runs in. So does the network stage run by hand.
func TestBoxLaunchByHand(t *testing.T) {
	for name, cmd := range map[string][]string{
		"no descriptor":      {"/bin/sh", "-c", `exec "$@"`, "sh"},
		"its own namespaces": {"/bin/sh", "-c", `exec 3</proc/self/ns/mnt 4</proc/self/ns/net; exec "$@"`, "sh"},
		"the network stage":  {"/bin/sh", "-c", `exec "$@"`, "sh"},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUnitBox(t)
			if err := os.Remove(u.home + "/.config/noclip/boxes/u1.json"); err != nil {
				t.Fatal(err)
			}
			args := []string{"box-launch", "start", "u1"}
			want := "runs only after its namespace step: use noclip box start"
			switch name {
			case "its own namespaces":
				args = []string{"box-launch", "3", "4", "start", "u1"}
			case "the network stage":
				args = []string{"box-net", "1", strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid()), "0:0", "", "box-launch", "start", "u1"}
				want = "the network stage runs only under pasta: use noclip box start"
			}
			argv := slices.Concat([]string{"/usr/bin/unshare", "--user", "--map-current-user", "--mount", "--propagation", "private", "--"},
				cmd, []string{u.argv[0]}, args)
			c := exec.Command(argv[0], argv[1:]...)
			c.Env = []string{"HOME=" + u.home, "XDG_RUNTIME_DIR=" + u.root + "/run", "PATH=/usr/bin:/bin"}
			out, err := c.CombinedOutput()
			if err == nil || !strings.Contains(string(out), want) {
				t.Errorf("%q: %v %q", argv, err, out)
			}
			for _, p := range []string{u.root + "/run/noclip", u.home + "/.local/share/noclip/boxes", u.home + "/.local/state/noclip"} {
				if _, err := os.Lstat(p); err == nil {
					t.Errorf("the refused launch created %s", p)
				}
			}
			// Expected by a hub, it says why.
			if err := launch.ExpectStart(u.root+"/run", "u1"); err != nil {
				t.Fatal(err)
			}
			c = exec.Command(argv[0], argv[1:]...)
			c.Env = []string{"HOME=" + u.home, "XDG_RUNTIME_DIR=" + u.root + "/run", "PATH=/usr/bin:/bin"}
			if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), want) {
				t.Errorf("%q: %v %q", argv, err, out)
			}
			if why := launch.WhyFailed(u.root+"/run", "u1"); !strings.HasSuffix(why, want) {
				t.Errorf("%q", why)
			}
		})
	}
}
