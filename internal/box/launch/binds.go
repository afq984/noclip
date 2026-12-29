package launch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
// So the look at the folders has one limit for all of them together.
const checkTimeout = 8 * time.Second

// MaxBinds is the most bind mounts a box has.
const MaxBinds = 32

// Why a folder was left out.
const (
	FolderMissing   = "missing"
	FolderLink      = "link" // a step of the path is a symbolic link
	FolderNotFolder = "not_folder"
	FolderDenied    = "denied"    // the user can't read it
	FolderProtected = "protected" // it holds or lies in what no box may read
	FolderNested    = "nested"    // it lies in another of the box's bind mounts
	FolderSlow      = "slow"
	FolderFailed    = "failed"
)

// One listed folder can't lie in another, for now: the inner mount point would
// be made through the outer folder's own files, where whoever may write there
// can put a link that leads the mount elsewhere, or move the folder away so
// that a read-only one is writable at the next start.

// ownPlaces are noclip's own on this computer, which no bind mount may reach,
// beside those that c.Protected names.
func (c Config) ownPlaces() []string {
	return []string{c.Data, c.State, filepath.Join(c.Home, ".local/bin/noclip"), filepath.Join(c.Home, ".cache/noclip")}
}

// Bind is one bind mount of a box's list.
type Bind struct {
	Path  string `json:"path"`
	Write bool   `json:"write,omitempty"` // the box may change what is in it
	// Keys are the folders known to hold logins that it is, holds or lies in,
	// as they were when it was added. The launcher doesn't read them.
	Keys []string `json:"keys,omitempty"`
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
	return filepath.Join(runtime, "noclip", "box-bind-reports", id+".json")
}

// ReadBindReport reads what the last start of box id left under runtime. A
// start of a box without bind mounts leaves nothing: an empty report.
func ReadBindReport(runtime, id string) (BindReport, error) {
	var r BindReport
	b, err := os.ReadFile(BindReportPath(runtime, id))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	} else if err != nil {
		return r, err
	}
	err = json.Unmarshal(b, &r)
	return r, err
}

// BindExemptions are what a bind mount may hold, though no other mount may:
// the user gives the folder knowing what a box can do with it. herdr's folder
// comes first, for the entries inside it.
func BindExemptions(configHome, dataHome string) []string {
	return []string{filepath.Join(configHome, "herdr"), filepath.Join(configHome, "systemd"),
		filepath.Join(dataHome, "systemd"), filepath.Join(configHome, "environment.d")}
}

var syncDir = (*os.File).Sync // a test fails it

// WriteBindMounts replaces box id's list of bind mounts under configHome.
func WriteBindMounts(configHome, id string, mounts []Bind) error {
	if !ValidID(id) || len(mounts) > MaxBinds {
		return fmt.Errorf("invalid bind mounts for box %q", id)
	}
	dir := filepath.Join(configHome, "noclip", "box-bind-mounts")
	path := filepath.Join(dir, id+".json")
	var b []byte
	if len(mounts) > 0 {
		var err error
		if b, err = json.Marshal(struct {
			Mounts []Bind `json:"mounts"`
		}{mounts}); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	// Opened before anything changes: an error after that would report as
	// failed what the list already says.
	d, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) && len(mounts) == 0 {
		return nil
	} else if err != nil {
		return err
	}
	defer d.Close()
	if len(mounts) == 0 {
		if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	} else {
		// Synced before it replaces the list: after a power loss an empty one
		// couldn't be read, and so couldn't be changed either.
		f, err := os.OpenFile(path+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(b)
		if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
			return err
		}
		if err := os.Rename(path+".new", path); err != nil {
			return err
		}
	}
	// The change is in force. Should a power loss undo it, the list is the old
	// one, whole.
	if err := syncDir(d); err != nil {
		log.Printf("box %s: its bind mounts are changed, but may not survive a power loss: %v", id, err)
	}
	return nil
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
	if len(v.Mounts) > MaxBinds {
		return nil, fmt.Errorf("%s lists more than %d bind mounts", path, MaxBinds)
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
// those inside it. It fails the start only if an earlier start's report can't
// be removed: the hub would take that for what this box has.
func (s *setup) binds(c Config) (ms []mount, err error) {
	report := BindReport{Invocation: os.Getenv("INVOCATION_ID"), Mounts: []BindMount{}, Error: c.BindMountsError}
	path := BindReportPath(c.Runtime, c.ID)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the last start's report of bind mounts can't be removed: %w", err)
	}
	if len(c.BindMounts) == 0 && c.BindMountsError == "" {
		return nil, nil
	}
	if c.BindMountsError != "" {
		fmt.Fprintf(os.Stderr, "the box starts without bind mounts: %s\n", c.BindMountsError)
	}
	for _, m := range slices.SortedFunc(slices.Values(c.BindMounts), func(a, b Bind) int { return strings.Compare(a.Path, b.Path) }) {
		b := BindMount{Bind: m, Given: true}
		if i := slices.IndexFunc(c.BindMounts, func(o Bind) bool { return o.Path != m.Path && within(m.Path, o.Path) }); i >= 0 {
			b.Given, b.Why, b.Detail = false, FolderNested, "it lies in the bind mount "+c.BindMounts[i].Path
			fmt.Fprintf(os.Stderr, "bind mount %s is left out: %s\n", b.Path, b.Detail)
		}
		report.Mounts = append(report.Mounts, b)
	}
	ms = s.checkAll(c, &report)
	if err := writeReport(path, report); err != nil {
		// The hub couldn't tell what the box has, so it gets nothing.
		fmt.Fprintf(os.Stderr, "the box starts without bind mounts: %v\n", err)
		return nil, nil
	}
	if len(ms) > 0 {
		ms = slices.Insert(ms, 0, mount{kind: "--tmpfs", dest: BindDir, obj: object{fd: -1}})
	}
	return ms, nil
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
// own, and returns the mounts of those that passed, their folders open.
func (s *setup) checkAll(c Config, report *BindReport) (ms []mount) {
	var protected []string
	for _, p := range s.g.forBinds(c.BindExempt).paths {
		protected = append(protected, p.names[0])
	}
	protected = append(protected, c.ownPlaces()...)
	type result struct {
		fd int
		checked
	}
	results := make([]result, len(report.Mounts))
	deadline := time.Now().Add(checkTimeout)
	var wg sync.WaitGroup
	for i, f := range report.Mounts {
		if !f.Given {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			fd, r := checkFolder(checking{f.Path, protected}, deadline)
			results[i] = result{fd, r}
		}()
	}
	wg.Wait()

	for i, r := range results {
		f := &report.Mounts[i]
		if !f.Given {
			continue
		}
		if r.Why != "" {
			f.Given, f.Why, f.Detail = false, r.Why, r.Detail
			fmt.Fprintf(os.Stderr, "bind mount %s is left out (%s): %s\n", f.Path, r.Why, r.Detail)
			continue
		}
		s.opened = append(s.opened, r.fd)
		kind := "--ro-bind-fd"
		if f.Write {
			kind = "--bind-fd"
		}
		obj := object{fd: r.fd, path: f.Path}
		ms = append(ms, mount{kind: kind, src: f.Path, dest: BindDir + f.Path, obj: obj})
	}
	return ms
}

// forBinds is g without the paths that a bind mount may hold though no other
// mount may. exempt are those paths; an entry inside the first of them,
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

// checking is what Check is asked: a folder, and the paths it may not reach.
type checking struct {
	Path      string
	Protected []string
}

// checked is its answer. A Why that isn't empty leaves the folder out.
type checked struct {
	Why, Detail string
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
	if err := errors.Join(pseudo(fd, path), interfaces("bind mount", obj.path), reaches(g, path, obj)); err != nil {
		return out(FolderProtected, err)
	}
	return fd, checked{}
}

// reaches fails if a mount of the folder obj at path would give a box what g
// protects, by the folder itself or by what is mounted inside it, which comes
// along.
func reaches(g *guard, path string, obj object) error {
	if err := g.check([]string{path, obj.path}, obj.fs, obj.info, nil); err != nil {
		return err
	}
	for _, m := range beneath(g.table, obj.path) {
		if err := errors.Join(interfaces("mount inside", m.point), pseudoAt(m.point),
			g.check([]string{m.point}, fsName{m.dev, m.root}, nil, nil)); err != nil {
			return err
		}
	}
	return nil
}

// pseudoAt is pseudo for what is at path. One that can't be opened can't be
// told apart, and fails: a box that may write around it could open it up.
func pseudoAt(path string) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	} else if err != nil {
		return err
	}
	defer unix.Close(fd)
	return pseudo(fd, path)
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
