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
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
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
// template's.
func TestUnit(t *testing.T) {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		t.Fatal("XDG_RUNTIME_DIR is not set: run with --test_env=XDG_RUNTIME_DIR")
	}
	if out, err := systemctl("show", "-p", "Version"); err != nil {
		t.Fatalf("the user's service manager: %v: %s", err, out)
	}
	if out, err := systemctl("cat", "noclip-box@probe.service"); err == nil {
		t.Fatalf("a noclip-box@ unit is already installed; this test won't touch it:\n%s", out)
	}
	root, err := os.MkdirTemp("/tmp", "nlu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	id := fmt.Sprintf("live-%x", rand.Uint32())
	bad := id + "-bad"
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
	_, statErr := os.Stat(units)
	madeUnits := os.IsNotExist(statErr)
	copyFile(t, runfile(t, "NOCLIP_BOX_UNIT"), units+"/noclip-box@.service", 0644)
	for i := range settings {
		dropIn := fmt.Sprintf("[Service]\nExecStart=\nExecStart=%s/bin/noclip box start %%i\nEnvironment=XDG_CONFIG_HOME=%s/config XDG_DATA_HOME=%s/data\n", root, root, root)
		if err := os.MkdirAll(units+"/noclip-box@"+i+".service.d", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(units+"/noclip-box@"+i+".service.d/live.conf", []byte(dropIn), 0644); err != nil {
			t.Fatal(err)
		}
	}
	_, statErr = os.Stat(runtime + "/noclip")
	madeNoclip := os.IsNotExist(statErr)
	t.Cleanup(func() {
		for i := range settings {
			systemctl("stop", "noclip-box@"+i)
			systemctl("reset-failed", "noclip-box@"+i)
			os.RemoveAll(units + "/noclip-box@" + i + ".service.d")
			os.RemoveAll(runtime + "/noclip/boxes/" + i)
		}
		os.Remove(units + "/noclip-box@.service")
		if madeUnits {
			os.Remove(units)
		}
		if madeNoclip {
			os.Remove(runtime + "/noclip/boxes")
			os.Remove(runtime + "/noclip")
		}
		systemctl("daemon-reload")
	})
	if out, err := systemctl("daemon-reload"); err != nil {
		t.Fatalf("daemon-reload: %v: %s", err, out)
	}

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
	if exe, _ := os.Readlink("/proc/" + props["MainPID"] + "/exe"); exe != "/usr/bin/bwrap" {
		t.Errorf("the unit's main process runs %s, want bubblewrap", exe)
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
	accounts := map[string]bool{}
	for env, linger := range map[string]bool{"NOCLIP_LINGER_ACCOUNT": true, "NOCLIP_NO_LINGER_ACCOUNT": false} {
		account := os.Getenv(env)
		if account == "" {
			t.Fatalf("%s is not set: run with --test_env=%s=<account>", env, env)
		}
		accounts[account] = linger
	}
	for account, linger := range accounts {
		t.Run(account, func(t *testing.T) { t.Parallel(); logout(t, account, linger) })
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
	t.Cleanup(func() { os.RemoveAll(stage) })
	os.Chmod(stage, 0755)
	self, _ := os.Executable()
	copyFile(t, runfile(t, "NOCLIP_BIN"), stage+"/noclip", 0755)
	copyFile(t, runfile(t, "NOCLIP_BOX_BIN"), stage+"/noclip-box", 0755)
	copyFile(t, runfile(t, "NOCLIP_BOX_UNIT"), stage+"/noclip-box@.service", 0644)
	copyFile(t, self, stage+"/live_test", 0755)
	id := fmt.Sprintf("logout-%x", rand.Uint32())
	marker := fmt.Sprintf("1000.%06d", rand.IntN(1000000))
	vars := fmt.Sprintf("S=%s\nID=%s\n", stage, id)
	ours := `~/.local/bin/noclip ~/.local/share/noclip ~/.local/state/noclip ~/.config/noclip ~/.config/systemd/user/noclip-box@.service "$XDG_RUNTIME_DIR/noclip"`
	parents := []string{"~/.local/state", "~/.config/systemd/user", "~/.config/systemd"}

	// The first session installs the box as a user would, starts it, starts
	// an agent in it, and logs out.
	out, err := ssh(account, vars+`set -eu
for p in `+ours+`; do
  if [ -e "$p" ]; then echo "refused: $p exists"; exit 1; fi
done
for d in `+strings.Join(parents, " ")+`; do [ -e "$d" ] && echo "had $d"; done
echo "linger $(loginctl show-user "$(id -u)" -p Linger --value)"
install -D -m 0755 "$S/noclip" ~/.local/bin/noclip
install -D -m 0700 "$S/noclip-box" ~/.local/share/noclip/box-programs/noclip-box-1
install -D -m 0644 "$S/noclip-box@.service" ~/.config/systemd/user/noclip-box@.service
install -d -m 0700 ~/.config/noclip ~/.config/noclip/boxes
printf '{"program":"noclip-box-1","harnesses":[],"picks":[],"state":"%s","protect":[]}' "$HOME/.local/state/noclip" > ~/.config/noclip/boxes/$ID.json
chmod 0600 ~/.config/noclip/boxes/$ID.json
systemctl --user daemon-reload
systemctl --user start noclip-box@$ID
echo "active $(systemctl --user is-active noclip-box@$ID)"
echo "cgroup $(systemctl --user show -p ControlGroup --value noclip-box@$ID)"
"$S/live_test" live-check "$XDG_RUNTIME_DIR/noclip/boxes/$ID/box.sock" "" `+marker+`
`)
	t.Logf("first session:\n%s", out)
	if strings.Contains(out, "refused: ") {
		t.Fatalf("the account already has noclip's files")
	}
	// From here on, clean up whatever the first session made.
	var had []string
	for line := range strings.Lines(out) {
		if d, ok := strings.CutPrefix(strings.TrimSpace(line), "had "); ok {
			had = append(had, d)
		}
	}
	var made []string
	for _, d := range parents {
		if !strings.Contains(strings.Join(had, " "), d) {
			made = append(made, d)
		}
	}
	cleanup := vars + `systemctl --user stop noclip-box@$ID
systemctl --user reset-failed noclip-box@$ID 2>/dev/null
rm -rf ` + ours + `
rm -rf ~/.local/state/noclip
for d in ` + strings.Join(made, " ") + `; do rmdir "$d"; done
systemctl --user daemon-reload
echo cleaned
`
	cleaned := false
	t.Cleanup(func() {
		if !cleaned {
			out, err := ssh(account, cleanup)
			t.Logf("cleanup: %v\n%s", err, out)
		}
	})
	if err != nil {
		t.Fatalf("first session: %v", err)
	}
	first := parseCheck(t, out)
	if want := map[bool]string{true: "yes", false: "no"}[linger]; !strings.Contains(out, "linger "+want+"\n") || !strings.Contains(out, "active active\n") ||
		first.Error != "" || first.Started == 0 {
		t.Fatalf("first session: want linger %s, an active unit and a started agent", want)
	}
	// Other users' processes are hidden here (hidepid), but control groups
	// are not: the unit's lists the box's processes.
	var cgroup string
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "cgroup "); ok {
			cgroup = "/sys/fs/cgroup" + v + "/cgroup.procs"
		}
	}
	members := func() []string {
		b, _ := os.ReadFile(cgroup)
		return strings.Fields(string(b))
	}
	// bubblewrap, its first process, the box process and the agent.
	if got := members(); cgroup == "" || len(got) != 4 {
		t.Fatalf("the box's control group %s holds %v, want four processes", cgroup, got)
	}

	time.Sleep(25 * time.Second)
	state, _ := exec.Command("loginctl", "show-user", account, "-p", "State", "--value").CombinedOutput()
	got := members()
	t.Logf("25 seconds after logout: the account is %q; the box's control group holds %v", strings.TrimSpace(string(state)), got)
	if want := map[bool]int{true: 4, false: 0}[linger]; len(got) != want {
		t.Errorf("want %d processes in the box after logout", want)
	}

	// The second session finds the box as the first left it, or gone, and
	// cleans up.
	out, err = ssh(account, vars+`echo "active $(systemctl --user is-active noclip-box@$ID)"
"$S/live_test" live-check "$XDG_RUNTIME_DIR/noclip/boxes/$ID/box.sock" "`+first.Instance+`" ""
`+cleanup)
	t.Logf("second session: %v\n%s", err, out)
	cleaned = strings.Contains(out, "cleaned\n")
	second := parseCheck(t, out)
	if linger {
		if !strings.Contains(out, "active active\n") || second.Error != "" || second.Instance != first.Instance ||
			len(second.Processes) != 1 || second.Processes[0].Exit != nil {
			t.Errorf("with linger, the box should still run its agent in instance %s", first.Instance)
		}
	} else if !strings.Contains(out, "active inactive\n") || second.Error == "" {
		t.Errorf("without linger, the box should be gone")
	}
	if left := members(); len(left) > 0 {
		t.Errorf("processes %v outlived the cleanup", left)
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
