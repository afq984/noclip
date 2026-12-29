package boxes

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// FolderError refuses a folder for a host agent, in the contract's words. It
// matches ErrFolder.
type FolderError struct {
	Why    string // missing, not_folder, no_access or box_home
	Folder string // with links followed, and the home as ~
	From   string // what was asked for, if a link led elsewhere
	// With box_home: whose home or journals hold the folder and, for a home,
	// the folder as that box sees it.
	Box, BoxFolder string
	What           string // of a bind mount with holds: which of launch.Holds…
}

func (e *FolderError) Error() string        { return "folder " + e.Folder + ": " + e.Why }
func (e *FolderError) Is(target error) bool { return target == ErrFolder }

// homesOf is home, and where its links lead if that is elsewhere.
func homesOf(home string) []string {
	homes := []string{filepath.Clean(home)}
	if real, err := filepath.EvalSymlinks(home); err == nil && real != homes[0] {
		homes = append(homes, real)
	}
	return homes
}

// homeShort is path with the home it is in written ~, as the app shows it.
func homeShort(path string, homes ...string) string {
	for _, home := range homes {
		if path == home {
			return "~"
		}
		if rest, ok := strings.CutPrefix(path, home+"/"); ok {
			return "~/" + rest
		}
	}
	return path
}

// HomeShort writes folders in the user's home with ~, as an agent's is shown.
func HomeShort(home string) func(string) string {
	homes := homesOf(home)
	return func(path string) string { return homeShort(path, homes...) }
}

// hostFolder is the folder a host agent starts in, with every link followed:
// any folder but one in a box's home or journals, where the box writes what a
// host agent would trust, hooks included. asked is absolute, under the home if
// relative or ~/, or empty for the home.
func (r records) hostFolder(ctx context.Context, s Setup, asked string) (string, error) {
	if asked == "~" {
		asked = ""
	}
	path := strings.TrimPrefix(asked, "~/")
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.Home, path)
	}
	homes := homesOf(s.Home)
	short := func(p string) string { return homeShort(p, homes...) }
	refuse := func(why, real string) *FolderError {
		e := &FolderError{Why: why, Folder: short(real)}
		if real != filepath.Clean(path) {
			e.From = short(filepath.Clean(path))
		}
		return e
	}
	real, err := filepath.EvalSymlinks(path)
	var info fs.FileInfo
	if err == nil {
		info, err = os.Stat(real)
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "", refuse("no_access", resolved(path))
	case errors.Is(err, syscall.ENOTDIR):
		return "", refuse("not_folder", resolved(path))
	case err != nil:
		return "", refuse("missing", resolved(path))
	case !info.IsDir():
		return "", refuse("not_folder", real)
	}
	owner, rest, journal, err := r.boxOwned(ctx, s, real)
	if err != nil {
		return "", err
	}
	if owner != "" {
		e := refuse("box_home", real)
		if e.Box = owner; !journal {
			e.BoxFolder = filepath.Join("~", rest)
		}
		return "", e
	}
	if unix.Access(real, unix.X_OK) != nil {
		return "", refuse("no_access", real)
	}
	return real, nil
}

// resolved follows the links in as much of path as can be followed.
func resolved(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for p := path; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest)
		}
		if p == filepath.Dir(p) {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// boxOwned says whose home or journals hold dir, and where in them. It goes by
// the folders themselves, not their names, up from dir, so that no link and no
// mount of a whole one hides it. A bind mount of a folder inside one is not
// seen; only the user can make such a mount, not a box.
func (r records) boxOwned(ctx context.Context, s Setup, dir string) (id, rest string, journal bool, err error) {
	paths, err := r.folderRoots(ctx, roots{DataHome: s.DataHome, StateDir: s.Settings.State})
	if err != nil {
		return "", "", false, err
	}
	all, err := paths.boxFolders()
	if err != nil {
		return "", "", false, err
	}
	for p := dir; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return "", "", false, err
		}
		for _, o := range all {
			if os.SameFile(info, o.info) {
				return o.id, rest, o.journal, nil
			}
		}
		if p == filepath.Dir(p) {
			return "", "", false, nil
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// A box's folders stay where its record has them. Finish reading the
// records before touching any of the filesystems they name.
type folderRoots []roots

func (r records) folderRoots(ctx context.Context, current roots) (folderRoots, error) {
	paths := folderRoots{current}
	rows, err := r.db.DB.QueryContext(ctx, "SELECT DISTINCT data_home,config_home,state_dir FROM boxes")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p roots
		if err := rows.Scan(&p.DataHome, &p.ConfigHome, &p.StateDir); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

func openPath(dir int, path string) (int, error) {
	return unix.Openat2(dir, path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_MAGICLINKS})
}

type folderID struct{ Dev, Ino uint64 }

func identify(fd int) (folderID, error) {
	// The inode reservation must precede any call that waits for the mount.
	var st unix.Statx_t
	err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_STATX_DONT_SYNC, unix.STATX_INO, &st)
	return folderID{unix.Mkdev(st.Dev_major, st.Dev_minor), st.Ino}, err
}

type boxFolder struct {
	info    fs.FileInfo
	id      string
	journal bool
}

func (paths folderRoots) boxFolders() ([]boxFolder, error) {
	data, states := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		data[p.DataHome] = true
		states[p.StateDir] = true
	}
	var all []boxFolder
	add := func(root, below string, journal bool) error {
		entries, err := os.ReadDir(root)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		for _, e := range entries {
			if e.Name() == launch.HostID {
				continue
			}
			info, err := os.Stat(filepath.Join(root, e.Name(), below))
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			if err != nil {
				return err
			}
			all = append(all, boxFolder{info, e.Name(), journal})
		}
		return err
	}
	for d := range data {
		if err := add(filepath.Join(d, "noclip", "boxes"), "home", false); err != nil {
			return nil, err
		}
	}
	for st := range states {
		if err := add(filepath.Join(st, "boxes"), "", true); err != nil {
			return nil, err
		}
	}
	return all, nil
}

type privateFolders []boxFolder

func (paths folderRoots) private() (privateFolders, error) {
	protected, err := paths.boxFolders()
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		for _, path := range []string{filepath.Join(p.DataHome, "noclip"), filepath.Join(p.ConfigHome, "noclip"), p.StateDir} {
			info, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			if err != nil {
				return nil, err
			}
			protected = append(protected, boxFolder{info: info})
		}
	}
	return protected, nil
}

// Check the opened folder and walk up by descriptor. The starting
// agent policy above applies only to box folders. The picker also keeps
// the hub's own data, settings and state private.
func (protected privateFolders) check(fd int, real string, refusal *FolderError) error {
	at, err := openPath(fd, ".")
	if err != nil {
		return err
	}
	defer func() { unix.Close(at) }()
	rest := ""
	for {
		info, err := os.Stat(fdPath(at))
		if err != nil {
			return err
		}
		for _, o := range protected {
			if os.SameFile(info, o.info) {
				refusal.Why = "noclip_home"
				if o.id != "" {
					refusal.Why = "box_home"
					refusal.Box = o.id
					if !o.journal {
						refusal.BoxFolder = filepath.Join("~", rest)
					}
				}
				return refusal
			}
		}
		parent, err := openPath(at, "..")
		if err != nil {
			return err
		}
		unix.Close(at)
		at = parent
		if real == "/" {
			root, err := os.Stat("/")
			if err != nil {
				return err
			}
			if !os.SameFile(info, root) {
				return unix.ESTALE
			}
			return nil
		}
		rest = filepath.Join(filepath.Base(real), rest)
		real = filepath.Dir(real)
	}
}
