package creds

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/harness"
	"golang.org/x/sys/unix"
)

const (
	firstPath  = ".claude/.credentials.json"
	secondPath = ".codex/auth.json"
	deepPath   = ".gemini/antigravity-cli/antigravity-oauth-token"
	secret     = `"synthetic-only-5fc236"` // whole JSON, as a .json login must be
)

var allHarnesses = func() []Harness {
	var names []Harness
	for _, h := range harness.Table {
		names = append(names, Harness(h.Name))
	}
	return names
}()

func TestHarnessTable(t *testing.T) {
	original := harness.Table
	t.Cleanup(func() { harness.Table = original })
	harness.Table = append(original, harness.Entry{
		Name: "trial", Command: ".local/bin/trial", LoginFiles: []string{".trial/a", ".trial/b"},
	})
	host, box := homes(t)
	enabled := []Harness{"trial", harness.Codex}
	want := []string{harness.Codex, "trial"}
	missing, err := First(host, box, enabled)
	must(t, err)
	if !slices.Equal(missing, want) {
		t.Errorf("First missing %v, want %v", missing, want)
	}
	for _, name := range enabled {
		if l, err := Read(host, name); err != nil || len(l.Files) != 0 {
			t.Errorf("the login of %s: %d files, %v", name, len(l.Files), err)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		if strings.Contains(err.Error(), secret) {
			t.Fatal("secret in error")
		}
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("copy succeeded unexpectedly")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("secret in error")
	}
}

func homes(t *testing.T) (string, string) {
	t.Helper()
	host := t.TempDir()
	must(t, os.Chmod(host, 0700))
	box := t.TempDir()
	must(t, os.Chmod(box, 0700))
	t.Setenv("HOME", host)
	return host, box
}

func put(t *testing.T, path, data string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(data), 0600))
}

func checkFile(t *testing.T, path, want string) {
	t.Helper()
	st, err := os.Lstat(path)
	must(t, err)
	if st.Mode() != 0600 {
		t.Fatalf("unexpected file mode %v", st.Mode())
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if string(data) != want {
		t.Fatal("wrong file contents")
	}
}

// Check opens, including reads that leave the target unchanged. Watch the
// actual files, so a second name or an absolute symlink cannot hide an open.
func guard(t *testing.T, paths ...string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	must(t, err)
	t.Cleanup(func() { unix.Close(fd) })
	for _, path := range paths {
		_, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN)
		must(t, err)
	}
	return func() {
		t.Helper()
		var buf [4096]byte
		if _, err := unix.Read(fd, buf[:]); err != unix.EAGAIN {
			t.Fatal("unexpected access to a guarded path")
		}
	}
}

func TestFirst(t *testing.T) {
	host, box := homes(t)
	files := map[string]string{
		firstPath:  secret + "\n",
		secondPath: "\x00" + secret + "\xff",
		deepPath:   secret,
	}
	for path, value := range files {
		put(t, filepath.Join(host, path), value)
	}
	var extras []string
	for _, name := range []string{".claude.json", ".claude/settings.json", ".codex/config.toml", ".gemini/config/hooks.json", ".ssh/id_ed25519", ".git-credentials"} {
		path := filepath.Join(host, name)
		put(t, path, secret)
		extras = append(extras, path)
	}
	check := guard(t, extras...)
	missing, err := First(host, box, allHarnesses)
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing files")
	}
	var got []string
	must(t, filepath.WalkDir(box, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == box {
			return err
		}
		rel, err := filepath.Rel(box, path)
		must(t, err)
		got = append(got, rel)
		if d.IsDir() {
			st, err := d.Info()
			must(t, err)
			if st.Mode() != fs.ModeDir|0700 {
				t.Fatalf("unexpected directory mode %v", st.Mode())
			}
		} else {
			checkFile(t, path, files[rel])
		}
		return nil
	}))
	if !slices.Equal(got, []string{".claude", firstPath, ".codex", secondPath, ".gemini", ".gemini/antigravity-cli", deepPath}) {
		t.Fatal("unexpected box tree")
	}
}

func TestMissing(t *testing.T) {
	host, box := homes(t)
	must(t, os.Mkdir(filepath.Join(host, ".claude"), 0700))
	put(t, filepath.Join(host, secondPath), secret)
	missing, err := First(host, box, allHarnesses)
	must(t, err)
	if !slices.Equal(missing, []string{harness.ClaudeCode, harness.Antigravity}) {
		t.Fatal("wrong missing logins")
	}
	checkFile(t, filepath.Join(box, secondPath), secret)
	entries, err := os.ReadDir(box)
	must(t, err)
	if len(entries) != 1 {
		t.Fatal("created folders for missing sources")
	}
}

func TestSymlinks(t *testing.T) {
	for _, side := range []string{"host", "box"} {
		for _, part := range []string{"parent", "home", ".gemini", ".gemini/antigravity-cli", deepPath} {
			t.Run(side+"/"+part, func(t *testing.T) {
				host, box := homes(t)
				home := &host
				if side == "box" {
					home = &box
					put(t, filepath.Join(host, deepPath), secret)
				}
				outside := t.TempDir()
				must(t, os.Chmod(outside, 0700))
				link, target := filepath.Join(*home, part), filepath.Join(outside, part)
				switch part {
				case "parent":
					*home = filepath.Join(link, "home")
					target = outside
					outside = filepath.Join(outside, "home")
				case "home":
					*home = link
					target = outside
				}
				outFile := filepath.Join(outside, deepPath)
				// A link above the home, or the home itself, is followed.
				// For a box home reached through a link, do not plant the
				// destination first: First must create it.
				if side == "host" || (part != "parent" && part != "home") {
					put(t, outFile, secret)
				}
				must(t, os.MkdirAll(filepath.Dir(link), 0700))
				must(t, os.Symlink(target, link))
				if part == "parent" {
					// The destination home itself, which put above
					// created for the other cases.
					must(t, os.MkdirAll(outside, 0700))
				}
				if part == "parent" || part == "home" {
					missing, err := First(host, box, allHarnesses)
					must(t, err)
					if !slices.Equal(missing, []string{harness.ClaudeCode, harness.Codex}) {
						t.Fatal("wrong missing logins through linked home")
					}
					if side == "host" {
						checkFile(t, filepath.Join(box, deepPath), secret)
					} else {
						checkFile(t, outFile, secret)
					}
					return
				}
				check := guard(t, outFile, filepath.Dir(outFile))
				_, err := First(host, box, allHarnesses)
				refused(t, err)
				if !errors.Is(err, unix.ELOOP) && !(side == "box" && part == deepPath && errors.Is(err, unix.EEXIST)) {
					t.Fatal("expected a link refusal")
				}
				check()
			})
		}
	}
}

func TestLinkedParent(t *testing.T) {
	realParent := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(realParent, "host"), 0700))
	must(t, os.MkdirAll(filepath.Join(realParent, "box"), 0700))
	linkParent := filepath.Join(t.TempDir(), "parent")
	must(t, os.Symlink(realParent, linkParent))
	host := filepath.Join(linkParent, "host")
	box := filepath.Join(linkParent, "box")
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	put(t, filepath.Join(host, deepPath), secret)
	missing, err := First(host, box, allHarnesses)
	must(t, err)
	if len(missing) != 0 {
		t.Fatal("reported missing files through linked parent")
	}
	checkFile(t, filepath.Join(box, firstPath), secret)
	checkFile(t, filepath.Join(box, secondPath), secret)
	checkFile(t, filepath.Join(box, deepPath), secret)
}

func TestFirstBoxHomeChecks(t *testing.T) {
	t.Run("mode", func(t *testing.T) {
		host, box := homes(t)
		put(t, filepath.Join(host, firstPath), secret)
		must(t, os.Chmod(box, 0755))
		_, err := First(host, box, allHarnesses)
		refused(t, err)
		entries, err := os.ReadDir(box)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("copied into a box home with a wide mode")
		}
	})
	t.Run("owner", func(t *testing.T) {
		host, box := homes(t)
		put(t, filepath.Join(host, firstPath), secret)
		// Pretend the box home belongs to a different uid. The
		// environment's uid map (0 0 1) allows no chown to another
		// uid, so stub getuid instead of skipping.
		old := getuid
		getuid = func() int { return os.Getuid() + 1 }
		t.Cleanup(func() { getuid = old })
		_, err := First(host, box, allHarnesses)
		refused(t, err)
		entries, err := os.ReadDir(box)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal("copied into a box home owned by another user")
		}
	})
}

func TestFirstEnabledHarnesses(t *testing.T) {
	host, box := homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	put(t, filepath.Join(host, deepPath), secret)
	check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, deepPath))
	missing, err := First(host, box, []Harness{harness.Codex})
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing logins for disabled harnesses")
	}
	checkFile(t, filepath.Join(box, secondPath), secret)
	entries, err := os.ReadDir(box)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != ".codex" {
		t.Fatal("copied a disabled harness")
	}

	host, box = homes(t)
	put(t, filepath.Join(host, firstPath), secret)
	put(t, filepath.Join(host, secondPath), secret)
	put(t, filepath.Join(host, deepPath), secret)
	check = guard(t, filepath.Join(host, firstPath), filepath.Join(host, secondPath), filepath.Join(host, deepPath))
	missing, err = First(host, box, nil)
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing logins with no harnesses enabled")
	}
	entries, err = os.ReadDir(box)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("copied with no harnesses enabled")
	}
}

func TestFirstLiteralHarnesses(t *testing.T) {
	cases := []struct{ name, path string }{
		{"claude", firstPath},
		{"codex", secondPath},
		{"agy", deepPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, box := homes(t)
			for _, path := range []string{firstPath, secondPath, deepPath} {
				put(t, filepath.Join(host, path), secret)
			}
			var guarded []string
			for _, path := range []string{firstPath, secondPath, deepPath} {
				if path != tc.path {
					guarded = append(guarded, filepath.Join(host, path))
				}
			}
			check := guard(t, guarded...)
			missing, err := First(host, box, []Harness{Harness(tc.name)})
			must(t, err)
			check()
			if len(missing) != 0 {
				t.Fatal("reported missing logins for disabled harnesses")
			}
			checkFile(t, filepath.Join(box, tc.path), secret)
			entries, err := os.ReadDir(box)
			must(t, err)
			if len(entries) != 1 || entries[0].Name() != strings.Split(tc.path, "/")[0] {
				t.Fatal("copied a disabled harness")
			}
		})
	}
}

func TestFirstInvalidSelection(t *testing.T) {
	cases := []struct {
		name    string
		enabled []Harness
		bad     string
	}{
		{"unknown old name", []Harness{harness.ClaudeCode, Harness("antigravity")}, "antigravity"},
		{"unknown", []Harness{harness.Codex, Harness("nope")}, "nope"},
		{"duplicate", []Harness{Harness("claude"), Harness("codex"), Harness("claude")}, "claude"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, box := homes(t)
			for _, path := range []string{firstPath, secondPath, deepPath} {
				put(t, filepath.Join(host, path), secret)
			}
			check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, secondPath), filepath.Join(host, deepPath))
			_, err := First(host, box, tc.enabled)
			if err == nil {
				t.Fatal("invalid selection succeeded")
			}
			if !strings.Contains(err.Error(), tc.bad) {
				t.Fatalf("error %q does not name %q", err, tc.bad)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("secret in error")
			}
			check()
			entries, err := os.ReadDir(box)
			must(t, err)
			if len(entries) != 0 {
				t.Fatal("copied with invalid selection")
			}
		})
	}
}

func TestFirstEmptySelection(t *testing.T) {
	host, box := homes(t)
	for _, path := range []string{firstPath, secondPath, deepPath} {
		put(t, filepath.Join(host, path), secret)
	}
	check := guard(t, filepath.Join(host, firstPath), filepath.Join(host, secondPath), filepath.Join(host, deepPath))
	missing, err := First(host, box, []Harness{})
	must(t, err)
	check()
	if len(missing) != 0 {
		t.Fatal("reported missing logins with no harnesses enabled")
	}
	entries, err := os.ReadDir(box)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("copied with no harnesses enabled")
	}
}

func TestFirstDisabledDanglingSymlink(t *testing.T) {
	paths := map[Harness]string{
		harness.ClaudeCode:  firstPath,
		harness.Codex:       secondPath,
		harness.Antigravity: deepPath,
	}
	for _, disabled := range allHarnesses {
		t.Run(string(disabled), func(t *testing.T) {
			host, box := homes(t)
			var enabled []Harness
			for _, h := range allHarnesses {
				if h != disabled {
					enabled = append(enabled, h)
					put(t, filepath.Join(host, paths[h]), secret)
				}
			}
			disabledPath := filepath.Join(host, paths[disabled])
			must(t, os.MkdirAll(filepath.Dir(disabledPath), 0700))
			must(t, os.Symlink(filepath.Join(t.TempDir(), "nowhere"), disabledPath))
			missing, err := First(host, box, enabled)
			must(t, err)
			if len(missing) != 0 {
				t.Fatal("reported missing logins for enabled harnesses")
			}
			for _, h := range enabled {
				checkFile(t, filepath.Join(box, paths[h]), secret)
			}
			entries, err := os.ReadDir(box)
			must(t, err)
			if len(entries) != len(enabled) {
				t.Fatal("copied a disabled harness")
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	for _, kind := range []string{"fifo", "directory", "hardlink", "existing", "existing without source", "public folder", "destination fifo"} {
		t.Run(kind, func(t *testing.T) {
			host, box := homes(t)
			src, dst := filepath.Join(host, firstPath), filepath.Join(box, firstPath)
			must(t, os.Mkdir(filepath.Dir(src), 0700))
			must(t, os.Mkdir(filepath.Dir(dst), 0700))
			switch kind {
			case "fifo":
				must(t, unix.Mkfifo(src, 0600))
			case "directory":
				must(t, os.Mkdir(src, 0700))
			case "hardlink":
				outside := filepath.Join(t.TempDir(), "other")
				put(t, outside, secret)
				must(t, os.Link(outside, src))
				defer guard(t, outside)()
			case "existing", "existing without source":
				if kind == "existing" {
					put(t, src, secret)
				}
				put(t, dst, "unchanged")
				defer guard(t, dst)()
			case "public folder":
				put(t, src, secret)
				must(t, os.Chmod(filepath.Dir(dst), 0755))
			case "destination fifo":
				put(t, src, secret)
				must(t, unix.Mkfifo(dst, 0600))
			}
			_, err := First(host, box, allHarnesses)
			refused(t, err)
		})
	}
}

// Replace a login after opening the source and before writing any bytes.
func TestFirstChangingSource(t *testing.T) {
	host, box := homes(t)
	path := filepath.Join(host, firstPath)
	put(t, path, secret)
	root, err := openRoot(box)
	must(t, err)
	defer unix.Close(root)
	_, err = copyLogins(host, []harness.Entry{harness.Table[0]}, func(name string, src *os.File) error {
		must(t, os.Rename(path, path+".old"))
		put(t, path, "new")
		unread := guard(t, path)
		err := create(root, name, src)
		unread()
		return err
	})
	must(t, err)
	checkFile(t, filepath.Join(box, firstPath), secret)
	checkFile(t, path, "new")
}

func TestFirstDelayedFailure(t *testing.T) {
	for _, at := range []string{deepPath, filepath.Dir(deepPath), ".gemini"} {
		t.Run(at, func(t *testing.T) {
			host, box := homes(t)
			put(t, filepath.Join(host, deepPath), secret)
			syncLogin = func(fd int) error {
				var st unix.Stat_t
				must(t, unix.Fstat(fd, &st))
				var target unix.Stat_t
				must(t, unix.Stat(filepath.Join(box, at), &target))
				if st.Ino == target.Ino && st.Dev == target.Dev {
					return unix.ENOSPC
				}
				return unix.Fsync(fd)
			}
			defer func() { syncLogin = unix.Fsync }()
			_, err := First(host, box, []Harness{"agy"})
			if !errors.Is(err, unix.ENOSPC) {
				t.Fatal(err)
			}
			checkFile(t, filepath.Join(box, deepPath), secret)
			syncLogin = unix.Fsync
			_, err = First(host, box, []Harness{"agy"})
			refused(t, err)
		})
	}
}
