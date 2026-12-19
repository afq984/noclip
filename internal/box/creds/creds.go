// Package creds copies login files from the host into a box. Both operations
// report missing sources by home-relative path and stop on the first error.
package creds

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Harness identifies a coding agent whose login file may be copied.
type Harness string

const (
	HarnessClaudeCode  Harness = "claude"
	HarnessCodex       Harness = "codex"
	HarnessAntigravity Harness = "agy"
)

type login struct {
	harness Harness
	path    string
}

// getuid is a variable so tests can simulate a box home owned by
// someone else without needing a uid map that allows chown.
var getuid = unix.Getuid

var logins = []login{
	{HarnessClaudeCode, ".claude/.credentials.json"},
	{HarnessCodex, ".codex/auth.json"},
	{HarnessAntigravity, ".gemini/antigravity-cli/antigravity-oauth-token"},
}

// selectLogins returns the enabled harnesses in canonical order. An
// empty list selects nothing. An unknown or duplicate name is an error.
func selectLogins(enabled []Harness) ([]login, error) {
	if len(enabled) == 0 {
		return nil, nil
	}
	known := make(map[Harness]bool, len(logins))
	for _, l := range logins {
		known[l.harness] = true
	}
	seen := make(map[Harness]bool, len(enabled))
	for _, h := range enabled {
		if !known[h] {
			return nil, fmt.Errorf("unknown harness %q", string(h))
		}
		if seen[h] {
			return nil, fmt.Errorf("duplicate harness %q", string(h))
		}
		seen[h] = true
	}
	var out []login
	for _, l := range logins {
		if seen[l.harness] {
			out = append(out, l)
		}
	}
	return out, nil
}

func openPath(dir int, path string, flags uint64) (int, error) {
	return unix.Openat2(dir, path, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC | flags,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
}

// openRoot opens a home itself, following links up to and including the
// home folder. Components below the home are opened with openPath, which
// still refuses links.
func openRoot(path string) (int, error) {
	return unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC | unix.O_DIRECTORY,
		Resolve: 0,
	})
}

// First populates an existing, private home before the box ever starts.
// Discard the new home on failure. Once started, use Refresh exclusively.
func First(hostHome, boxHome string, enabled []Harness) ([]string, error) {
	selected, err := selectLogins(enabled)
	if err != nil {
		return nil, err
	}
	root, err := openRoot(boxHome)
	if err != nil {
		return nil, fmt.Errorf("open box home: %w", err)
	}
	defer unix.Close(root)
	var st unix.Stat_t
	if err := unix.Fstat(root, &st); err != nil {
		return nil, fmt.Errorf("stat box home: %w", err)
	}
	if st.Uid != uint32(getuid()) {
		return nil, errors.New("box home is not owned by the current user")
	}
	if st.Mode&07777 != 0700 {
		return nil, errors.New("box home must have mode 0700")
	}
	return copyLogins(hostHome, selected, func(path string, src *os.File) error {
		if src == nil {
			// A missing source must leave the new box signed out.
			fd, err := openPath(root, path, 0)
			if err == unix.ENOENT {
				return nil
			}
			if err != nil {
				return err
			}
			unix.Close(fd)
			return unix.EEXIST
		}
		return create(root, path, src)
	})
}

func create(dir int, path string, src *os.File) error {
	for name := range strings.SplitSeq(filepath.Dir(path), "/") {
		if err := unix.Mkdirat(dir, name, 0700); err != nil && err != unix.EEXIST {
			return err
		}
		next, err := openPath(dir, name, unix.O_DIRECTORY)
		if err != nil {
			return err
		}
		defer unix.Close(next)
		dir = next
		var st unix.Stat_t
		if err := unix.Fstat(dir, &st); err != nil {
			return err
		}
		if st.Mode&07777 != 0700 {
			return errors.New("expected private directory (0700)")
		}
	}
	const flags = unix.O_WRONLY | unix.O_CLOEXEC | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW
	fd, err := unix.Openat(dir, filepath.Base(path), flags, 0600)
	if err != nil {
		return err
	}
	dst := os.NewFile(uintptr(fd), path)
	if err = dst.Chmod(0600); err == nil {
		_, err = io.Copy(dst, src)
	}
	return errors.Join(err, dst.Close())
}

func copyLogins(home string, selected []login, put func(string, *os.File) error) (missing []string, err error) {
	root, err := openRoot(home)
	if err != nil {
		return nil, fmt.Errorf("open host home: %w", err)
	}
	defer unix.Close(root)
	for _, sel := range selected {
		path := sel.path
		src, err := source(root, path)
		if err == nil {
			if src == nil {
				missing = append(missing, path)
			} else {
				defer src.Close()
			}
			err = put(path, src)
		}
		if err != nil {
			return missing, fmt.Errorf("copy %s: %w", path, err)
		}
	}
	return missing, nil
}

func source(root int, path string) (*os.File, error) {
	fd, err := openPath(root, path, 0)
	if err == unix.ENOENT {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return nil, errors.New("expected a regular file with one link")
	}
	// O_PATH pins the inode without opening a device or FIFO for I/O.
	// Reopen that exact inode, even if the host path has since changed.
	return os.Open(fmt.Sprintf("/proc/self/fd/%d", fd))
}
