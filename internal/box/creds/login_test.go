package creds

import (
	"bytes"
	"context"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

// A lent login can't be renewed, where that would end the one it was copied from. All else is as it was.
func TestLend(t *testing.T) {
	for h, x := range map[Harness][2]string{
		"claude": {`{"a":{"accessToken":"one","refreshToken":"two","expiresAt":1893456000000123456},"b":[{"refreshToken":"three"}]}`,
			`{"a":{"accessToken":"one","expiresAt":1893456000000123456,"refreshToken":""},"b":[{"refreshToken":""}]}`},
		"codex": {`{"tokens":{"refresh_token":"two","id_token":"one"},"refreshToken":"x"}`,
			`{"refreshToken":"x","tokens":{"id_token":"one","refresh_token":""}}`},
		"agy": {`{"refresh_token":"two"} `, `{"refresh_token":"two"} `},
	} {
		host, home := t.TempDir(), t.TempDir()
		entry, _ := harness.Lookup(string(h))
		path := entry.LoginFiles[0]
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(host, path)), 0700))
		must(t, os.WriteFile(filepath.Join(host, path), []byte(x[0]), 0600))
		l, err := Read(host, h)
		must(t, err)
		must(t, l.Lend(home, h))
		got, err := os.ReadFile(filepath.Join(home, path))
		must(t, err)
		if string(got) != x[1] {
			t.Errorf("%s: %s, want %s", h, got, x[1])
		}
		if i, err := os.Stat(filepath.Join(home, path)); err != nil || i.Mode() != 0600 {
			t.Error(h, i.Mode(), err)
		}
		if again, err := Read(host, h); err != nil || string(again.Data()) != x[0] {
			t.Errorf("%s: the host has %s (%v)", h, again.Data(), err)
		}
	}
}

// copyIn runs the login's command in the box, attached, with the login, and
// returns all it says.
func copyIn(t *testing.T, b *client.Box, l Login) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	said, err := b.Attach(ctx, client.Command{Args: l.Command()}, l.Data(), 4096)
	must(t, err)
	if strings.Contains(string(said), secret) {
		t.Fatal("secret in what the command says")
	}
	return string(said)
}

func login(t *testing.T, host string, h Harness) Login {
	t.Helper()
	l, err := Read(host, h)
	must(t, err)
	if len(l.Files) == 0 {
		t.Fatal("no login")
	}
	return l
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
	if l, err := Read(host, harness.ClaudeCode); err != nil || len(l.Files) != 0 {
		t.Fatal("a login where none is", err)
	}
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), strings.Repeat("x", maxLogin+1))
	if l := login(t, host, harness.ClaudeCode); l.Files[0].Path != firstPath || string(l.Data()) != secret {
		t.Fatal("another login than the host's")
	}
	_, err := Read(host, harness.Codex)
	refused(t, err)
	// Each of two fits, and both together don't.
	put(t, filepath.Join(host, pairPath), strings.Repeat("x", maxLogin))
	login(t, host, harness.Antigravity)
	put(t, filepath.Join(host, deepPath), "x")
	_, err = Read(host, harness.Antigravity)
	refused(t, err)
}

// A login that would replace a working one with nothing usable isn't read.
func TestLoginsNotWhole(t *testing.T) {
	for name, data := range map[string]string{"empty": "", "cut off": `{"claudeAiOauth":{"accessToken":"` + secret} {
		t.Run(name, func(t *testing.T) {
			host, _ := homes(t)
			put(t, filepath.Join(host, firstPath), data)
			l, err := Read(host, harness.ClaudeCode)
			if err == nil || len(l.Files) != 0 {
				t.Fatal("read as a login:", len(l.Files))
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
	l.Files[0].Data = []byte(large)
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
		_, err := b.Attach(ctx, client.Command{Args: l.Command()}, l.Data()[:3], 64)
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
	if said := run(box, login(t, host, harness.ClaudeCode), []byte(secret[1:])); said != "failed" {
		t.Fatalf("%q", said)
	}
	checkFile(t, filepath.Join(box, firstPath), "old-login")
	assertNoTemp(t, filepath.Join(box, ".claude"))
}

// Antigravity's login is a pair of files, one of them empty, or an older single file.
const pairPath, markPath = deepPath + "-unified", deepPath + "-unified-session"

// folder returns the files of a login's folder, by name.
func folder(t *testing.T, home string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(home, filepath.Dir(deepPath)))
	must(t, err)
	got := make(map[string]string)
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(home, filepath.Dir(deepPath), e.Name()))
		must(t, err)
		got[e.Name()] = string(data)
	}
	return got
}

// The box ends up with exactly the files the host has, whichever it had.
func TestLoginSet(t *testing.T) {
	sets := map[string]map[string]string{
		"older":    {deepPath: "older-login"},
		"pair":     {pairPath: "new-login", markPath: ""},
		"all":      {deepPath: "older-login", pairPath: "new-login", markPath: ""},
		"one half": {pairPath: "new-login"},
	}
	fill := func(home, set string) {
		must(t, os.MkdirAll(filepath.Join(home, filepath.Dir(deepPath)), 0700))
		for path, data := range sets[set] {
			put(t, filepath.Join(home, path), data)
		}
	}
	for set := range sets {
		want := make(map[string]string)
		for path, data := range sets[set] {
			want[filepath.Base(path)] = data
		}
		t.Run(set+" first", func(t *testing.T) {
			host, box := homes(t)
			fill(host, set)
			missing, err := First(host, box, []Harness{harness.Antigravity})
			must(t, err)
			if got := folder(t, box); len(missing) != 0 || !maps.Equal(got, want) {
				t.Fatalf("missing %v, %d files", missing, len(got))
			}
		})
		for before := range sets {
			t.Run(set+" after "+before, func(t *testing.T) {
				host, box := homes(t)
				fill(host, set)
				fill(box, before)
				put(t, filepath.Join(box, filepath.Dir(deepPath), "settings.json"), "{}")
				want := maps.Clone(want)
				want["settings.json"] = "{}"
				l := login(t, host, harness.Antigravity)
				said := run(box, l, l.Data())
				if got := folder(t, box); said != Copied || !maps.Equal(got, want) {
					t.Fatalf("%q, %d files", said, len(got))
				}
			})
		}
	}
}

// The empty file says nothing by itself: there is no login to copy.
func TestLoginMarkAlone(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, markPath), "")
	missing, err := First(host, box, []Harness{harness.Antigravity})
	must(t, err)
	if entries, err := os.ReadDir(box); err != nil || len(entries) != 0 || !slices.Equal(missing, []string{harness.Antigravity}) {
		t.Fatal("copied without a login", missing, err)
	}
	if l, err := Read(host, harness.Antigravity); err != nil || len(l.Files) != 0 {
		t.Fatal("a login where none is", err)
	}
	// Only that file can be empty.
	put(t, filepath.Join(host, pairPath), "")
	_, err = Read(host, harness.Antigravity)
	refused(t, err)
}

// A copy that fails at any of the files leaves the old login as it was.
func TestLoginSetFails(t *testing.T) {
	for _, tc := range []string{"short", "a folder in the way", "a folder in place of one that goes"} {
		t.Run(tc, func(t *testing.T) {
			host, box := homes(t)
			put(t, filepath.Join(host, pairPath), "new-login")
			put(t, filepath.Join(host, deepPath), secret)
			put(t, filepath.Join(box, pairPath), "old-login")
			put(t, filepath.Join(box, markPath), "")
			switch tc {
			case "a folder in the way":
				must(t, os.Mkdir(filepath.Join(box, deepPath), 0700))
			case "a folder in place of one that goes":
				must(t, os.Remove(filepath.Join(host, deepPath)))
				must(t, os.Mkdir(filepath.Join(box, deepPath), 0700))
			}
			l := login(t, host, harness.Antigravity)
			data := l.Data()
			if tc == "short" {
				data = data[1:]
			}
			if said := run(box, l, data); said != "failed" {
				t.Fatalf("%q", said)
			}
			checkFile(t, filepath.Join(box, pairPath), "old-login")
			checkFile(t, filepath.Join(box, markPath), "")
			assertNoTemp(t, filepath.Join(box, filepath.Dir(deepPath)))
		})
	}
}

// A box killed at any step of a copy has the old login whole, or the new one.
func TestLoginSetKilled(t *testing.T) {
	// taken is the login that Antigravity 1.6.4 goes by, or "" for none (measured).
	taken := func(files map[string]string) string {
		if _, ok := files[filepath.Base(markPath)]; ok {
			return files[filepath.Base(pairPath)]
		}
		return files[filepath.Base(deepPath)]
	}
	older, pair := map[string]string{deepPath: "older-login"}, map[string]string{pairPath: "pair-login", markPath: ""}
	for name, tc := range map[string]struct{ had, has map[string]string }{"older to pair": {older, pair}, "pair to older": {pair, older}} {
		for step := 1; ; step++ {
			host, box := homes(t)
			for path, data := range tc.has {
				put(t, filepath.Join(host, path), data)
			}
			for path, data := range tc.had {
				put(t, filepath.Join(box, path), data)
			}
			// The shell dies after so many of its steps on the login files.
			tools := t.TempDir()
			for _, tool := range []string{"mv", "rm"} {
				must(t, os.WriteFile(filepath.Join(tools, tool), []byte(`#!/bin/sh
/usr/bin/`+tool+` "$@"
case "$*" in *oauth-token*) echo >>`+tools+`/done; [ "$(wc -l <`+tools+`/done)" -lt `+strconv.Itoa(step)+` ] || kill -9 $PPID;; esac
`), 0700))
			}
			l := login(t, host, harness.Antigravity)
			said := runWith(tools+":/usr/bin:/bin", box, l, l.Data())
			if got := taken(folder(t, box)); got != "older-login" && got != "pair-login" {
				t.Errorf("%s, killed after step %d: no login", name, step)
			}
			if said == Copied {
				if step < 4 {
					t.Errorf("%s: done in %d steps", name, step)
				}
				break
			}
		}
	}
}

// run runs the login's command in the box's home, and returns what it says.
func run(box string, l Login, data []byte) string {
	return runWith("/usr/bin:/bin", box, l, data)
}

func runWith(path, box string, l Login, data []byte) string {
	args := l.Command()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = []string{"HOME=" + box, "PATH=" + path}
	cmd.Stdin = bytes.NewReader(data)
	said, _ := cmd.Output()
	return strings.TrimSpace(string(said))
}
