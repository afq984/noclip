// Package creds copies login files from the host into a box. Both operations
// stop on the first error.
package creds

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/box/harness"
	"golang.org/x/sys/unix"
)

// Harness identifies a coding agent whose login file may be copied.
type Harness string

// getuid is a variable so tests can simulate a box home owned by
// someone else without needing a uid map that allows chown.
var getuid = unix.Getuid
var syncLogin = unix.Fsync

// selectLogins returns the enabled harnesses in table order. An
// empty list selects nothing. An unknown or duplicate name is an error.
func selectLogins(enabled []Harness) ([]harness.Entry, error) {
	if len(enabled) == 0 {
		return nil, nil
	}
	seen := make(map[Harness]bool, len(enabled))
	for _, h := range enabled {
		if _, ok := harness.Lookup(string(h)); !ok {
			return nil, fmt.Errorf("unknown harness %q", string(h))
		}
		if seen[h] {
			return nil, fmt.Errorf("duplicate harness %q", string(h))
		}
		seen[h] = true
	}
	var out []harness.Entry
	for _, h := range harness.Table {
		if seen[Harness(h.Name)] {
			out = append(out, h)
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

// First populates an existing, private home before the box ever starts, and
// returns the harnesses that the host has no login of.
// Discard the new home on failure. Once it has started, only Command writes its
// logins, from inside the box.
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

func create(dir int, path string, src *os.File) (result error) {
	for name := range strings.SplitSeq(filepath.Dir(path), "/") {
		if err := unix.Mkdirat(dir, name, 0700); err != nil && err != unix.EEXIST {
			return err
		}
		next, err := unix.Openat2(dir, name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY,
			Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
		if err != nil {
			return err
		}
		defer unix.Close(next)
		defer func() { result = errors.Join(result, syncLogin(next)) }()
		dir = next
		var st unix.Stat_t
		if err := unix.Fstat(dir, &st); err != nil {
			return err
		}
		if st.Mode&07777 != 0700 || st.Uid != uint32(getuid()) {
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
	return errors.Join(err, syncLogin(fd), dst.Close())
}

// Check reports the login file that First couldn't copy, before there is a box
// to copy it to. A missing one is fine.
func Check(hostHome string, enabled []Harness) error {
	selected, err := selectLogins(enabled)
	if err == nil {
		_, err = copyLogins(hostHome, selected, func(string, *os.File) error { return nil })
	}
	return err
}

// copyLogins has put copy each login file of the selected harnesses, with a nil
// file for one that isn't to be in the copy.
func copyLogins(home string, selected []harness.Entry, put func(string, *os.File) error) (missing []string, err error) {
	root, err := openRoot(home)
	if err != nil {
		return nil, fmt.Errorf("open host home: %w", err)
	}
	defer unix.Close(root)
	for _, h := range selected {
		there := make([]*os.File, len(h.LoginFiles))
		login := false
		for i, path := range h.LoginFiles {
			if there[i], err = source(root, path); err != nil {
				return missing, &os.PathError{Op: "copy", Path: path, Err: err}
			}
			if there[i] != nil {
				defer there[i].Close()
				login = login || path != h.LoginMark
			}
		}
		if !login {
			missing = append(missing, h.Name)
			clear(there)
		}
		for i, path := range h.LoginFiles {
			if err := put(path, there[i]); err != nil {
				return missing, &os.PathError{Op: "copy", Path: path, Err: err}
			}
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
