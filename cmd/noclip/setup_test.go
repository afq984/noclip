package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/testbin"
	"github.com/afq984/noclip/internal/testherdr"
	"golang.org/x/sys/unix"
)

type setupTest struct {
	home, config, bin, units, exe string
}

func newSetupTest(t *testing.T) setupTest {
	t.Helper()
	home, config := t.TempDir(), t.TempDir()+"/config"
	write(t, home+"/tools/systemctl", []byte(`#!/bin/sh
echo "systemctl $*" >> "$HOME/calls"
if test "$FAIL" = interrupt-reload; then kill -INT "$PPID"; exec /usr/bin/sleep 3; fi
units=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
test -s "$units/noclip.service" && test -s "$units/noclip-box@.service" && test -s "$units/noclip-host.service" || exit 2
if test "$FAIL" = reload; then echo 'reload refused' >&2; exit 1; fi
`), 0700)
	write(t, home+"/tools/loginctl", []byte(`#!/bin/sh
echo "loginctl $*" >> "$HOME/calls"
step=$1
if test -e "$HOME/linger"; then step=verify; fi
if test "$FAIL" = "interrupt-$step"; then kill -INT "$PPID"; exec /usr/bin/sleep 3; fi
case "$1" in
show-user)
  if test "$FAIL" = query; then echo Linger=yes; exit 1; fi
  if test -e "$HOME/linger"; then echo Linger=yes; else echo Linger=no; fi ;;
enable-linger)
  if test "$FAIL" = refused || test "$FAIL" = reload; then echo 'access denied' >&2; exit 1; fi
  if test "$FAIL" != ignored; then : > "$HOME/linger"; fi ;;
*) exit 2 ;;
esac
`), 0700)
	return setupTest{home, config, home + "/.local/bin/noclip", config + "/systemd/user", testbin.RequireBinary(t, "NOCLIP_BIN")}
}

func (s setupTest) run(t *testing.T, fail string, wantErr bool) string {
	t.Helper()
	cmd := exec.Command(s.exe, "setup")
	if fail == "root" {
		cmd = exec.Command("/usr/bin/unshare", "--user", "--map-root-user", "--", s.exe, "setup")
	}
	cmd.Env = []string{"HOME=" + s.home, "XDG_CONFIG_HOME=" + s.config, "PATH=" + s.home + "/tools", "USER=wrong", "FAIL=" + fail}
	out, err := cmd.CombinedOutput()
	if (err != nil) != wantErr {
		t.Fatalf("setup (%s): %v\n%s", fail, err, out)
	}
	return string(out)
}

func setupRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func setupCalls() (first, repeat string) {
	uid := os.Getuid()
	query := fmt.Sprintf("loginctl show-user %d -p Linger\n", uid)
	want := "systemctl --user daemon-reload\n" + query + fmt.Sprintf("loginctl enable-linger %d --no-ask-password\n", uid) + query
	return want, query
}

// resolverRoot runs the test with temporary /etc and /run so both spellings
// of the stub link stay inside the fixture. Keep the caller's UID for setup
// and drop capabilities so an unreadable file really is unreadable.
func resolverRoot(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("NOCLIP_TEST_RESOLVER_ROOT"); root != "" {
		return root
	}
	root := t.TempDir()
	write(t, root+"/etc/resolv.conf", []byte("nameserver 127.0.0.53\n"), 0600)
	if err := os.Mkdir(root+"/run", 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/usr/bin/bwrap", "--die-with-parent", "--unshare-user", "--unshare-pid",
		"--bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
		"--ro-bind", root+"/etc", "/etc", "--ro-bind", root+"/run", "/run",
		"--setenv", "NOCLIP_TEST_RESOLVER_ROOT", root, "--", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=30s")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("with temporary resolver files: %v\n%s", err, out)
	}
	return ""
}

func TestSetupResolver(t *testing.T) {
	root := resolverRoot(t)
	if root == "" {
		return
	}
	const stub = "/run/systemd/resolve/stub-resolv.conf"
	const uplink = "/run/systemd/resolve/resolv.conf"
	const networkManager = "/run/NetworkManager/resolv.conf"
	for _, c := range []struct{ name, link, kind, problem string }{
		{"regular", "", "file", ""},
		{"relative stub", ".." + stub, "file", ""},
		{"absolute stub", stub, "file", ""},
		{"uplink", ".." + uplink, "file", "links to .." + uplink},
		{"NetworkManager", networkManager, "file", "links to " + networkManager},
		{"extra dot", "/." + stub, "file", "links to /." + stub},
		{"fifo", "", "fifo", "isn't a regular file"},
		{"missing", "", "missing", "no such file"},
		{"unreadable", "", "unreadable", "permission denied"},
		{"missing stub", stub, "missing", ""},
		{"stub fifo", stub, "fifo", "leads to something other than a regular file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := root + "/etc/resolv.conf"
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if c.link != "" {
				if err := os.Symlink(c.link, path); err != nil {
					t.Fatal(err)
				}
				path = root + strings.TrimPrefix(c.link, "..")
				t.Cleanup(func() { os.Remove(path) })
			}
			switch c.kind {
			case "file":
				write(t, path, []byte("search lan\n"), 0600)
			case "unreadable":
				write(t, path, nil, 0000)
			case "fifo":
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := unix.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
			}
			s := newSetupTest(t)
			out := s.run(t, "", false)
			want, _ := setupCalls()
			if got := string(setupRead(t, s.home+"/calls")); got != want {
				t.Errorf("calls = %q, want %q", got, want)
			}
			t.Setenv("PATH", s.home+"/tools")
			t.Setenv("HOME", s.home)
			status := readSetupStatus(t.Context(), s.home, s.config, setupRead(t, s.exe))
			if status.Binary != "same as the running hub" || status.HubUnit != "installed" || status.BoxUnit != "installed" || status.HostUnit != "installed" || status.Linger != "yes" {
				t.Errorf("incomplete setup: %+v", status)
			}
			if c.problem == "" {
				if status.Resolver != "ok" || strings.Contains(out, "Warning:") {
					t.Errorf("resolver = %q, setup output: %s", status.Resolver, out)
				}
			} else if !strings.HasPrefix(status.Resolver, "boxes can't start on this host: ") ||
				!strings.Contains(status.Resolver, "/etc/resolv.conf") || !strings.Contains(status.Resolver, c.problem) ||
				!strings.Contains(out, "Warning: "+status.Resolver+"\n") {
				t.Errorf("want %q, resolver = %q, setup output: %s", c.problem, status.Resolver, out)
			}
		})
	}
}

func TestSetup(t *testing.T) {
	if resolverRoot(t) == "" {
		return
	}
	s := newSetupTest(t)
	// Replace a running executable. Writing it in place would fail with ETXTBSY.
	write(t, s.bin, setupRead(t, "/usr/bin/sleep"), 0700)
	old := exec.Command(s.bin, "60")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { old.Process.Kill(); old.Wait() }()
	for _, dir := range []string{s.home + "/.local/bin", s.units} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if out := s.run(t, "", false); strings.Contains(out, "Warning") {
		t.Fatal(out)
	}
	want, query := setupCalls()
	calls := s.home + "/calls"
	if got := string(setupRead(t, calls)); got != want {
		t.Fatalf("calls = %q", got)
	}
	hub := s.units + "/noclip.service"
	box := s.units + "/noclip-box@.service"
	host := s.units + "/noclip-host.service"
	if !bytes.Equal(setupRead(t, host), setupRead(t, testbin.Binary("NOCLIP_HOST_UNIT"))) {
		t.Fatal("wrong host unit")
	}
	for _, line := range []string{"ExecStart=%h/.local/bin/noclip host start", "KillMode=control-group", "Restart=no",
		"TimeoutStopSec=10", "MemoryMax=50%", "MemorySwapMax=25%", "TasksMax=65536"} {
		if !strings.Contains(string(setupRead(t, host)), "\n"+line+"\n") {
			t.Errorf("host unit misses %s", line)
		}
	}
	if !bytes.Equal(setupRead(t, s.bin), setupRead(t, s.exe)) ||
		!bytes.Equal(setupRead(t, box), setupRead(t, testbin.Binary("NOCLIP_BOX_UNIT"))) {
		t.Fatal("wrong binary or box template")
	}
	unit := string(setupRead(t, hub))
	for _, line := range []string{
		"ExecStart=%h/.local/bin/noclip serve", "WorkingDirectory=%h", "WantedBy=default.target",
		"Restart=on-failure", "RestartSec=5s", "StartLimitIntervalSec=60s", "StartLimitBurst=5",
	} {
		if !strings.Contains(unit, line+"\n") {
			t.Errorf("missing %s", line)
		}
	}
	t.Run("verify", func(t *testing.T) {
		verify := exec.Command("systemd-analyze", "--user", "verify", hub)
		if errors.Is(verify.Err, exec.ErrNotFound) {
			t.Skip("systemd-analyze is unavailable")
		}
		verify.Env = []string{"HOME=" + s.home, "XDG_CONFIG_HOME=" + s.config, "XDG_RUNTIME_DIR=" + t.TempDir(), "PATH=/usr/bin:/bin"}
		if out, err := verify.CombinedOutput(); err != nil {
			t.Fatalf("verify: %v %s", err, out)
		} else if len(out) > 0 {
			t.Logf("verify: %s", out)
		}
	})
	before := map[string]os.FileInfo{}
	for path, mode := range map[string]os.FileMode{s.bin: 0700, hub: 0600, box: 0600, host: 0600} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode() != mode {
			t.Fatalf("%s: %v %v", path, info, err)
		}
		before[path] = info
	}
	s.exe = s.bin
	s.run(t, "", false)
	for path, info := range before {
		now, err := os.Lstat(path)
		if err != nil || !os.SameFile(info, now) || info.ModTime() != now.ModTime() {
			t.Errorf("reinstalled %s", path)
		}
	}
	if got := string(setupRead(t, calls)); got != want+query {
		t.Errorf("repeat calls = %q", got)
	}
}

func TestSetupLinger(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []string{"refused", "ignored", "query"} {
		t.Run(fail, func(t *testing.T) {
			s := newSetupTest(t)
			out := s.run(t, fail, false)
			if !strings.Contains(out, "sudo loginctl enable-linger "+u.Username+"\n") ||
				fail == "ignored" && !strings.Contains(out, "linger is off") ||
				!strings.Contains(out, "logging out stops the hub and boxes") ||
				fail == "refused" && !strings.Contains(out, "access denied") {
				t.Fatalf("warning = %q", out)
			}
			if strings.Count(string(setupRead(t, s.home+"/calls")), "show-user") != 2 {
				t.Error("missing linger check")
			}
		})
	}
}

// The fake command signals its parent and stays alive until CommandContext
// kills it. No timing guess is needed to interrupt a particular step.
func TestSetupInterrupt(t *testing.T) {
	if resolverRoot(t) == "" {
		return
	}
	for i, step := range []string{"reload", "show-user", "enable-linger", "verify"} {
		t.Run(step, func(t *testing.T) {
			s := newSetupTest(t)
			out := s.run(t, "interrupt-"+step, true)
			if strings.Contains(out, "Warning:") || strings.Contains(out, "sudo loginctl") {
				t.Errorf("linger advice after interrupt: %s", out)
			}
			if calls := string(setupRead(t, s.home+"/calls")); strings.Count(calls, "\n") != i+1 {
				t.Errorf("calls = %q", calls)
			}
		})
	}
}

func TestSetupReloadRetry(t *testing.T) {
	s := newSetupTest(t)
	out := s.run(t, "reload", true)
	for _, message := range []string{"reload refused", "daemon-reload", "access denied", "sudo loginctl enable-linger "} {
		if !strings.Contains(out, message) {
			t.Fatalf("missing %q in %q", message, out)
		}
	}
	want, _ := setupCalls()
	if got := string(setupRead(t, s.home+"/calls")); got != want {
		t.Fatalf("failed reload calls = %q", got)
	}
	s.run(t, "", false)
	if calls := string(setupRead(t, s.home+"/calls")); strings.Count(calls, "daemon-reload") != 2 {
		t.Errorf("calls = %q", calls)
	}
	if got := names(t, s.units); !slices.Equal(got, []string{"noclip-box@.service", "noclip-host.service", "noclip.service"}) {
		t.Errorf("left %v", got)
	}
}

func TestSetupUpdates(t *testing.T) {
	s := newSetupTest(t)
	s.config = ""
	s.run(t, "", false)
	// A binary update alone needs no reload. Change a byte beyond the
	// first read buffer, keeping the file size and permissions.
	data := setupRead(t, s.bin)
	data[len(data)-1] ^= 1
	write(t, s.bin, data, 0700)
	if out := s.run(t, "", false); !strings.Contains(out, "systemctl --user restart noclip.service") {
		t.Errorf("missing upgrade instructions: %s", out)
	}
	if !bytes.Equal(setupRead(t, s.bin), setupRead(t, s.exe)) {
		t.Fatal("kept an outdated executable")
	}
	for i, name := range []string{"noclip-box@.service", "noclip-host.service", "noclip.service"} {
		path := s.home + "/.config/systemd/user/" + name
		want := setupRead(t, path)
		write(t, path, []byte("old"), 0600)
		s.run(t, "", false)
		if got := setupRead(t, path); !bytes.Equal(got, want) {
			t.Errorf("outdated %s", name)
		}
		if calls := string(setupRead(t, s.home+"/calls")); strings.Count(calls, "daemon-reload") != i+2 {
			t.Errorf("calls = %q", calls)
		}
	}
}

func TestSetupRefusesRoot(t *testing.T) {
	s := newSetupTest(t)
	if out := s.run(t, "root", true); !strings.Contains(out, "hub user") || !slices.Equal(names(t, s.home), []string{"tools"}) {
		t.Fatal(out)
	}
}

func TestSetupUnsafePaths(t *testing.T) {
	for _, path := range []string{".local", ".local/bin/noclip", "config/systemd", "config/systemd/user", "config/systemd/user/noclip.service", "config/systemd/user/noclip-box@.service", "config/systemd/user/noclip-host.service"} {
		t.Run(path, func(t *testing.T) {
			s := newSetupTest(t)
			s.config = s.home + "/config"
			target := t.TempDir()
			if strings.HasSuffix(path, "noclip") || strings.HasSuffix(path, ".service") {
				target = "absent"
			}
			if err := os.MkdirAll(filepath.Dir(s.home+"/"+path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, s.home+"/"+path); err != nil {
				t.Fatal(err)
			}
			s.run(t, "", true)
			if got, err := os.Readlink(s.home + "/" + path); err != nil || got != target {
				t.Errorf("link changed: %q %v", got, err)
			}
		})
	}
	s := newSetupTest(t)
	if err := os.Chmod(s.home, 0777); err != nil {
		t.Fatal(err)
	}
	s.run(t, "", true)
	if calls := string(setupRead(t, s.home+"/calls")); !strings.Contains(calls, "loginctl enable-linger") {
		t.Errorf("no linger attempt after folder error: %q", calls)
	}
	if _, err := setupDir("/"); err == nil {
		t.Fatal("accepted someone else's folder")
	}
}

func TestSetupPublishFailure(t *testing.T) {
	s := newSetupTest(t)
	bin, err := setupDir(s.home, ".local", "bin")
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(bin)
	units, err := setupDir(s.config, "systemd", "user")
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(units)
	t.Setenv("PATH", s.home+"/tools")
	t.Setenv("HOME", s.home)
	t.Setenv("XDG_CONFIG_HOME", s.config)
	// A separate open file description competes for the lock at rename.
	contender, err := os.Open(s.units)
	if err != nil {
		t.Fatal(err)
	}
	defer contender.Close()
	// Leave the box's and the host's up to date so only the hub unit needs a rename.
	write(t, s.units+"/noclip-box@.service", setupRead(t, testbin.Binary("NOCLIP_BOX_UNIT")), 0600)
	write(t, s.units+"/noclip-host.service", setupRead(t, testbin.Binary("NOCLIP_HOST_UNIT")), 0600)
	t.Cleanup(func() { beforeRename = func() error { return nil } })
	for _, path := range []string{s.bin, s.units + "/noclip.service"} {
		write(t, path, []byte("old"), 0600)
		beforeRename = func() error {
			if err := unix.Flock(int(contender.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != unix.EWOULDBLOCK {
				t.Fatalf("expected exclusive setup lock, contender got %v", err)
			}
			_, pending := os.Stat(s.units + "/.noclip-reload-pending")
			if path == s.bin || pending == nil {
				return unix.EIO
			}
			return nil
		}
		if err := installSetupFiles(t.Context(), bin, units, []byte("new")); !errors.Is(err, unix.EIO) {
			t.Fatalf("%s: %v", path, err)
		}
		if got := string(setupRead(t, path)); got != "old" {
			t.Errorf("%s: %q", path, got)
		}
		for _, dir := range []string{s.home + "/.local/bin", s.units} {
			for _, entry := range names(t, dir) {
				if strings.HasPrefix(entry, ".tmp-") {
					t.Errorf("partial %s", entry)
				}
			}
		}
	}
}

// Supply the installed unit's Environment lines to the real hub with no
// login shell. Only the test's herdr can tell ssh which target to expect.
func TestSetupUnitEnvironment(t *testing.T) {
	s := newSetupTest(t)
	s.run(t, "", false)
	run := t.TempDir()
	agent := run + "/owner/agent.sock"
	cmd := exec.Command(s.bin, "serve")
	cmd.Dir = s.home
	// The manager supplies the owner's agent before unit overrides apply.
	cmd.Env = []string{"HOME=" + s.home, "XDG_CONFIG_HOME=" + s.config, "XDG_RUNTIME_DIR=" + run, "SSH_AUTH_SOCK=" + agent}
	expand := strings.NewReplacer("%h", s.home, "%t", run)
	for line := range strings.Lines(string(setupRead(t, s.units+"/noclip.service"))) {
		if env, ok := strings.CutPrefix(strings.TrimSpace(line), "Environment="); ok {
			cmd.Env = append(cmd.Env, expand.Replace(env))
		}
	}
	// Never fall through to a host herdr or ssh in a broken unit.
	if !slices.Contains(cmd.Env, "PATH="+s.home+"/.local/bin:/usr/local/bin:/usr/bin:/bin") {
		t.Fatalf("unexpected service environment %q", cmd.Env)
	}
	write(t, s.config+"/noclip/noclip.toml", []byte("listen = \"127.0.0.1:0\"\ncoordinator = \"/nonexistent\"\n"), 0600)
	write(t, s.home+"/.local/bin/herdr", []byte(`#!/bin/sh
[ "$*" = "machine list --json" ] || exit 1
echo '[{"id":"vm","target":"test-vm"}]'
`), 0700)
	write(t, s.home+"/.local/bin/ssh", []byte(`#!/bin/sh
echo "$1 $SSH_AUTH_SOCK" > "$HOME/ssh-env"
exit 1
`), 0700)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Signal(unix.SIGTERM); cmd.Wait() }()
	testherdr.Wait(t, func() bool {
		data, _ := os.ReadFile(s.home + "/ssh-env")
		return bytes.HasSuffix(data, []byte("\n"))
	})
	if got := string(setupRead(t, s.home+"/ssh-env")); got != "test-vm "+agent+"\n" {
		t.Fatalf("ssh got %q", got)
	}
}

func TestSetupRootLinks(t *testing.T) {
	s := newSetupTest(t)
	link := t.TempDir() + "/linked"
	if err := os.Symlink(filepath.Dir(s.home), link); err != nil {
		t.Fatal(err)
	}
	s.home = link + "/" + filepath.Base(s.home)
	s.config = s.home + "/.config"
	config := t.TempDir()
	if err := os.Symlink(config, s.config); err != nil {
		t.Fatal(err)
	}
	s.run(t, "", false)
	if !bytes.Equal(setupRead(t, config+"/systemd/user/noclip.service"), hubUnit) {
		t.Fatal("wrong unit at configuration root")
	}
}

func TestSetupModeAndLinks(t *testing.T) {
	s := newSetupTest(t)
	s.run(t, "", false)
	unit := s.units + "/noclip.service"
	for _, path := range []string{s.bin, unit} {
		if err := os.Chmod(path, 0666); err != nil {
			t.Fatal(err)
		}
	}
	s.run(t, "", false)
	if readFileMode(t, s.bin) != 0700 || readFileMode(t, unit) != 0600 {
		t.Fatal("kept unsafe permissions on matching files")
	}
	if err := os.Link(unit, unit+".link"); err != nil {
		t.Fatal(err)
	}
	s.run(t, "", true)
}

func TestSetupFileMount(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	dir := t.TempDir()
	write(t, dir+"/unit", hubUnit, 0600)
	write(t, dir+"/other", hubUnit, 0600)
	bind(t, dir+"/other", dir+"/unit")
	fd, err := setupDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	file := setupFile{fd, "unit", hubUnit, 0600}
	if _, err := file.matches(); !errors.Is(err, unix.EXDEV) {
		t.Fatalf("bind mount: %v", err)
	}
}

func TestSetupUserAndFlags(t *testing.T) {
	if checkSetupUser(123, 456) == nil {
		t.Error("accepted mismatched real and effective UIDs")
	}
	s := newSetupTest(t)
	cmd := exec.Command(s.exe, "--state", "x", "setup")
	cmd.Env = []string{"HOME=" + s.home, "XDG_CONFIG_HOME=" + s.config, "PATH=" + s.home + "/tools"}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "usage: noclip setup") {
		t.Errorf("setup with flags: %v %s", err, out)
	}
	if got := names(t, s.home); !slices.Equal(got, []string{"tools"}) {
		t.Errorf("wrote %v", got)
	}
}

func TestSetupMarker(t *testing.T) {
	s := newSetupTest(t)
	s.run(t, "", false)
	marker := s.units + "/.noclip-reload-pending"
	for i, change := range []bool{false, true} {
		write(t, marker, []byte("pending"), 0600)
		if err := os.Chmod(marker, 0000); err != nil {
			t.Fatal(err)
		}
		if change {
			write(t, s.units+"/noclip.service", []byte("old"), 0600)
		}
		s.run(t, "", false)
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker after reload: %v", err)
		}
		if calls := string(setupRead(t, s.home+"/calls")); strings.Count(calls, "daemon-reload") != i+2 {
			t.Errorf("calls = %q", calls)
		}
	}
}
