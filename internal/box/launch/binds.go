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

// A container box has bind mounts of the host's folders: each at BindDir and
// the folder's full path, read-only or read-write. It gives what the folder
// holds as it is: mounts inside it, sockets, FIFOs and file locks included.
//
// A bind mount that can't be made doesn't stop the box: it is left out, and
// the report says why.

// BindDir holds the bind mounts inside a box. It is a tmpfs of its own,
// read-only once they are made, so the box can't put files of its own beside
// them.
const BindDir = "/host"

// CheckStage is the launcher's argument for Check, which looks at one folder.
const CheckStage = "box-check"

// A FUSE or network filesystem can hang, and the hub waits 30 s for a start.
// So each step has one limit for all folders together: the look at them, and
// the search of other boxes. They add up to less.
const (
	checkTimeout = 8 * time.Second
	walkTimeout  = 8 * time.Second
)

// maxBinds is the most bind mounts a box has.
const maxBinds = 32

// Why a folder was left out.
const (
	FolderMissing   = "missing"
	FolderLink      = "link"      // a step of the path is a symbolic link
	FolderNotFolder = "not_folder"
	FolderDenied    = "denied"    // the user can't read it
	FolderProtected = "protected" // it holds or lies in what no box may read
	FolderBoxFile   = "box_file"  // it names a file that is also in another box
	FolderUnchecked = "unchecked" // its files with other names couldn't all be checked
	FolderSlow      = "slow"
	FolderFailed    = "failed"
)

// Bind is one bind mount of a box's list.
type Bind struct {
	Path  string `json:"path"`
	Write bool   `json:"write,omitempty"` // the box may change what is in it
}

// BindMount is what became of one bind mount at a box's start.
type BindMount struct {
	Bind
	Given  bool   `json:"given"`
	Why    string `json:"why,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// BindReport is what the launcher leaves for the hub, at BindReportPath.
type BindReport struct {
	// Invocation is systemd's ID of the unit's run that wrote the report.
	Invocation string      `json:"invocation"`
	Mounts     []BindMount `json:"mounts"`
	// Error says why the list of bind mounts couldn't be read.
	Error string `json:"error,omitempty"`
}

// BindReportPath is in the user's runtime folder, of which no box mounts
// anything.
func BindReportPath(runtime, id string) string {
	return filepath.Join(runtime, "noclip", "box-bind-mounts", id+".json")
}

// ReadBindMounts reads box id's bind mounts from configHome:
// noclip/box-bind-mounts/<id>.json. It is a file apart from the box's
// settings, so that a hub or launcher that doesn't know of bind mounts never
// reads it. No file means none.
func ReadBindMounts(configHome, id string) ([]Bind, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("invalid box ID %q", id)
	}
	var v struct {
		Mounts []Bind `json:"mounts"`
	}
	path, err := readPrivate(configHome, &v, fmt.Sprintf("box %s bind mounts", id), "noclip", "box-bind-mounts", id+".json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(v.Mounts) > maxBinds {
		return nil, fmt.Errorf("%s lists more than %d bind mounts", path, maxBinds)
	}
	for i, m := range v.Mounts {
		if err := cleanAbs("folder", m.Path); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if slices.ContainsFunc(v.Mounts[:i], func(other Bind) bool { return other.Path == m.Path }) {
			return nil, fmt.Errorf("%s: %s is listed twice", path, m.Path)
		}
	}
	return v.Mounts, nil
}

// binds checks c's bind mounts, leaving out what a box may not have or can't
// be given, and writes the report. It returns the mounts, a folder before
// those inside it.
func (s *setup) binds(c Config) (ms []mount) {
	report := BindReport{Invocation: os.Getenv("INVOCATION_ID"), Mounts: []BindMount{}, Error: c.BindMountsError}
	path := BindReportPath(c.Runtime, c.ID)
	if len(c.BindMounts) == 0 && c.BindMountsError == "" {
		os.Remove(path) // a report of an earlier start
		return nil
	}
	if c.BindMountsError != "" {
		fmt.Fprintf(os.Stderr, "the box starts without bind mounts: %s\n", c.BindMountsError)
	}
	for _, m := range slices.SortedFunc(slices.Values(c.BindMounts), func(a, b Bind) int { return strings.Compare(a.Path, b.Path) }) {
		report.Mounts = append(report.Mounts, BindMount{Bind: m, Given: true})
	}
	ms = s.checkAll(c, &report)
	if err := writeReport(path, report); err != nil {
		// The hub couldn't tell what the box has, so it gets nothing.
		fmt.Fprintf(os.Stderr, "the box starts without bind mounts: %v\n", err)
		return nil
	}
	if len(ms) > 0 {
		ms = slices.Insert(ms, 0, mount{kind: "--tmpfs", dest: BindDir, obj: object{fd: -1}})
	}
	return ms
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
func (s *setup) checkAll(c Config, report *BindReport) (ms []mount) {
	// What a box may only read, and what it may also write.
	var read, write []string
	for _, p := range s.g.forBinds(c.BindExempt).paths {
		read = append(read, p.names[0])
	}
	for _, p := range s.g.paths {
		write = append(write, p.names[0])
	}
	type result struct {
		fd int
		checked
	}
	results := make([]result, len(report.Mounts))
	deadline := time.Now().Add(checkTimeout)
	var wg sync.WaitGroup
	for i, f := range report.Mounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			protected := read
			if f.Write {
				protected = write
			}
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
		f := &report.Mounts[i]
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
			f.Given, f.Why, f.Detail = false, r.Why, r.Detail
			fmt.Fprintf(os.Stderr, "bind mount %s is left out (%s): %s\n", f.Path, r.Why, r.Detail)
			continue
		}
		obj := object{fd: r.fd, path: f.Path}
		kind := "--ro-bind-fd"
		if f.Write {
			kind = "--bind-fd"
		}
		ms = append(ms, mount{kind: kind, src: f.Path, dest: BindDir + f.Path, obj: obj})
	}
	return ms
}

// forBinds is g without the paths that a read-only bind mount may hold though
// no other mount may. exempt are those paths; an entry inside the first of them,
// herdr's folder, such as its socket, goes too.
func (g *guard) forBinds(exempt []string) *guard {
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
			if err := MoveAway(tree); err != nil {
				fmt.Fprintf(os.Stderr, "a process stuck in a folder stays with the box, whose stop will wait for it: %v\n", err)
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

// MoveAway puts processes that survived a kill into a separate scope,
// so that stopping the caller’s unit doesn't wait for a filesystem. The launcher
// shares the host's process IDs (pasta runs with --no-pidns). The scope ends
// with the processes.
func MoveAway(pids []int) error {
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
	fd, got := checkBind(g, ask.Path)
	if got.Why == "" {
		if err := unix.Sendmsg(3, []byte{0}, unix.UnixRights(fd), nil, 0); err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(got)
}

// checkBind opens a folder, following no link, and checks it.
func checkBind(g *guard, path string) (fd int, got checked) {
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
	if err := errors.Join(pseudo(fd, path), interfaces("bind mount", obj.path),
		g.check([]string{path, obj.path}, obj.fs, obj.info, nil)); err != nil {
		return out(FolderProtected, err)
	}
	// What is mounted inside comes along, so it has to pass too.
	for _, m := range beneath(g.table, obj.path) {
		if err := errors.Join(interfaces("mount inside", m.point), pseudoAt(m.point),
			g.check([]string{m.point}, fsName{m.dev, m.root}, nil, nil)); err != nil {
			return out(FolderProtected, err)
		}
	}
	linked, err := linkedFiles("/proc/self/fd/" + strconv.Itoa(fd) + "/.")
	if err != nil {
		return out(FolderUnchecked, err)
	}
	return fd, checked{Linked: linked}
}

// pseudoAt is pseudo for what is at path. What the user can't open, the box
// can't either.
func pseudoAt(path string) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOENT) {
		return nil
	} else if err != nil {
		return err
	}
	defer unix.Close(fd)
	return pseudo(fd, path)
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
// have. A folder holding a second name of one would give the box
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

func writeReport(path string, r BindReport) error {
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
