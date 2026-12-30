package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/testbin"
	"golang.org/x/sys/unix"
)

// hostSetup is a temporary home installed as the hub leaves it, and the
// command of the host's unit.
type hostSetup struct {
	root, home, program string
	argv                []string
}

func newHostSetup(t *testing.T) *hostSetup {
	t.Helper()
	// A short path: the socket's address must hold it.
	root, err := os.MkdirTemp("/tmp", "nho")
	createCheck(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	home := root + "/home"
	box := setupRead(t, testbin.RequireBinary(t, "NOCLIP_BOX_BIN"))
	program := fmt.Sprintf("noclip-box-%x", sha256.Sum256(box))
	for path, data := range map[string][]byte{home + "/.local/bin/noclip": setupRead(t, testbin.RequireBinary(t, "NOCLIP_BIN")),
		home + "/.local/share/noclip/box-programs/" + program: box} {
		createCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
		createCheck(t, os.WriteFile(path, data, 0700))
	}
	for _, dir := range []string{home + "/.local/state/noclip", home + "/project", root + "/run"} {
		createCheck(t, os.MkdirAll(dir, 0700))
	}
	writeHostSettings(t, home+"/.config", launch.HostSettings{Program: program, State: home + "/.local/state/noclip"})
	var argv []string
	for line := range strings.Lines(string(setupRead(t, testbin.RequireBinary(t, "NOCLIP_HOST_UNIT")))) {
		if cmd, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart="); ok {
			for _, word := range strings.Fields(cmd) {
				argv = append(argv, strings.ReplaceAll(word, "%h", home))
			}
		}
	}
	return &hostSetup{root, home, home + "/.local/share/noclip/box-programs/" + program, argv}
}

func writeHostSettings(t *testing.T, configHome string, s launch.HostSettings) {
	t.Helper()
	b, err := json.Marshal(s)
	createCheck(t, err)
	createCheck(t, os.MkdirAll(configHome+"/noclip/host", 0700))
	createCheck(t, os.WriteFile(configHome+"/noclip/host/settings.json", b, 0600))
}

// command is the unit's command under a user manager whose umask is 027 and
// whose environment has more than the host's agents may inherit. GODEBUG keeps
// the Go runtime's cgroup file off descriptor 3, so its poller can take it.
func (h *hostSetup) command(out *bytes.Buffer) *exec.Cmd {
	cmd := exec.Command("/bin/sh", append([]string{"-c", `umask 027; exec "$@"`, "sh"}, h.argv...)...)
	cmd.Env = []string{"HOME=" + h.home, "XDG_RUNTIME_DIR=" + h.root + "/run", "PATH=/nonexistent",
		"TEST_PARENT_ENV=1", "TEST_PARENT_ID=p1", "SSH_AUTH_SOCK=/nonexistent",
		"GODEBUG=containermaxprocs=0"}
	cmd.Stdout, cmd.Stderr = out, out
	return cmd
}

// start runs the unit's command and waits for the socket to answer.
func (h *hostSetup) start(t *testing.T) *exec.Cmd {
	t.Helper()
	var log bytes.Buffer
	cmd := h.command(&log)
	// A nonblocking input makes the Go runtime create its poller as it starts,
	// on the lowest free descriptor: 3, where the listener must go.
	var p [2]int
	createCheck(t, unix.Pipe2(p[:], unix.O_NONBLOCK|unix.O_CLOEXEC))
	in := os.NewFile(uintptr(p[0]), "nonblocking input")
	t.Cleanup(func() { in.Close(); unix.Close(p[1]) })
	cmd.Stdin = in
	createCheck(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if conn, err := net.Dial("unix", h.socket()); err == nil {
			conn.Close()
			return cmd
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	t.Fatalf("the host's socket never answered: %s", log.String())
	return nil
}

func (h *hostSetup) socket() string { return launch.SocketPath(h.root+"/run", launch.HostID) }

// run runs script in the project folder through the host box and returns its
// output.
func (h *hostSetup) run(t *testing.T, b *client.Box, id uint64, script string) string {
	t.Helper()
	ctx := t.Context()
	n, err := b.Start(ctx, id, client.Command{Args: []string{"sh", "-c", script}, Dir: h.home + "/project"}, nil)
	createCheck(t, err)
	var out []byte
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		r, err := b.Read(ctx, n, "stdout", int64(len(out)), 0)
		createCheck(t, err)
		out = append(out, r.Data...)
		if r.EOF {
			return string(out)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no end of output: %q", out)
		}
	}
}

// tree lists what is under dir, with each entry's mode, size and time.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	createCheck(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		found[path] = info.Mode().String()
		if !d.IsDir() {
			found[path] += fmt.Sprint(" ", info.Size(), info.ModTime())
		}
		return nil
	}))
	return found
}

// The unit's command becomes noclip-box, on the host: it answers on the host's
// socket, runs a command in a chosen folder with the host's PATH and files and
// the user's umask, and a second start is refused while the first runs. In the
// home it makes only noclip's journal folder.
func TestHostStart(t *testing.T) {
	h := newHostSetup(t)
	before := tree(t, h.home)
	first := h.start(t)
	b := client.New(h.socket(), "")
	defer b.Close()
	got := h.run(t, b, 1, `pwd; echo "$PATH"; echo "$HOME"; umask; env | grep -c -e TEST_PARENT_ -e SSH_; ls -l /proc/$$/fd | grep -c socket:`)
	// The box program has answered, so the exec is done.
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", first.Process.Pid)); err != nil || exe != h.program {
		t.Fatalf("the unit's main process is %q, not the box program: %v", exe, err)
	}
	want := h.home + "/project\n/usr/local/bin:/usr/bin:/bin\n" + h.home + "\n0027\n0\n0\n"
	if got != want {
		t.Errorf("in the host box: %q, want %q", got, want)
	}

	var log bytes.Buffer
	second := h.command(&log)
	if err := second.Run(); err == nil || !strings.Contains(log.String(), "already running") {
		t.Fatalf("second start: %v: %s", err, log.String())
	}
	if got := h.run(t, b, 2, "echo still"); got != "still\n" {
		t.Errorf("after the refused start: %q", got)
	}

	after := tree(t, h.home)
	for path, state := range before {
		if after[path] != state && !strings.HasPrefix(state, "d") {
			t.Errorf("changed %s: %q to %q", path, state, after[path])
		}
		delete(after, path)
	}
	journals := h.home + "/.local/state/noclip/boxes"
	if got := slices.Sorted(maps.Keys(after)); !slices.Equal(got, []string{journals, journals + "/host"}) {
		t.Errorf("the home gained %v", got)
	}
	for path, mode := range map[string]os.FileMode{journals: 0700, journals + "/host": 0700,
		h.root + "/run/noclip/boxes/host": 0700, h.socket(): 0600} {
		if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", path, info.Mode(), err)
		}
	}

	// systemd's stop. The socket stays behind, and the next start replaces it.
	createCheck(t, first.Process.Signal(syscall.SIGTERM))
	first.Wait()
	h.start(t)
}

// A settings file that asks for anything else, or that others could have
// written, starts nothing.
func TestHostSettings(t *testing.T) {
	h := newHostSetup(t)
	config := h.home + "/.config"
	file := config + "/noclip/host/settings.json"
	env := func(k string) string {
		return map[string]string{"HOME": h.home, "XDG_RUNTIME_DIR": h.root + "/run"}[k]
	}
	c, err := hostConfig(env)
	createCheck(t, err)
	want := launch.HostConfig{Home: h.home, Runtime: h.root + "/run", Data: h.home + "/.local/share/noclip",
		State: h.home + "/.local/state/noclip", Program: filepath.Base(h.program)}
	if c != want {
		t.Errorf("config = %+v", c)
	}
	// A box's settings are not the host's.
	writeBoxSettings(t, config, launch.HostID, launch.Settings{Program: "p", Harnesses: []string{}, Picks: []string{},
		State: "/s", Protect: []string{}})
	good := string(setupRead(t, file))
	for _, c := range []struct {
		name, text, want string
		change           func(*testing.T)
	}{
		{name: "unknown field", text: `{"program":"p","state":"/s","args":[]}`, want: "unknown field"},
		{name: "missing field", text: `{"program":"p"}`, want: "lacks state"},
		{name: "repeated field", text: `{"program":"p","program":"q","state":"/s"}`, want: "twice"},
		{name: "readable by others", text: good, want: "private", change: func(t *testing.T) { createCheck(t, os.Chmod(file, 0644)) }},
		{name: "folder open to others", text: good, want: "private", change: func(t *testing.T) { createCheck(t, os.Chmod(filepath.Dir(file), 0755)) }},
		{name: "a link", text: good, want: "must not be a link", change: func(t *testing.T) {
			createCheck(t, os.Rename(file, file+".real"))
			createCheck(t, os.Symlink(file+".real", file))
		}},
		{name: "no file", want: "no such file", change: func(t *testing.T) { createCheck(t, os.Remove(file)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			createCheck(t, os.WriteFile(file, []byte(c.text), 0600))
			t.Cleanup(func() {
				os.Remove(file)
				os.Chmod(filepath.Dir(file), 0700)
			})
			if c.change != nil {
				c.change(t)
			}
			if _, err := hostConfig(env); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("hostConfig = %v, want %q", err, c.want)
			}
		})
	}
}

// A program the settings can't name, or that isn't there, starts nothing and
// creates nothing.
func TestHostRefuses(t *testing.T) {
	h := newHostSetup(t)
	c := launch.HostConfig{Home: h.home, Runtime: h.root + "/run", Data: h.home + "/.local/share/noclip",
		State: h.home + "/.local/state/noclip"}
	link := c.Data + "/box-programs/link"
	createCheck(t, os.Symlink("/usr/bin/true", link))
	createCheck(t, os.WriteFile(c.Data+"/box-programs/data", nil, 0600))
	before := tree(t, h.root)
	for program, want := range map[string]string{"../../../../.local/bin/noclip": "invalid box program name",
		"/usr/bin/true": "invalid box program name", "": "invalid box program name", "none": "no such file",
		"link": "must be an executable file", "data": "must be an executable file"} {
		c.Program = program
		if err := launch.Host(c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Host(program %q) = %v, want %q", program, err, want)
		}
	}
	if after := tree(t, h.root); !maps.Equal(before, after) {
		t.Errorf("a refused start changed %v", after)
	}
}

// `noclip host start` takes no argument.
func TestHostUsage(t *testing.T) {
	h := newHostSetup(t)
	for _, args := range [][]string{{"host"}, {"host", "stop"}, {"host", "start", "b-1"}, {"host", "start", "--state", "/s"}} {
		cmd := exec.Command(h.argv[0], args...)
		cmd.Env = []string{"HOME=" + h.home, "XDG_RUNTIME_DIR=" + h.root + "/run"}
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "usage: noclip host start") {
			t.Errorf("noclip %v: %v: %s", args, err, out)
		}
	}
	// The second stage by hand has no socket kept for it.
	cmd := exec.Command(h.argv[0], "host-launch")
	cmd.Env = []string{"HOME=" + h.home, "XDG_RUNTIME_DIR=" + h.root + "/run"}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "descriptor 3 isn't kept") {
		t.Errorf("noclip host-launch: %v: %s", err, out)
	}
	if _, err := os.Lstat(h.socket()); !os.IsNotExist(err) {
		t.Error("a refused command made the socket", err)
	}
}

// `noclip box start host` is refused, even with a box's settings under that
// name, and before anything is made.
func TestBoxStartRefusesHost(t *testing.T) {
	u := newUnitBox(t)
	writeBoxSettings(t, u.home+"/.config", launch.HostID, launch.Settings{Program: standIn, Harnesses: []string{"claude"},
		Picks: []string{}, State: u.home + "/.local/state/noclip", Protect: []string{}})
	argv := slices.Clone(u.argv)
	argv[len(argv)-1] = launch.HostID
	// A box that did start would run on until killed.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"HOME=" + u.home, "XDG_RUNTIME_DIR=" + u.root + "/run", "PATH=/usr/bin:/bin"}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), `box ID "host" is the host's`) {
		t.Fatalf("noclip box start host: %v: %s", err, out)
	}
	for _, path := range []string{u.root + "/run/noclip", u.home + "/.local/share/noclip/boxes", u.home + "/.local/state"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("made %s: %v", path, err)
		}
	}
}
