package creds

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	firstPath  = ".claude/.credentials.json"
	secondPath = ".codex/auth.json"
	deepPath   = ".gemini/antigravity-cli/antigravity-oauth-token"
	secret     = "synthetic-only-5fc236"
)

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
	t.Setenv("HOME", host)
	return host, t.TempDir()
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
	missing, err := First(host, box)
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
	missing, err := First(host, box)
	must(t, err)
	if !slices.Equal(missing, []string{firstPath, deepPath}) {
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
				put(t, outFile, secret)
				must(t, os.MkdirAll(filepath.Dir(link), 0700))
				must(t, os.Symlink(target, link))
				check := guard(t, outFile, filepath.Dir(outFile))
				_, err := First(host, box)
				refused(t, err)
				if !errors.Is(err, unix.ELOOP) && !(side == "box" && part == deepPath && errors.Is(err, unix.EEXIST)) {
					t.Fatal("expected a link refusal")
				}
				check()
			})
		}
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
			_, err := First(host, box)
			refused(t, err)
		})
	}
}
