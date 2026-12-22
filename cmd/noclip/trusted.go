package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// mountOf is the ID of the mount the descriptor's object is on.
func mountOf(fd int) (uint64, error) {
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stx); err != nil {
		return 0, err
	}
	if stx.Mask&unix.STATX_MNT_ID == 0 {
		return 0, fmt.Errorf("the kernel gave no mount ID")
	}
	return stx.Mnt_id, nil
}

// syncDir and makeDir are the system calls that make a folder durable, here
// so tests can watch them and fail them.
var (
	syncDir = unix.Fsync
	makeDir = unix.Mkdirat
	boxUID  = os.Getuid
	// beforeRename runs in publish with the new file complete and staged.
	beforeRename = func() error { return nil }
)

// openPrivate opens the folder root/names..., creating the folders that are
// missing, and returns its descriptor. root must be a clean absolute path, as
// the launcher takes its own roots, so that both choose the same folder; it
// is followed itself, and no link below it is. Every folder below root must be
// the user's, with no group or other write permission, on root's own mount;
// the last one must be 0700. Each folder's parent is synced before it is
// closed, so that a folder this call returns, made by it or not, is durable.
func openPrivate(root string, names ...string) (int, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return -1, fmt.Errorf("%q must be an absolute path without . or .. parts", root)
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	return openOwned(fd, root, true, unix.O_CREAT, names...)
}

// openOwned takes ownership of fd. Shared installation folders such as
// ~/.local/bin may be readable by others. For a box's private tree require
// 0700 throughout, O_EXCL on first creation and zero for lookup only.
func openOwned(fd int, root string, private bool, create int, names ...string) (int, error) {
	mount, err := mountOf(fd)
	path := root
	for i := 0; err == nil && i < len(names); i++ {
		path += "/" + names[i]
		const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if create&unix.O_EXCL != 0 {
			if err = makeDir(fd, names[i], 0700); err != nil {
				break
			}
		}
		var next int
		next, err = unix.Openat(fd, names[i], flags, 0)
		if err == unix.ENOENT && create == unix.O_CREAT {
			if err = makeDir(fd, names[i], 0700); err == nil || err == unix.EEXIST {
				next, err = unix.Openat(fd, names[i], flags, 0)
			}
		}
		// The entry is durable only once its parent is synced, however it came
		// to be there: made here, made just now by another process, or an
		// earlier attempt's that failed to sync.
		if err == nil {
			if err = syncDir(fd); err != nil {
				unix.Close(next)
				next = -1
			}
		}
		unix.Close(fd)
		fd = next
		if err == unix.ELOOP || err == unix.ENOTDIR {
			err = fmt.Errorf("%s must be a folder, not a link", path)
		} else if err == nil {
			var st unix.Stat_t
			if err = unix.Fstat(fd, &st); err != nil {
				break
			}
			m, merr := mountOf(fd)
			switch {
			case merr != nil:
				err = merr
			case st.Uid != uint32(boxUID()) || st.Mode&0022 != 0 || private && (create != unix.O_CREAT || i == len(names)-1) && st.Mode&0777 != 0700:
				err = fmt.Errorf("%s must be the user's own and private", path)
			case m != mount:
				err = fmt.Errorf("%s is on another mount than %s", path, root)
			}
		}
	}
	if err != nil {
		if fd >= 0 {
			unix.Close(fd)
		}
		return -1, err
	}
	return fd, nil
}

// publish writes data to a new file, with permissions mode, in the folder
// stage, syncs it, and renames it to name in the folder dir, which must be on
// the same filesystem, then syncs both folders. flags are renameat2's:
// unix.RENAME_NOREPLACE fails with EEXIST rather than replace name. A failure
// leaves no staged file.
func publish(stage, dir int, name string, data []byte, mode uint32, flags uint) (err error) {
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		return err
	}
	tmp := ".tmp-" + hex.EncodeToString(random[:])
	fd, err := unix.Openat(stage, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			unix.Unlinkat(stage, tmp, 0)
		}
	}()
	f := os.NewFile(uintptr(fd), tmp)
	if err = unix.Fchmod(fd, mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = beforeRename()
	}
	if err == nil {
		err = unix.Renameat2(stage, tmp, dir, name, flags)
	}
	if err == nil {
		err = syncDir(dir)
	}
	if err == nil && stage != dir {
		err = syncDir(stage)
	}
	return err
}
