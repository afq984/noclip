package launch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// The launcher's arguments for Probe, run inside a trial box, and for Check,
// which looks at one picked folder.
const (
	ProbeStage = "box-probe"
	CheckStage = "box-check"
)

// bash closes the folders' descriptors before the box's program starts.
const bash = "/usr/bin/bash"

// A FUSE or network filesystem can hang, and the hub waits 30 s for a start.
// So each step with the folders has one limit for all of them together: the
// check of the overlay, the look at the folders, the search of other boxes,
// and the trials. They add up to less.
const (
	probeTimeout = 4 * time.Second
	checkTimeout = 8 * time.Second
	walkTimeout  = 8 * time.Second
	trialTimeout = 4 * time.Second
)

// maxPicks is the most folders a box reads.
const maxPicks = 32

// Why a folder was left out.
const (
	FolderMissing   = "missing"
	FolderLink      = "link"      // a step of the path is a symbolic link
	FolderNotFolder = "not_folder"
	FolderDenied    = "denied"    // the user can't read it
	FolderProtected = "protected" // it holds or lies in what no box may read
	FolderMount     = "mount"     // another filesystem is mounted inside it
	FolderBoxFile   = "box_file"  // it names a file that is also in another box
	FolderUnchecked = "unchecked" // its files with other names couldn't all be checked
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
	if len(v.Folders) > maxPicks {
		return nil, fmt.Errorf("%s lists more than %d folders", path, maxPicks)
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
	if err := probeOverlay(c, filepath.Join(dir, c.ID+".probe"), empty, time.Now().Add(probeTimeout)); err != nil {
		all(FolderUnsafe, err)
		return nil, ""
	}
	ok = s.checkAll(c, &report, leave)
	// All together first, as most starts have nothing to leave out; then each
	// by itself, and those that pass together once more.
	deadline := time.Now().Add(trialTimeout)
	if len(ok) == 0 || trial(c, empty, ok, deadline) == nil {
		return ok, empty
	}
	errs := make([]error, len(ok))
	var wg sync.WaitGroup
	for i, p := range ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = trial(c, empty, []picked{p}, deadline)
		}()
	}
	wg.Wait()
	var passed []picked
	for i, p := range ok {
		if errs[i] == nil {
			passed = append(passed, p)
			continue
		}
		j := slices.IndexFunc(report.Folders, func(f Folder) bool { return f.Path == p.path })
		leave(&report.Folders[j], failure(errs[i]), errs[i])
	}
	ok = passed
	if len(ok) > 0 {
		if err := trial(c, empty, ok, deadline); err != nil {
			all(failure(err), err)
		}
	}
	return ok, empty
}

// errSlow is a folder's answer not coming within the limit.
var errSlow = errors.New("no answer in time")

func failure(err error) string {
	if errors.Is(err, errSlow) {
		return FolderSlow
	}
	return FolderFailed
}

// checkAll checks the report's folders side by side, each in a process of its
// own, and then looks in other boxes for those of their files that have more
// than one name. It returns the folders that passed, open.
func (s *setup) checkAll(c Config, report *Report, leave func(*Folder, string, error)) (ok []picked) {
	var protected []string
	for _, p := range s.g.forPicks(c.PickExempt).paths {
		protected = append(protected, p.names[0])
	}
	type result struct {
		fd int
		checked
	}
	results := make([]result, len(report.Folders))
	deadline := time.Now().Add(checkTimeout)
	var wg sync.WaitGroup
	for i, f := range report.Folders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fd, r := checkFolder(checking{f.Path, protected}, deadline)
			results[i] = result{fd, r}
		}()
	}
	wg.Wait()

	linked := map[inode]bool{}
	for _, r := range results {
		for _, f := range r.Linked {
			linked[f] = true
		}
	}
	var others map[inode]string
	var unread error
	if len(linked) > 0 {
		others, unread = inBoxes(c, s.g.states.names[1], linked, time.Now().Add(walkTimeout))
	}
	for i, r := range results {
		f := &report.Folders[i]
		if r.Why == "" {
			s.opened = append(s.opened, r.fd)
			for _, file := range r.Linked {
				if other, found := others[file]; found {
					r.Why, r.Detail = FolderBoxFile, "it holds a second name of another box's file "+other
					break
				}
			}
			if r.Why == "" && unread != nil && len(r.Linked) > 0 {
				r.Why, r.Detail = FolderUnchecked, unread.Error()
			}
		}
		if r.Why != "" {
			leave(f, r.Why, errors.New(r.Detail))
			continue
		}
		ok = append(ok, picked{f.Path, r.fd})
	}
	return ok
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

type inode struct {
	Dev, Ino uint64
}

// checking is what Check is asked: a folder, and the paths it may not reach.
type checking struct {
	Path      string
	Protected []string
}

// checked is its answer. A Why that isn't empty leaves the folder out; else
// Linked lists the files in it that have more than one name.
type checked struct {
	Why, Detail string
	Linked      []inode
}

// runUntil starts cmd and waits for it until deadline. A process stuck in a
// filesystem can't always be killed, and is then left behind: that is why the
// folders are looked at by other processes than the launcher, which can't exec
// while a thread of its own is stuck.
func runUntil(cmd *exec.Cmd, deadline time.Time) error {
	var errs strings.Builder
	cmd.Stderr = &errs
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(errs.String()))
		}
		return nil
	case <-time.After(time.Until(deadline)):
		// Its children are looked up first, as killing it orphans them.
		tree := descendants(cmd.Process.Pid)
		cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(killWait):
			if err := moveAway(tree); err != nil {
				fmt.Fprintf(os.Stderr, "a process stuck in a picked folder stays with the box, whose stop will wait for it: %v\n", err)
			}
		}
		return errSlow
	}
}

// killWait is how long a killed process has to end before it counts as stuck.
const killWait = 200 * time.Millisecond

// busctl is systemd's D-Bus client.
var busctl = "/usr/bin/busctl"

// descendants lists pid and the processes below it.
func descendants(pid int) []int {
	all := []int{pid}
	for i := 0; i < len(all); i++ {
		tasks, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", all[i]))
		for _, t := range tasks {
			b, _ := os.ReadFile(t)
			for _, f := range strings.Fields(string(b)) {
				if child, err := strconv.Atoi(f); err == nil {
					all = append(all, child)
				}
			}
		}
	}
	return all
}

// moveAway puts processes that a kill didn't end into a scope of their own,
// so that stopping the box's unit doesn't wait for a filesystem. The launcher
// shares the host's process IDs (pasta runs with --no-pidns). The scope ends
// with the processes.
func moveAway(pids []int) error {
	var alive []string
	for _, pid := range pids {
		if unix.Kill(pid, 0) == nil {
			alive = append(alive, strconv.Itoa(pid))
		}
	}
	if len(alive) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	args := append([]string{"--user", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager", "StartTransientUnit", "ssa(sv)a(sa(sv))",
		"noclip-stuck-" + alive[0] + ".scope", "fail", "1", "PIDs", "au", strconv.Itoa(len(alive))}, alive...)
	out, err := exec.CommandContext(ctx, busctl, append(args, "0")...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// checkFolder runs Check in a process of its own, which answers on its output
// and passes the open folder over a socket.
func checkFolder(ask checking, deadline time.Time) (fd int, got checked) {
	fail := func(why string, err error) (int, checked) { return -1, checked{Why: why, Detail: err.Error()} }
	exe, err := os.Executable()
	if err != nil {
		return fail(FolderFailed, err)
	}
	in, err := json.Marshal(ask)
	if err != nil {
		return fail(FolderFailed, err)
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fail(FolderFailed, err)
	}
	defer unix.Close(pair[0])
	theirs := os.NewFile(uintptr(pair[1]), "socket")
	defer theirs.Close()
	cmd := exec.Command(exe, CheckStage)
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.ExtraFiles = bytes.NewReader(in), &out, []*os.File{theirs}
	if err := runUntil(cmd, deadline); err != nil {
		return fail(failure(err), err)
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		return fail(FolderFailed, err)
	}
	if got.Why != "" {
		return -1, got
	}
	rights := make([]byte, unix.CmsgSpace(4))
	_, n, _, _, err := unix.Recvmsg(pair[0], make([]byte, 1), rights, unix.MSG_DONTWAIT|unix.MSG_CMSG_CLOEXEC)
	if err != nil {
		return fail(FolderFailed, err)
	}
	messages, err := unix.ParseSocketControlMessage(rights[:n])
	if err != nil || len(messages) != 1 {
		return fail(FolderFailed, fmt.Errorf("no folder came back: %v", err))
	}
	fds, err := unix.ParseUnixRights(&messages[0])
	if err != nil || len(fds) != 1 {
		return fail(FolderFailed, fmt.Errorf("no folder came back: %v", err))
	}
	return fds[0], got
}

// Check is the launcher's look at one folder: it reads what is asked from in,
// writes the answer to out and passes the open folder to the socket on
// descriptor 3.
func Check(in io.Reader, out io.Writer) error {
	var ask checking
	if err := json.NewDecoder(in).Decode(&ask); err != nil {
		return err
	}
	table, err := mountTable()
	if err != nil {
		return err
	}
	g := &guard{table: table}
	for _, p := range ask.Protected {
		if _, err := g.add(p); err != nil {
			return err
		}
	}
	fd, got := checkPick(g, ask.Path)
	if got.Why == "" {
		if err := unix.Sendmsg(3, []byte{0}, unix.UnixRights(fd), nil, 0); err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(got)
}

// checkPick opens a picked folder, following no link, and checks it.
func checkPick(g *guard, path string) (fd int, got checked) {
	out := func(why string, err error) (int, checked) {
		if fd >= 0 {
			unix.Close(fd)
		}
		return -1, checked{Why: why, Detail: err.Error()}
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	switch {
	case errors.Is(err, unix.ENOENT):
		return out(FolderMissing, err)
	case errors.Is(err, unix.ELOOP):
		return out(FolderLink, err)
	case errors.Is(err, unix.ENOTDIR):
		return out(FolderNotFolder, err)
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return out(FolderDenied, err)
	case err != nil:
		return out(FolderFailed, err)
	}
	read, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return out(FolderDenied, err)
	}
	unix.Close(read)
	obj, err := (&setup{g: g}).name(fd, path)
	if err != nil {
		return out(FolderFailed, err)
	}
	if err := errors.Join(pseudo(fd, path), interfaces("picked folder", obj.path),
		g.check([]string{path, obj.path}, obj.fs, obj.info, nil)); err != nil {
		return out(FolderProtected, err)
	}
	if under := beneath(g.table, obj.path); len(under) > 0 {
		return out(FolderMount, fmt.Errorf("%s is mounted inside it", under[0].point))
	}
	linked, err := linkedFiles("/proc/self/fd/" + strconv.Itoa(fd) + "/.")
	if err != nil {
		return out(FolderUnchecked, err)
	}
	return fd, checked{Linked: linked}
}

// linkedFiles lists the files under folder that have more than one name. What
// the user can't read, the box can't either.
func linkedFiles(folder string) (linked []inode, err error) {
	seen := map[inode]bool{}
	err = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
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
		if st := info.Sys().(*syscall.Stat_t); st.Nlink > 1 {
			if k := (inode{st.Dev, st.Ino}); !seen[k] {
				seen[k] = true
				linked = append(linked, k)
			}
		}
		return nil
	})
	return linked, err
}

// inBoxes finds which of the wanted files other boxes' homes and journals
// have. A picked folder holding a second name of one would give the box
// another box's file: a hard link somebody on the host made, as `git clone` of
// a repository in a box's home does. journals is the state folder. The search
// goes on past what can't be read, which a box can make in its own home, and
// reports it: only folders with files of more than one name then wait for it.
func inBoxes(c Config, journals string, wanted map[inode]bool, deadline time.Time) (found map[inode]string, unread error) {
	found = map[inode]string{}
	note := func(err error) {
		if unread == nil {
			unread = err
		}
	}
	for _, root := range []string{filepath.Join(c.Data, "boxes"), filepath.Join(journals, "boxes")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case time.Now().After(deadline):
				return fmt.Errorf("other boxes weren't searched within %v", walkTimeout)
			case errors.Is(err, fs.ErrNotExist): // running boxes delete files
				return nil
			case err != nil:
				note(err)
				return nil
			case d.IsDir():
				if path == filepath.Join(root, c.ID) {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					note(err)
				}
				return nil
			}
			st := info.Sys().(*syscall.Stat_t)
			if k := (inode{st.Dev, st.Ino}); wanted[k] {
				found[k] = path
			}
			return nil
		})
		if err != nil {
			note(err)
		}
	}
	return found, unread
}

// sandbox runs args in a throwaway bubblewrap that has the system folders and
// the given mounts, with fds as descriptors 3 and up.
func sandbox(c Config, deadline time.Time, mounts []string, fds []int, args ...string) error {
	argv := []string{"--unshare-user", "--unshare-pid", "--die-with-parent"}
	for _, p := range SystemFolders {
		argv = append(argv, "--ro-bind-try", p, p)
	}
	argv = append(argv, "--proc", "/proc", "--dev", "/dev")
	argv = append(append(append(argv, mounts...), "--"), args...)
	cmd := exec.Command(c.Bwrap, argv...)
	for _, fd := range fds {
		dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 4)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(dup), "folder")
		defer f.Close()
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
	return runUntil(cmd, deadline)
}

// trial makes the overlays of folders once, before the box's own bubblewrap,
// which would end over one it can't make, and runs the command the box
// process is run by, with true in its place.
func trial(c Config, empty string, folders []picked, deadline time.Time) error {
	var as []picked
	var fds []int
	for i, p := range folders {
		as = append(as, picked{p.path, 3 + i})
		fds = append(fds, p.fd)
	}
	mounts, _, command := pickedArguments(as, empty, []string{"/usr/bin/true"})
	return sandbox(c, deadline, mounts, fds, command...)
}

// probeOverlay tries, with a socket and a FIFO of the launcher's own, that an
// overlay on this computer cuts both off from the programs behind them.
func probeOverlay(c Config, dir, empty string, deadline time.Time) error {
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
	return sandbox(c, deadline, mounts, nil, "/probe", ProbeStage, PickedDir)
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
