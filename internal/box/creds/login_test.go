package creds

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/harness"
	"golang.org/x/sys/unix"
)

func isolated(command ...string) *exec.Cmd {
	args := []string{"--die-with-parent", "--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--chdir", "/"}
	return exec.Command("/usr/bin/bwrap", append(args, command...)...)
}

// Run the real box server with the listener on fd 3. Give the box home the
// same absolute name inside its mount namespace as the host home outside it.
func launch(t *testing.T, host, box string, extra ...string) *client.Box {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "creds-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "box.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	must(t, err)
	l.SetUnlinkOnClose(false)
	defer l.Close()
	f, err := l.File()
	must(t, err)
	defer f.Close()
	bin := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_BOX_BIN"))
	args := []string{"--ro-bind", bin, "/noclip-box", "--bind", t.TempDir(), "/state",
		"--bind", box, host}
	// Extra binds come after the box-home bind so they overlay it.
	args = append(args, extra...)
	args = append(args, "/noclip-box", "--state", "/state")
	cmd := isolated(args...)
	cmd.Env = []string{"HOME=" + host, "PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{f}
	cmd.Stderr = os.Stderr
	must(t, cmd.Start())
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	b := client.New(path, "")
	t.Cleanup(func() { b.Close() })
	return b
}

// copyIn runs the login's command in the box, attached, with the login, and
// returns all it says.
func copyIn(t *testing.T, b *client.Box, l Login) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	said, err := b.Attach(ctx, client.Command{Args: l.Command()}, l.Data, 4096)
	must(t, err)
	if strings.Contains(string(said), secret) {
		t.Fatal("secret in what the command says")
	}
	return string(said)
}

func login(t *testing.T, host string, h Harness) Login {
	t.Helper()
	found, err := Logins(host, h)
	must(t, err)
	if len(found) != 1 {
		t.Fatal("logins found:", len(found))
	}
	return found[0]
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".noclip.") {
			t.Fatal("temporary file left behind")
		}
	}
}

func TestLogins(t *testing.T) {
	host, _ := homes(t)
	if found, err := Logins(host, harness.ClaudeCode); err != nil || len(found) != 0 {
		t.Fatal("a login where none is", err)
	}
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), strings.Repeat("x", maxLogin+1))
	if l := login(t, host, harness.ClaudeCode); l.Path != firstPath || string(l.Data) != secret {
		t.Fatal("another login than the host's")
	}
	_, err := Logins(host, harness.Codex)
	refused(t, err)
}

// A login that would replace a working one with nothing usable isn't read.
func TestLoginsNotWhole(t *testing.T) {
	for name, data := range map[string]string{"empty": "", "cut off": `{"claudeAiOauth":{"accessToken":"` + secret} {
		t.Run(name, func(t *testing.T) {
			host, _ := homes(t)
			put(t, filepath.Join(host, firstPath), data)
			found, err := Logins(host, harness.ClaudeCode)
			if err == nil || found != nil {
				t.Fatal("read as a login:", len(found))
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("secret in the error")
			}
		})
	}
}

func TestCommand(t *testing.T) {
	host, box := homes(t)
	link := filepath.Join(box, firstPath)
	must(t, os.Mkdir(filepath.Dir(link), 0700))
	target := filepath.Join(host, "target")
	put(t, target, "host only")
	must(t, os.Symlink(target, link))
	// Larger than any buffer on the way.
	large := strings.Repeat(secret+"\xff\n\x00", 100000)
	put(t, filepath.Join(host, firstPath), secret)
	check := guard(t, target)
	b := launch(t, host, box)
	l := login(t, host, harness.ClaudeCode)
	l.Data = []byte(large)
	// What earlier copies left goes; nothing else does.
	left := filepath.Join(box, ".claude/.noclip.aB3xYz")
	others := []string{filepath.Join(box, ".claude/.noclip.toolong1"), filepath.Join(box, ".claude/.noclip.a.b"), filepath.Join(box, ".claude/noclip.aB3xYz")}
	for _, path := range append(others, left) {
		put(t, path, "left")
	}
	if said := copyIn(t, b, l); said != Copied+"\n" {
		t.Fatalf("%q", said)
	}
	if _, err := os.Lstat(left); !os.IsNotExist(err) {
		t.Fatal("an earlier copy's file stays", err)
	}
	for _, path := range others {
		checkFile(t, path, "left")
		must(t, os.Remove(path))
	}
	check()
	// The rename replaces the link itself with a regular 0600 file.
	checkFile(t, link, large)
	checkFile(t, target, "host only")
	assertNoTemp(t, filepath.Dir(link))
}

func TestCommandLinkToDirectory(t *testing.T) {
	host, box := homes(t)
	linked := t.TempDir()
	put(t, filepath.Join(host, firstPath), secret)
	must(t, os.Mkdir(filepath.Join(box, ".claude"), 0700))
	must(t, os.Symlink(linked, filepath.Join(box, firstPath)))
	// Bound at the same path in the box, or the link would dangle there.
	b := launch(t, host, box, "--bind", linked, linked)
	l := login(t, host, harness.ClaudeCode)
	if said := copyIn(t, b, l); said != Copied+"\n" {
		t.Fatalf("%q", said)
	}
	checkFile(t, filepath.Join(box, firstPath), secret)
	entries, err := os.ReadDir(linked)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("temporary file moved into the linked directory")
	}
}

// Whatever stops it, the command says failed and the old login stays.
func TestCommandFailed(t *testing.T) {
	for _, kind := range []string{"directory", "fifo", "fifo folder", "rename"} {
		t.Run(kind, func(t *testing.T) {
			host, box := homes(t)
			put(t, filepath.Join(host, firstPath), secret)
			target := filepath.Join(box, firstPath)
			var extra []string
			old := filepath.Join(t.TempDir(), "old-login")
			switch kind {
			case "directory":
				must(t, os.MkdirAll(target, 0700))
			case "fifo":
				must(t, os.MkdirAll(filepath.Dir(target), 0700))
				must(t, unix.Mkfifo(target, 0600))
			case "fifo folder":
				must(t, unix.Mkfifo(filepath.Dir(target), 0600))
			case "rename":
				// Renaming onto a mount point fails with EBUSY.
				must(t, os.WriteFile(old, []byte("old-login"), 0600))
				put(t, target, "placeholder")
				extra = []string{"--bind", old, filepath.Join(host, firstPath)}
			}
			b := launch(t, host, box, extra...)
			l := login(t, host, harness.ClaudeCode)
			if said := copyIn(t, b, l); said != "failed\n" {
				t.Fatalf("%q", said)
			}
			switch kind {
			case "fifo", "fifo folder":
				if kind == "fifo folder" {
					target = filepath.Dir(target)
				}
				st, err := os.Lstat(target)
				must(t, err)
				if st.Mode()&os.ModeNamedPipe == 0 {
					t.Fatal("FIFO was replaced")
				}
			case "rename":
				checkFile(t, old, "old-login")
			}
			if kind != "fifo folder" {
				assertNoTemp(t, filepath.Join(box, ".claude"))
			}
		})
	}
}

// The hub hanging up with the login half sent leaves the old one.
func TestCommandCut(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(box, firstPath), "old-login")
	b := launch(t, host, box)
	l := login(t, host, harness.ClaudeCode)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	// The command waits for the rest.
	go func() {
		_, err := b.Attach(ctx, client.Command{Args: l.Command()}, l.Data[:3], 64)
		ended <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if found, _ := filepath.Glob(filepath.Join(box, ".claude/.noclip.*")); len(found) == 1 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("no temporary file")
		}
	}
	cancel()
	if err := <-ended; err == nil {
		t.Fatal("a cut copy ended well")
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if found, _ := filepath.Glob(filepath.Join(box, ".claude/.noclip.*")); len(found) == 0 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("temporary file left behind")
		}
	}
	checkFile(t, filepath.Join(box, firstPath), "old-login")
}

// head ends well on input that ends early, so the size is what protects the old
// login.
func TestCommandShort(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(box, firstPath), "old-login")
	args := login(t, host, harness.ClaudeCode).Command()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = []string{"HOME=" + box, "PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader(secret[1:])
	said, _ := cmd.Output()
	if string(said) != "failed\n" {
		t.Fatalf("%q", said)
	}
	checkFile(t, filepath.Join(box, firstPath), "old-login")
	assertNoTemp(t, filepath.Join(box, ".claude"))
}
