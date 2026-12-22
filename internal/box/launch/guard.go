package launch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// mountPoint is one line of /proc/self/mountinfo.
type mountPoint struct {
	id    uint64
	dev   string // major:minor
	root  string // the folder of its filesystem the mount shows
	point string // where it is mounted
}

// mountTable reads /proc/self/mountinfo. Its fields are separated by ASCII
// spaces; spaces, tabs, newlines and backslashes inside paths are octal
// escapes, and every other byte, other Unicode spaces included, is literal.
func mountTable() ([]mountPoint, error) {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	unescape := func(s string) string {
		var out strings.Builder
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' && i+3 < len(s) {
				if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
					out.WriteByte(byte(n))
					i += 3
					continue
				}
			}
			out.WriteByte(s[i])
		}
		return out.String()
	}
	var table []mountPoint
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		f := strings.Split(line, " ")
		id, err := strconv.ParseUint(f[0], 10, 64)
		if len(f) < 7 || err != nil || !slices.Contains(f[6:], "-") {
			return nil, fmt.Errorf("mountinfo line %q", line)
		}
		table = append(table, mountPoint{id: id, dev: f[2], root: unescape(f[3]), point: unescape(f[4])})
	}
	return table, nil
}

// mountID is the ID of the mount the descriptor's object is on.
func mountID(fd int) (uint64, error) {
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stx); err != nil {
		return 0, err
	}
	if stx.Mask&unix.STATX_MNT_ID == 0 {
		return 0, errors.New("the kernel gave no mount ID")
	}
	return stx.Mnt_id, nil
}

// fsName is a path by its filesystem: the device and the path inside it,
// the same for every bind mount that shows it.
type fsName struct{ dev, path string }

func (a fsName) within(b fsName) bool { return a.dev == b.dev && within(a.path, b.path) }

// identify names the object at path, open as fd, by its filesystem: the
// visible mount is the one with the descriptor's mount ID.
func identify(table []mountPoint, fd int, path string) (fsName, error) {
	id, err := mountID(fd)
	if err != nil {
		return fsName{}, err
	}
	for _, m := range table {
		if m.id == id {
			if !within(path, m.point) {
				return fsName{}, fmt.Errorf("%s is not below its mount %s", path, m.point)
			}
			return fsName{m.dev, filepath.Join(m.root, strings.TrimPrefix(path, m.point))}, nil
		}
	}
	return fsName{}, fmt.Errorf("%s: mount %d is not in mountinfo", path, id)
}

// beneath lists the mounts strictly below path. A bind of a folder brings
// them along, wherever they come from.
func beneath(table []mountPoint, path string) []mountPoint {
	var under []mountPoint
	for _, m := range table {
		if m.point != path && within(m.point, path) {
			under = append(under, m)
		}
	}
	return under
}

// resolve follows every symbolic link in p, a dangling one too: the part of
// the path that doesn't exist is kept below the link's target.
func resolve(p string) (string, error) { return follow(p, func(string) {}) }

// follow is resolve that also tells passed every step of the way. Whoever can
// replace one, a link or a folder that ".." leaves, chooses what p names.
func follow(p string, passed func(string)) (string, error) {
	done, rest, links := "/", strings.Split(strings.TrimPrefix(p, "/"), "/"), 0
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			done = filepath.Dir(done)
			continue
		}
		next := filepath.Join(done, part)
		passed(next)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			return filepath.Join(append([]string{next}, rest...)...), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			done = next
			continue
		}
		if links++; links > 40 {
			return "", fmt.Errorf("%s: too many links", p)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			done = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return done, nil
}

// protected is a path no mount may reach: as given and resolved, by its
// filesystem, and by every mount below it.
type protected struct {
	names []string
	way   []string // every step that leads there
	fs    []fsName
	info  os.FileInfo // nil if the path does not exist
}

type guard struct {
	table                  []mountPoint
	paths                  []*protected
	runtime, homes, states *protected // the user's runtime folder; the roots of every box's homes and journals
}

// On failure p stays listed, with the part of the way that was followed.
func (g *guard) add(p string) (*protected, error) {
	if err := cleanAbs("protected path", p); err != nil {
		return nil, err
	}
	e := &protected{names: []string{p, p}}
	g.paths = append(g.paths, e)
	r, err := follow(p, func(q string) { e.way = append(e.way, q) })
	if err != nil {
		return nil, err
	}
	e.names[1] = r
	e.info, _ = os.Stat(r)
	// Name the longest existing part by its filesystem; the rest follows.
	existing := r
	for {
		fd, err := unix.Open(existing, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err == nil {
			name, err := identify(g.table, fd, existing)
			unix.Close(fd)
			if err != nil {
				return nil, err
			}
			name.path = filepath.Join(name.path, strings.TrimPrefix(r, existing))
			e.fs = append(e.fs, name)
			break
		}
		if existing == "/" || err != unix.ENOENT {
			return nil, fmt.Errorf("%s: %w", existing, err)
		}
		existing = filepath.Dir(existing)
	}
	for _, m := range beneath(g.table, r) {
		e.fs = append(e.fs, fsName{m.dev, m.root})
	}
	return e, nil
}

// check refuses a mount source whose names are, hold or sit inside a
// protected path, or that is a protected file. A box's own folder may sit
// inside root, its one enclosing protected root, and no other.
func (g *guard) check(names []string, fsn fsName, info os.FileInfo, root *protected) error {
	for _, p := range g.paths {
		for _, q := range p.names {
			for _, name := range names {
				if within(q, name) {
					return fmt.Errorf("mount %s would reach protected %s", names[0], q)
				}
				if within(name, q) && p != root {
					return fmt.Errorf("mount %s is inside protected %s", names[0], q)
				}
			}
		}
		for _, q := range p.way {
			if slices.ContainsFunc(names, func(name string) bool { return within(q, name) }) {
				return fmt.Errorf("mount %s would reach %s, on the way to protected %s", names[0], q, p.names[0])
			}
		}
		for _, q := range p.fs {
			if q.within(fsn) {
				return fmt.Errorf("mount %s would reach protected %s through its filesystem", names[0], p.names[0])
			}
			if fsn.within(q) && p != root {
				return fmt.Errorf("mount %s is inside protected %s through its filesystem", names[0], p.names[0])
			}
		}
		if info != nil && p.info != nil && os.SameFile(info, p.info) {
			return fmt.Errorf("mount %s is the same file as protected %s", names[0], p.names[0])
		}
	}
	return nil
}

// links refuses a protected file, or a file in a protected folder, with a
// second name, which could sit in a mounted folder. Folders are searched
// without following links, and every box's own folders, under skip, are left
// out. In the user's runtime folder, runtime, FUSE and kernel interface
// filesystems and folders the user can't read (such as systemd's
// inaccessible/dir) are left out too. Anywhere else, a folder that can't be
// checked refuses the box.
func (g *guard) links(skip []string, runtime *protected) error {
	for _, p := range g.paths {
		lenient := p == runtime
		err := filepath.WalkDir(p.names[1], func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) && path == p.names[1] {
					return nil
				}
				if lenient && errors.Is(err, fs.ErrPermission) && d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return fmt.Errorf("can't check protected %s for hard links: %w", path, err)
			}
			if d.IsDir() {
				if slices.Contains(skip, path) {
					return filepath.SkipDir
				}
				var sfs unix.Statfs_t
				if err := unix.Statfs(path, &sfs); err != nil {
					return fmt.Errorf("can't check protected %s for hard links: %w", path, err)
				}
				if sfs.Type == unix.FUSE_SUPER_MAGIC || pseudoFS(sfs.Type) {
					if lenient {
						return filepath.SkipDir
					}
					return fmt.Errorf("can't check protected %s for hard links: it is on a FUSE or kernel interface filesystem", path)
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return fmt.Errorf("can't check protected %s for hard links: %w", path, err)
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
				return fmt.Errorf("protected %s has %d hard links; remove the others to start a box", path, st.Nlink)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func pseudoFS(t int64) bool {
	switch t {
	case unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.DEVPTS_SUPER_MAGIC, unix.CGROUP_SUPER_MAGIC,
		unix.CGROUP2_SUPER_MAGIC, unix.DEBUGFS_MAGIC, unix.TRACEFS_MAGIC, unix.SECURITYFS_MAGIC,
		unix.BPF_FS_MAGIC, unix.PSTOREFS_MAGIC, unix.EFIVARFS_MAGIC, unix.BINFMTFS_MAGIC,
		unix.NSFS_MAGIC, unix.SELINUX_MAGIC, unix.SMACK_MAGIC:
		return true
	}
	return false
}

// pseudo refuses a device node, and an object on a kernel interface
// filesystem such as the host's procfs, which would show the host's
// processes whatever its path.
func pseudo(fd int, name string) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if t := st.Mode & unix.S_IFMT; t == unix.S_IFCHR || t == unix.S_IFBLK {
		return fmt.Errorf("mount %s is a device", name)
	}
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(fd, &sfs); err != nil {
		return err
	}
	if pseudoFS(sfs.Type) {
		return fmt.Errorf("mount %s is on a kernel interface filesystem (0x%x)", name, sfs.Type)
	}
	// The host's /dev and its shared memory are tmpfs, so they are told by
	// device instead.
	var dev unix.Stat_t
	for _, d := range []string{"/dev", "/dev/shm"} {
		if unix.Stat(d, &dev) == nil && st.Dev == dev.Dev {
			return fmt.Errorf("mount %s is on the host's %s", name, d)
		}
	}
	return nil
}
