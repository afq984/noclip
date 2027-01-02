package launch

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/afq984/noclip/internal/box/harness"
	"golang.org/x/sys/unix"
)

// The test binary is also the helpers that need a mount namespace, new
// standard output and error, or end in exec.
func TestMain(m *testing.M) {
	// Helpers built with the race detector otherwise sleep a second on exit.
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	// An inner stage's job, past the descriptor Private passes it.
	inner := func() string {
		args, err := Entered(os.Args[2:])
		if err != nil || len(args) != 1 {
			fmt.Fprintln(os.Stderr, "launch:", err)
			os.Exit(1)
		}
		return args[0]
	}
	if len(os.Args) > 2 {
		switch os.Args[1] {
		case "launch-step":
			// As `noclip box`: the namespace step, then the inner stage
			// os.Args[2] with its job.
			fmt.Fprintln(os.Stderr, "launch:", Private(os.Getuid(), os.Getgid(), os.Args[2], os.Args[3:]...))
			os.Exit(1)
		case "launch-mounts":
			mountsMain(os.Args[2])
		case "launch-swap":
			swapMain(inner())
		case "launch-outputs":
			outputsMain(os.Args[2], os.Args[3])
		case "launch-run":
			runMain(inner())
		case "launch-hostns":
			hostMain(os.Args[2])
		case "launch-hooked":
			hookedMain(inner(), true)
		case "launch-hooked-unchecked":
			hookedMain(os.Args[2], false)
		case "launch-privatecheck":
			privateCheckMain()
		case "launch-save":
			saveMain(os.Args[2])
		case "launch-retry":
			retryMain(inner())
		case "launch-boxfds":
			boxFDsMain()
		case "launch-start":
			startMain(os.Args[2], os.Args[3:])
		case "launch-net":
			netMain(os.Args[2:])
		case "launch-netinner":
			netInnerMain(os.Args[2:])
		case "launch-nethooked":
			netHookedMain(os.Args[2:])
		case "launch-resolv":
			resolvMain(os.Args[2], os.Args[3:])
		}
	}
	os.Exit(m.Run())
}

func mkfile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(filepath.Base(path)), mode); err != nil {
		t.Fatal(err)
	}
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// layoutAt builds a stand-in host under root and a config for box b1 on it,
// with the harnesses installed as on the hub's computer: a command linking
// into its folder of versions (claude), one linking to a release's bin folder
// (codex), and a command that is a file (agy).
func layoutAt(t *testing.T, root string) Config {
	home := root + "/home"
	c := Config{ID: "b1", Bwrap: "/usr/bin/bwrap", Home: home, Runtime: root + "/run",
		Data: home + "/.local/share/noclip", State: home + "/.local/state/noclip",
		Programs: home + "/.local/share/noclip/box-programs", Program: "noclip-box-1",
		Harnesses: []string{"claude", "agy", "codex"},
		Protected: []string{root + "/bin/noclip", home + "/.config/noclip"}}
	mkfile(t, c.Programs+"/noclip-box-1", 0700)
	mkfile(t, root+"/bin/noclip", 0700)
	mkfile(t, home+"/.config/noclip/noclip.toml", 0600)
	mkfile(t, c.State+"/hub.db", 0600)
	mkfile(t, root+"/src/file", 0600)
	mkfile(t, home+"/.local/share/claude/versions/2.0", 0700)
	mustLink(t, "../share/claude/versions/2.0", home+"/.local/bin/claude")
	mkfile(t, home+"/.local/bin/agy", 0700)
	codex := home + "/.codex/packages/standalone"
	mkfile(t, codex+"/releases/1.0/bin/codex", 0700)
	mkfile(t, codex+"/releases/1.0/bin/codex-exec-server", 0700)
	mkfile(t, codex+"/releases/1.0/codex-package.json", 0600)
	mkfile(t, home+"/.codex/auth.json", 0600)
	mustLink(t, codex+"/releases/1.0", codex+"/current")
	mustLink(t, codex+"/current/bin/codex", home+"/.local/bin/codex")
	return c
}

func layout(t *testing.T) Config { return layoutAt(t, t.TempDir()) }

// prepare runs Prepare and closes the descriptors it keeps open.
func prepare(c Config) ([]string, error) { return prepareHook(c, nil) }

func prepareHook(c Config, created func()) ([]string, error) {
	args, fds, err := prepareWith(c, created)
	for _, fd := range fds {
		unix.Close(fd)
	}
	return args, err
}

func TestValidID(t *testing.T) {
	for _, id := range []string{"b1", "a", "work-2", strings.Repeat("x", 48)} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "-a", "A", "a_b", "a.b", "..", "a/b", "a b", strings.Repeat("x", 49)} {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true", id)
		}
	}
}

// A harness that isn't installed is refused by name, before a box is made.
func TestCheckHarness(t *testing.T) {
	c := layout(t)
	for _, h := range harness.Table {
		if err := CheckHarness(c.Home, h.Name); err != nil {
			t.Error(err)
		}
		command := filepath.Join(c.Home, h.Command)
		if err := os.Remove(command); err != nil {
			t.Fatal(err)
		}
		if err := CheckHarness(c.Home, h.Name); err == nil || !strings.Contains(err.Error(), command+": no such file") {
			t.Errorf("without %s: %v", command, err)
		}
	}
	if err := CheckHarness(c.Home, "antigravity"); err == nil {
		t.Error("one that isn't in the table")
	}
}

func TestUnknownHarness(t *testing.T) {
	c := layout(t)
	c.Harnesses = nil
	for _, h := range harness.Table {
		c.Harnesses = append(c.Harnesses, h.Name)
	}
	if err := validate(c); err != nil {
		t.Fatal(err)
	}
	c.Harnesses = append(c.Harnesses, "antigravity")
	want := `unknown harness "antigravity": the launcher knows agy, claude, codex`
	if err := validate(c); err == nil || err.Error() != want {
		t.Errorf("validate = %v, want %q", err, want)
	}
}

func TestPrepare(t *testing.T) {
	c := layout(t)
	// The runtime folder may hold folders the user can't read, as systemd's
	// inaccessible/dir; the hard-link search leaves them out there.
	os.MkdirAll(c.Runtime+"/systemd/inaccessible/dir", 0700)
	os.Chmod(c.Runtime+"/systemd/inaccessible/dir", 0)
	t.Cleanup(func() { os.Chmod(c.Runtime+"/systemd/inaccessible/dir", 0700) })
	root := filepath.Dir(c.Home)
	args, fds, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()
	// Each bind names a descriptor; show what it holds.
	var shown []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--bind-fd", "--ro-bind-fd":
			fd, _ := strconv.Atoi(args[i+1])
			if !slices.Contains(fds, fd) {
				t.Errorf("%s %s names a descriptor Prepare didn't return", args[i], args[i+1])
			}
			if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
				t.Errorf("descriptor %d is not close-on-exec until Exec clears it", fd)
			}
			target, _ := os.Readlink("/proc/self/fd/" + args[i+1])
			shown = append(shown, args[i]+" "+target+" "+args[i+2])
			i += 2
		case "--ro-bind-data":
			// The file's text, which bubblewrap reads from the pipe.
			fd, _ := strconv.Atoi(args[i+1])
			b := make([]byte, 100)
			n, _ := unix.Read(fd, b)
			if !slices.Contains(fds, fd) {
				t.Errorf("%s %s names a descriptor Prepare didn't return", args[i], args[i+1])
			}
			shown = append(shown, fmt.Sprintf("%s %q %s", args[i], b[:n], args[i+2]))
			i += 2
		case "--symlink":
			shown = append(shown, strings.Join(args[i:i+3], " "))
			i += 2
		case "--proc", "--dev", "--tmpfs", "--dir", "--remount-ro", "--chdir", "--hostname":
			shown = append(shown, strings.Join(args[i:i+2], " "))
			i++
		}
	}
	if len(fds) != strings.Count(strings.Join(shown, " "), "-bind-fd ")+strings.Count(strings.Join(shown, " "), "--ro-bind-data ") {
		t.Errorf("Prepare returned %d descriptors for %v", len(fds), shown)
	}
	line := strings.Join(shown, " | ")
	// The box's resolver file, as this computer's /etc/resolv.conf allows.
	resolver := `--ro-bind-data "nameserver 169.254.1.1\n" /etc/resolv.conf`
	if _, err := os.Readlink("/etc/resolv.conf"); err == nil {
		resolver = `--dir /run/systemd/resolve | --ro-bind-data "nameserver 169.254.1.1\n" /run/systemd/resolve/stub-resolv.conf`
	}
	for _, want := range []string{
		"--ro-bind-fd /usr /usr | ",
		"--ro-bind-fd /etc /etc | --tmpfs /run | " + resolver + " | --proc /proc",
		"--proc /proc | --dev /dev | --tmpfs /dev/shm | --tmpfs /tmp | --ro-bind-fd " + c.Programs + " /run/noclip/bin" +
			" | --bind-fd " + c.Data + "/boxes/b1/home " + c.Home +
			" | --bind-fd " + c.State + "/boxes/b1 /run/noclip/state" +
			// Of Codex, only the bin folder of its release, and a link to it.
			" | --ro-bind-fd " + c.Home + "/.codex/packages/standalone/releases/1.0/bin " + c.Home + "/.codex/packages/standalone/current/bin" +
			" | --ro-bind-fd " + c.Home + "/.local/bin/agy " + c.Home + "/.local/bin/agy" +
			// The command is mounted from its target, at its own path.
			" | --ro-bind-fd " + c.Home + "/.local/share/claude/versions/2.0 " + c.Home + "/.local/bin/claude" +
			" | --symlink " + c.Home + "/.codex/packages/standalone/current/bin/codex " + c.Home + "/.local/bin/codex" +
			" | --ro-bind-fd " + c.Home + "/.local/share/claude/versions " + c.Home + "/.local/share/claude/versions" +
			" | --remount-ro /run | --chdir " + c.Home,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("mounts lack %q:\n%s", want, line)
		}
	}
	all := strings.Join(args, " ")
	for _, want := range []string{"/usr/bin/bwrap --die-with-parent --new-session --unshare-user --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup-try --hostname b1 --clearenv --setenv HOME " + c.Home + " --setenv PATH /usr/local/bin:/usr/bin:/bin ",
		" -- /run/noclip/bin/noclip-box-1"} {
		if !strings.Contains(all, want) {
			t.Errorf("arguments lack %q", want)
		}
	}
	for _, flag := range []string{"--as-pid-1", "--disable-userns", "--unshare-net", "--unshare-all", "--cap-add", "--bind", "--ro-bind"} {
		if slices.Contains(args, flag) {
			t.Errorf("arguments include %s", flag)
		}
	}
	for _, p := range []string{c.Data + "/boxes/b1/home", c.State + "/boxes/b1"} {
		if info, err := os.Lstat(p); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Errorf("%s: %v %v", p, info, err)
		}
	}
	_ = root
}

type refusal struct {
	name, want string
	change     func(t *testing.T, c *Config)
}

func TestPrepareRefuses(t *testing.T) {
	src := func(c *Config) string { return filepath.Dir(c.Home) + "/src" }
	versions := func(c *Config) string { return c.Home + "/.local/share/claude/versions" }
	codex := func(c *Config) string { return c.Home + "/.codex/packages/standalone" }
	cases := []refusal{
		{"bad ID", "invalid box ID", func(t *testing.T, c *Config) { c.ID = "../b1" }},
		{"program path", "invalid box program", func(t *testing.T, c *Config) { c.Program = "../noclip" }},
		{"program missing", "no such file", func(t *testing.T, c *Config) { c.Program = "noclip-box-2" }},
		{"a link in the programs folder", "only executable files", func(t *testing.T, c *Config) {
			mustLink(t, c.Protected[0], c.Programs+"/noclip-box-2")
		}},
		{"a trailing slash", "absolute path", func(t *testing.T, c *Config) { c.Home += "/" }},
		{"a harness twice", "listed twice", func(t *testing.T, c *Config) { c.Harnesses = append(c.Harnesses, c.Harnesses[0]) }},
		// Only the table's harnesses: a folder of the user's, relabelled as
		// a harness, is refused, and so is any path.
		{"a pick relabelled as a harness", "unknown harness", func(t *testing.T, c *Config) {
			c.Harnesses = []string{src(c)}
		}},
		{"a command path as a harness", "unknown harness", func(t *testing.T, c *Config) {
			c.Harnesses = []string{c.Home + "/.local/bin/agy"}
		}},
		{"an unrelated executable beside the hub", "unknown harness", func(t *testing.T, c *Config) {
			mkfile(t, c.Home+"/.local/bin/noclip", 0700)
			mkfile(t, c.Home+"/.local/bin/tool", 0700)
			c.Harnesses = []string{"tool"}
		}},
		{"claude leading outside its versions folder", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, src(c)+"/tool", 0700)
			os.Remove(c.Home + "/.local/bin/claude")
			mustLink(t, src(c)+"/tool", c.Home+"/.local/bin/claude")
		}},
		{"claude leading into a lookalike versions folder", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, c.Home+"/.local/share/claude-x/versions/2.0", 0700)
			os.Remove(c.Home + "/.local/bin/claude")
			mustLink(t, "../share/claude-x/versions/2.0", c.Home+"/.local/bin/claude")
		}},
		{"claude's versions folder reached through a link", "not where its installation does", func(t *testing.T, c *Config) {
			os.Rename(versions(c), src(c)+"/versions")
			mustLink(t, src(c)+"/versions", versions(c))
		}},
		{"claude linking to agy", "not where its installation does", func(t *testing.T, c *Config) {
			os.Remove(c.Home + "/.local/bin/claude")
			mustLink(t, "agy", c.Home+"/.local/bin/claude")
		}},
		{"agy linking into claude's versions", "not where its installation does", func(t *testing.T, c *Config) {
			os.Remove(c.Home + "/.local/bin/agy")
			mustLink(t, "../share/claude/versions/2.0", c.Home+"/.local/bin/agy")
		}},
		{"agy that isn't executable", "executable file", func(t *testing.T, c *Config) { os.Chmod(c.Home+"/.local/bin/agy", 0600) }},
		{"agy that is a folder", "executable file", func(t *testing.T, c *Config) {
			os.Remove(c.Home + "/.local/bin/agy")
			os.MkdirAll(c.Home+"/.local/bin/agy", 0700)
		}},
		{"codex leading outside its releases", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, src(c)+"/1.0/bin/codex", 0700)
			os.Remove(codex(c) + "/current")
			mustLink(t, src(c)+"/1.0", codex(c)+"/current")
		}},
		{"codex leading out of its releases by ..", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, c.Home+"/.codex/packages/bin/codex", 0700)
			os.Remove(codex(c) + "/current")
			mustLink(t, "releases/1.0/../../..", codex(c)+"/current")
		}},
		{"codex's releases reached through a link", "not where its installation does", func(t *testing.T, c *Config) {
			os.Rename(codex(c)+"/releases", src(c)+"/releases")
			mustLink(t, src(c)+"/releases", codex(c)+"/releases")
		}},
		{"codex's bin folder reached through a link", "not where its installation does", func(t *testing.T, c *Config) {
			os.Rename(codex(c)+"/releases/1.0/bin", src(c)+"/bin")
			mustLink(t, src(c)+"/bin", codex(c)+"/releases/1.0/bin")
		}},
		{"codex beside its bin folder", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, codex(c)+"/releases/1.0/codex", 0700)
			os.Remove(c.Home + "/.local/bin/codex")
			mustLink(t, codex(c)+"/releases/1.0/codex", c.Home+"/.local/bin/codex")
		}},
		{"codex in another folder of its release", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, codex(c)+"/releases/1.0/other/codex", 0700)
			os.Remove(c.Home + "/.local/bin/codex")
			mustLink(t, codex(c)+"/releases/1.0/other/codex", c.Home+"/.local/bin/codex")
		}},
		{"codex leading to another program of its release", "not where its installation does", func(t *testing.T, c *Config) {
			os.Remove(c.Home + "/.local/bin/codex")
			mustLink(t, codex(c)+"/current/bin/codex-exec-server", c.Home+"/.local/bin/codex")
		}},
		{"codex's bin folder holding a link to its login", "only executable files", func(t *testing.T, c *Config) {
			mustLink(t, "../../../../../auth.json", codex(c)+"/releases/1.0/bin/login")
		}},
		{"codex's bin folder holding a folder", "only executable files", func(t *testing.T, c *Config) {
			os.MkdirAll(codex(c)+"/releases/1.0/bin/sub", 0700)
		}},
		{"a protected path in codex's bin folder", "would reach protected", func(t *testing.T, c *Config) {
			c.Protected = append(c.Protected, codex(c)+"/releases/1.0/bin/agent.sock")
		}},
		{"a missing harness", "no such file", func(t *testing.T, c *Config) { os.Remove(c.Home + "/.local/bin/agy") }},
		// The unit's hub binary is always reserved, whatever protect says.
		{"the unit's hub binary as agy, by a link", "not where its installation does", func(t *testing.T, c *Config) {
			mkfile(t, c.Home+"/.local/bin/noclip", 0700)
			os.Remove(c.Home + "/.local/bin/agy")
			mustLink(t, "noclip", c.Home+"/.local/bin/agy")
		}},
		{"a different launcher with an empty protect, and agy a hard link of the unit's hub binary", "hard links", func(t *testing.T, c *Config) {
			mkfile(t, c.Home+"/.local/bin/noclip", 0700)
			os.Remove(c.Home + "/.local/bin/agy")
			if err := os.Link(c.Home+"/.local/bin/noclip", c.Home+"/.local/bin/agy"); err != nil {
				t.Fatal(err)
			}
			c.Protected = nil
		}},
		{"the unit's hub binary in the programs folder, before it exists", "/.local/bin/noclip", func(t *testing.T, c *Config) {
			os.Remove(c.Home + "/.local/bin/claude")
			os.Remove(c.Home + "/.local/bin/agy")
			os.Remove(c.Home + "/.local/bin/codex")
			mkfile(t, c.Home+"/.local/bin/noclip-box-1", 0700)
			c.Programs, c.Harnesses, c.Protected = c.Home+"/.local/bin", nil, nil
		}},
		{"a versions folder holding a link", "only executable files", func(t *testing.T, c *Config) {
			mustLink(t, c.State, versions(c)+"/state")
		}},
		{"a versions folder holding a folder", "only executable files", func(t *testing.T, c *Config) {
			os.MkdirAll(versions(c)+"/sub", 0700)
		}},
		{"a versions folder holding a file that isn't executable", "only executable files", func(t *testing.T, c *Config) {
			mkfile(t, versions(c)+"/notes", 0600)
		}},
		{"the hub's binary hard-linked into a versions folder", "hard links", func(t *testing.T, c *Config) {
			if err := os.Link(c.Protected[0], versions(c)+"/9.9"); err != nil {
				t.Fatal(err)
			}
		}},
		{"the hub's binary hard-linked into the programs folder", "hard links", func(t *testing.T, c *Config) {
			if err := os.Link(c.Protected[0], c.Programs+"/noclip-box-2"); err != nil {
				t.Fatal(err)
			}
		}},
		{"an unreadable folder in the hub's state", "can't check protected", func(t *testing.T, c *Config) {
			os.MkdirAll(c.State+"/sealed", 0700)
			os.Chmod(c.State+"/sealed", 0)
			t.Cleanup(func() { os.Chmod(c.State+"/sealed", 0700) })
		}},
		{"a hard link to the hub's database", "hard links", func(t *testing.T, c *Config) {
			if err := os.Link(c.State+"/hub.db", src(c)+"/db"); err != nil {
				t.Fatal(err)
			}
		}},
		{"a protected path in a versions folder that doesn't exist yet", "would reach protected", func(t *testing.T, c *Config) {
			c.Protected = append(c.Protected, versions(c)+"/agent.sock")
		}},
		{"a dangling protected link into the programs folder", "would reach protected", func(t *testing.T, c *Config) {
			mustLink(t, c.Programs+"/future/agent.sock", filepath.Dir(c.Home)+"/agent.sock")
			c.Protected = append(c.Protected, filepath.Dir(c.Home)+"/agent.sock")
		}},
		{"web assets in the programs folder", "would reach protected", func(t *testing.T, c *Config) {
			c.Protected = append(c.Protected, c.Programs)
		}},
		{"programs in the state", "inside protected", func(t *testing.T, c *Config) {
			mkfile(t, c.State+"/bin/noclip-box-1", 0700)
			c.Programs = c.State + "/bin"
		}},
		{"programs beside the hub's binary", "would reach protected", func(t *testing.T, c *Config) {
			mkfile(t, filepath.Dir(c.Protected[0])+"/noclip-box-1", 0700)
			c.Programs = filepath.Dir(c.Protected[0])
		}},
		{"programs in another box's home", "inside protected", func(t *testing.T, c *Config) {
			mkfile(t, c.Data+"/boxes/b2/home/noclip-box-1", 0700)
			c.Programs = c.Data + "/boxes/b2/home"
		}},
		{"programs in /proc", "kernel interface filesystem", func(t *testing.T, c *Config) { c.Programs = "/proc/self" }},
		{"a protected path in /usr", "would reach protected /usr/lib/noclip-test", func(t *testing.T, c *Config) {
			c.Protected = append(c.Protected, "/usr/lib/noclip-test")
		}},
		{"the host's ID", "is the host's", func(t *testing.T, c *Config) { c.ID = HostID }},
		{"home in /usr", "overlaps /usr", func(t *testing.T, c *Config) { c.Home = "/usr/home" }},
		{"home at the root", "overlaps", func(t *testing.T, c *Config) { c.Home = "/" }},
		{"box home is a link", "not a link", func(t *testing.T, c *Config) {
			mustLink(t, src(c), c.Data+"/boxes/b1/home")
		}},
		{"box folder links to a sibling's", "not a link", func(t *testing.T, c *Config) {
			mkfile(t, c.Data+"/boxes/b2/home/f", 0600)
			mustLink(t, "b2", c.Data+"/boxes/b1")
		}},
		{"the boxes folder is a link", "not a link", func(t *testing.T, c *Config) {
			mkfile(t, filepath.Dir(c.Home)+"/elsewhere/b1/home/f", 0600)
			mustLink(t, filepath.Dir(c.Home)+"/elsewhere", c.Data+"/boxes")
		}},
		{"journals link to a sibling's", "not a link", func(t *testing.T, c *Config) {
			mkfile(t, c.State+"/boxes/b2/out", 0600)
			mustLink(t, "b2", c.State+"/boxes/b1")
		}},
		{"journals in the runtime folder", "inside protected", func(t *testing.T, c *Config) { c.State = c.Runtime + "/state" }},
		{"homes in the hub's state", "inside protected", func(t *testing.T, c *Config) { c.Data = c.State + "/data" }},
		{"journals in the configuration", "inside protected", func(t *testing.T, c *Config) { c.State = c.Protected[1] + "/state" }},
		// /run/noclip is the box's own; no source lies there, by either name.
		{"homes in /run/noclip", "box folder /run/noclip/data/boxes/b1/home is inside /run/noclip", func(t *testing.T, c *Config) {
			c.Data = "/run/noclip/data"
		}},
		{"journals linked into /run/noclip", "box folder /run/noclip/state/boxes/b1 is inside /run/noclip", func(t *testing.T, c *Config) {
			mustLink(t, "/run/noclip/state", filepath.Dir(c.Home)+"/state-link")
			c.State = filepath.Dir(c.Home) + "/state-link"
		}},
		// The name as given is refused on its own: it resolves to the
		// ordinary data folder.
		{"homes named through /proc", "/boxes/b1/home is inside /proc", func(t *testing.T, c *Config) {
			f, err := os.Open(c.Data)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { f.Close() })
			c.Data = fmt.Sprintf("/proc/self/fd/%d", f.Fd())
		}},
		{"a link left in the box's home", "symbolic link at", func(t *testing.T, c *Config) {
			mustLink(t, "/", c.Data+"/boxes/b1/home/.local")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := layout(t)
			tc.change(t, &c)
			before := absent(boxFolders(c))
			_, err := prepare(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Prepare = %v, want an error containing %q", err, tc.want)
			}
			// A refused box gets no folders, nor any folder on the way.
			for _, p := range before {
				if _, err := os.Lstat(p); err == nil {
					t.Errorf("Prepare created %s before refusing", p)
				}
			}
		})
	}
}

// boxFolders lists each folder on the way to the box's own folders, from
// their roots.
func boxFolders(c Config) []string {
	var paths []string
	for _, f := range ownFolderList(c, &guard{}) {
		p := f.root
		paths = append(paths, p)
		for _, part := range f.parts {
			p = filepath.Join(p, part)
			paths = append(paths, p)
		}
	}
	return paths
}

// absent lists the paths that don't exist.
func absent(paths []string) []string {
	var out []string
	for _, p := range paths {
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			out = append(out, p)
		}
	}
	return out
}

// The box's folders are created where they were checked: a root swapped for
// a link between the checks and creating them is refused.
func TestFolderMoved(t *testing.T) {
	c := layout(t)
	elsewhere := filepath.Dir(c.Home) + "/elsewhere"
	_, err := prepareHook(c, func() {
		if err := os.Rename(c.Data, elsewhere); err == nil {
			err = os.Symlink(elsewhere, c.Data)
		}
	})
	if want := "box folder " + c.Data + "/boxes/b1/home came out as " + elsewhere + "/boxes/b1/home"; err == nil || err.Error() != want {
		t.Fatalf("Prepare = %v, want %q", err, want)
	}
}

// Prepare returns only the descriptors it names: the one it opened only to
// check the command of a harness whose folder is mounted is closed.
func TestPrepareCloses(t *testing.T) {
	c := layout(t)
	open := func() []string {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		var fds []string
		for _, e := range entries {
			fds = append(fds, e.Name())
		}
		return fds
	}
	before := open()
	_, fds, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		unix.Close(fd)
	}
	if after := open(); !slices.Equal(after, before) {
		t.Errorf("open descriptors %v after Prepare, %v before", after, before)
	}
}

// The unit's hub binary and the running executable are reserved whatever
// protect says, the first whether or not it exists.
func TestReserved(t *testing.T) {
	c := layout(t)
	c.Protected = nil
	g, err := protect(c)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	var names []string
	for _, p := range g.paths {
		names = append(names, p.names...)
	}
	for _, want := range []string{c.Home + "/.local/bin/noclip", exe} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is not reserved: %v", want, names)
		}
	}
}

// The link to Codex in the box's home: an earlier start's is left, and nothing
// else may be there, or lead bubblewrap elsewhere on the way.
func TestBoxLink(t *testing.T) {
	const at = "/.local/bin/codex"
	target := func(c Config) string { return c.Home + "/.codex/packages/standalone/current/bin/codex" }
	for name, tc := range map[string]struct {
		leave func(t *testing.T, c Config, home string)
		want  string
	}{
		"an earlier start's": {func(t *testing.T, c Config, home string) { mustLink(t, target(c), home+at) }, ""},
		"another link":       {func(t *testing.T, c Config, home string) { mustLink(t, "/usr/bin/true", home+at) }, "something else at"},
		"a file":             {func(t *testing.T, c Config, home string) { mkfile(t, home+at, 0700) }, "something else at"},
		"a link on the way": {func(t *testing.T, c Config, home string) {
			mustLink(t, filepath.Dir(c.Home)+"/src", home+"/.local/bin")
		}, "symbolic link at"},
		"a link on the way to the folder": {func(t *testing.T, c Config, home string) {
			mustLink(t, filepath.Dir(c.Home)+"/src", home+"/.codex/packages/standalone/current")
		}, "symbolic link at"},
	} {
		t.Run(name, func(t *testing.T) {
			c := layout(t)
			c.Harnesses = []string{"codex"} // no other mount is on the way
			tc.leave(t, c, c.Data+"/boxes/b1/home")
			_, err := prepare(c)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Prepare = %v, want %q", err, tc.want)
			}
		})
	}
}

// pseudo knows device nodes and kernel interface filesystems by identity,
// whatever their path.
func TestPseudo(t *testing.T) {
	for p, want := range map[string]bool{"/proc/self": true, "/sys": true, "/dev": true, "/dev/shm": true, "/dev/null": true, t.TempDir(): false} {
		fd, err := unix.Open(p, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := pseudo(fd, p); (err != nil) != want {
			t.Errorf("pseudo(%s) = %v", p, err)
		}
		unix.Close(fd)
	}
}

// The mount table is split on ASCII spaces only: other Unicode spaces are
// part of a path.
func TestMountTable(t *testing.T) {
	table, err := mountTable()
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if name, err := identify(table, fd, "/"); err != nil || name.dev == "" {
		t.Errorf("identify(/) = %+v %v", name, err)
	}
	if !(fsName{"0:1", "/a/b"}).within(fsName{"0:1", "/"}) || (fsName{"0:1", "/a"}).within(fsName{"0:2", "/"}) {
		t.Error("filesystem names compare wrongly at a filesystem's root")
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	mkfile(t, root+"/real/file", 0600)
	mustLink(t, "real", root+"/link")
	mustLink(t, root+"/real/missing/x.sock", root+"/dangling")
	mustLink(t, "../real", root+"/real/up")
	for in, want := range map[string]string{
		root + "/link/file":         root + "/real/file",
		root + "/dangling":          root + "/real/missing/x.sock",
		root + "/dangling/more":     root + "/real/missing/x.sock/more",
		root + "/real/up/up/file":   root + "/real/file",
		root + "/link/../link/file": root + "/real/file",
		root + "/nothing/here.sock": root + "/nothing/here.sock",
	} {
		if got, err := resolve(in); err != nil || got != want {
			t.Errorf("resolve(%s) = %s %v, want %s", in, got, err, want)
		}
	}
	mustLink(t, "loop", root+"/loop")
	if _, err := resolve(root + "/loop"); err == nil {
		t.Error("resolve followed a loop")
	}
}

type mountsJob struct {
	Mounts  [][3]string // type, target, options: a new filesystem
	Files   []string    // executable files to write after the mounts
	Binds   [][2]string // source, target
	Protect []string    // more protected paths
	Renames [][2]string // old, new: renamed once the checks are done, before the box's folders are created
	Config  Config
}

// mountsMain runs in its own user and mount namespace: it makes the mounts,
// then prints what Prepare says, and each folder on the way to the box's
// folders that it created.
func mountsMain(arg string) {
	var job mountsJob
	if err := json.Unmarshal([]byte(arg), &job); err != nil {
		fmt.Println(err)
		os.Exit(0)
	}
	setup := func(err error) {
		if err != nil {
			fmt.Println("setup:", err)
			os.Exit(0)
		}
	}
	setup(unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""))
	for _, m := range job.Mounts {
		setup(os.MkdirAll(m[1], 0700))
		setup(unix.Mount(m[0], m[1], m[0], 0, m[2]))
	}
	for _, f := range job.Files {
		setup(os.MkdirAll(filepath.Dir(f), 0700))
		setup(os.WriteFile(f, nil, 0700))
	}
	for _, b := range job.Binds {
		setup(unix.Mount(b[0], b[1], "", unix.MS_BIND, ""))
	}
	before := absent(boxFolders(job.Config))
	_, err := prepareHook(job.Config, func() {
		for _, r := range job.Renames {
			setup(os.Rename(r[0], r[1]))
		}
	})
	fmt.Println("prepare:", err)
	for _, p := range before {
		if _, err := os.Lstat(p); err == nil {
			fmt.Println("created", p)
		}
	}
	os.Exit(0)
}

// etcFolder is a folder in /etc to mount over, in a test's own namespace.
func etcFolder(t *testing.T) string {
	entries, err := os.ReadDir("/etc")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			return "/etc/" + e.Name()
		}
	}
	t.Fatal("no folder in /etc")
	return ""
}

// Mounts on the host reach a box through its own folders, a harness or a
// system folder: one crossed below a trusted root, one beneath a recursively
// bound folder, or a bind that shows a protected folder under another name.
func TestPrepareRefusesMounts(t *testing.T) {
	versions := func(c Config) string { return c.Home + "/.local/share/claude/versions" }
	etc := etcFolder(t)
	cases := []struct {
		name, want string
		nbsp       bool // the stand-in host's path has a no-break space
		job        func(t *testing.T, c Config) mountsJob
	}{
		{"none", "prepare: <nil>", false, func(*testing.T, Config) mountsJob { return mountsJob{} }},
		{"a sibling's home bound over the home", "another mount", false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, c.Data+"/boxes/b2/home/f", 0600)
			os.MkdirAll(c.Data+"/boxes/b1/home", 0700)
			return mountsJob{Binds: [][2]string{{c.Data + "/boxes/b2/home", c.Data + "/boxes/b1/home"}}}
		}},
		{"a sibling's journals bound over the journals", "another mount", false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, c.State+"/boxes/b2/out", 0600)
			os.MkdirAll(c.State+"/boxes/b1", 0700)
			return mountsJob{Binds: [][2]string{{c.State + "/boxes/b2", c.State + "/boxes/b1"}}}
		}},
		{"a same-filesystem bind below the root", "another mount", false, func(t *testing.T, c Config) mountsJob {
			os.MkdirAll(c.Data+"/boxes", 0700)
			os.MkdirAll(c.Data+"/elsewhere", 0700)
			return mountsJob{Binds: [][2]string{{c.Data + "/elsewhere", c.Data + "/boxes"}}}
		}},
		{"the hub's state mounted below a home", "mount beneath it", false, func(t *testing.T, c Config) mountsJob {
			os.MkdirAll(c.Data+"/boxes/b1/home/x", 0700)
			return mountsJob{Binds: [][2]string{{c.State, c.Data + "/boxes/b1/home/x"}}}
		}},
		{"a mount beneath the programs folder", "mount beneath it", false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, filepath.Dir(c.Home)+"/other/tool", 0700)
			os.MkdirAll(c.Programs+"/sub", 0700)
			return mountsJob{Binds: [][2]string{{filepath.Dir(c.Home) + "/other", c.Programs + "/sub"}}}
		}},
		{"a mount beneath a versions folder whose path has a no-break space", "mount beneath it", true, func(t *testing.T, c Config) mountsJob {
			// A parser that splits on any space would cut the mount point
			// short, above the versions folder.
			mkfile(t, filepath.Dir(c.Home)+"/other/tool", 0700)
			os.MkdirAll(versions(c)+"/sub", 0700)
			return mountsJob{Binds: [][2]string{{filepath.Dir(c.Home) + "/other", versions(c) + "/sub"}}}
		}},
		{"a protected bind under a system folder", "system folder /etc has a mount beneath it at " + etc, false, func(t *testing.T, c Config) mountsJob {
			return mountsJob{Binds: [][2]string{{c.State, etc}}}
		}},
		{"a versions folder that shows a protected folder", "through its filesystem", false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, filepath.Dir(c.Protected[0])+"/2.0", 0700)
			return mountsJob{Binds: [][2]string{{filepath.Dir(c.Protected[0]), versions(c)}}}
		}},
		{"a versions folder that shows a protected folder's submount", "through its filesystem", false, func(t *testing.T, c Config) mountsJob {
			root := filepath.Dir(c.Home)
			mkfile(t, root+"/hidden/2.0", 0700)
			os.MkdirAll(root+"/web/dist", 0700)
			return mountsJob{Binds: [][2]string{{root + "/hidden", root + "/web/dist"}, {root + "/hidden", versions(c)}},
				Protect: []string{root + "/web"}}
		}},
		{"a versions folder inside a protected filesystem's root", "through its filesystem", false, func(t *testing.T, c Config) mountsJob {
			root := filepath.Dir(c.Home)
			return mountsJob{Mounts: [][3]string{{"tmpfs", root + "/web", ""}}, Files: []string{root + "/web/sub/2.0"},
				Binds: [][2]string{{root + "/web/sub", versions(c)}}, Protect: []string{root + "/web"}}
		}},
		// Accepted (council session 011, answer 1): the checks hold when they
		// are made. No host mount reaches the launcher's own namespace, but
		// a rename after the checks can still move a mount it copied from
		// the host, here one below a versions folder, and bubblewrap's
		// recursive bind brings it along, read-only. Only the user's own
		// processes and root can do this, as they can change the folder's
		// contents at any time.
		{"an existing mount moved below a versions folder after the checks", "prepare: <nil>", false, func(t *testing.T, c Config) mountsJob {
			root := filepath.Dir(c.Home)
			return mountsJob{Mounts: [][3]string{{"tmpfs", root + "/x/m", ""}}, Renames: [][2]string{{root + "/x", versions(c) + "/x"}}}
		}},
		{"programs on a kernel interface filesystem", "kernel interface filesystem", false, func(t *testing.T, c Config) mountsJob {
			return mountsJob{Mounts: [][3]string{{"devpts", c.Programs, "newinstance"}}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.nbsp {
				root += "/a\u00a0b"
			}
			c := layoutAt(t, root)
			j := tc.job(t, c)
			c.Protected = append(c.Protected, j.Protect...)
			j.Config = c
			b, _ := json.Marshal(j)
			cmd := exec.Command(os.Args[0], "launch-mounts", string(b))
			cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNS,
				UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
				GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("got %v %q, want %q", err, out, tc.want)
			}
			// A refused box gets no folders, nor any folder on the way.
			if tc.want != "prepare: <nil>" && strings.Contains(string(out), "created") {
				t.Errorf("Prepare created a folder before refusing: %q", out)
			}
		})
	}
}

func TestListen(t *testing.T) {
	run := t.TempDir()
	fd, err := Listen(run, "b1")
	if err != nil {
		t.Fatal(err)
	}
	path := SocketPath(run, "b1")
	for p, want := range map[string]os.FileMode{filepath.Dir(path): os.ModeDir | 0700, path: os.ModeSocket | 0600} {
		if info, err := os.Lstat(p); err != nil || info.Mode() != want {
			t.Errorf("%s: %v %v, want %v", p, info, err, want)
		}
	}
	if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("the listener is not close-on-exec: %v", err)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, err := Listen(run, "b1"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("second Listen = %v", err)
	}
	// A full backlog still counts as running, and the check doesn't wait.
	var clients []int
	for i := 0; i < 1000; i++ {
		c, _ := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
		clients = append(clients, c)
		if unix.Connect(c, &unix.SockaddrUnix{Name: path}) == unix.EAGAIN {
			break
		}
	}
	if _, err := Listen(run, "b1"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("Listen with a full backlog = %v", err)
	}
	for _, c := range clients {
		unix.Close(c)
	}
	// A socket left by a box that ended is replaced.
	unix.Close(fd)
	fd, err = Listen(run, "b1")
	if err != nil {
		t.Fatalf("Listen over a stale socket: %v", err)
	}
	unix.Close(fd)
	// Another launcher setting up the same box holds the lock.
	lock, err := unix.Open(filepath.Join(filepath.Dir(path), "lock"), unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	unix.Flock(lock, unix.LOCK_EX)
	if _, err := Listen(run, "b1"); err == nil || !strings.Contains(err.Error(), "being started") {
		t.Errorf("Listen during another launch = %v", err)
	}
	unix.Close(lock)

	os.Remove(path)
	os.WriteFile(path, nil, 0600)
	if _, err := Listen(run, "b1"); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("Listen over a file = %v", err)
	}
	other := t.TempDir()
	os.MkdirAll(other+"/noclip", 0700)
	os.Symlink(run, other+"/noclip/boxes")
	if _, err := Listen(other, "b1"); err == nil || !strings.Contains(err.Error(), "not a link") {
		t.Errorf("Listen through a link = %v", err)
	}
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 100))
	if err := os.Mkdir(long, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(long, "b1"); err == nil || !strings.Contains(err.Error(), "is too long") {
		t.Errorf("Listen with a socket path past the limit = %v", err)
	}
	if _, err := os.Lstat(long + "/noclip"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Listen with a socket path past the limit created %s/noclip: %v", long, err)
	}
}

// A launch whose socket path is too long is refused before any folder is
// created.
func TestLongSocketPath(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "nbs")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	c := layoutAt(t, root)
	c.Runtime = root + "/" + strings.Repeat("x", 100)
	os.Mkdir(c.Runtime, 0700)
	before := absent(append(boxFolders(c), c.Runtime+"/noclip"))
	b, _ := json.Marshal(runJob{Config: c})
	out, err := exec.Command(os.Args[0], "launch-step", "launch-run", string(b)).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "is too long") {
		t.Fatalf("launch with a long socket path: %v %q", err, out)
	}
	for _, p := range before {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("the refused launch created %s", p)
		}
	}
}

// saveMain, given "restore", saves its output and error, then puts them
// back for a failed launch with the descriptor limit at 2, so the copy can't
// go back on 2, and reports what restoreOutputs said. Otherwise it leaves
// room for one more descriptor from 4, then saves its output and error, and
// reports what saveOutputs said and whether that descriptor is free again.
func saveMain(mode string) {
	var lim unix.Rlimit
	unix.Getrlimit(unix.RLIMIT_NOFILE, &lim)
	if mode == "restore" {
		saved, err := saveOutputs()
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		low, failed := lim, errors.New("the launch failed")
		low.Cur = 2
		unix.Setrlimit(unix.RLIMIT_NOFILE, &low)
		err = restoreOutputs(saved, failed)
		unix.Setrlimit(unix.RLIMIT_NOFILE, &lim)
		fmt.Printf("%v %v: %v\n", errors.Is(err, failed), errors.Is(err, unix.EBADF), strings.ReplaceAll(err.Error(), "\n", " | "))
		os.Exit(0)
	}
	free, err := unix.FcntlInt(1, unix.F_DUPFD_CLOEXEC, 4)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	unix.Close(free)
	lim.Cur = uint64(free + 1)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &lim); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	saved, err := saveOutputs()
	_, open := unix.FcntlInt(uintptr(free), unix.F_GETFD, 0)
	fmt.Printf("saved %v: %v; descriptor %d free: %v\n", saved, err, free, open != nil)
	os.Exit(0)
}

// When the caller's output and error can't both be saved, the launch says
// so before replacing either, and keeps no partial copy. A copy that can't
// be put back is reported with the launch's own error.
func TestSaveOutputs(t *testing.T) {
	out, err := exec.Command(os.Args[0], "launch-save", "-").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "saved []: can't keep descriptor 2 to report errors on: too many open files;") ||
		!strings.HasSuffix(string(out), "free: true\n") {
		t.Errorf("saving with room for one copy: %v %q", err, out)
	}
	out, err = exec.Command(os.Args[0], "launch-save", "restore").CombinedOutput()
	if want := "true true: the launch failed | can't put back descriptor 2: bad file descriptor\n"; err != nil || string(out) != want {
		t.Errorf("putting back with the limit at 2: %v %q, want %q", err, out, want)
	}
}

// retryMain is a launcher's inner stage that fails once it listens: its hook
// sets the descriptor limit so that the lock and the listener fit, which
// leaves room for one copy of its output and error, not two. Once run fails,
// it restores the limit, reports what descriptor 3 is, and listens again.
func retryMain(arg string) {
	var job runJob
	if err := json.Unmarshal([]byte(arg), &job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var lim unix.Rlimit
	unix.Getrlimit(unix.RLIMIT_NOFILE, &lim)
	err := run(job.Config, options{peer: job.Journal, checked: func() {
		// The two lowest free descriptors.
		a, _ := unix.Dup(0)
		b, _ := unix.Dup(0)
		unix.Close(a)
		unix.Close(b)
		low := lim
		low.Cur = uint64(b + 1)
		unix.Setrlimit(unix.RLIMIT_NOFILE, &low)
	}})
	unix.Setrlimit(unix.RLIMIT_NOFILE, &lim)
	fmt.Fprintln(os.Stderr, "launch:", err)
	_, err = unix.Getsockname(3)
	fmt.Fprintln(os.Stderr, "descriptor 3:", err)
	_, err = Listen(job.Config.Runtime, job.Config.ID)
	fmt.Fprintln(os.Stderr, "listening again:", err)
	os.Exit(1)
}

// A launch that fails once it listens stops listening: it says why on the
// caller's own error output, and a second launch can listen.
func TestFailedLaunchStopsListening(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "nbr")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	c := layoutAt(t, root)
	os.Mkdir(c.Runtime, 0700)
	b, _ := json.Marshal(runJob{Config: c})
	cmd := exec.Command(os.Args[0], "launch-step", "launch-retry", string(b))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.Run()
	want := "launch: can't keep descriptor 2 to report errors on: too many open files\n" +
		"descriptor 3: bad file descriptor\nlistening again: <nil>\n"
	if stderr.String() != want {
		t.Errorf("after a launch that failed once it listened: %q, want %q", stderr.String(), want)
	}
}

// outputsMain runs outputs on its own standard output and error, then
// reports what they are on descriptor 3.
func outputsMain(journal, peer string) {
	null, _ := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	err := outputs(null, journal, peer)
	report := os.NewFile(3, "report")
	for _, fd := range []string{"1", "2"} {
		link, _ := os.Readlink("/proc/self/fd/" + fd)
		fmt.Fprintln(report, link)
	}
	fmt.Fprintln(report, err)
	os.Exit(0)
}

// Standard output and error stay only if each is the journal stream: named by
// $JOURNAL_STREAM, a Unix stream socket, and connected to journald's socket.
// Each expectation is recorded from the test's own side.
func TestOutputs(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journal.sock")
	agent := filepath.Join(dir, "agent.sock")
	for _, p := range []string{journal, agent} {
		ln, err := net.Listen("unix", p)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
	}
	connect := func(p string) *os.File {
		c, err := net.Dial("unix", p)
		if err != nil {
			t.Fatal(err)
		}
		f, _ := c.(*net.UnixConn).File()
		c.Close()
		t.Cleanup(func() { f.Close() })
		return f
	}
	id := func(f *os.File) (string, string) {
		var st unix.Stat_t
		unix.Fstat(int(f.Fd()), &st)
		link, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino), link
	}
	stream := connect(journal)
	streamID, streamLink := id(stream)
	otherStream := connect(journal)
	toAgent := connect(agent)
	agentID, _ := id(toAgent)
	file, _ := os.Create(filepath.Join(dir, "out.txt"))
	fileID, _ := id(file)
	folder, _ := os.Open(dir)
	folderID, _ := id(folder)
	pr, pw, _ := os.Pipe()
	defer pr.Close()
	pipeID, _ := id(pw)
	var dev, ino uint64
	fmt.Sscanf(streamID, "%d:%d", &dev, &ino)
	// A datagram socket whose peer is the expected path: only its type is
	// wrong.
	dgramPath := filepath.Join(dir, "dgram.sock")
	dgramServer, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: dgramPath, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer dgramServer.Close()
	dgramConn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: dgramPath, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	dgram, _ := dgramConn.File()
	dgramConn.Close()
	defer dgram.Close()
	dgramID, _ := id(dgram)
	cases := []struct {
		name             string
		stdout, stderr   *os.File
		journal          string
		wantOut, wantErr string
		peer             string // journald's stand-in, if not journal
	}{
		{"the journal on both", stream, stream, streamID, streamLink, streamLink, ""},
		{"the journal, and another stream to it", stream, otherStream, streamID, streamLink, "/dev/null", ""},
		{"no $JOURNAL_STREAM", stream, stream, "", "/dev/null", "/dev/null", ""},
		{"a socket to another service, named", toAgent, toAgent, agentID, "/dev/null", "/dev/null", ""},
		{"a file, named", file, file, fileID, "/dev/null", "/dev/null", ""},
		{"a folder, named", folder, folder, folderID, "/dev/null", "/dev/null", ""},
		{"a pipe, named", pw, pw, pipeID, "/dev/null", "/dev/null", ""},
		{"the journal, by its inode on another device", stream, stream, fmt.Sprintf("%d:%d", dev+1, ino), "/dev/null", "/dev/null", ""},
		{"a datagram socket to the journal's path, named", dgram, dgram, dgramID, "/dev/null", "/dev/null", dgramPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			peer := journal
			if tc.peer != "" {
				peer = tc.peer
			}
			cmd := exec.Command(os.Args[0], "launch-outputs", tc.journal, peer)
			cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = tc.stdout, tc.stderr, []*os.File{w}
			err = cmd.Run()
			w.Close()
			var got []string
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				got = append(got, sc.Text())
			}
			if err != nil || len(got) != 3 || got[0] != tc.wantOut || got[1] != tc.wantErr || got[2] != "<nil>" {
				t.Errorf("outputs: %v %q, want %q and %q", err, got, tc.wantOut, tc.wantErr)
			}
		})
	}
}

func writeSettings(t *testing.T, configHome, id, text string) {
	t.Helper()
	if err := os.MkdirAll(configHome+"/noclip/boxes", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configHome+"/noclip/boxes/"+id+".json", []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReadSettings(t *testing.T) {
	good := `{"program": "noclip-box-1", "harnesses": ["/h"], "picks": [], "state": "/s q\n%i", "protect": []}`
	configHome := t.TempDir()
	writeSettings(t, configHome, "b1", good)
	s, err := ReadSettings(configHome, "b1")
	want := Settings{Program: "noclip-box-1", Harnesses: []string{"/h"}, Picks: []string{}, State: "/s q\n%i", Protect: []string{}}
	if err != nil || fmt.Sprint(s) != fmt.Sprint(want) {
		t.Fatalf("ReadSettings = %+v %v", s, err)
	}
	file := func(configHome string) string { return configHome + "/noclip/boxes/b1.json" }
	cases := []struct {
		name, want string
		change     func(configHome string)
	}{
		{"missing", "no such file", func(h string) { os.Remove(file(h)) }},
		{"a missing field", "lacks protect", func(h string) {
			writeSettings(t, h, "b1", strings.Replace(good, `, "protect": []`, "", 1))
		}},
		{"a null field", "lacks picks", func(h string) {
			writeSettings(t, h, "b1", strings.Replace(good, `"picks": []`, `"picks": null`, 1))
		}},
		{"an unknown field", `unknown field "programs"`, func(h string) {
			writeSettings(t, h, "b1", strings.Replace(good, `{`, `{"programs": "x", `, 1))
		}},
		{"a repeated field", `"protect" appears twice`, func(h string) {
			writeSettings(t, h, "b1", strings.Replace(good, `"protect": []`, `"protect": ["/hub.sock"], "protect": []`, 1))
		}},
		{"data after the object", "after the object", func(h string) { writeSettings(t, h, "b1", good+"{}") }},
		{"a wrong type", "cannot unmarshal", func(h string) {
			writeSettings(t, h, "b1", strings.Replace(good, `"/h"`, `1`, 1))
		}},
		{"picked folders", "not yet implemented", func(h string) {
			writeSettings(t, h, "b1", strings.Replace(good, `"picks": []`, `"picks": ["/home/u/src"]`, 1))
		}},
		{"a file past the limit", "larger than", func(h string) {
			writeSettings(t, h, "b1", good+strings.Repeat(" ", maxSettings))
		}},
		{"a linked file", "must not be a link", func(h string) {
			writeSettings(t, h, "b2", good)
			os.Remove(file(h))
			os.Symlink("b2.json", file(h))
		}},
		{"a linked boxes folder", "must not be a link", func(h string) {
			os.Rename(h+"/noclip/boxes", h+"/noclip/real")
			os.Symlink("real", h+"/noclip/boxes")
		}},
		{"a linked noclip folder", "must not be a link", func(h string) {
			os.Rename(h+"/noclip", h+"/real")
			os.Symlink("real", h+"/noclip")
		}},
		{"a file others can read", "private", func(h string) { os.Chmod(file(h), 0644) }},
		{"a folder others can read", "private", func(h string) { os.Chmod(h+"/noclip/boxes", 0755) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := t.TempDir()
			writeSettings(t, h, "b1", good)
			tc.change(h)
			if _, err := ReadSettings(h, "b1"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReadSettings = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := ReadSettings(configHome, "../b1"); err == nil || !strings.Contains(err.Error(), "invalid box ID") {
		t.Errorf("ReadSettings with a bad ID = %v", err)
	}
}

// swapMain is a launcher's inner stage that swaps claude's versions folder
// for a link to the hub's state between the checks and exec. Its output goes
// to a stand-in journal socket, named by $TEST_JOURNAL.
func swapMain(arg string) {
	var c Config
	if err := json.Unmarshal([]byte(arg), &c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	versions := c.Home + "/.local/share/claude/versions"
	err := run(c, options{peer: os.Getenv("TEST_JOURNAL"), checked: func() {
		if err := os.Rename(versions, versions+".old"); err == nil {
			err = os.Symlink(c.State, versions)
		}
	}})
	fmt.Fprintln(os.Stderr, "launch:", err)
	os.Exit(1)
}

// What was checked is what is mounted: a harness folder replaced between the
// checks and exec still shows the checked folder.
func TestReplacedAfterCheck(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "nbl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	c := layoutAt(t, root)
	versions := c.Home + "/.local/share/claude/versions"
	c.Harnesses = []string{"claude"}
	os.Mkdir(c.Runtime, 0700)
	os.WriteFile(versions+"/approved", []byte("approved\n"), 0700)
	os.WriteFile(c.Programs+"/noclip-box-1", []byte("#!/bin/sh\ncat \"$1/approved\"; ls \"$1\"\n"), 0700)
	c.Args = []string{versions}
	b, _ := json.Marshal(c)
	journal := root + "/journal.sock"
	ln, err := net.Listen("unix", journal)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conn, err := net.Dial("unix", journal)
	if err != nil {
		t.Fatal(err)
	}
	stream, _ := conn.(*net.UnixConn).File()
	conn.Close()
	var st unix.Stat_t
	unix.Fstat(int(stream.Fd()), &st)
	cmd := exec.Command(os.Args[0], "launch-step", "launch-swap", string(b))
	cmd.Stdout, cmd.Stderr = stream, stream
	cmd.Env = append(os.Environ(), fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino), "TEST_JOURNAL="+journal)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stream.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	sc := bufio.NewScanner(server)
	for sc.Scan() {
		out.WriteString(sc.Text() + "\n")
	}
	err = cmd.Wait()
	if err != nil || !strings.Contains(out.String(), "approved") || strings.Contains(out.String(), "hub.db") {
		t.Fatalf("box after a swap: %v\n%s", err, out.String())
	}
	if target, _ := os.Readlink(versions); target != c.State {
		t.Fatalf("the swap didn't happen: %q", target)
	}
}

type runJob struct {
	Config  Config
	Journal string // journald's stand-in
	Close   []int  // descriptors to close before the launch
}

// runMain is a launcher's inner stage, past Entered: it closes the job's
// descriptors, says on its output what descriptor 3 holds, then runs the
// whole launch, and prints its error on its error output.
func runMain(arg string) {
	var job runJob
	if err := json.Unmarshal([]byte(arg), &job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, fd := range job.Close {
		unix.Close(fd)
	}
	if target, err := os.Readlink("/proc/self/fd/3"); err != nil {
		fmt.Println("fd3 free")
	} else {
		fmt.Println("fd3", target)
	}
	err := run(job.Config, options{peer: job.Journal})
	fmt.Fprintln(os.Stderr, "launch:", err)
	os.Exit(1)
}

// journalStandIn listens as journald's stand-in and returns a stream to it,
// with its $JOURNAL_STREAM value and its inode.
func journalStandIn(t *testing.T, path string) (net.Listener, *os.File, string, uint64) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stream, _ := conn.(*net.UnixConn).File()
	conn.Close()
	var st unix.Stat_t
	unix.Fstat(int(stream.Fd()), &st)
	return ln, stream, fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino), st.Ino
}

// boxFDsMain is the box process: it reports its descriptors 0 to 3, and
// whether 3 is a listening socket and its name.
func boxFDsMain() {
	for fd := range 4 {
		link, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		if err != nil {
			link = "none"
		}
		fmt.Println(link)
	}
	listening, err := unix.GetsockoptInt(3, unix.SOL_SOCKET, unix.SO_ACCEPTCONN)
	sa, err2 := unix.Getsockname(3)
	name := ""
	if a, ok := sa.(*unix.SockaddrUnix); ok {
		name = a.Name
	}
	fmt.Println("listening", listening, err, name, err2)
	os.Exit(0)
}

// The whole handoff, with descriptor 3 free when the launch starts, holding
// the /dev/null Entered puts there once the namespace step's descriptor on 3
// closes (the Go runtime closes its cgroup file under containermaxprocs=0, so
// the step passes the mount namespace's descriptor on 3), taken by an
// inherited file, and with standard descriptors closed: the box process holds
// null on 0 and 2, the journal on 1, and the box's listening socket, nothing
// else, on 3.
func TestHandoff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		open3 bool  // descriptor 3 is an inherited file
		close []int // descriptors the launcher closes before the launch
	}{
		{"fd3 free", false, []int{3}},
		{"fd3 reserved", false, nil},
		{"fd3 open", true, nil},
		{"input closed", false, []int{0}},
		{"input and error closed", true, []int{0, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := os.MkdirTemp("/tmp", "nbh")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)
			c := layoutAt(t, root)
			os.Mkdir(c.Runtime, 0700)
			self, err := os.ReadFile(os.Args[0])
			if err != nil {
				t.Fatal(err)
			}
			os.WriteFile(c.Programs+"/noclip-box-1", self, 0700)
			c.Args = []string{"launch-boxfds", "-"}
			ln, stream, journalEnv, ino := journalStandIn(t, root+"/journal.sock")
			file, _ := os.Create(root + "/err.txt")
			defer file.Close()
			b, _ := json.Marshal(runJob{c, root + "/journal.sock", tc.close})
			cmd := exec.Command(os.Args[0], "launch-step", "launch-run", string(b))
			cmd.Stdout, cmd.Stderr = stream, file
			cmd.Env = append(os.Environ(), journalEnv, "GODEBUG=containermaxprocs=0")
			if tc.open3 {
				cmd.ExtraFiles = []*os.File{file}
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			stream.Close()
			server, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			sc := bufio.NewScanner(server)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
			cmd.Wait()
			errText, _ := os.ReadFile(root + "/err.txt")
			at3 := "fd3 /dev/null"
			if tc.open3 {
				at3 = "fd3 " + file.Name()
			} else if slices.Contains(tc.close, 3) {
				at3 = "fd3 free"
			}
			want := []string{at3, "/dev/null", fmt.Sprintf("socket:[%d]", ino), "/dev/null"}
			if len(lines) != 6 || !slices.Equal(lines[:4], want) || !strings.HasPrefix(lines[4], "socket:[") || lines[4] == want[2] ||
				lines[5] != "listening 1 <nil> "+SocketPath(c.Runtime, c.ID)+" <nil>" {
				t.Fatalf("box process descriptors %q, want %q, then the box's listener on 3\n%s", lines, want, errText)
			}
		})
	}
}

// A launch that fails after the outputs are replaced still reports on the
// caller's own error output.
func TestLateError(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "nbe")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	c := layoutAt(t, root)
	c.Bwrap = root + "/missing/bwrap"
	os.Mkdir(c.Runtime, 0700)
	b, _ := json.Marshal(runJob{Config: c, Journal: root + "/journal.sock"})
	cmd := exec.Command(os.Args[0], "launch-step", "launch-run", string(b))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if err == nil || !strings.Contains(stderr.String(), "launch: no such file or directory") || !strings.Contains(stdout.String(), "fd3") {
		t.Fatalf("launch with a missing bwrap: %v, output %q, error %q", err, stdout.String(), stderr.String())
	}
}

// The unit template passes systemd's own check. A copy with a mistake is
// checked too, to show the check reports mistakes.
func TestUnit(t *testing.T) {
	unit, err := os.ReadFile("noclip-box@.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ExecStart=%h/.local/bin/noclip box start %i\n", "TasksMax=4096\n", "MemoryMax=50%\n",
		"OOMPolicy=continue\n", "OOMScoreAdjust=200\n", "StandardOutput=journal\n", "StandardError=journal\n", "KillMode=control-group\n"} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("unit lacks %q", want)
		}
	}
	// systemd-analyze needs a runtime folder, and checks that ExecStart's
	// program exists under %h.
	home, run := t.TempDir(), t.TempDir()
	mkfile(t, home+"/.local/bin/noclip", 0700)
	verify := func(text string) string {
		dir := t.TempDir()
		os.WriteFile(dir+"/noclip-box@.service", []byte(text), 0600)
		cmd := exec.Command("systemd-analyze", "--user", "verify", dir+"/noclip-box@.service")
		cmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + run, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return err.Error() + ": " + string(out)
		}
		return string(out)
	}
	if out := verify(string(unit)); out != "" {
		t.Errorf("systemd-analyze verify: %s", out)
	}
	if out := verify(strings.Replace(string(unit), "TasksMax=4096", "TasksMax=lots", 1)); !strings.Contains(out, "'lots'") {
		t.Errorf("systemd-analyze verify missed a bad value: %q", out)
	}
}

// Exactly the host's ID names the host's unit. Every other ID, however close,
// names a box's.
func TestUnitName(t *testing.T) {
	if got := UnitName(HostID); got != "noclip-host.service" {
		t.Errorf("the host's unit is %q", got)
	}
	for _, id := range []string{"b-host", "host-1", "hos", "hosts", "Host", "HOST", "host.service", " host", "host ", "b-1", ""} {
		if got := UnitName(id); got != "noclip-box@"+id+".service" {
			t.Errorf("UnitName(%q) = %q", id, got)
		}
	}
}
