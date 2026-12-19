package launch

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// The test binary is also the helpers that need a mount namespace, new
// standard output and error, or end in exec.
func TestMain(m *testing.M) {
	// Helpers built with the race detector otherwise sleep a second on exit.
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	if len(os.Args) > 2 {
		switch os.Args[1] {
		case "launch-step":
			// As `noclip box`: the namespace step, then os.Args[2:], the
			// launcher's inner stage.
			fmt.Fprintln(os.Stderr, "launch:", Private(os.Args[2:]))
			os.Exit(1)
		case "launch-mounts":
			mountsMain(os.Args[2])
		case "launch-swap":
			swapMain(os.Args[2])
		case "launch-outputs":
			outputsMain(os.Args[2], os.Args[3])
		case "launch-run":
			runMain(os.Args[2])
		case "launch-hostns":
			hostMain(os.Args[2])
		case "launch-hooked":
			hookedMain(os.Args[2], true)
		case "launch-hooked-unchecked":
			hookedMain(os.Args[2], false)
		case "launch-privatecheck":
			privateCheckMain()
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
// with two harnesses installed as on the hub's computer: a command linking
// into its folder of versions (claude), and a command that is a file (agy).
func layoutAt(t *testing.T, root string) Config {
	home := root + "/home"
	c := Config{ID: "b1", Bwrap: "/usr/bin/bwrap", Home: home, Runtime: root + "/run",
		Data: home + "/.local/share/noclip", State: home + "/.local/state/noclip",
		Programs: home + "/.local/share/noclip/box-programs", Program: "noclip-box-1",
		Harnesses: []string{"claude", "agy"},
		Protected: []string{root + "/bin/noclip", home + "/.config/noclip"}}
	mkfile(t, c.Programs+"/noclip-box-1", 0700)
	mkfile(t, root+"/bin/noclip", 0700)
	mkfile(t, home+"/.config/noclip/noclip.toml", 0600)
	mkfile(t, c.State+"/hub.db", 0600)
	mkfile(t, root+"/src/file", 0600)
	mkfile(t, home+"/.local/share/claude/versions/2.0", 0700)
	mustLink(t, "../share/claude/versions/2.0", home+"/.local/bin/claude")
	mkfile(t, home+"/.local/bin/agy", 0700)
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
		case "--symlink":
			shown = append(shown, strings.Join(args[i:i+3], " "))
			i += 2
		case "--proc", "--dev", "--tmpfs", "--chdir", "--hostname":
			shown = append(shown, strings.Join(args[i:i+2], " "))
			i++
		}
	}
	if len(fds) != strings.Count(strings.Join(shown, " "), "-bind-fd ") {
		t.Errorf("Prepare returned %d descriptors for %v", len(fds), shown)
	}
	line := strings.Join(shown, " | ")
	for _, want := range []string{
		"--ro-bind-fd /usr /usr | ",
		"--ro-bind-fd /etc /etc | ",
		"--proc /proc | --dev /dev | --tmpfs /dev/shm | --tmpfs /tmp | --ro-bind-fd " + c.Programs + " /run/noclip/bin" +
			" | --bind-fd " + c.Data + "/boxes/b1/home " + c.Home +
			" | --bind-fd " + c.State + "/boxes/b1 /run/noclip/state" +
			" | --ro-bind-fd " + c.Home + "/.local/bin/agy " + c.Home + "/.local/bin/agy" +
			// The command is mounted from its target, at its own path.
			" | --ro-bind-fd " + c.Home + "/.local/share/claude/versions/2.0 " + c.Home + "/.local/bin/claude" +
			" | --ro-bind-fd " + c.Home + "/.local/share/claude/versions " + c.Home + "/.local/share/claude/versions" +
			" | --chdir " + c.Home,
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
		{"a link left in the box's home", "symbolic link at", func(t *testing.T, c *Config) {
			mustLink(t, "/", c.Data+"/boxes/b1/home/.local")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := layout(t)
			tc.change(t, &c)
			folders := []string{c.Data + "/boxes/b1/home", c.State + "/boxes/b1"}
			var before []bool
			for _, p := range folders {
				_, err := os.Lstat(p)
				before = append(before, err == nil)
			}
			_, err := prepare(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Prepare = %v, want an error containing %q", err, tc.want)
			}
			// A refused box gets no folders.
			for i, p := range folders {
				if _, err := os.Lstat(p); err == nil && !before[i] {
					t.Errorf("Prepare created %s before refusing", p)
				}
			}
		})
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

// The table's rule for a harness whose command leads below a system folder,
// as Codex's does; the hub's computer can't be given one in a test.
func TestInstallCheck(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "codex")
	mkfile(t, exe, 0700)
	info, _ := os.Stat(exe)
	for target, ok := range map[string]bool{"/usr/lib/openai-codex/bin/codex": true, "/usr/lib/openai-codex": false,
		"/usr/lib/openai-codex-x/codex": false, "/usr/bin/codex": false} {
		err := installs["codex"].check("codex", "/home/u", "/usr/bin/codex", object{path: target, info: info})
		if (err == nil) != ok {
			t.Errorf("codex leading to %s: %v", target, err)
		}
	}
	notExec, _ := os.Stat(t.TempDir())
	if err := installs["codex"].check("codex", "/home/u", "/usr/bin/codex", object{path: "/usr/lib/openai-codex/bin/codex", info: notExec}); err == nil {
		t.Error("codex leading to a folder passed")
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
	Later   [][2]string // binds made after the box's folders are created, before the final checks
	Config  Config
}

// mountsMain runs in its own user and mount namespace: it makes the mounts,
// then prints what Prepare says, and whether it created the box's folders.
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
	_, err := prepareHook(job.Config, func() {
		for _, b := range job.Later {
			setup(unix.Mount(b[0], b[1], "", unix.MS_BIND, ""))
		}
	})
	fmt.Println("prepare:", err)
	for _, p := range []string{job.Config.Data + "/boxes/b1/home", job.Config.State + "/boxes/b1"} {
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
		existed    bool // whether the box's folders existed before
		nbsp       bool // the stand-in host's path has a no-break space
		job        func(t *testing.T, c Config) mountsJob
	}{
		{"none", "prepare: <nil>", false, false, func(*testing.T, Config) mountsJob { return mountsJob{} }},
		{"a sibling's home bound over the home", "another mount", true, false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, c.Data+"/boxes/b2/home/f", 0600)
			os.MkdirAll(c.Data+"/boxes/b1/home", 0700)
			return mountsJob{Binds: [][2]string{{c.Data + "/boxes/b2/home", c.Data + "/boxes/b1/home"}}}
		}},
		{"a sibling's journals bound over the journals", "another mount", true, false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, c.State+"/boxes/b2/out", 0600)
			os.MkdirAll(c.State+"/boxes/b1", 0700)
			return mountsJob{Binds: [][2]string{{c.State + "/boxes/b2", c.State + "/boxes/b1"}}}
		}},
		{"a same-filesystem bind below the root", "another mount", false, false, func(t *testing.T, c Config) mountsJob {
			os.MkdirAll(c.Data+"/boxes", 0700)
			os.MkdirAll(c.Data+"/elsewhere", 0700)
			return mountsJob{Binds: [][2]string{{c.Data + "/elsewhere", c.Data + "/boxes"}}}
		}},
		{"the hub's state mounted below a home", "mount beneath it", true, false, func(t *testing.T, c Config) mountsJob {
			os.MkdirAll(c.Data+"/boxes/b1/home/x", 0700)
			return mountsJob{Binds: [][2]string{{c.State, c.Data + "/boxes/b1/home/x"}}}
		}},
		{"a mount beneath the programs folder", "mount beneath it", false, false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, filepath.Dir(c.Home)+"/other/tool", 0700)
			os.MkdirAll(c.Programs+"/sub", 0700)
			return mountsJob{Binds: [][2]string{{filepath.Dir(c.Home) + "/other", c.Programs + "/sub"}}}
		}},
		{"a mount beneath a versions folder whose path has a no-break space", "mount beneath it", false, true, func(t *testing.T, c Config) mountsJob {
			// A parser that splits on any space would cut the mount point
			// short, above the versions folder.
			mkfile(t, filepath.Dir(c.Home)+"/other/tool", 0700)
			os.MkdirAll(versions(c)+"/sub", 0700)
			return mountsJob{Binds: [][2]string{{filepath.Dir(c.Home) + "/other", versions(c) + "/sub"}}}
		}},
		{"a protected bind under a system folder", "system folder /etc has a mount beneath it at " + etc, false, false, func(t *testing.T, c Config) mountsJob {
			return mountsJob{Binds: [][2]string{{c.State, etc}}}
		}},
		{"a mount made under a system folder between the checks", "/etc has a mount beneath it at " + etc, true, false, func(t *testing.T, c Config) mountsJob {
			return mountsJob{Later: [][2]string{{c.State, etc}}}
		}},
		{"a versions folder that shows a protected folder", "through its filesystem", false, false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, filepath.Dir(c.Protected[0])+"/2.0", 0700)
			return mountsJob{Binds: [][2]string{{filepath.Dir(c.Protected[0]), versions(c)}}}
		}},
		{"a versions folder that shows a protected folder's submount", "through its filesystem", false, false, func(t *testing.T, c Config) mountsJob {
			root := filepath.Dir(c.Home)
			mkfile(t, root+"/hidden/2.0", 0700)
			os.MkdirAll(root+"/web/dist", 0700)
			return mountsJob{Binds: [][2]string{{root + "/hidden", root + "/web/dist"}, {root + "/hidden", versions(c)}},
				Protect: []string{root + "/web"}}
		}},
		{"a versions folder inside a protected filesystem's root", "through its filesystem", false, false, func(t *testing.T, c Config) mountsJob {
			root := filepath.Dir(c.Home)
			return mountsJob{Mounts: [][3]string{{"tmpfs", root + "/web", ""}}, Files: []string{root + "/web/sub/2.0"},
				Binds: [][2]string{{root + "/web/sub", versions(c)}}, Protect: []string{root + "/web"}}
		}},
		{"a mount made below the home between the checks", "mount beneath it", true, false, func(t *testing.T, c Config) mountsJob {
			os.MkdirAll(c.Data+"/boxes/b1/home/x", 0700)
			return mountsJob{Later: [][2]string{{c.State, c.Data + "/boxes/b1/home/x"}}}
		}},
		{"a mount made below the programs folder between the checks", "mount beneath it", true, false, func(t *testing.T, c Config) mountsJob {
			mkfile(t, filepath.Dir(c.Home)+"/other/tool", 0700)
			return mountsJob{Later: [][2]string{{filepath.Dir(c.Home) + "/other/tool", c.Programs + "/noclip-box-1"}}}
		}},
		{"programs on a kernel interface filesystem", "kernel interface filesystem", false, false, func(t *testing.T, c Config) mountsJob {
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
			// A refused box gets no folders.
			if tc.name != "none" && !tc.existed && strings.Contains(string(out), "created") {
				t.Errorf("Prepare created a box folder before refusing: %q", out)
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
}

// runMain is a launcher's inner stage: it says whether descriptor 3 is free
// on its output, then runs the whole launch, and prints its error on its
// error output.
func runMain(arg string) {
	var job runJob
	if err := json.Unmarshal([]byte(arg), &job); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := unix.FcntlInt(3, unix.F_GETFD, 0); err != nil {
		fmt.Println("fd3 free")
	} else {
		fmt.Println("fd3 open")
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

// The whole handoff, with descriptor 3 free when the launcher starts (the Go
// runtime closes its cgroup file under containermaxprocs=0) and with it
// taken by an inherited file: the box process holds the journal on 1, null
// on 2 and the listener, nothing else, on 3.
func TestHandoff(t *testing.T) {
	for _, free := range []bool{true, false} {
		t.Run(map[bool]string{true: "fd3 free", false: "fd3 open"}[free], func(t *testing.T) {
			root, err := os.MkdirTemp("/tmp", "nbh")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)
			c := layoutAt(t, root)
			os.Mkdir(c.Runtime, 0700)
			os.WriteFile(c.Programs+"/noclip-box-1", []byte("#!/bin/sh\nfor fd in 1 2 3; do readlink /proc/$$/fd/$fd || echo none; done\n"), 0700)
			ln, stream, journalEnv, ino := journalStandIn(t, root+"/journal.sock")
			file, _ := os.Create(root + "/err.txt")
			defer file.Close()
			b, _ := json.Marshal(runJob{c, root + "/journal.sock"})
			cmd := exec.Command(os.Args[0], "launch-step", "launch-run", string(b))
			cmd.Stdout, cmd.Stderr = stream, file
			cmd.Env = append(os.Environ(), journalEnv, "GODEBUG=containermaxprocs=0")
			if !free {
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
			want := []string{map[bool]string{true: "fd3 free", false: "fd3 open"}[free], fmt.Sprintf("socket:[%d]", ino), "/dev/null"}
			if len(lines) != 4 || !slices.Equal(lines[:3], want) || !strings.HasPrefix(lines[3], "socket:[") || lines[3] == want[1] {
				t.Fatalf("box process descriptors %q, want %q and the listener on 3\n%s", lines, want, errText)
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
	b, _ := json.Marshal(runJob{c, root + "/journal.sock"})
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
