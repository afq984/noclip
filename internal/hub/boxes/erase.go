package boxes

import (
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

var disposable = regexp.MustCompile(`^b-[a-z2-7]{26}$`)

const (
	settingsFile = iota
	savedOutput
	journalDir
	runtimeDir
	dataDir
)

// The order matters. Nothing below settingsFile may go until the unit is dead.
func (b box) targets() []string {
	return []string{b.ConfigHome + "/noclip/boxes/" + b.ID + ".json", b.StateDir + "/lost-output/" + b.ID + "-*",
		b.StateDir + "/boxes/" + b.ID, b.RuntimeDir + "/noclip/boxes/" + b.ID, b.DataHome + "/noclip/boxes/" + b.ID}
}

const confined = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV

func pin(parent int, name string) (int, error) {
	resolve := uint64(confined)
	if parent == unix.AT_FDCWD {
		// Follow ordinary links only while pinning the hub's configured root.
		resolve = unix.RESOLVE_NO_MAGICLINKS
	}
	return unix.Openat2(parent, name, &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_PATH | unix.O_CLOEXEC, Resolve: resolve})
}

func eraseParentError(step int, err error) error {
	if errors.Is(err, unix.ENOENT) {
		// A missing ancestor can mean the disk with the home and logins
		// is offline. Check for a missing box only after opening noclip/boxes.
		if step == dataDir {
			return errors.New("The data folder isn't there. Check that it's available and try again.")
		}
		return nil
	}
	return err
}

func (r records) erase(ctx context.Context, b box, step int) error {
	if !disposable.MatchString(b.ID) || b.Phase != "deleting" {
		return errStale
	}
	root := []string{b.ConfigHome, b.StateDir, b.StateDir, b.RuntimeDir, b.DataHome}[step]
	if !validPath(root) || !validPath(b.DataHome) {
		return errStale
	}
	fd, err := pin(unix.AT_FDCWD, root)
	if err != nil {
		return eraseParentError(step, err)
	}
	defer unix.Close(fd)
	if step != savedOutput && step != journalDir {
		dir, err := pin(fd, "noclip")
		if err != nil {
			return eraseParentError(step, err)
		}
		defer unix.Close(dir)
		var st unix.Stat_t
		if err = unix.Fstat(dir, &st); err != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
			return errors.New("unsafe noclip folder")
		}
		fd = dir
	}
	if step == journalDir || step == runtimeDir {
		// Even through a root alias, never walk a home as a disposable
		// journal or runtime tree. Only dataDir verifies the home first.
		var here, data unix.Stat_t
		if err := unix.Fstat(fd, &here); err != nil {
			return err
		}
		if err := unix.Lstat(b.DataHome+"/noclip", &data); err != nil && err != unix.ENOENT {
			return err
		}
		if here.Dev == data.Dev && here.Ino == data.Ino {
			return errStale
		}
	}
	parent := "boxes"
	if step == savedOutput {
		parent = "lost-output"
	}
	dir, err := privateEntry(fd, parent, privateDir)
	if err != nil {
		return eraseParentError(step, err)
	}
	defer unix.Close(dir)
	parentDir, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer parentDir.Close()
	regular := func(name string) error {
		var st unix.Stat_t
		if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return errors.New("expected a regular file")
		}
		return unix.Unlinkat(dir, name, 0)
	}
	switch step {
	case settingsFile:
		err = regular(b.ID + ".json")
	case savedOutput:
		err = eachName(ctx, parentDir, func(name string) error {
			if strings.HasPrefix(name, b.ID+"-") {
				return regular(name)
			}
			return nil
		})
	case dataDir:
		var data int
		data, err = privateEntry(dir, b.ID, privateDir)
		if err == nil {
			defer unix.Close(data)
			err = eraseTree(ctx, data, "home", func(home int) error {
				var st unix.Statx_t
				const mask = unix.STATX_INO | unix.STATX_BTIME
				if err := unix.Statx(home, "", unix.AT_EMPTY_PATH, mask, &st); err != nil {
					return err
				}
				var ok bool
				err := r.db.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM box_folders
					WHERE box=? AND role='home' AND inode=? AND birth_sec=? AND birth_nsec=?)`,
					b.ID, int64(st.Ino), st.Btime.Sec, st.Btime.Nsec).Scan(&ok)
				if err != nil || st.Mask&mask != mask || !ok {
					return errors.New("the home folder changed or could not be verified")
				}
				return nil
			})
			if err == nil {
				return r.finishHome(ctx, b.ID, parentDir, data)
			}
		}
		if errors.Is(err, unix.ENOENT) {
			// Start can recreate noclip/boxes while the data disk is offline.
			// Neither a missing box nor a missing home proves it was erased.
			var recorded bool
			if err := r.db.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM box_folders
				WHERE box=? AND role='home')`, b.ID).Scan(&recorded); err != nil {
				return err
			}
			if recorded {
				return errors.New("The box's home isn't there. Check that the data folder is available and try again.")
			}
			if data >= 0 {
				err = unix.Unlinkat(dir, b.ID, unix.AT_REMOVEDIR)
			}
		}
	default:
		err = eraseTree(ctx, dir, b.ID, nil)
	}
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	// Sync the surviving parent, even on retry. Once its entry is gone
	// durably, nothing below that name can reappear. Until all these
	// syncs finish, a power cut leaves the deleting row for startup.
	return parentDir.Sync()
}

// Only forget a verified home after its removal is durable. A crash in
// between leaves the record, so startup asks before leaving any files.
func (r records) finishHome(ctx context.Context, id string, boxes *os.File, data int) error {
	removeErr := unix.Unlinkat(int(boxes.Fd()), id, unix.AT_REMOVEDIR)
	parent := boxes
	if removeErr != nil {
		// An unexpected sibling can keep the box directory in place.
		// Sync it instead so removing the sibling and retrying still works.
		f, err := openFolder(data)
		if err != nil {
			return err
		}
		defer f.Close()
		parent = f
	}
	if err := parent.Sync(); err != nil {
		return err
	}
	if _, err := r.db.DB.ExecContext(ctx, "DELETE FROM box_folders WHERE box=? AND role='home'", id); err != nil {
		return err
	}
	return removeErr
}

func openFolder(dir int) (*os.File, error) {
	fd, err := unix.Openat2(dir, ".", &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: confined})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "folder"), nil
}

func eachName(ctx context.Context, f *os.File, visit func(string) error) error {
	for {
		names, err := f.Readdirnames(128)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := visit(name); err != nil && !errors.Is(err, unix.ENOENT) {
				return err
			}
		}
	}
}

// Unlink leaves (including links) without opening them. Only chmod a pinned
// directory, after checking the mount and, for home, its recorded identity.
func eraseTree(ctx context.Context, parent int, name string, verify func(int) error) error {
	fd, err := pin(parent, name)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if verify != nil {
		if err = verify(fd); err != nil {
			return err
		}
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Uid == uint32(os.Geteuid()) && st.Mode&0700 != 0700 {
		if err = unix.Fchmodat(fd, "", 0700, unix.AT_EMPTY_PATH); err != nil {
			return err
		}
	}
	f, err := openFolder(fd)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = eachName(ctx, f, func(child string) error {
		err := unix.Unlinkat(fd, child, 0)
		if err == unix.EISDIR {
			return eraseTree(ctx, fd, child, nil)
		}
		return err
	}); err != nil {
		return err
	}
	return unix.Unlinkat(parent, name, unix.AT_REMOVEDIR)
}
