// Package live checks the box unit in a real user service manager. TestUnit
// starts one box with systemctl in the user's own manager and checks its
// handshake, limits, journal output and stop. TestLogout starts a box in each
// of two test accounts over ssh, logs out, and checks that the box survives
// with linger and ends without it.
//
// It changes the computer's state, so its target is tagged manual and runs
// only when asked, outside the sandbox, with the user's runtime folder:
//
//	bazel test //internal/box/live:live_test --test_output=streamed \
//	  --test_env=XDG_RUNTIME_DIR \
//	  --test_env=NOCLIP_LINGER_ACCOUNT=<account with linger> \
//	  --test_env=NOCLIP_NO_LINGER_ACCOUNT=<account without>
//
// The accounts must accept `ssh <account>@localhost` without a password. The
// test removes everything it creates, and refuses an account or manager that
// already has noclip's files or units.
package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
)

// The test binary also runs in the test accounts, to check a box there.
func TestMain(m *testing.M) {
	if len(os.Args) == 5 && os.Args[1] == "live-check" {
		checkMain(os.Args[2], os.Args[3], os.Args[4])
		return
	}
	os.Exit(m.Run())
}

// check is what checkMain reports about a box.
type check struct {
	Instance  string
	Error     string
	Started   int
	Processes []wire.Process
}

// checkMain connects to the box socket at sock, expecting instance ("" for
// a fresh box, whose socket it waits for), starts `sleep marker` in the box
// unless marker is empty, and prints what it found as "check" and JSON.
func checkMain(sock, instance, marker string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b := client.New(sock, instance)
	defer b.Close()
	var r check
	s, err := b.Watch(ctx, 0, 0)
	for err != nil && instance == "" && ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)
		s, err = b.Watch(ctx, 0, 0)
	}
	if err == nil && marker != "" {
		if r.Started, err = b.Start(ctx, 1, client.Command{Args: []string{"/usr/bin/sleep", marker}}, nil); err == nil {
			s, err = b.Watch(ctx, 0, 0)
		}
	}
	r.Instance, r.Processes = b.Instance(), s.Processes
	if err != nil {
		r.Error = err.Error()
	}
	out, _ := json.Marshal(r)
	fmt.Printf("check %s\n", out)
}

func runfile(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv(name))
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return p
}

func copyFile(t *testing.T, from, to string, mode os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(to), 0700)
	}
	if err == nil {
		err = os.WriteFile(to, b, mode)
	}
	if err == nil {
		err = os.Chmod(to, mode)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// mkdir makes the folder path, which must not exist, and removes it when the
// test ends: with tree, with everything below it, which only this run puts
// there; otherwise it must be empty by then. A failed removal fails the test.
func mkdir(t *testing.T, path string, tree bool) {
	t.Helper()
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		remove := os.Remove
		if tree {
			remove = os.RemoveAll
		}
		if err := remove(path); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
}

// ensureDir makes the folder path unless it is one already, which the test
// then leaves alone.
func ensureDir(t *testing.T, path string) {
	t.Helper()
	switch info, err := os.Lstat(path); {
	case err == nil && info.IsDir():
	case errors.Is(err, fs.ErrNotExist):
		mkdir(t, path, false)
	case err == nil:
		t.Fatalf("%s is not a folder", path)
	default:
		t.Fatal(err)
	}
}

// create makes the file path, which must not exist, holding data, and
// removes it when the test ends.
func create(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(path, mode)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func systemctl(args ...string) (string, error) {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// show returns a unit's properties.
func show(t *testing.T, unit string, props ...string) map[string]string {
	t.Helper()
	args := []string{"show", unit}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	out, err := systemctl(args...)
	if err != nil {
		t.Fatalf("systemctl show %s: %v: %s", unit, err, out)
	}
	m := map[string]string{}
	for line := range strings.Lines(out) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		m[k] = v
	}
	return m
}

// processes lists the processes of user uid whose command line holds
// marker, its arguments separated by NUL.
func processes(uid int, marker string) []int {
	var found []int
	cmdlines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range cmdlines {
		if b, err := os.ReadFile(p); err != nil || !bytes.Contains(b, []byte(marker)) {
			continue
		}
		if statUID(filepath.Dir(p)) == uid {
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
			found = append(found, pid)
		}
	}
	return found
}

// statUID returns the real user ID of the process at /proc/PID.
func statUID(proc string) int {
	f, err := os.Open(proc + "/status")
	if err != nil {
		return -1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "Uid:"); ok {
			fields := strings.Fields(v)
			if len(fields) > 0 {
				n, _ := strconv.Atoi(fields[0])
				return n
			}
		}
	}
	return -1
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// TestUnit starts one box from the unit template in the user's own service
// manager. A drop-in for its instance runs this build's noclip and keeps the
// box's settings and folders in a temporary folder; everything else is the
// template's. Outside that folder, the test makes only what is absent, and
// removes each thing it made when the test ends.
func TestUnit(t *testing.T) {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		t.Fatal("XDG_RUNTIME_DIR is not set: run with --test_env=XDG_RUNTIME_DIR")
	}
	loaded := func(unit string) string {
		t.Helper()
		state, err := systemctl("show", "-p", "LoadState", "--value", unit)
		if err != nil {
			t.Fatalf("the user's service manager: %v: %s", err, state)
		}
		return state
	}
	if state := loaded("noclip-box@probe.service"); state != "not-found" {
		t.Fatalf("a noclip-box@ unit is already %s; this test won't touch it", state)
	}
	id := fmt.Sprintf("live-%x", rand.Uint32())
	bad := id + "-bad"
	// Last, once every file below is gone, the manager reloads and knows
	// neither box.
	t.Cleanup(func() {
		if out, err := systemctl("daemon-reload"); err != nil {
			t.Errorf("cleanup: daemon-reload: %v: %s", err, out)
		}
		for _, i := range []string{id, bad} {
			if state := loaded("noclip-box@" + i + ".service"); state != "not-found" {
				t.Errorf("cleanup: noclip-box@%s is still %s", i, state)
			}
			if _, err := os.Lstat(runtime + "/noclip/boxes/" + i); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("cleanup: the box's runtime folder is left: %v", err)
			}
		}
	})
	root, err := os.MkdirTemp("/tmp", "nlu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	copyFile(t, runfile(t, "NOCLIP_BIN"), root+"/bin/noclip", 0755)
	copyFile(t, runfile(t, "NOCLIP_BOX_BIN"), root+"/data/noclip/box-programs/noclip-box-1", 0700)
	settings := map[string]string{
		id:  fmt.Sprintf(`{"program":"noclip-box-1","harnesses":[],"picks":[],"state":%q,"protect":[]}`, root+"/state"),
		bad: fmt.Sprintf(`{"program":"noclip-box-1","harnesses":[],"picks":[],"state":%q,"protect":[],"extra":1}`, root+"/state"),
	}
	for i, s := range settings {
		if err := os.MkdirAll(root+"/config/noclip/boxes", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(root+"/config/noclip/boxes/"+i+".json", []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// The template, and a drop-in for each instance, in the runtime unit
	// folder, which systemd reads after the user's own.
	units := runtime + "/systemd/user"
	ensureDir(t, units)
	template, err := os.ReadFile(runfile(t, "NOCLIP_BOX_UNIT"))
	if err != nil {
		t.Fatal(err)
	}
	create(t, units+"/noclip-box@.service", template, 0644)
	for i := range settings {
		dropIn := fmt.Sprintf("[Service]\nExecStart=\nExecStart=%s/bin/noclip box start %%i\nEnvironment=XDG_CONFIG_HOME=%s/config XDG_DATA_HOME=%s/data\n", root, root, root)
		mkdir(t, units+"/noclip-box@"+i+".service.d", false)
		create(t, units+"/noclip-box@"+i+".service.d/live.conf", []byte(dropIn), 0644)
	}
	// The boxes' runtime folders, which the launcher fills.
	ensureDir(t, runtime+"/noclip")
	ensureDir(t, runtime+"/noclip/boxes")
	for i := range settings {
		mkdir(t, runtime+"/noclip/boxes/"+i, true)
	}
	if out, err := systemctl("daemon-reload"); err != nil {
		t.Fatalf("daemon-reload: %v: %s", err, out)
	}
	// The units stop before their files go.
	t.Cleanup(func() {
		for i := range settings {
			unit := "noclip-box@" + i + ".service"
			if out, err := systemctl("stop", unit); err != nil {
				t.Errorf("cleanup: stop %s: %v: %s", unit, err, out)
			}
			systemctl("reset-failed", unit) // fails for a unit that hasn't
			if state := show(t, unit, "ActiveState")["ActiveState"]; state != "inactive" {
				t.Errorf("cleanup: %s is %s", unit, state)
			}
		}
	})

	unit := "noclip-box@" + id + ".service"
	since := time.Now().Add(-time.Second).Format("2006-01-02 15:04:05")
	if out, err := systemctl("start", unit); err != nil {
		t.Fatalf("start: %v: %s", err, out)
	}

	// The handshake, and an agent in the box.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sock := launch.SocketPath(runtime, id)
	b := client.New(sock, "")
	defer b.Close()
	_, err = b.Watch(ctx, 0, 0)
	for deadline := time.Now().Add(20 * time.Second); err != nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_, err = b.Watch(ctx, 0, 0)
	}
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	t.Logf("handshake: box %s, instance %s", id, b.Instance())
	marker := fmt.Sprintf("1000.%06d", rand.IntN(1000000))
	p, err := b.Start(ctx, 1, client.Command{Args: []string{"/bin/sh", "-c",
		`echo kept > "$HOME/kept"; readlink /proc/$PPID/fd/1 /proc/$PPID/fd/2; exec /usr/bin/sleep ` + marker}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for bytes.Count(out, []byte("\n")) < 2 {
		o, err := b.Read(ctx, p, "stdout", int64(len(out)), 0)
		if err != nil || o.EOF {
			t.Fatalf("the agent's output: %q %v", out, err)
		}
		out = append(out, o.Data...)
		time.Sleep(10 * time.Millisecond)
	}
	// The box process's output and error are journald's stream, which the
	// launcher kept.
	for _, line := range strings.Fields(string(out)) {
		if !strings.HasPrefix(line, "socket:[") {
			t.Errorf("the box process's output is %s, want journald's stream", line)
		}
	}
	t.Logf("the box process's output and error, from inside: %s", strings.Fields(string(out)))

	// The unit's limits, on the unit and in its control group, and the
	// agent's place in it.
	props := show(t, unit, "ActiveState", "MainPID", "ControlGroup", "TasksMax", "MemoryMax", "OOMPolicy", "OOMScoreAdjust", "KillMode", "Type")
	t.Logf("unit: %v", props)
	for k, want := range map[string]string{"ActiveState": "active", "TasksMax": "4096", "OOMPolicy": "continue",
		"OOMScoreAdjust": "200", "KillMode": "control-group", "Type": "exec"} {
		if props[k] != want {
			t.Errorf("%s = %q, want %q", k, props[k], want)
		}
	}
	var memKB int64
	fmt.Sscanf(readFile(t, "/proc/meminfo"), "MemTotal: %d kB", &memKB)
	memMax, _ := strconv.ParseInt(props["MemoryMax"], 10, 64)
	if half := memKB * 1024 / 2; memMax < half*99/100 || memMax > half*101/100 {
		t.Errorf("MemoryMax = %d, want about half of %d", memMax, memKB*1024)
	}
	cgroup := "/sys/fs/cgroup" + props["ControlGroup"]
	if got := readFile(t, cgroup+"/pids.max"); got != "4096" {
		t.Errorf("pids.max = %s", got)
	}
	if got := readFile(t, cgroup+"/memory.max"); got != props["MemoryMax"] {
		t.Errorf("memory.max = %s, want %s", got, props["MemoryMax"])
	}
	// The main process is pasta, whose /proc entry the user may not read;
	// its one child is bubblewrap. The control group holds pasta,
	// bubblewrap's two processes, the box process and the agent.
	procs := strings.Fields(readFile(t, cgroup+"/cgroup.procs"))
	if len(procs) != 5 || !slices.Contains(procs, props["MainPID"]) {
		t.Errorf("the control group holds %v, want five with the main process %s", procs, props["MainPID"])
	}
	var children []string
	for _, pid := range procs {
		if stat, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil {
			f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
			if len(f) > 1 && f[1] == props["MainPID"] {
				children = append(children, pid)
			}
		}
	}
	if len(children) != 1 {
		t.Errorf("the main process's children: %v, want bubblewrap alone", children)
	} else if exe, _ := os.Readlink("/proc/" + children[0] + "/exe"); exe != "/usr/bin/bwrap" {
		t.Errorf("the main process's child runs %s, want bubblewrap", exe)
	}
	agents := processes(os.Getuid(), "sleep\x00"+marker)
	if len(agents) != 1 {
		t.Fatalf("found agents %v on the host, want one", agents)
	}
	agent := strconv.Itoa(agents[0])
	if got := readFile(t, "/proc/"+agent+"/cgroup"); !strings.HasSuffix(got, "/"+unit) || "/sys/fs/cgroup"+strings.TrimPrefix(got, "0::") != cgroup {
		t.Errorf("the agent's control group is %s, want %s", got, cgroup)
	}
	if got := readFile(t, "/proc/"+agent+"/oom_score_adj"); got != "200" {
		t.Errorf("the agent's oom_score_adj = %s", got)
	}
	t.Logf("cgroup %s: pids.max %s, memory.max %s; agent %s oom_score_adj %s", props["ControlGroup"],
		readFile(t, cgroup+"/pids.max"), readFile(t, cgroup+"/memory.max"), agent, readFile(t, "/proc/"+agent+"/oom_score_adj"))

	checkNetwork(t, ctx, b)

	// A box the launcher refuses: its message reaches the unit's journal.
	badUnit := "noclip-box@" + bad + ".service"
	systemctl("start", badUnit)
	journal := func(unit string, want string) string {
		t.Helper()
		var text string
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			out, _ := exec.Command("journalctl", "--user", "-u", unit, "--since", since, "-o", "cat", "--no-pager").CombinedOutput()
			if text = string(out); strings.Contains(text, want) {
				return text
			}
		}
		t.Errorf("the journal of %s lacks %q:\n%s", unit, want, text)
		return text
	}
	t.Logf("journal of %s:\n%s", badUnit, journal(badUnit, `noclip box: `+root+`/config/noclip/boxes/`+bad+`.json has unknown field "extra"`))
	if state := show(t, badUnit, "ActiveState")["ActiveState"]; state != "failed" {
		t.Errorf("the refused box's unit is %s, want failed", state)
	}

	// Stopping the unit ends every process in the box and keeps its home.
	if out, err := systemctl("stop", unit); err != nil {
		t.Fatalf("stop: %v: %s", err, out)
	}
	if props := show(t, unit, "ActiveState", "Result"); props["ActiveState"] != "inactive" || props["Result"] != "success" {
		t.Errorf("after the stop: %v", props)
	}
	if left := processes(os.Getuid(), "sleep\x00"+marker); len(left) > 0 {
		t.Errorf("agents %v outlived the box", left)
	}
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		t.Errorf("the stopped box's socket still answers")
	}
	if got := readFile(t, root+"/data/noclip/boxes/"+id+"/home/kept"); got != "kept" {
		t.Errorf("the home after the stop holds %q", got)
	}
	t.Logf("journal of %s:\n%s", unit, journal(unit, "Stopped noclip box "+id+"."))
}

// checkNetwork has a second agent try, from inside the box, each of this
// computer's addresses on port 9, where nothing listens. The rules refuse
// each (EHOSTUNREACH for IPv4, EACCES for IPv6), except the address pasta
// copied into the box, which is the box's own and refuses the connection
// itself; and an IPv6 address the box has no route to, which the kernel
// refuses before the rules (ENETUNREACH). A loopback listener of the test's is the box's own loopback, and
// sees nothing. A public address and the DNS forwarder, which leads to the
// host's resolver, connect, and a public name resolves through NSS, by the
// box's resolver file, which names only the forwarder; resolved's socket
// isn't in the box. This needs the internet.
func checkNetwork(t *testing.T, ctx context.Context, b *client.Box) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var accepted atomic.Int64
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			c.Close()
		}
	}()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	type target struct{ host, port string }
	targets := []target{{"127.0.0.1", strconv.Itoa(l.Addr().(*net.TCPAddr).Port)}, {"1.1.1.1", "443"}, {"169.254.1.1", "53"}}
	for _, a := range addrs {
		if ip := a.(*net.IPNet).IP; !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			targets = append(targets, target{ip.String(), "9"})
		}
	}
	script := `ip -o addr show | while read -r _ _ _ a _; do echo "own ${a%/*}"; done
while [ $# -gt 0 ]; do
  if out=$( (exec 3<>"/dev/tcp/$1/$2") 2>&1 ); then echo "$1 $2 connected"; else echo "$1 $2 ${out##*: }"; fi
  shift 2
done
echo "resolver $(cat /etc/resolv.conf)"
if getent ahostsv4 example.com >/dev/null; then echo "lookup ok"; else echo "lookup failed: $?"; fi
if [ -e /run/systemd/resolve/io.systemd.Resolve ]; then echo "resolved socket present"; fi`
	args := []string{"/bin/bash", "-c", script, "bash"}
	for _, tg := range targets {
		args = append(args, tg.host, tg.port)
	}
	p, err := b.Start(ctx, 2, client.Command{Args: args}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for {
		o, err := b.Read(ctx, p, "stdout", int64(len(out)), 0)
		if err != nil {
			t.Fatalf("the network agent's output: %q %v", out, err)
		}
		if out = append(out, o.Data...); o.EOF {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("from inside the box:\n%s", out)
	own := map[string]bool{}
	got := map[string]string{}
	for l := range strings.Lines(string(out)) {
		f := strings.SplitN(strings.TrimSpace(l), " ", 3)
		switch {
		case len(f) == 2 && f[0] == "own":
			own[f[1]] = true
		case len(f) == 3:
			got[f[0]+" "+f[1]] = f[2]
		}
	}
	for _, tg := range targets {
		want := "No route to host"
		switch {
		case tg.host == "127.0.0.1" || own[tg.host]:
			want = "Connection refused"
		case tg.port != "9":
			want = "connected"
		case strings.Contains(tg.host, ":"):
			want = "Permission denied"
		}
		g := got[tg.host+" "+tg.port]
		if want == "Permission denied" && g == "Network is unreachable" {
			continue
		}
		if g != want {
			t.Errorf("from inside the box, %s port %s: %q, want %q", tg.host, tg.port, g, want)
		}
	}
	if n := accepted.Load(); n != 0 {
		t.Errorf("the test's loopback listener accepted %d connections from the box", n)
	}
	for l, want := range map[string]bool{"resolver nameserver 169.254.1.1\n": true, "lookup ok\n": true, "resolved socket present\n": false} {
		if strings.Contains(string(out), "\n"+l) != want {
			t.Errorf("from inside the box, %q: %v, want %v", strings.TrimSpace(l), !want, want)
		}
	}
}

// ssh runs script with bash in account's login session on this computer,
// and returns its output.
func ssh(account, script string) (string, error) {
	cmd := exec.Command("ssh", "-o", "BatchMode=yes", account+"@localhost", "bash", "-s")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestLogout starts a box in each test account, logs out, and checks it 25
// seconds later: with linger it still runs, with its agent and instance;
// without, it is gone.
func TestLogout(t *testing.T) {
	lingering, other := os.Getenv("NOCLIP_LINGER_ACCOUNT"), os.Getenv("NOCLIP_NO_LINGER_ACCOUNT")
	if lingering == "" || other == "" || lingering == other {
		t.Fatal("run with --test_env=NOCLIP_LINGER_ACCOUNT=<account> --test_env=NOCLIP_NO_LINGER_ACCOUNT=<another account>")
	}
	for account, linger := range map[string]bool{lingering: true, other: false} {
		t.Run(account, func(t *testing.T) { t.Parallel(); logout(t, account, linger) })
	}
}

// remote starts every script run in a test account: this run's staging
// folder, box ID and token, and the manifest that records, by exact path,
// everything the run makes in the account. The manifest's first line is the
// token, so a manifest this run didn't make is never acted on.
func remote(stage, id string) string {
	return fmt.Sprintf("set -u\nS=%s\nID=%s\nT=%x\nM=\"$HOME/.noclip-live-$ID\"\nthere() { [ -e \"$1\" ] || [ -L \"$1\" ]; }\n",
		stage, id, rand.Uint64())
}

// install installs the box as a user would and starts it. It refuses before
// making anything if a path of noclip's exists, links included, or a parent
// folder is a link. It records each folder and file in the manifest the
// moment it exists, with its device and inode: dir for a folder that must be
// empty again at the end, tree for a folder this run made for itself, whose
// contents are all its own, file for a file. If a record can't be written,
// it removes what it just made and stops before filling it. It prints
// "manifest made" once the manifest exists.
const install = `
refuse() { echo "refused: $*"; exit 1; }
for p in "$M" ~/.local/bin/noclip ~/.local/share/noclip ~/.local/state/noclip ~/.config/noclip \
  ~/.config/systemd/user/noclip-box@.service "$XDG_RUNTIME_DIR/noclip"; do
  if there "$p"; then refuse "$p exists"; fi
done
for p in ~/.local ~/.local/bin ~/.local/share ~/.local/state ~/.config ~/.config/systemd ~/.config/systemd/user; do
  if [ -L "$p" ] || { there "$p" && [ ! -d "$p" ]; }; then refuse "$p is not a folder"; fi
done
( set -o noclobber; : > "$M" ) || refuse "can't make $M"
echo "token $T" >> "$M" || { rm -f -- "$M"; refuse "can't write $M"; }
echo "manifest made"
record() { local id; id=$(stat -c %d:%i -- "$2") && echo "$1 $id $2" >> "$M"; }
dir() {
  [ -d "$1" ] && return
  mkdir -m 0700 -- "$1" || refuse "mkdir $1"
  record dir "$1" || { rmdir -- "$1"; refuse "can't record $1"; }
}
tree() {
  mkdir -m 0700 -- "$1" || refuse "mkdir $1"
  record tree "$1" || { rmdir -- "$1"; refuse "can't record $1"; }
}
file() {
  ( set -o noclobber; : > "$2" ) || refuse "can't make $2"
  record file "$2" || { rm -f -- "$2"; refuse "can't record $2"; }
  { cat -- "$1" > "$2" && chmod "$3" -- "$2"; } || refuse "can't write $2"
}
dir ~/.local; dir ~/.local/bin; dir ~/.local/share; dir ~/.local/state
dir ~/.config; dir ~/.config/systemd; dir ~/.config/systemd/user
tree ~/.local/share/noclip; tree ~/.local/state/noclip; tree ~/.config/noclip
dir "$XDG_RUNTIME_DIR/noclip"; dir "$XDG_RUNTIME_DIR/noclip/boxes"; tree "$XDG_RUNTIME_DIR/noclip/boxes/$ID"
file "$S/noclip" ~/.local/bin/noclip 0755
file "$S/noclip-box@.service" ~/.config/systemd/user/noclip-box@.service 0644
mkdir -m 0700 ~/.local/share/noclip/box-programs ~/.config/noclip/boxes || refuse "mkdir"
{ cp "$S/noclip-box" ~/.local/share/noclip/box-programs/noclip-box-1 &&
  chmod 0700 ~/.local/share/noclip/box-programs/noclip-box-1; } || refuse "the box program"
{ printf '{"program":"noclip-box-1","harnesses":[],"picks":[],"state":"%s","protect":[]}' "$HOME/.local/state/noclip" \
  > ~/.config/noclip/boxes/$ID.json && chmod 0600 ~/.config/noclip/boxes/$ID.json; } || refuse "the settings"
echo "linger $(loginctl show-user "$(id -u)" -p Linger --value)"
systemctl --user daemon-reload || refuse "daemon-reload"
systemctl --user start noclip-box@$ID || refuse "start"
echo "active $(systemctl --user is-active noclip-box@$ID)"
echo "cgroup $(systemctl --user show -p ControlGroup --value noclip-box@$ID)"
`

// uninstall stops the box and removes what the manifest records, deepest
// first: only a path that still has the device and inode it had when this
// run made it, so a folder that replaced it, such as a later login's
// runtime folder, stays. It then checks that nothing it made is left. A path
// is gone only if looking it up says it doesn't exist; any other failed
// lookup, read or removal leaves the path alone, keeps the manifest and
// exits with an error, so a later run can retry. Without this run's
// manifest it does nothing.
const uninstall = `
fail=0
# state ID PATH prints ours (the thing this run made), gone (it doesn't
# exist), other (something else is there) or unknown (the lookup failed).
state() {
  local out
  if out=$(LC_ALL=C stat -c '%F %d:%i' -- "$2" 2>&1); then
    case $out in
      "symbolic link "*) echo other ;;
      *" $1") echo ours ;;
      *) echo other ;;
    esac
  else
    case $out in
      *": No such file or directory") echo gone ;;
      *) echo unknown ;;
    esac
  fi
}
if ! out=$(LC_ALL=C stat -c %F -- "$M" 2>&1); then
  case $out in
    *": No such file or directory") echo "nothing to clean"; exit 0 ;;
    *) echo "can't check $M: $out"; exit 1 ;;
  esac
fi
[ "$out" = "regular file" ] || { echo "nothing to clean"; exit 0; }
content=$(cat -- "$M") || { echo "can't read $M"; exit 1; }
IFS=$'\n'; set -f; lines=($content); set +f; unset IFS
[ "${lines[0]-}" = "token $T" ] || { echo "nothing to clean"; exit 0; }
entries=("${lines[@]:1}")
# entry LINE sets kind, id and path, or fails for a line this run doesn't write.
entry() {
  kind=${1%% *}; local rest=${1#* }; id=${rest%% *}; path=${rest#* }
  case $kind in file|dir|tree) ;; *) return 1 ;; esac
  [[ $id =~ ^[0-9]+:[0-9]+$ && $path == /* ]]
}
unit=noclip-box@$ID.service
if [ "$(systemctl --user show -p LoadState --value $unit)" != not-found ]; then
  systemctl --user stop $unit || fail=1
  systemctl --user reset-failed $unit 2>/dev/null
fi
for ((i = ${#entries[@]} - 1; i >= 0; i--)); do
  if ! entry "${entries[i]}"; then echo "bad entry: ${entries[i]}"; fail=1; continue; fi
  case $(state "$id" "$path") in
    ours)
      case $kind in
        file) rm -f -- "$path" ;;
        dir) rmdir -- "$path" ;;
        tree) rm -rf -- "$path" ;;
      esac || fail=1 ;;
    gone | other) ;;
    *) echo "can't check: $path"; fail=1 ;;
  esac
done
systemctl --user daemon-reload || fail=1
if [ "$(systemctl --user show -p LoadState --value $unit)" != not-found ]; then echo "left: $unit"; fail=1; fi
for e in "${entries[@]}"; do
  entry "$e" || { fail=1; continue; }
  case $(state "$id" "$path") in
    gone) ;;
    other) echo "kept, not this run's: $path" ;;
    ours) echo "left: $path"; fail=1 ;;
    *) echo "can't check: $path"; fail=1 ;;
  esac
done
[ $fail = 0 ] || exit 1
rm -f -- "$M" || exit 1
echo cleaned
`

// cleanedUp reports whether a cleanup succeeded. Once the install confirmed
// its manifest, only "cleaned" will do; before, the manifest may never have
// been made.
func cleanedUp(confirmed bool, out string, err error) bool {
	if err != nil {
		return false
	}
	return strings.HasSuffix(out, "\ncleaned\n") || out == "cleaned\n" || !confirmed && out == "nothing to clean\n"
}

// The cleanup's result decides the test: after a confirmed install, a
// missing manifest is a failure, not nothing to do.
func TestCleanedUp(t *testing.T) {
	for _, c := range []struct {
		confirmed bool
		out       string
		err       error
		want      bool
	}{
		{true, "cleaned\n", nil, true},
		{true, "kept, not this run's: /run/user/1/noclip\ncleaned\n", nil, true},
		{true, "nothing to clean\n", nil, false},
		{false, "nothing to clean\n", nil, true},
		{true, "left: /home/a/.local\n", errors.New("exit status 1"), false},
		{false, "cleaned\n", errors.New("exit status 255"), false},
		{false, "", nil, false},
	} {
		if got := cleanedUp(c.confirmed, c.out, c.err); got != c.want {
			t.Errorf("cleanedUp(%v, %q, %v) = %v", c.confirmed, c.out, c.err, got)
		}
	}
}

func logout(t *testing.T, account string, linger bool) {
	if _, err := user.Lookup(account); err != nil {
		t.Fatal(err)
	}
	// Stage the programs where the account can read them.
	stage, err := os.MkdirTemp("/tmp", "nlo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(stage); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	os.Chmod(stage, 0755)
	self, _ := os.Executable()
	copyFile(t, runfile(t, "NOCLIP_BIN"), stage+"/noclip", 0755)
	copyFile(t, runfile(t, "NOCLIP_BOX_BIN"), stage+"/noclip-box", 0755)
	copyFile(t, runfile(t, "NOCLIP_BOX_UNIT"), stage+"/noclip-box@.service", 0644)
	copyFile(t, self, stage+"/live_test", 0755)
	id := fmt.Sprintf("logout-%x", rand.Uint32())
	marker := fmt.Sprintf("1000.%06d", rand.IntN(1000000))
	head := remote(stage, id)

	// Other users' processes are hidden here (hidepid), but control groups
	// are not: the unit's lists the box's processes.
	var cgroup string
	members := func() []string {
		t.Helper()
		b, err := os.ReadFile(cgroup)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(b))
	}
	// The cleanup acts only on this run's manifest, so it is safe from the
	// start, even if the first session's reply is lost.
	confirmed := false
	t.Cleanup(func() {
		out, err := ssh(account, head+uninstall)
		t.Logf("cleanup: %v\n%s", err, out)
		if !cleanedUp(confirmed, out, err) {
			t.Errorf("the cleanup in %s failed", account)
		}
		if cgroup != "" && len(members()) > 0 {
			t.Errorf("processes outlived the cleanup: %v", members())
		}
	})

	// The first session installs and starts the box, starts an agent in it,
	// and logs out.
	out, err := ssh(account, head+install+`"$S/live_test" live-check "$XDG_RUNTIME_DIR/noclip/boxes/$ID/box.sock" "" `+marker+"\n")
	t.Logf("first session: %v\n%s", err, out)
	confirmed = strings.Contains(out, "manifest made\n")
	if err != nil {
		t.Fatalf("first session: %v", err)
	}
	first := parseCheck(t, out)
	if want := map[bool]string{true: "yes", false: "no"}[linger]; !strings.Contains(out, "linger "+want+"\n") || !strings.Contains(out, "active active\n") ||
		first.Error != "" || first.Started == 0 {
		t.Fatalf("first session: want linger %s, an active unit and a started agent", want)
	}
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "cgroup "); ok {
			cgroup = "/sys/fs/cgroup" + v + "/cgroup.procs"
		}
	}
	// bubblewrap, its first process, the box process and the agent.
	// pasta, bubblewrap's two processes, the box process and the agent.
	if got := members(); cgroup == "" || len(got) != 5 {
		t.Fatalf("the box's control group %s holds %v, want five processes", cgroup, got)
	}

	// The session ends, and the account has no other login: with linger its
	// manager lingers alone, without it the account leaves.
	logins := func() []string {
		t.Helper()
		out, err := exec.Command("loginctl", "list-sessions", "--json=short", "--no-pager").Output()
		var sessions []struct{ Session, User, Class string }
		if err == nil {
			err = json.Unmarshal(out, &sessions)
		}
		if err != nil {
			t.Fatalf("loginctl list-sessions: %v", err)
		}
		var found []string
		for _, s := range sessions {
			// The service manager has a session of its own, of class manager.
			if s.User == account && !strings.HasPrefix(s.Class, "manager") {
				found = append(found, s.Session+" "+s.Class)
			}
		}
		return found
	}
	for deadline := time.Now().Add(20 * time.Second); len(logins()) > 0; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still logged in: %v", account, logins())
		}
	}
	time.Sleep(25 * time.Second)
	out2, err := exec.Command("loginctl", "show-user", account, "-p", "State").CombinedOutput()
	state, others := strings.TrimSpace(string(out2)), logins()
	got := members()
	t.Logf("25 seconds after logout: loginctl %q, %v; other logins %v; the box's control group holds %v", state, err, others, got)
	if len(others) > 0 || linger && (err != nil || state != "State=lingering") || !linger && (err == nil || !strings.Contains(state, "not logged in")) {
		t.Fatalf("%s is not logged out as the test needs", account)
	}
	if want := map[bool]int{true: 5, false: 0}[linger]; len(got) != want {
		t.Errorf("want %d processes in the box after logout", want)
	}

	// The second session finds the box as the first left it, or gone.
	out, err = ssh(account, head+`echo "active $(systemctl --user is-active noclip-box@$ID)"
"$S/live_test" live-check "$XDG_RUNTIME_DIR/noclip/boxes/$ID/box.sock" "`+first.Instance+`" ""
`)
	t.Logf("second session: %v\n%s", err, out)
	if err != nil {
		t.Fatalf("second session: %v", err)
	}
	second := parseCheck(t, out)
	if linger {
		if !strings.Contains(out, "active active\n") || second.Error != "" || second.Instance != first.Instance ||
			len(second.Processes) != 1 || second.Processes[0].Exit != nil {
			t.Errorf("with linger, the box should still run its agent in instance %s", first.Instance)
		}
	} else if !strings.Contains(out, "active inactive\n") || second.Error == "" {
		t.Errorf("without linger, the box should be gone")
	}
}

func parseCheck(t *testing.T, out string) check {
	t.Helper()
	var c check
	for line := range strings.Lines(out) {
		if j, ok := strings.CutPrefix(line, "check "); ok {
			if err := json.Unmarshal([]byte(j), &c); err != nil {
				t.Fatal(err)
			}
			return c
		}
	}
	t.Fatalf("no check in the output")
	return c
}
