// Package live checks the box unit in a real user service manager. TestUnit
// starts one box with systemctl in the user's own manager and checks its
// handshake, limits, journal output and stop.
//
// Run manually with a clean user manager and network access:
//
//	bazel test //internal/box/live:live_test --test_output=streamed --test_env=XDG_RUNTIME_DIR
package live

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
)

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
