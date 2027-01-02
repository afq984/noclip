// Package launch starts a box. It checks every object the box will mount,
// creates the box's runtime folder and listening socket, and replaces itself
// with bubblewrap, which mounts those same objects by descriptor and runs the
// box process in new user, mount, PID, IPC and UTS namespaces.
//
// A box runs as the user's own Unix ID, so the mounts and descriptors chosen
// here are the whole boundary: anything reachable inside is reachable as the
// user.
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

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/box/netrules"
	"golang.org/x/sys/unix"
)

// Paths inside every box.
const (
	ProgramsDir = "/run/noclip/bin"   // box-side programs, read-only
	StateDir    = "/run/noclip/state" // the box process's journals, read-write
)

// systemPath is the PATH the box process starts with, in a box and on the host.
const systemPath = "/usr/local/bin:/usr/bin:/bin"

// Config describes one box. Every host path is a parameter, so tests can run
// against stand-in folders.
type Config struct {
	ID string
	// Bwrap is the absolute path of the bubblewrap binary.
	Bwrap string
	// Home is the user's home folder. The box's own home appears at this path.
	Home string
	// Runtime is the user's runtime folder ($XDG_RUNTIME_DIR). The box's socket
	// is Runtime/noclip/boxes/ID/box.sock. No part of Runtime is mounted.
	Runtime string
	// Data is noclip's data folder ($XDG_DATA_HOME/noclip). The box's home
	// is Data/boxes/ID/home on the host.
	Data string
	// State is the hub's state folder. The box's journals are State/boxes/ID
	// on the host.
	State string
	// Programs is a folder holding only box-side programs. Program is the file
	// in it that runs as the box process, with Args.
	Programs, Program string
	Args              []string
	// Harnesses names the harnesses the box gets. The launcher derives
	// their mounts from the harness table.
	Harnesses []string
	// Protected lists more host paths that no mount may reach, such as the
	// hub's configuration, sockets and binary. Runtime, State, Data/boxes, the
	// unit's hub binary (Home/.local/bin/noclip) and the running executable
	// are always protected.
	Protected []string
	// BindMounts are the host's folders the box gets, at BindDir.
	BindMounts []Bind
	// BindExempt are the protected paths a bind mount may hold, herdr's folder
	// first.
	BindExempt []string
	// BindMountsError says why the list couldn't be read.
	BindMountsError string
}

// Folders the launcher mounts itself. Harnesses may not cover them, and the
// box's home may not sit in one, except in /tmp.
var boxPaths = []string{"/usr", "/etc", "/bin", "/sbin", "/lib", "/lib64", "/proc", "/dev", "/tmp", "/run/noclip", "/run/systemd/resolve"}

// ValidID reports whether id can name a box: 1 to 48 lowercase letters, digits
// and hyphens, starting with a letter or digit. It is also the box's host name.
func ValidID(id string) bool {
	if len(id) == 0 || len(id) > 48 || id[0] == '-' {
		return false
	}
	for _, c := range []byte(id) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// within reports whether p is dir or inside it. Both paths are clean.
func within(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

func cleanAbs(what, p string) error {
	// Clean removes every ".." from an absolute path, so a path that is already
	// clean has none.
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("%s %q must be an absolute path without . or .. parts", what, p)
	}
	return nil
}

// object is an open object to mount.
type object struct {
	fd   int
	path string // where the descriptor's object is, from /proc/self/fd
	info os.FileInfo
	fs   fsName
}

// mount is one bwrap mount option.
type mount struct {
	kind string // bwrap option
	src  string // the source's host path, or a link's target
	fs   fsName // the source by its filesystem, as checked
	dest string
	obj  object // the open source; fd -1 for none
}

// setup owns the descriptors Prepare opens: it closes all of them if Prepare
// fails, and hands them over if it succeeds.
type setup struct {
	g      *guard
	opened []int
}

// open opens the object at p, following links, and finds where it is.
func (s *setup) open(p string, flags int) (object, error) {
	fd, err := unix.Open(p, unix.O_PATH|unix.O_CLOEXEC|flags, 0)
	if err != nil {
		return object{fd: -1}, fmt.Errorf("%s: %w", p, err)
	}
	return s.pin(fd, p)
}

// pin takes ownership of fd, finds where its object is, and checks that the
// path names it.
func (s *setup) pin(fd int, name string) (object, error) {
	s.opened = append(s.opened, fd)
	return s.name(fd, name)
}

// name finds where fd's object is, checks that the path names it, and names
// it by its filesystem.
func (s *setup) name(fd int, name string) (object, error) {
	path, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err == nil {
		err = cleanAbs("mount", path)
	}
	var st unix.Stat_t
	if err == nil {
		err = unix.Fstat(fd, &st)
	}
	var info os.FileInfo
	if err == nil {
		info, err = os.Stat(path)
	}
	if err == nil {
		if at := info.Sys().(*syscall.Stat_t); at.Dev != st.Dev || at.Ino != st.Ino {
			err = errors.New("changed while it was checked")
		}
	}
	var fsn fsName
	if err == nil {
		fsn, err = identify(s.g.table, fd, path)
	}
	if err != nil {
		return object{fd: -1}, fmt.Errorf("%s: %w", name, err)
	}
	return object{fd, path, info, fsn}, nil
}

// Prepare checks c, opens every object the box mounts, and returns
// bubblewrap's argument list with the descriptors it names, which the caller
// keeps open until exec; every other descriptor it opened is closed. In
// order: it checks the config and gathers the protected paths; opens and
// checks every read-only source; checks the box's own folders, creating
// nothing; creates and opens them, where they were checked; and builds the
// arguments. The checks hold when they are made: the user's own processes
// and root can still rename or mount below a source afterwards.
func Prepare(c Config) (args []string, fds []int, err error) { return prepareWith(c, nil) }

// prepareWith is Prepare, with a hook between the checks and creating the
// box's folders, for tests.
func prepareWith(c Config, checked func()) (args []string, fds []int, err error) {
	s := &setup{}
	defer func() {
		if err != nil {
			for _, fd := range s.opened {
				unix.Close(fd)
			}
		}
	}()
	if err := validate(c); err != nil {
		return nil, nil, err
	}
	if s.g, err = protect(c); err != nil {
		return nil, nil, err
	}
	system, harnesses, err := s.sources(c)
	if err != nil {
		return nil, nil, err
	}
	own, err := s.ownFolders(c, slices.Concat(system, harnesses))
	if err != nil {
		return nil, nil, err
	}
	if checked != nil {
		checked()
	}
	if err := s.create(c, own); err != nil {
		return nil, nil, err
	}
	// Last, as they are left out rather than stop the box.
	binds, err := s.binds(c)
	if err != nil {
		return nil, nil, err
	}
	// The harnesses live in the home, so they come after it.
	args, fds = arguments(c, slices.Concat(system, own, harnesses, binds))
	// Descriptors opened only to check, such as the command of a harness whose
	// folder is mounted, end here.
	for _, fd := range s.opened {
		if !slices.Contains(fds, fd) {
			unix.Close(fd)
		}
	}
	return args, fds, nil
}

// validate checks the config's shape.
func validate(c Config) error {
	if !ValidID(c.ID) {
		return fmt.Errorf("invalid box ID %q", c.ID)
	}
	if c.ID == HostID {
		return fmt.Errorf("box ID %q is the host's: only noclip host start runs it", c.ID)
	}
	if err := programName(c.Program); err != nil {
		return err
	}
	for what, p := range map[string]string{"bwrap": c.Bwrap, "home": c.Home, "runtime folder": c.Runtime,
		"data folder": c.Data, "state folder": c.State, "programs folder": c.Programs} {
		if err := cleanAbs(what, p); err != nil {
			return err
		}
	}
	for _, r := range boxPaths {
		if within(r, c.Home) || within(c.Home, r) && r != "/tmp" {
			return fmt.Errorf("home %s overlaps %s", c.Home, r)
		}
	}
	for i, h := range c.Harnesses {
		if _, ok := harness.Lookup(h); !ok {
			var names []string
			for _, entry := range harness.Table {
				names = append(names, entry.Name)
			}
			slices.Sort(names)
			return fmt.Errorf("unknown harness %q: the launcher knows %s", h, strings.Join(names, ", "))
		}
		if slices.Contains(c.Harnesses[:i], h) {
			return fmt.Errorf("harness %s is listed twice", h)
		}
	}
	return nil
}

// programName requires a file name in the box-programs folder.
func programName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("invalid box program name %q", name)
	}
	return nil
}

// protect gathers the protected paths, and refuses a protected file with a
// second name.
func protect(c Config) (*guard, error) {
	table, err := mountTable()
	if err != nil {
		return nil, err
	}
	g := &guard{table: table}
	if g.runtime, err = g.add(c.Runtime); err != nil {
		return nil, err
	}
	if g.homes, err = g.add(filepath.Join(c.Data, "boxes")); err != nil {
		return nil, err
	}
	if g.states, err = g.add(c.State); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	for _, p := range append([]string{filepath.Join(c.Home, ".local/bin/noclip"), exe}, c.Protected...) {
		if _, err := g.add(p); err != nil {
			return nil, err
		}
	}
	if err := g.links([]string{g.homes.names[1], filepath.Join(g.states.names[1], "boxes")}, g.runtime); err != nil {
		return nil, err
	}
	return g, nil
}

// SystemFolders are the host's folders that every box has, read-only.
var SystemFolders = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc"}

// sources opens and checks the read-only mounts: the system, the box's
// resolver file and the box-programs folder, then the harnesses, parents
// before children.
func (s *setup) sources(c Config) (system, harnesses []mount, err error) {
	var ms []mount
	// Merged /usr layouts link /bin and the like into it.
	for _, p := range SystemFolders {
		info, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, nil, err
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return nil, nil, err
			}
			ms = append(ms, mount{kind: "--symlink", src: target, dest: p, obj: object{fd: -1}})
		default:
			obj, err := s.open(p, unix.O_DIRECTORY)
			if err != nil {
				return nil, nil, err
			}
			if err := s.check(obj, []string{p}); err != nil {
				return nil, nil, err
			}
			// bubblewrap binds recursively, so a mount below would come along.
			if under := beneath(s.g.table, obj.path); len(under) > 0 {
				return nil, nil, fmt.Errorf("system folder %s has a mount beneath it at %s", p, under[0].point)
			}
			ms = append(ms, mount{kind: "--ro-bind-fd", src: obj.path, fs: obj.fs, dest: p, obj: obj})
		}
	}
	// /run is a tmpfs of its own, under every mount there, and read-only once
	// they are made (arguments): nothing in it, such as the folder that holds
	// the box's resolver file, can be moved or replaced.
	ms = append(ms, mount{kind: "--tmpfs", dest: "/run", obj: object{fd: -1}})
	resolver, err := s.resolverFile()
	if err != nil {
		return nil, nil, err
	}
	ms = append(ms, resolver...)
	for _, kind := range []string{"--proc", "--dev", "--tmpfs", "--tmpfs"} {
		ms = append(ms, mount{kind: kind, obj: object{fd: -1}})
	}
	ms[len(ms)-4].dest, ms[len(ms)-3].dest, ms[len(ms)-2].dest, ms[len(ms)-1].dest = "/proc", "/dev", "/dev/shm", "/tmp"

	programs, err := s.open(c.Programs, unix.O_DIRECTORY)
	if err != nil {
		return nil, nil, err
	}
	if err := s.exported(programs, c.Programs, c.Home); err != nil {
		return nil, nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(programs.fd, c.Program, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nil, fmt.Errorf("box program %s: %w", c.Program, err)
	}
	ms = append(ms, mount{kind: "--ro-bind-fd", src: programs.path, fs: programs.fs, dest: ProgramsDir, obj: programs})

	home, err := resolve(c.Home)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range slices.Sorted(slices.Values(c.Harnesses)) {
		in, command, obj, err := s.command(c.Home, home, name)
		if err != nil {
			return nil, nil, err
		}
		if in.Releases != "" {
			dir, err := s.open(filepath.Dir(obj.path), unix.O_DIRECTORY|unix.O_NOFOLLOW)
			if err != nil {
				return nil, nil, fmt.Errorf("harness %s: %w", name, err)
			}
			if dir.path != filepath.Dir(obj.path) {
				return nil, nil, fmt.Errorf("harness %s: %s changed while it was checked", name, filepath.Dir(obj.path))
			}
			if err := s.exported(dir, dir.path, c.Home); err != nil {
				return nil, nil, err
			}
			bin := filepath.Join(c.Home, in.Bin)
			harnesses = append(harnesses, mount{kind: "--ro-bind-fd", src: dir.path, fs: dir.fs, dest: bin, obj: dir},
				mount{kind: "--symlink", src: filepath.Join(bin, filepath.Base(obj.path)), dest: command, obj: object{fd: -1}})
			continue
		}
		if err := s.exported(obj, command, c.Home); err != nil {
			return nil, nil, err
		}
		harnesses = append(harnesses, mount{kind: "--ro-bind-fd", src: obj.path, fs: obj.fs, dest: command, obj: obj})
		if in.Versions != "" {
			versions := filepath.Join(c.Home, in.Versions)
			dir, err := s.open(versions, unix.O_DIRECTORY)
			if err != nil {
				return nil, nil, fmt.Errorf("harness %s: %w", name, err)
			}
			if dir.path != filepath.Join(home, in.Versions) {
				return nil, nil, fmt.Errorf("harness %s: %s must be a folder, not a link to one", name, versions)
			}
			if err := s.exported(dir, versions, c.Home); err != nil {
				return nil, nil, err
			}
			harnesses = append(harnesses, mount{kind: "--ro-bind-fd", src: dir.path, fs: dir.fs, dest: versions, obj: dir})
		}
	}
	slices.SortFunc(harnesses, func(a, b mount) int { return strings.Compare(a.dest, b.dest) })
	return ms, harnesses, nil
}

// check refuses a source on a kernel interface filesystem, or that would
// reach a protected path.
func (s *setup) check(obj object, names []string) error {
	if err := pseudo(obj.fd, obj.path); err != nil {
		return err
	}
	return s.g.check(append(names, obj.path), obj.fs, obj.info, nil)
}

// exported checks a read-only folder or file of the user's that a box gets:
// both its names meet the path rules and the protected paths, and no mount
// sits below it.
func (s *setup) exported(obj object, given, home string) error {
	if err := pseudo(obj.fd, given); err != nil {
		return err
	}
	for _, name := range []string{given, obj.path} {
		for _, r := range append(slices.Clone(boxPaths), home) {
			if within(r, name) {
				return fmt.Errorf("read-only mount %s would cover %s", name, r)
			}
		}
		if err := interfaces("read-only mount", name); err != nil {
			return err
		}
	}
	if under := beneath(s.g.table, obj.path); len(under) > 0 {
		return fmt.Errorf("read-only mount %s has a mount beneath it at %s", given, under[0].point)
	}
	if !obj.info.IsDir() {
		if !obj.info.Mode().IsRegular() || obj.info.Mode()&0111 == 0 {
			return fmt.Errorf("read-only mount %s must be a folder or an executable file", given)
		}
	} else if err := executablesOnly(obj, given); err != nil {
		return err
	}
	return s.check(obj, []string{given})
}

// interfaces refuses a source named in /proc, /sys, /dev or /run/noclip,
// whatever filesystem holds it there.
func interfaces(what, name string) error {
	for _, r := range []string{"/proc", "/sys", "/dev", "/run/noclip"} {
		if within(name, r) {
			return fmt.Errorf("%s %s is inside %s", what, name, r)
		}
	}
	return nil
}

// executablesOnly refuses a folder holding anything but executable files:
// no folders, links, sockets or other files.
func executablesOnly(obj object, given string) error {
	dir, err := unix.Openat(obj.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	var names []string
	buf := make([]byte, 8192)
	for {
		n, err := unix.Getdents(dir, buf)
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
	for _, name := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0111 == 0 {
			return fmt.Errorf("%s may hold only executable files, not %s", given, name)
		}
	}
	return nil
}

// command opens the harness's command. home is userHome resolved.
func (s *setup) command(userHome, home, name string) (in harness.Entry, command string, obj object, err error) {
	in, ok := harness.Lookup(name)
	if !ok {
		return in, "", obj, fmt.Errorf("unknown harness %q", name)
	}
	command = filepath.Join(userHome, in.Command)
	if obj, err = s.open(command, 0); err != nil {
		return in, command, obj, fmt.Errorf("harness %s: %w", name, err)
	}
	return in, command, obj, checkCommand(in, home, command, obj)
}

// CheckHarness says why a box of the user with this home couldn't start with the harness, as when
// it isn't installed.
func CheckHarness(userHome, name string) error {
	home, err := resolve(userHome)
	if err != nil {
		return err
	}
	table, err := mountTable()
	if err != nil {
		return err
	}
	s := &setup{g: &guard{table: table}}
	defer func() {
		for _, fd := range s.opened {
			unix.Close(fd)
		}
	}()
	_, _, _, err = s.command(userHome, home, name)
	return err
}

// checkCommand requires an executable file where the table says the command
// leads. home is the user's resolved home and obj is the opened command.
func checkCommand(in harness.Entry, home, command string, obj object) error {
	if !obj.info.Mode().IsRegular() || obj.info.Mode()&0111 == 0 {
		return fmt.Errorf("harness %s: %s must lead to an executable file", in.Name, command)
	}
	var ok bool
	switch {
	case in.Versions != "":
		ok = filepath.Dir(obj.path) == filepath.Join(home, in.Versions)
	case in.Releases != "":
		ok = released(in, home, obj.path)
	default:
		ok = obj.path == filepath.Join(home, in.Command)
	}
	if !ok {
		return fmt.Errorf("harness %s: %s leads to %s, not where its installation does", in.Name, command, obj.path)
	}
	return nil
}

// released says whether target is the command in the bin folder of one of the
// harness's releases. home is the user's resolved home.
func released(in harness.Entry, home, target string) bool {
	bin := filepath.Dir(target)
	return filepath.Base(target) == filepath.Base(in.Command) && filepath.Base(bin) == "bin" &&
		filepath.Dir(filepath.Dir(bin)) == filepath.Join(home, in.Releases)
}

// ownFolder is one of the box's own folders: under root, a trusted folder
// that holds every box's folders of this kind.
type ownFolder struct {
	root  string
	parts []string
	dest  string
	guard *protected
}

func ownFolderList(c Config, g *guard) []ownFolder {
	return []ownFolder{{c.Data, []string{"boxes", c.ID, "home"}, c.Home, g.homes},
		{c.State, []string{"boxes", c.ID}, StateDir, g.states}}
}

// ownFolders checks the box's home and journal folders without creating
// anything: the parts that exist are real folders on their root's mount,
// with nothing mounted below them, and none would reach a protected path or
// overlap another mount.
func (s *setup) ownFolders(c Config, sources []mount) ([]mount, error) {
	var own []mount
	for _, f := range ownFolderList(c, s.g) {
		obj, err := s.boxDir(f, false)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{filepath.Join(append([]string{f.root}, f.parts...)...), obj.path} {
			if err := interfaces("box folder", name); err != nil {
				return nil, err
			}
		}
		if err := s.g.check([]string{obj.path}, obj.fs, nil, f.guard); err != nil {
			return nil, err
		}
		if under := beneath(s.g.table, obj.path); len(under) > 0 {
			return nil, fmt.Errorf("box folder %s has a mount beneath it at %s", obj.path, under[0].point)
		}
		own = append(own, mount{kind: "--bind-fd", src: obj.path, fs: obj.fs, dest: f.dest, obj: object{fd: -1}})
	}
	// A writable mount shares nothing with any other mount.
	binds := slices.Concat(own, sources)
	for i, m := range own {
		for j, n := range binds {
			if i != j && n.kind != "--symlink" && n.src != "" && (within(n.src, m.src) || within(m.src, n.src) || n.fs.within(m.fs) || m.fs.within(n.fs)) {
				return nil, fmt.Errorf("writable mount %s overlaps mount %s", m.src, n.src)
			}
		}
	}
	var dests []string
	for _, m := range sources {
		if m.obj.fd >= 0 && within(m.dest, c.Home) {
			dests = append(dests, m.dest)
		}
	}
	for _, d := range dests {
		if err := homeLinks(own[0].src, c.Home, d, dests); err != nil {
			return nil, err
		}
	}
	for _, m := range sources {
		if m.kind == "--symlink" && within(m.dest, c.Home) {
			if err := homeLink(own[0].src, c.Home, m, dests); err != nil {
				return nil, err
			}
		}
	}
	return own, nil
}

// create makes the box's folders and holds them open. Each must be where it
// was checked, by the descriptor it opens.
func (s *setup) create(c Config, own []mount) error {
	for i, f := range ownFolderList(c, s.g) {
		obj, err := s.boxDir(f, true)
		if err != nil {
			return err
		}
		if obj.path != own[i].src {
			return fmt.Errorf("box folder %s came out as %s", own[i].src, obj.path)
		}
		own[i].obj = obj
	}
	return nil
}

// boxDir walks root/parts one component at a time, never following a link
// and never crossing onto another mount, bind mounts of the same filesystem
// included. With create it makes what is missing and returns the folder open;
// without, a missing component ends the walk, which creates nothing, and the
// result holds only the folder's path and filesystem name.
func (s *setup) boxDir(f ownFolder, create bool) (object, error) {
	if create {
		if err := os.MkdirAll(f.root, 0700); err != nil {
			return object{fd: -1}, err
		}
	}
	path, err := resolve(f.root)
	if err != nil {
		return object{fd: -1}, err
	}
	dir, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT && !create {
		// The root itself is missing: name the folder by the root's nearest
		// existing parent.
		return s.missing(path, f.parts)
	}
	if err != nil {
		return object{fd: -1}, fmt.Errorf("%s: %w", path, err)
	}
	root, err := mountID(dir)
	if err == nil {
		err = pseudo(dir, path)
	}
	if err != nil {
		unix.Close(dir)
		return object{fd: -1}, err
	}
	for i, part := range f.parts {
		if create {
			if err := unix.Mkdirat(dir, part, 0700); err != nil && err != unix.EEXIST {
				unix.Close(dir)
				return object{fd: -1}, fmt.Errorf("%s/%s: %w", path, part, err)
			}
		}
		next, err := unix.Openat(dir, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT && !create {
			obj, err := s.name(dir, path)
			unix.Close(dir)
			if err != nil {
				return object{fd: -1}, err
			}
			rest := filepath.Join(f.parts[i:]...)
			return object{fd: -1, path: filepath.Join(obj.path, rest), fs: fsName{obj.fs.dev, filepath.Join(obj.fs.path, rest)}}, nil
		}
		unix.Close(dir)
		switch {
		case err == unix.ELOOP || err == unix.ENOTDIR || err == unix.ENOENT:
			return object{fd: -1}, fmt.Errorf("%s/%s must be a folder, not a link or a file", path, part)
		case err != nil:
			return object{fd: -1}, fmt.Errorf("%s/%s: %w", path, part, err)
		}
		dir, path = next, filepath.Join(path, part)
		if id, err := mountID(dir); err != nil || id != root {
			unix.Close(dir)
			return object{fd: -1}, fmt.Errorf("%s is on another mount than %s: %v", path, f.root, err)
		}
	}
	if create {
		return s.pin(dir, path)
	}
	obj, err := s.name(dir, path)
	unix.Close(dir)
	return object{fd: -1, path: obj.path, fs: obj.fs}, err
}

// The host's resolver file, and systemd-resolved's stub file.
const (
	resolvConf   = "/etc/resolv.conf"
	resolvedStub = "/run/systemd/resolve/stub-resolv.conf"
)

// resolverLayout says where the box's resolver file goes, by the host's
// /etc/resolv.conf: over it, if it is a regular file; or at resolved's stub
// file, in a folder of the box's own, if it is resolved's stub link, spelled
// as systemd-resolved documents it, absolute or from /etc. It reads only the
// link, never the file. Anything else is an error naming the path. Both the
// outer stage and Prepare check it.
func resolverLayout() (dest string, err error) {
	need := fmt.Sprintf("the box's DNS needs a regular file there, or systemd-resolved's stub link to %s", resolvedStub)
	info, err := os.Lstat(resolvConf)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w: %s", err, need)
	case info.Mode().IsRegular():
		return resolvConf, nil
	case info.Mode()&fs.ModeSymlink == 0:
		return "", fmt.Errorf("%s isn't a regular file or a link: %s", resolvConf, need)
	}
	target, err := os.Readlink(resolvConf)
	if err != nil {
		return "", err
	}
	// The link's text as written: the kernel follows it one name at a time,
	// so a cleaned path can lead elsewhere than the link.
	if target != resolvedStub && target != ".."+resolvedStub {
		return "", fmt.Errorf("%s links to %s: %s", resolvConf, target, need)
	}
	return resolvedStub, nil
}

// resolverFile makes the box's resolver file, read-only, naming only pasta's
// forwarder, where resolverLayout says. At resolved's stub file, it sits in a
// folder of the box's own: the host's folder, which holds resolved's socket,
// stays out.
func (s *setup) resolverFile() ([]mount, error) {
	dest, err := resolverLayout()
	if err != nil {
		return nil, err
	}
	var ms []mount
	if dest == resolvedStub {
		ms = append(ms, mount{kind: "--dir", dest: filepath.Dir(resolvedStub), obj: object{fd: -1}})
	}
	// bubblewrap reads the file's text from the pipe.
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		return nil, err
	}
	s.opened = append(s.opened, p[0])
	_, err = unix.Write(p[1], []byte("nameserver "+netrules.Forwarder.String()+"\n"))
	unix.Close(p[1])
	if err != nil {
		return nil, err
	}
	return append(ms, mount{kind: "--ro-bind-data", dest: dest, obj: object{fd: p[0]}}), nil
}

// missing names the folder root/parts when root doesn't exist yet: below the
// nearest existing parent, by that parent's filesystem.
func (s *setup) missing(path string, parts []string) (object, error) {
	existing := path
	for {
		existing = filepath.Dir(existing)
		fd, err := unix.Open(existing, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT {
			continue
		}
		if err != nil {
			return object{fd: -1}, err
		}
		obj, err := s.name(fd, existing)
		if err == nil {
			err = pseudo(fd, existing)
		}
		unix.Close(fd)
		if err != nil {
			return object{fd: -1}, err
		}
		rest := filepath.Join(append([]string{strings.TrimPrefix(path, existing)}, parts...)...)
		return object{fd: -1, path: filepath.Join(existing, rest), fs: fsName{obj.fs.dev, filepath.Join(obj.fs.path, rest)}}, nil
	}
}

// homeLinks refuses a harness whose path inside the box's home passes through
// a symbolic link the box left there: bubblewrap would follow it when it makes
// the mount point. Below another harness, the path is the user's own folder,
// not the box's.
func homeLinks(home, homePath, dest string, others []string) error {
	if !within(dest, homePath) {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(dest, homePath+"/"), "/")
	host, inside := home, homePath
	for _, part := range parts {
		host, inside = filepath.Join(host, part), filepath.Join(inside, part)
		if inside != dest && slices.Contains(others, inside) {
			return nil
		}
		info, err := os.Lstat(host)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("the box's home has a symbolic link at %s; remove it to start the box", inside)
		}
	}
	return nil
}

// homeLink requires that bubblewrap can make the link m in the box's home:
// no link on the way there, and nothing at its place but the same link, which
// an earlier start made.
func homeLink(home, homePath string, m mount, others []string) error {
	if err := homeLinks(home, homePath, filepath.Dir(m.dest), others); err != nil {
		return err
	}
	host := filepath.Join(home, strings.TrimPrefix(m.dest, homePath))
	if _, err := os.Lstat(host); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if target, err := os.Readlink(host); err != nil || target != m.src {
		return fmt.Errorf("the box's home has something else at %s; remove it to start the box", m.dest)
	}
	return nil
}

// arguments builds bubblewrap's argument list, and lists the descriptors it
// names.
func arguments(c Config, ms []mount) (args []string, fds []int) {
	args = []string{c.Bwrap,
		"--die-with-parent", "--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-cgroup-try",
		"--hostname", c.ID,
		"--clearenv", "--setenv", "HOME", c.Home, "--setenv", "PATH", systemPath}
	for _, m := range ms {
		switch {
		case m.obj.fd >= 0:
			args = append(args, m.kind, strconv.Itoa(m.obj.fd), m.dest)
			fds = append(fds, m.obj.fd)
		case m.kind == "--symlink":
			args = append(args, m.kind, m.src, m.dest)
		default:
			args = append(args, m.kind, m.dest)
		}
	}
	// /run stays as its mounts left it; the mounts below it keep their own
	// modes, and the rest of the root stays writable.
	args = append(args, "--remount-ro", "/run")
	if slices.ContainsFunc(ms, func(m mount) bool { return m.dest == BindDir }) {
		args = append(args, "--remount-ro", BindDir)
	}
	args = append(args, "--chdir", c.Home, "--", ProgramsDir+"/"+c.Program)
	return append(args, c.Args...), fds
}
