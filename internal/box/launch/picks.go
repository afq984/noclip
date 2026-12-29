package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A box can read the folders the user picked, at PickedDir and the folder's
// full path, each through a read-only overlay. A plain bind mount is never
// used: through one, a box could connect to a socket or a FIFO that a program
// on the host listens on. An overlay has inodes of its own, so nothing listens
// there. The box sees the folder as it was when it first looked at each name;
// changes on the host may not show until the box's next start.
//
// A folder never stops the box: one that can't be given is left out, and the
// report says why.

// PickedDir holds the picked folders inside a box. It is a tmpfs of its own,
// read-only once they are mounted, so the box can't put its own files there.
const PickedDir = "/host"

// ProbeStage is the launcher's argument for Probe, run inside a trial box.
const ProbeStage = "box-probe"

// bash closes the folders' descriptors before the box's program starts.
const bash = "/usr/bin/bash"

// pickTimeout bounds what is done with one folder before the box starts: a
// FUSE or network filesystem can hang.
var pickTimeout = 10 * time.Second

// Why a folder was left out.
const (
	FolderMissing   = "missing"
	FolderLink      = "link"      // a step of the path is a symbolic link
	FolderNotFolder = "not_folder"
	FolderDenied    = "denied"    // the user can't read it
	FolderProtected = "protected" // it holds or lies in what no box may read
	FolderMount     = "mount"     // another filesystem is mounted inside it
	FolderBoxFile   = "box_file"  // it names a file that is also in another box
	FolderSlow      = "slow"
	FolderFailed    = "failed" // no overlay could be made of it
	FolderUnsafe    = "unsafe" // the overlay didn't cut off sockets and FIFOs
)

// Folder is what became of one picked folder at a box's start.
type Folder struct {
	Path   string `json:"path"`
	Given  bool   `json:"given"`
	Why    string `json:"why,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Report is what the launcher leaves for the hub, at ReportPath.
type Report struct {
	// Invocation is systemd's ID of the unit's run that wrote the report.
	Invocation string   `json:"invocation"`
	Folders    []Folder `json:"folders"`
	// Error says why the list of folders couldn't be read.
	Error string `json:"error,omitempty"`
}

// ReportPath is in the user's runtime folder, of which no box mounts anything.
func ReportPath(runtime, id string) string {
	return filepath.Join(runtime, "noclip", "box-folders", id+".json")
}

// ReadFolders reads box id's picked folders from configHome:
// noclip/box-folders/<id>.json. It is a file apart from the box's settings, so
// that a hub or launcher that doesn't know of folders never reads it. No file
// means no folders.
func ReadFolders(configHome, id string) ([]string, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("invalid box ID %q", id)
	}
	var v struct {
		Folders []string `json:"folders"`
	}
	path, err := readPrivate(configHome, &v, fmt.Sprintf("box %s folders", id), "noclip", "box-folders", id+".json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for i, p := range v.Folders {
		if err := cleanAbs("folder", p); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if slices.Contains(v.Folders[:i], p) {
			return nil, fmt.Errorf("%s: folder %s is listed twice", path, p)
		}
	}
	return v.Folders, nil
}

// picked is a folder that passed the checks: fd is the open folder.
type picked struct {
	path string
	fd   int
}

// overlayArgs mounts a read-only overlay of the folder src at dest. overlayfs
// wants two layers, so an empty folder lies below.
func overlayArgs(src, empty, dest string) []string {
	return []string{"--overlay-src", src, "--overlay-src", empty, "--ro-overlay", dest}
}

// picks checks c's picked folders, leaving out what a box may not have or
// can't be given, and writes the report. It returns the folders to mount, in
// an order that puts a folder before those inside it, and the empty folder.
func (s *setup) picks(c Config) (ok []picked, empty string) {
	report := Report{Invocation: os.Getenv("INVOCATION_ID"), Folders: []Folder{}, Error: c.FoldersError}
	path := ReportPath(c.Runtime, c.ID)
	if len(c.Picks) == 0 && c.FoldersError == "" {
		os.Remove(path) // a report of an earlier start
		return nil, ""
	}
	leave := func(f *Folder, why string, err error) {
		f.Given, f.Why = false, why
		if err != nil {
			f.Detail = err.Error()
		}
		fmt.Fprintf(os.Stderr, "picked folder %s is left out (%s): %v\n", f.Path, why, err)
	}
	if c.FoldersError != "" {
		fmt.Fprintf(os.Stderr, "the box starts without picked folders: %s\n", c.FoldersError)
	}

	for _, p := range slices.Sorted(slices.Values(c.Picks)) {
		report.Folders = append(report.Folders, Folder{Path: p, Given: true})
	}
	all := func(why string, err error) {
		for i := range report.Folders {
			if report.Folders[i].Given {
				leave(&report.Folders[i], why, err)
			}
		}
		ok = nil
	}
	defer func() {
		if err := writeReport(path, report); err != nil {
			// The hub couldn't tell what the box has, so it gets nothing.
			fmt.Fprintf(os.Stderr, "the box starts without picked folders: %v\n", err)
			ok = nil
		}
	}()
	if len(c.Picks) == 0 {
		return nil, ""
	}

	dir := filepath.Dir(path)
	empty = filepath.Join(dir, c.ID+".empty")
	if err := emptyFolder(empty); err != nil {
		all(FolderFailed, err)
		return nil, ""
	}
	if err := probeOverlay(c, filepath.Join(dir, c.ID+".probe"), empty); err != nil {
		all(FolderUnsafe, err)
		return nil, ""
	}
	g := s.g.forPicks(c.PickExempt)
	shared, err := boxFiles(c, s.g.states.names[1])
	if err != nil {
		all(FolderBoxFile, fmt.Errorf("can't tell which files of other boxes have names elsewhere: %w", err))
		return nil, ""
	}
	for i := range report.Folders {
		f := &report.Folders[i]
		fd, why, err := timed(func() (int, string, error) { return checkPick(g, f.Path, shared) })
		if why != "" {
			leave(f, why, err)
			continue
		}
		s.opened = append(s.opened, fd)
		ok = append(ok, picked{f.Path, fd})
	}
	// All together first, as most starts have nothing to leave out; then each
	// by itself, and those that pass together once more.
	if len(ok) == 0 || trial(c, empty, ok) == nil {
		return ok, empty
	}
	ok = slices.DeleteFunc(ok, func(p picked) bool {
		err := trial(c, empty, []picked{p})
		if err != nil {
			i := slices.IndexFunc(report.Folders, func(f Folder) bool { return f.Path == p.path })
			leave(&report.Folders[i], FolderFailed, err)
		}
		return err != nil
	})
	if len(ok) > 0 {
		if err := trial(c, empty, ok); err != nil {
			all(FolderFailed, err)
		}
	}
	return ok, empty
}

// forPicks is g without the paths that only a plain mount would give away:
// sockets that an overlay cuts off, and folders that only writing could
// misuse. exempt are those paths; an entry inside the first of them, herdr's
// folder, such as its socket, goes too.
func (g *guard) forPicks(exempt []string) *guard {
	out := &guard{table: g.table, runtime: g.runtime, homes: g.homes, states: g.states}
	for _, p := range g.paths {
		own := p == g.runtime || p == g.homes || p == g.states
		if !own && len(exempt) > 0 && (slices.Contains(exempt, p.names[0]) || within(p.names[0], exempt[0])) {
			continue
		}
		out.paths = append(out.paths, p)
	}
	return out
}

// timed runs f, and gives up on it after pickTimeout. What f opens after that
// stays open in this process, and closes at the exec.
func timed(f func() (int, string, error)) (int, string, error) {
	type result struct {
		fd  int
		why string
		err error
	}
	done := make(chan result, 1)
	go func() {
		fd, why, err := f()
		done <- result{fd, why, err}
	}()
	select {
	case r := <-done:
		return r.fd, r.why, r.err
	case <-time.After(pickTimeout):
		return -1, FolderSlow, fmt.Errorf("no answer in %v", pickTimeout)
	}
}

type inode struct{ dev, ino uint64 }

// checkPick opens a picked folder, following no link, and checks it. A why
// that isn't empty leaves it out.
func checkPick(g *guard, path string, shared map[inode]string) (fd int, why string, err error) {
	fd, err = unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	switch {
	case errors.Is(err, unix.ENOENT):
		return -1, FolderMissing, err
	case errors.Is(err, unix.ELOOP):
		return -1, FolderLink, err
	case errors.Is(err, unix.ENOTDIR):
		return -1, FolderNotFolder, err
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return -1, FolderDenied, err
	case err != nil:
		return -1, FolderFailed, err
	}
	leave := func(why string, err error) (int, string, error) {
		unix.Close(fd)
		return -1, why, err
	}
	read, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return leave(FolderDenied, err)
	}
	unix.Close(read)
	obj, err := (&setup{g: g}).name(fd, path)
	if err != nil {
		return leave(FolderFailed, err)
	}
	if err := errors.Join(pseudo(fd, path), interfaces("picked folder", obj.path),
		g.check([]string{path, obj.path}, obj.fs, obj.info, nil)); err != nil {
		return leave(FolderProtected, err)
	}
	if under := beneath(g.table, obj.path); len(under) > 0 {
		return leave(FolderMount, fmt.Errorf("%s is mounted inside it", under[0].point))
	}
	if len(shared) > 0 {
		if err := holds(obj.path, shared); err != nil {
			return leave(FolderBoxFile, err)
		}
	}
	return fd, "", nil
}

// boxFiles lists the files in other boxes' homes and journals that have a name
// outside them: a hard link somebody on the host made, as `git clone` of a
// repository in a box's home does. A picked folder holding that name would
// give the box another box's file. journals is the state folder.
func boxFiles(c Config, journals string) (map[inode]string, error) {
	type file struct {
		names, links uint64
		path         string
	}
	found := map[inode]*file{}
	for _, root := range []string{filepath.Join(c.Data, "boxes"), filepath.Join(journals, "boxes")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, fs.ErrNotExist): // running boxes delete files
				return nil
			case err != nil:
				return err
			case d.IsDir():
				if path == filepath.Join(root, c.ID) {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			} else if err != nil {
				return err
			}
			if st := info.Sys().(*syscall.Stat_t); st.Nlink > 1 {
				k := inode{st.Dev, st.Ino}
				if found[k] == nil {
					found[k] = &file{links: uint64(st.Nlink), path: path}
				}
				found[k].names++
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	shared := map[inode]string{}
	for k, f := range found {
		if f.names < f.links {
			shared[k] = f.path
		}
	}
	return shared, nil
}

// holds refuses a folder with a name of one of the shared files. What the
// user can't read, the box can't either.
func holds(folder string, shared map[inode]string) error {
	return filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
			return nil
		case err != nil:
			return err
		case d.IsDir():
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		if other, ok := shared[inode{st.Dev, st.Ino}]; ok {
			return fmt.Errorf("%s is the same file as %s, another box's", path, other)
		}
		return nil
	})
}

// sandbox runs args in a throwaway bubblewrap that has the system folders and
// the given mounts, with fds as descriptors 3 and up.
func sandbox(c Config, mounts []string, fds []int, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), pickTimeout)
	defer cancel()
	argv := []string{"--unshare-user", "--unshare-pid", "--die-with-parent"}
	for _, p := range SystemFolders {
		argv = append(argv, "--ro-bind-try", p, p)
	}
	argv = append(argv, "--proc", "/proc", "--dev", "/dev")
	argv = append(append(append(argv, mounts...), "--"), args...)
	cmd := exec.CommandContext(ctx, c.Bwrap, argv...)
	for _, fd := range fds {
		dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 4)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(dup), "folder")
		defer f.Close()
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
	var out strings.Builder
	cmd.Stderr = &out
	cmd.WaitDelay = time.Second
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
		}
		return nil
	case <-time.After(pickTimeout + 2*time.Second):
		return fmt.Errorf("no answer in %v", pickTimeout)
	}
}

// trial makes the overlays of folders once, before the box's own bubblewrap,
// which would end over one it can't make.
func trial(c Config, empty string, folders []picked) error {
	var mounts []string
	var fds []int
	for i, p := range folders {
		mounts = append(mounts, overlayArgs("/proc/self/fd/"+strconv.Itoa(3+i), empty, PickedDir+p.path)...)
		fds = append(fds, p.fd)
	}
	return sandbox(c, mounts, fds, "/usr/bin/true")
}

// probeOverlay tries, with a socket and a FIFO of the launcher's own, that an
// overlay on this computer cuts both off from the programs behind them.
func probeOverlay(c Config, dir, empty string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	d, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(d)
	sock, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(sock)
	// By the open folder, as the path may be too long for a socket address.
	if err := unix.Bind(sock, &unix.SockaddrUnix{Name: "/proc/self/fd/" + strconv.Itoa(d) + "/s"}); err != nil {
		return err
	}
	if err := unix.Listen(sock, 1); err != nil {
		return err
	}
	if err := unix.Mkfifoat(d, "p", 0600); err != nil {
		return err
	}
	reader, err := unix.Openat(d, "p", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(reader)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mounts := append(overlayArgs(dir, empty, PickedDir), "--ro-bind", exe, "/probe")
	return sandbox(c, mounts, nil, "/probe", ProbeStage, PickedDir)
}

// Probe succeeds only if neither the socket s nor the FIFO p in dir leads to
// anyone.
func Probe(dir string) error {
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Connect(fd, &unix.SockaddrUnix{Name: filepath.Join(dir, "s")}); err != unix.ECONNREFUSED {
		return fmt.Errorf("connecting to the socket: %v, want it refused", err)
	}
	w, err := unix.Open(filepath.Join(dir, "p"), unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == nil {
		unix.Close(w)
	}
	if err != unix.ENXIO {
		return fmt.Errorf("opening the FIFO: %v, want no reader", err)
	}
	return nil
}

// emptyFolder makes, or finds, an empty folder at path.
func emptyFolder(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err == nil && len(entries) > 0 {
		err = fmt.Errorf("%s isn't empty", path)
	}
	return err
}

func writeReport(path string, r Report) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", b, 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// pickedArguments mounts the picked folders, then runs command with their
// descriptors closed: bubblewrap leaves open what an overlay was made from,
// and through one a box would reach the folder itself, sockets and all.
func pickedArguments(folders []picked, empty string, command []string) (args []string, fds []int, run []string) {
	if len(folders) == 0 {
		return nil, nil, command
	}
	args = []string{"--tmpfs", PickedDir}
	var script strings.Builder
	for _, p := range folders {
		args = append(args, overlayArgs("/proc/self/fd/"+strconv.Itoa(p.fd), empty, PickedDir+p.path)...)
		fds = append(fds, p.fd)
		fmt.Fprintf(&script, "exec %d<&-; ", p.fd)
	}
	// env takes out what bash put into the environment.
	script.WriteString(`exec /usr/bin/env -u SHLVL -u _ "$0" "$@"`)
	args = append(args, "--remount-ro", PickedDir)
	return args, fds, append([]string{bash, "--norc", "--noprofile", "-p", "-c", script.String()}, command...)
}
