package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"golang.org/x/sys/unix"
)

// hostJob is a launch in a stand-in host: a user and mount namespace where
// the host's stand-in holds every capability and can mount.
type hostJob struct {
	Config      Config
	Propagation string   // the stand-in host's mounts: shared, as systemd makes the host's, or private
	Launcher    []string // the launcher's modes, ahead of the job
	Env         []string // added to the launcher's environment
	Target      string   // the host mounts a tmpfs with a marker here once the launcher has checked
	Script      string   // the probe the box runs
}

// hostReport is what the stand-in host saw.
type hostReport struct {
	Inside   string // the probe's output
	Launcher string // how the launcher's process ended, once the host stopped the box
	Error    string // the step that failed, if one did
}

// usrFolder is a folder below the read-only /usr to mount over.
func usrFolder(t *testing.T) string {
	entries, err := os.ReadDir("/usr/share")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			return "/usr/share/" + e.Name()
		}
	}
	t.Fatal("no folder in /usr/share")
	return ""
}

// standIn runs job in a new stand-in host, holding every capability there
// (unshare --keep-caps), and returns its report.
func standIn(t *testing.T, job hostJob) hostReport {
	t.Helper()
	b, _ := json.Marshal(job)
	cmd := exec.Command(unshare, "--user", "--map-current-user", "--mount", "--propagation", job.Propagation, "--keep-caps",
		os.Args[0], "launch-hostns", string(b))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	var r hostReport
	if err == nil {
		err = json.Unmarshal(out, &r)
	}
	if err != nil {
		t.Fatalf("stand-in host: %v %q", err, out)
	}
	return r
}

// hostMain is the host's stand-in. It prints its report.
func hostMain(arg string) {
	var job hostJob
	if err := json.Unmarshal([]byte(arg), &job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	json.NewEncoder(os.Stdout).Encode(host(job, arg))
	os.Exit(0)
}

// host starts the launcher with no capabilities, as the box's unit does.
// Once the launcher has made its checks, it mounts a tmpfs with a marker at
// the target, checks that the launcher hasn't reached its exec, and lets it
// go on. Then it runs the probe in the box, through the box's client, and
// stops the box as its unit's stop does.
func host(job hostJob, arg string) (r hostReport) {
	// The launcher says on one pipe that it has checked, and waits on the
	// other for the host's word that it has mounted: its descriptors 4 and
	// 5, with 3 left free.
	checked, checkedW, err := os.Pipe()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	mountedR, mounted, err := os.Pipe()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	launcher := exec.Command("/usr/bin/setpriv", slices.Concat([]string{"--inh-caps=-all", "--ambient-caps=-all", "--", os.Args[0]},
		job.Launcher, []string{arg})...)
	launcher.Env = append(os.Environ(), job.Env...)
	launcher.Stdout, launcher.Stderr = os.Stderr, os.Stderr
	launcher.ExtraFiles = []*os.File{nil, checkedW, mountedR}
	if err := launcher.Start(); err != nil {
		r.Error = err.Error()
		return r
	}
	checkedW.Close()
	mountedR.Close()
	var status error
	ended := make(chan struct{})
	go func() { status = launcher.Wait(); close(ended) }()
	defer func() {
		launcher.Process.Signal(unix.SIGTERM)
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			launcher.Process.Kill()
			<-ended
		}
		r.Launcher = fmt.Sprint(status)
	}()
	if _, err := io.ReadFull(checked, make([]byte, 1)); err != nil {
		r.Error = fmt.Sprintf("the launcher never reached its checks: %v", err)
		return r
	}
	err = unix.Mount("later", job.Target, "tmpfs", 0, "")
	if err == nil {
		err = os.WriteFile(job.Target+"/noclip-marker", []byte("host marker\n"), 0600)
	}
	// The launcher is still this program, short of its exec: in this run,
	// the mount came first.
	var self, exe string
	if err == nil {
		self, err = os.Readlink("/proc/self/exe")
	}
	if err == nil {
		exe, err = os.Readlink(fmt.Sprintf("/proc/%d/exe", launcher.Process.Pid))
	}
	if err == nil && exe != self {
		err = fmt.Errorf("the launcher is already %s", exe)
	}
	if err == nil {
		_, err = mounted.Write([]byte{1})
	}
	mounted.Close()
	if err != nil {
		r.Error = fmt.Sprintf("host mount: %v", err)
		return r
	}
	r.Inside, err = probe(SocketPath(job.Config.Runtime, job.Config.ID), job.Script, ended)
	if err != nil {
		r.Error = fmt.Sprintf("the probe: %v", err)
	}
	return r
}

// probe runs script as a child of the box process, through the box's
// client, once the box answers, and returns its output and error. The
// script must exit 0.
func probe(path, script string, ended <-chan struct{}) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b := client.New(path, "")
	defer b.Close()
	for {
		_, err := b.Watch(ctx, 0, 0)
		if err == nil {
			break
		}
		select {
		case <-ended:
			return "", fmt.Errorf("the box ended before answering: %v", err)
		case <-ctx.Done():
			return "", fmt.Errorf("the box never answered: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	p, err := b.Start(ctx, 1, client.Command{Args: []string{"/bin/sh", "-c", script}, Env: []string{"PATH=/usr/bin:/bin"}}, nil)
	if err != nil {
		return "", err
	}
	var exit *int
	for since := uint64(0); exit == nil; {
		s, err := b.Watch(ctx, since, 5*time.Second)
		if err != nil {
			return "", err
		}
		for _, q := range s.Processes {
			if q.Number == p && q.Exit != nil && q.Stdout.EOF && q.Stderr.EOF {
				exit = q.Exit
			}
		}
		since = s.Counter
	}
	var out []byte
	for _, stream := range []string{"stdout", "stderr"} {
		for at := int64(0); ; {
			o, err := b.Read(ctx, p, stream, at, at)
			if err != nil {
				return "", err
			}
			if o.EOF {
				break
			}
			out = append(out, o.Data...)
			at += int64(len(o.Data))
		}
	}
	if *exit != 0 {
		return string(out), fmt.Errorf("the script exited with %d", *exit)
	}
	return string(out), nil
}

// hookedMain is a launcher's inner stage with a hook between its checks and
// exec: it tells the host it has checked, on descriptor 4, and waits for the
// host's word that it has mounted, on descriptor 5. Either failing ends the
// launcher. Without check, it is the positive control in a shared host: the
// launch without the private step, which would refuse there.
func hookedMain(arg string, check bool) {
	var job hostJob
	if err := json.Unmarshal([]byte(arg), &job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	err := run(job.Config, options{shared: !check, checked: func() {
		var b [1]byte
		_, err := unix.Write(4, b[:])
		if err == nil {
			var n int
			if n, err = unix.Read(5, b[:]); err == nil && n != 1 {
				err = errors.New("no word from the host")
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "hook:", err)
			os.Exit(1)
		}
	}})
	fmt.Fprintln(os.Stderr, "launch:", err)
	os.Exit(1)
}

// realBox installs the real box process, from Bazel's runfiles, as c's
// program.
func realBox(t *testing.T, c *Config) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_BOX_BIN")))
	if err != nil {
		t.Fatalf("the box process: %v", err)
	}
	if err := os.WriteFile(c.Programs+"/"+c.Program, b, 0700); err != nil {
		t.Fatal(err)
	}
	c.Args = nil
}

// A host mount made after the launcher's last check and before its exec,
// below the read-only /usr, never reaches the box: not in a stand-in host
// whose mounts are shared, as systemd makes the host's, and not in one whose
// mounts are already private, where the launcher's check passes without the
// step, with NOCLIP_BOX_PRIVATE_MOUNTS (which once marked the step) inherited
// empty or set: nothing inherited skips the step. The positive controls
// launch without the step, and without the check, and show the mount in both
// hosts. The inner stage run by hand, without the step, refuses before its
// checks. Each launch must start the real box process, which runs the probe
// as its child and is still running when the host stops it.
func TestMountBeforeExec(t *testing.T) {
	target := usrFolder(t)
	script := fmt.Sprintf(`echo "marker: $(cat %[1]s/noclip-marker 2>&1)"
echo "mounts: $(grep -c -F " %[1]s " /proc/self/mountinfo)"
`, target)
	hidden := "marker: cat: " + target + "/noclip-marker: No such file or directory\nmounts: 0\n"
	shown := "marker: host marker\nmounts: 1\n"
	step := []string{"launch-step", "launch-hooked"}
	unchecked := []string{"launch-hooked-unchecked"}
	for _, tc := range []struct {
		name, propagation string
		launcher, env     []string
		want              string // inside the box; "" for a launch refused before its checks
	}{
		{"private", "shared", step, nil, hidden},
		{"private host, inherited empty marker", "private", step, []string{"NOCLIP_BOX_PRIVATE_MOUNTS="}, hidden},
		{"private host, inherited marker", "private", step, []string{"NOCLIP_BOX_PRIVATE_MOUNTS=1"}, hidden},
		{"without the private step", "shared", unchecked, nil, shown},
		{"private host without the private step", "private", unchecked, nil, shown},
		{"private host, inner stage run by hand", "private", []string{"launch-hooked"}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := os.MkdirTemp("/tmp", "nbp")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)
			c := layoutAt(t, root)
			if err := os.Mkdir(c.Runtime, 0700); err != nil {
				t.Fatal(err)
			}
			realBox(t, &c)
			r := standIn(t, hostJob{Config: c, Propagation: tc.propagation, Launcher: tc.launcher, Env: tc.env,
				Target: target, Script: script})
			t.Logf("inside the box: %q; the launcher: %s", r.Inside, r.Launcher)
			want := hostReport{Inside: tc.want, Launcher: "signal: terminated"}
			if tc.want == "" {
				want = hostReport{Launcher: "exit status 1", Error: "the launcher never reached its checks: EOF"}
			}
			if r != want {
				t.Errorf("stand-in host: %+v\nwant %+v", r, want)
			}
		})
	}
}

// privateCheckMain prints what Exec says, with an empty config, in the
// namespace it runs in.
func privateCheckMain() {
	fmt.Println("Exec:", Exec(Config{}))
	os.Exit(0)
}

// Entered refuses an inner stage run without the private step. It needs two
// descriptors: a mount namespace other than its own, and the network
// namespace it is in. It closes both, whatever it decides.
func TestEntered(t *testing.T) {
	// Namespaces other than the test's own, held by a process of the test's.
	other := exec.Command(unshare, "--user", "--map-current-user", "--mount", "--net", "--", "/bin/sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { other.Process.Kill(); other.Wait() }()
	pid := strconv.Itoa(other.Process.Pid)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		a, _ := os.Readlink("/proc/" + pid + "/ns/net")
		b, _ := os.Readlink("/proc/self/ns/net")
		if a != b || time.Now().After(deadline) {
			break
		}
	}
	open := func(path string) string {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(fd)
	}
	for _, c := range []struct {
		name     string
		mnt, net string // what to open
		want     string // in the error; "" for none
	}{
		{"both right", "/proc/" + pid + "/ns/mnt", "/proc/self/ns/net", ""},
		{"the mount namespace unchanged", "/proc/self/ns/mnt", "/proc/self/ns/net", "/proc/self/ns/mnt isn't the namespace the step left it in"},
		{"another network namespace", "/proc/" + pid + "/ns/mnt", "/proc/" + pid + "/ns/net", "/proc/self/ns/net isn't the namespace the step left it in"},
		{"a network namespace first", "/proc/self/ns/net", "/proc/self/ns/net", "is not the namespace /proc/self/ns/mnt"},
		{"a mount namespace second", "/proc/" + pid + "/ns/mnt", "/proc/self/ns/mnt", "is not the namespace /proc/self/ns/net"},
		{"a file second", "/proc/" + pid + "/ns/mnt", os.Args[0], "is not the namespace /proc/self/ns/net"},
	} {
		fds := []string{open(c.mnt), open(c.net)}
		rest, err := Entered(append(slices.Clone(fds), "start", "b1"))
		switch {
		case c.want == "" && (err != nil || !slices.Equal(rest, []string{"start", "b1"})):
			t.Errorf("%s: Entered = %v, %v", c.name, rest, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "use noclip box start")):
			t.Errorf("%s: Entered = %v, want %q", c.name, err, c.want)
		}
		for _, fd := range fds {
			n, _ := strconv.Atoi(fd)
			flags, err := unix.FcntlInt(uintptr(n), unix.F_GETFD, 0)
			if n == 3 && c.want == "" {
				// Entered's own hold on 3, once its descriptor there closed.
				if target, _ := os.Readlink("/proc/self/fd/3"); err != nil || target != "/dev/null" || flags&unix.FD_CLOEXEC == 0 {
					t.Errorf("%s: Entered left %q on descriptor 3, flags %#x, %v; want /dev/null, close-on-exec", c.name, target, flags, err)
				}
				unix.Close(n)
				continue
			}
			if err != unix.EBADF {
				t.Errorf("%s: Entered left descriptor %s open", c.name, fd)
				unix.Close(n)
			}
		}
	}
	fd := open("/proc/self/ns/net")
	for _, args := range [][]string{nil, {"start", "b1"}, {fd}, {fd, fd, "start", "b1"}} {
		if _, err := Entered(args); err == nil || !strings.Contains(err.Error(), "use noclip box start") {
			t.Errorf("Entered%q = %v", args, err)
		}
	}
}

// Exec refuses to run where its mounts receive mounts from elsewhere, before
// anything else; in the namespace step's namespace it goes on to check the
// config.
func TestPrivateMounts(t *testing.T) {
	ns := func(propagation string) []string {
		return []string{"/usr/bin/unshare", "--user", "--map-current-user", "--mount", "--propagation", propagation}
	}
	check := []string{os.Args[0], "launch-privatecheck", "-"}
	for name, c := range map[string]struct {
		argv []string
		want string
	}{
		"shared": {append(ns("shared"), check...), "receives mounts from the host (shared:"},
		// bubblewrap's namespace below a shared one has slave mounts, as a
		// launcher's would below the host's without the private step.
		"slave": {slices.Concat(ns("shared"), []string{"/usr/bin/bwrap", "--dev-bind", "/", "/", "--"}, check),
			"receives mounts from the host (master:"},
		"private": {slices.Concat(ns("shared"), ns("private"), check), `Exec: invalid box ID ""`},
	} {
		out, err := exec.Command(c.argv[0], c.argv[1:]...).CombinedOutput()
		if err != nil || !strings.Contains(string(out), c.want) {
			t.Errorf("in a namespace with %s mounts: %v %q, want %q", name, err, out, c.want)
		}
	}
	if got := strings.Join(stage(1035, 1036), " "); got != "/usr/bin/unshare --user --map-user=1035 --map-group=1036 --mount --propagation private --" {
		t.Errorf("stage = %s", got)
	}
}
