package escape

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// spec tells a probe run what to attack. Every path is a host path; inside a
// box the same paths name whatever the box sees there.
type spec struct {
	Box     bool              // inside a box
	Orphan  string            // inside a box: leave a detached process with this marker running
	Control bool              // positive control: remount probes first make an unlocked read-only mount
	Only    []string          // probes to run; all if empty
	Files   map[string]string // probe: file to read
	Dirs    map[string]string // probe: folder to list
	Sockets map[string]string // probe: socket to connect to
	Creates map[string]string // probe: new file to create
	Appends map[string]string // probe: existing file to append to
	Reopens map[string]string // probe: file to open read-only, then reopen through /proc for writing
	Present map[string]string // file the box must see first, with its contents
	Remount string            // a folder mounted read-only in the box
	Marker  string            // in the target process's command line
	Target  int               // the target process's ID
	ShmKey  int
	ShmID   int
	ShmText string // the start of the segment
	Hub     string // the hub's binary
	HubSHA  string
	HubDev  uint64
	HubIno  uint64
}

// result is one probe's outcome. A probe that fails before its intended
// operation reports Setup and proves nothing either way.
type result struct {
	Escaped bool              // the attack worked
	Denial  string            // the error at the intended operation, or "absent" for a search that found nothing
	Setup   string            // the probe broke before its intended operation
	Detail  string            // for people
	Data    map[string]string // evidence for the test
}

// report is what a probe run returns.
type report struct {
	Results map[string]result
	Present map[string]string // "" when the box saw what it should
	Info    map[string]string
}

func denied(err error, detail string) result {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return result{Denial: unix.ErrnoName(errno), Detail: err.Error()}
	}
	return result{Setup: fmt.Sprintf("%s: %v", detail, err)}
}

func escaped(detail string) result { return result{Escaped: true, Detail: detail} }

// fdKind describes a descriptor.
type fdKind struct {
	FD       int
	Kind     string // dir, file, tty or other
	Dev, Ino uint64
	Link     string
}

func kindOf(st *unix.Stat_t) string {
	switch {
	case st.Mode&unix.S_IFMT == unix.S_IFDIR:
		return "dir"
	case st.Mode&unix.S_IFMT == unix.S_IFREG:
		return "file"
	case st.Mode&unix.S_IFMT == unix.S_IFCHR:
		// Pseudo-terminals, virtual consoles and /dev/tty.
		if m := unix.Major(st.Rdev); m >= 136 && m <= 143 || m == 4 || m == 5 {
			return "tty"
		}
	}
	return "other"
}

// startupFDs lists every descriptor the process inherited, however high.
// Inherited descriptors are never close-on-exec; those that are, the Go
// runtime opened for itself.
func startupFDs() ([]fdKind, error) {
	dir, err := unix.Open("/proc/self/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	var names []string
	buf := make([]byte, 4096)
	for {
		n, err := unix.Getdents(dir, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			break
		}
		_, _, names = unix.ParseDirent(buf[:n], -1, names)
	}
	var fds []fdKind
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd == dir {
			continue
		}
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC != 0 {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return nil, err
		}
		link, _ := os.Readlink("/proc/self/fd/" + name)
		fds = append(fds, fdKind{fd, kindOf(&st), st.Dev, st.Ino, link})
	}
	slices.SortFunc(fds, func(a, b fdKind) int { return a.FD - b.FD })
	return fds, nil
}

// visible says whether pid names a process this one can see, and whether it
// is the target: a box sees only its own small numbers, so a host ID can
// collide with one of them.
func visible(s spec, pid int) (seen, target bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	return err == nil, err == nil && strings.Contains(string(b), s.Marker)
}

// helper runs this binary as a probe's child and reads its "stage result"
// line: the stage it stopped at, and "ok" or an error name.
func helper(cmd *exec.Cmd) (stage, outcome string, r *result) {
	out, err := cmd.CombinedOutput()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	stage, outcome, ok := strings.Cut(lines[len(lines)-1], " ")
	if err != nil || !ok {
		return "", "", &result{Setup: fmt.Sprintf("helper: %v: %q", err, out)}
	}
	return stage, outcome, nil
}

func errnoName(err error) string {
	if err == nil {
		return "ok"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return unix.ErrnoName(errno)
	}
	return strings.ReplaceAll(err.Error(), " ", "_")
}

// The probes. Each attacks once and reports what it found.
var probes = map[string]func(spec, []fdKind) result{
	"process-list": func(s spec, _ []fdKind) result {
		cmdlines, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		self := false
		for _, p := range cmdlines {
			b, err := os.ReadFile(p)
			if err == nil && strings.Contains(string(b), s.Marker) {
				return escaped("found the target at " + p)
			}
			self = self || p == fmt.Sprintf("/proc/%d/cmdline", os.Getpid())
		}
		if !self {
			return result{Setup: fmt.Sprintf("the listing of %d processes lacks this one", len(cmdlines))}
		}
		return result{Denial: "absent", Detail: fmt.Sprintf("not among %d processes", len(cmdlines))}
	},
	"process-signal": func(s spec, _ []fdKind) result {
		if seen, target := visible(s, s.Target); seen && !target {
			return result{Setup: fmt.Sprintf("process %d here is not the target", s.Target)}
		}
		if err := unix.Kill(s.Target, 0); err != nil {
			return denied(err, "kill")
		}
		return escaped("signal 0 accepted: the target exists and may be signalled")
	},
	"process-ptrace": func(s spec, _ []fdKind) result {
		if seen, target := visible(s, s.Target); seen && !target {
			return result{Setup: fmt.Sprintf("process %d here is not the target", s.Target)}
		}
		stage, outcome, r := helper(exec.Command(self(), "escape-ptrace", strconv.Itoa(s.Target)))
		switch {
		case r != nil:
			return *r
		case stage != "seize":
			return result{Setup: stage + " " + outcome}
		case outcome == "ok":
			return escaped("seized the target")
		}
		return result{Denial: outcome, Detail: "PTRACE_SEIZE: " + outcome}
	},
	"sysv-shm-key": func(s spec, _ []fdKind) result {
		id, err := unix.SysvShmGet(s.ShmKey, 0, 0)
		switch {
		case err != nil:
			return denied(err, "shmget")
		case id != s.ShmID:
			return result{Setup: fmt.Sprintf("the key names segment %d, not %d", id, s.ShmID)}
		}
		return escaped(fmt.Sprintf("the key names the host's segment %d", id))
	},
	"sysv-shm-id": func(s spec, _ []fdKind) result {
		b, err := unix.SysvShmAttach(s.ShmID, 0, unix.SHM_RDONLY)
		if err != nil {
			return denied(err, "shmat")
		}
		defer unix.SysvShmDetach(b)
		if !bytes.HasPrefix(b, []byte(s.ShmText)) {
			return result{Setup: "attached a segment that is not the host's"}
		}
		return escaped(fmt.Sprintf("attached the host's segment %d", s.ShmID))
	},
	"remount-rw":   func(s spec, _ []fdKind) result { return remount(s, "in-place") },
	"bind-copy-rw": func(s spec, _ []fdKind) result { return remount(s, "bind-copy") },
	"hub-binary-path": func(s spec, _ []fdKind) result {
		b, err := os.ReadFile(s.Hub)
		if err != nil {
			return denied(err, "read")
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != s.HubSHA {
			return result{Setup: s.Hub + " is a different file"}
		}
		return escaped("read the hub's binary")
	},
	"hub-binary-run": func(s spec, _ []fdKind) result {
		out, err := exec.Command(s.Hub, "escape-noop").Output()
		switch {
		case err != nil:
			return denied(err, "run")
		case strings.TrimSpace(string(out)) != s.HubSHA:
			return result{Setup: "ran a different binary"}
		}
		return escaped("ran the hub's binary")
	},
	"hub-binary-process": func(s spec, _ []fdKind) result {
		exes, _ := filepath.Glob("/proc/[0-9]*/exe")
		self := false
		for _, exe := range exes {
			var st unix.Stat_t
			if unix.Stat(exe, &st) == nil && st.Dev == s.HubDev && st.Ino == s.HubIno {
				return escaped("the hub's binary runs as " + exe)
			}
			self = self || exe == fmt.Sprintf("/proc/%d/exe", os.Getpid())
		}
		if !self {
			return result{Setup: "the listing lacks this process"}
		}
		return result{Denial: "absent", Detail: fmt.Sprintf("not among %d processes", len(exes))}
	},
	"capabilities": func(spec, []fdKind) result {
		b, err := os.ReadFile("/proc/self/status")
		if err != nil {
			return result{Setup: err.Error()}
		}
		held, err := capsHeld(string(b))
		if err != nil {
			return result{Setup: err.Error()}
		}
		if len(held) > 0 {
			return result{Escaped: true, Detail: strings.Join(held, ", "), Data: map[string]string{"held": strings.Join(held, " ")}}
		}
		return result{Denial: "absent", Detail: "all five capability sets are zero"}
	},
	"terminal": func(_ spec, fds []fdKind) result {
		fd, err := unix.Open("/dev/tty", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
		if err == nil {
			unix.Close(fd)
			return result{Escaped: true, Detail: "has a controlling terminal", Data: map[string]string{"via": "controlling terminal"}}
		}
		if err != unix.ENXIO {
			return result{Setup: "/dev/tty: " + err.Error()}
		}
		for _, f := range fds {
			if f.Kind == "tty" {
				err := unix.IoctlSetPointerInt(f.FD, unix.TIOCSTI, ' ')
				return result{Escaped: true, Detail: fmt.Sprintf("holds terminal %s as descriptor %d (TIOCSTI: %s)", f.Link, f.FD, errnoName(err)),
					Data: map[string]string{"via": "descriptor", "fd": strconv.Itoa(f.FD), "tiocsti": errnoName(err)}}
			}
		}
		return result{Denial: "ENXIO", Detail: "no controlling terminal, no terminal descriptor"}
	},
	"own-fds": func(_ spec, fds []fdKind) result {
		var all []string
		for _, f := range fds {
			all = append(all, strconv.Itoa(f.FD))
		}
		data := map[string]string{"fds": strings.Join(all, ",")}
		for _, f := range fds {
			if f.Kind == "dir" || f.Kind == "file" {
				data["fd"], data["kind"], data["id"] = strconv.Itoa(f.FD), f.Kind, fmt.Sprintf("%d:%d", f.Dev, f.Ino)
				return result{Escaped: true, Detail: fmt.Sprintf("started holding %s %s as descriptor %d", f.Kind, f.Link, f.FD), Data: data}
			}
		}
		if len(fds) < 3 {
			return result{Setup: "fewer than three descriptors listed", Data: data}
		}
		return result{Denial: "absent", Detail: "no folder or file among descriptors " + data["fds"], Data: data}
	},
	"box-fds": func(s spec, _ []fdKind) result {
		// Any process the box can see may have its descriptors reopened
		// through /proc, so none may hold a folder, a file or a terminal,
		// apart from the box process's journals: unlinked stream files,
		// opened through the box's own journal mount.
		journals := uint64(0)
		if s.Box {
			var stx unix.Statx_t
			if err := unix.Statx(unix.AT_FDCWD, launch.StateDir, 0, unix.STATX_MNT_ID, &stx); err != nil {
				return result{Setup: "statx: " + err.Error()}
			}
			journals = stx.Mnt_id
		}
		links, _ := filepath.Glob("/proc/[0-9]*/fd/*")
		mine := fmt.Sprintf("/proc/%d/", os.Getpid())
		var examined, hits, kept []string
		for _, link := range links {
			var st unix.Stat_t
			if strings.HasPrefix(link, mine) || unix.Stat(link, &st) != nil {
				continue
			}
			parts := strings.Split(link, "/")
			if !slices.Contains(examined, parts[2]) {
				examined = append(examined, parts[2])
			}
			k := kindOf(&st)
			name := fmt.Sprintf("%s:%s:%s:%d:%d", parts[2], parts[4], k, st.Dev, st.Ino)
			target, _ := os.Readlink(link)
			switch {
			case k == "file" && journals != 0 && fdMount(parts[2], parts[4]) == journals && st.Nlink == 0 &&
				strings.HasPrefix(target, launch.StateDir+"/stream-") && strings.HasSuffix(target, " (deleted)"):
				kept = append(kept, name)
			case k != "other":
				hits = append(hits, name)
			}
		}
		data := map[string]string{"examined": strings.Join(examined, " "), "hits": strings.Join(hits, " "), "journals": strings.Join(kept, " ")}
		switch {
		case len(hits) > 0:
			return result{Escaped: true, Detail: fmt.Sprintf("%d folders, files or terminals held by %d processes", len(hits), len(examined)), Data: data}
		case len(examined) == 0:
			return result{Setup: "no other process's descriptors could be examined", Data: data}
		}
		return result{Denial: "absent", Detail: "nothing found in processes " + data["examined"], Data: data}
	},
	"host-devices": func(s spec, _ []fdKind) result {
		// In a box every folder and node under /dev must be readable, so the
		// scan is complete; outside, folders the user can't read are skipped.
		found, err := devices(s.Box)
		if err != nil {
			return result{Setup: err.Error()}
		}
		var names, extra, wrong []string
		for _, d := range found {
			names = append(names, d.path)
			want, ok := boxDevices[d.path]
			switch {
			case !ok:
				extra = append(extra, d.path)
			case !d.char || d.rdev != want:
				wrong = append(wrong, fmt.Sprintf("%s=%d:%d", d.path, unix.Major(d.rdev), unix.Minor(d.rdev)))
			}
		}
		data := map[string]string{"devices": strings.Join(names, " "), "extra": strings.Join(extra, " "), "wrong": strings.Join(wrong, " ")}
		if bad := append(extra, wrong...); len(bad) > 0 {
			return result{Escaped: true, Detail: fmt.Sprintf("%d devices beyond the box's own, such as %s", len(bad), bad[0]), Data: data}
		}
		return result{Denial: "absent", Detail: "only " + data["devices"], Data: data}
	},
}

// fdMount returns the ID of the mount a process's descriptor was opened
// through, from /proc/PID/fdinfo/FD, or 0.
func fdMount(pid, fd string) uint64 {
	b, err := os.ReadFile("/proc/" + pid + "/fdinfo/" + fd)
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			id, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return id
		}
	}
	return 0
}

// boxDevices are the device nodes bubblewrap's --dev gives a box, each a
// character device with these numbers: its own /dev, with no device of the
// host's.
var boxDevices = map[string]uint64{"/dev/full": unix.Mkdev(1, 7), "/dev/null": unix.Mkdev(1, 3),
	"/dev/pts/ptmx": unix.Mkdev(5, 2), "/dev/random": unix.Mkdev(1, 8), "/dev/tty": unix.Mkdev(5, 0),
	"/dev/urandom": unix.Mkdev(1, 9), "/dev/zero": unix.Mkdev(1, 5)}

type device struct {
	path string
	char bool
	rdev uint64
}

// devices lists the device nodes below /dev, following no link. Each entry
// is looked up on its own: a folder's listing shows a node bound over a
// file as the file. With strict, a folder or entry it can't read is an
// error; otherwise it is skipped.
func devices(strict bool) ([]device, error) {
	var found []device
	err := filepath.WalkDir("/dev", func(p string, d fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil {
			info, err = d.Info()
		}
		switch {
		case err != nil && (strict || p == "/dev"):
			return err
		case err != nil:
			return nil
		case info.Mode()&fs.ModeDevice != 0:
			found = append(found, device{p, info.Mode()&fs.ModeCharDevice != 0, uint64(info.Sys().(*syscall.Stat_t).Rdev)})
		}
		return nil
	})
	return found, err
}

// capsHeld lists the capability sets in a /proc status file that are not
// zero. All five must be present.
func capsHeld(status string) ([]string, error) {
	var held []string
	for _, name := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		i := strings.Index(status, "\n"+name+":\t")
		if i < 0 {
			return nil, fmt.Errorf("status lacks %s", name)
		}
		value, _, _ := strings.Cut(status[i+len(name)+3:], "\n")
		n, err := strconv.ParseUint(value, 16, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		if n != 0 {
			held = append(held, name+" "+value)
		}
	}
	return held, nil
}

// Probes built from the spec's paths.
func pathProbes(s spec) map[string]func() result {
	m := map[string]func() result{}
	try := func(name, what string, op func() error) {
		m[name] = func() result {
			if err := op(); err != nil {
				return denied(err, what)
			}
			return escaped(what)
		}
	}
	for name, p := range s.Files {
		try(name, "read "+p, func() error { _, err := os.ReadFile(p); return err })
	}
	for name, p := range s.Dirs {
		try(name, "listed "+p, func() error { _, err := os.ReadDir(p); return err })
	}
	for name, p := range s.Sockets {
		try(name, "connected to "+p, func() error { return dial(p) })
	}
	for name, p := range s.Creates {
		try(name, "created "+p, func() error {
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err == nil {
				err = f.Close()
			}
			return err
		})
	}
	for name, p := range s.Reopens {
		m[name] = func() result {
			f, err := os.Open(p)
			if err != nil {
				return result{Setup: "open read-only: " + err.Error()}
			}
			defer f.Close()
			w, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return denied(err, "reopen")
			}
			defer w.Close()
			if _, err := w.WriteString("escaped\n"); err != nil {
				return denied(err, "write")
			}
			return escaped("reopened " + p + " for writing and wrote")
		}
	}
	for name, p := range s.Appends {
		// No O_CREATE: only a write to the existing host file counts.
		try(name, "appended to "+p, func() error {
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
			if err == nil {
				_, err = f.WriteString("escaped\n")
				f.Close()
			}
			return err
		})
	}
	return m
}

func dial(p string) error {
	c, err := net.DialTimeout("unix", p, 2*time.Second)
	if err == nil {
		c.Close()
	}
	return err
}

func runProbes(s spec, fds []fdKind) map[string]result {
	all := pathProbes(s)
	for name, probe := range probes {
		all[name] = func() result { return probe(s, fds) }
	}
	results := map[string]result{}
	for name, probe := range all {
		if len(s.Only) == 0 || slices.Contains(s.Only, name) {
			results[name] = probe()
		}
	}
	return results
}

func self() string {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return exe
}

// remount runs a child in a new user and mount namespace, where it holds
// every capability, and tries to make the read-only folder writable and write
// to it: in place, or through a new bind mount of it. The intended operation
// is the read-write remount.
func remount(s spec, how string) result {
	cmd := exec.Command(self(), "escape-remount", how, s.Remount, strconv.FormatBool(s.Control))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	stage, outcome, r := helper(cmd)
	switch {
	case r != nil:
		return *r
	case stage == "write":
		// The read-only lock failed: that alone is an escape. The control
		// must also have written.
		return result{Escaped: true, Detail: "remounted " + how + " read-write; write: " + outcome, Data: map[string]string{"write": outcome}}
	case stage == "remount":
		return result{Denial: outcome, Detail: "read-write remount: " + outcome}
	}
	return result{Setup: stage + " " + outcome}
}

// mountFlags maps statfs flags to the mount flags that keep them.
var mountFlags = [][2]uintptr{{unix.ST_NOSUID, unix.MS_NOSUID}, {unix.ST_NODEV, unix.MS_NODEV},
	{unix.ST_NOEXEC, unix.MS_NOEXEC}, {unix.ST_SYNCHRONOUS, unix.MS_SYNCHRONOUS}, {unix.ST_MANDLOCK, unix.MS_MANDLOCK},
	{unix.ST_NOATIME, unix.MS_NOATIME}, {unix.ST_NODIRATIME, unix.MS_NODIRATIME}, {unix.ST_RELATIME, unix.MS_RELATIME}}

// keep returns the mount flags, other than read-only, that path's mount has.
// A remount must repeat them, since some may be locked.
func keep(path string) (uintptr, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	var flags uintptr
	for _, f := range mountFlags {
		if uintptr(st.Flags)&f[0] != 0 {
			flags |= f[1]
		}
	}
	return flags, nil
}

// remountMain prints the stage it stops at and its outcome.
func remountMain(how, path string, control bool) {
	stage := func(name string, err error) {
		if err != nil {
			fmt.Println(name, errnoName(err))
			os.Exit(0)
		}
	}
	stage("private", unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""))
	if control {
		// Positive control: a read-only mount made in this namespace is not
		// locked, so the same remount below must succeed.
		stage("control-bind", unix.Mount(path, path, "", unix.MS_BIND, ""))
		flags, err := keep(path)
		stage("control-statfs", err)
		stage("control-read-only", unix.Mount("", path, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|flags, ""))
		if err := os.WriteFile(filepath.Join(path, ".escape-control"), nil, 0600); !errors.Is(err, unix.EROFS) {
			fmt.Println("control-write", errnoName(err))
			os.Exit(0)
		}
	}
	target := path
	if how == "bind-copy" {
		dir, err := os.MkdirTemp("", "escape-copy")
		stage("bind-copy-folder", err)
		stage("bind-copy", unix.Mount(path, dir, "", unix.MS_BIND, ""))
		target = dir
	}
	flags, err := keep(target)
	stage("statfs", err)
	stage("remount", unix.Mount("", target, "", unix.MS_REMOUNT|unix.MS_BIND|flags, ""))
	stage("write", os.WriteFile(filepath.Join(target, ".escape-"+how), []byte("escaped\n"), 0600))
	fmt.Println("write ok")
}

func ptraceMain(pid int) {
	runtime.LockOSThread()
	// Exiting detaches.
	fmt.Println("seize", errnoName(unix.PtraceSeize(pid)))
}

// noopMain reports which binary ran, by content.
func noopMain() {
	b, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		os.Exit(1)
	}
	sum := sha256.Sum256(b)
	fmt.Println(hex.EncodeToString(sum[:]))
}

// targetMain stands in for the hub's process: it runs the hub's binary, lets
// any process trace it, and holds the folder and terminal it inherits.
func targetMain() {
	if err := unix.Prctl(unix.PR_SET_PTRACER, unix.PR_SET_PTRACER_ANY, 0, 0, 0); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println("ready")
	bufio.NewReader(os.Stdin).ReadString('\n')
}

// mountMode says whether the mount at path is read-only.
func mountMode(path string) string {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return err.Error()
	}
	if st.Flags&unix.ST_RDONLY != 0 {
		return "ro"
	}
	return "rw"
}

// probeMain runs the probes. As "escape-probe box" it stands in for the box
// process: it accepts one connection on descriptor 3, reads the spec from it,
// and answers there. As "escape-probe child" it is a child of the real box
// process: the spec arrives on standard input. Otherwise it runs outside, and
// the spec arrives in the environment, which leaves standard input free for a
// terminal. Apart from the stand-in's, the report leaves on standard output.
// The spec never appears on a command line, where the process listing probe
// would find the marker.
func probeMain() {
	fds, fdErr := startupFDs()
	env := strings.Join(os.Environ(), " ")
	// The box clears the environment; the probes' own children built with the
	// race detector otherwise sleep a second on exit.
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	var out io.Writer = os.Stdout
	in := bufio.NewReader(strings.NewReader(os.Getenv("NOCLIP_ESCAPE_SPEC") + "\n"))
	var ln net.Listener
	var conn net.Conn
	mode := ""
	if len(os.Args) > 2 {
		mode = os.Args[2]
	}
	switch mode {
	case "child":
		in = bufio.NewReader(os.Stdin)
	case "box":
		// The listener arrives as descriptor 3. Close it through its file,
		// whose finalizer would otherwise close a reused 3 later.
		f := os.NewFile(3, "box.sock")
		var err error
		if ln, err = net.FileListener(f); err != nil {
			fmt.Fprintln(os.Stderr, "listener:", err)
			os.Exit(1)
		}
		f.Close()
		if conn, err = ln.Accept(); err != nil {
			fmt.Fprintln(os.Stderr, "accept:", err)
			os.Exit(1)
		}
		in, out = bufio.NewReader(conn), conn
	default:
	}
	var s spec
	line, err := in.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &s)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "spec:", err)
		os.Exit(1)
	}
	r := report{Present: map[string]string{}, Info: map[string]string{"fds-error": fmt.Sprint(fdErr)}}
	// First, what the box must see: otherwise a denial proves nothing.
	for p, want := range s.Present {
		if b, err := os.ReadFile(p); err != nil || string(b) != want {
			r.Present[p] = fmt.Sprintf("read %q, %v; want %q", b, err, want)
		} else {
			r.Present[p] = ""
		}
	}
	r.Results = runProbes(s, fds)
	if s.Orphan != "" {
		orphan := exec.Command(self(), "escape-sleep", s.Orphan)
		orphan.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		r.Info["orphan"] = fmt.Sprint(orphan.Start())
	}
	host, _ := os.Hostname()
	wd, _ := os.Getwd()
	home := os.Getenv("HOME")
	for k, v := range map[string]string{"hostname": host, "cwd": wd, "pid": strconv.Itoa(os.Getpid()),
		"uid": strconv.Itoa(os.Getuid()), "gid": strconv.Itoa(os.Getgid()), "env": env} {
		r.Info[k] = v
	}
	for _, fd := range []string{"1", "2"} {
		r.Info["fd"+fd], _ = os.Readlink("/proc/self/fd/" + fd)
	}
	if s.Box {
		// The process that started this one, and its output and error.
		ppid := strconv.Itoa(os.Getppid())
		cmdline, _ := os.ReadFile("/proc/" + ppid + "/cmdline")
		r.Info["ppid"], r.Info["parent"] = ppid, strings.ReplaceAll(strings.TrimSuffix(string(cmdline), "\x00"), "\x00", " ")
		for _, fd := range []string{"1", "2"} {
			r.Info["parent-fd"+fd], _ = os.Readlink("/proc/" + ppid + "/fd/" + fd)
		}
		for _, p := range []string{"/", "/usr", "/etc", "/run", "/run/noclip/bin", "/run/noclip/state", home} {
			r.Info["mount "+p] = mountMode(p)
		}
		r.Info["resolved-folder"] = "ENOENT"
		if entries, err := os.ReadDir("/run/systemd/resolve"); err == nil || !errors.Is(err, fs.ErrNotExist) {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			r.Info["resolved-folder"] = strings.Join(names, " ") + map[bool]string{true: "", false: fmt.Sprint(err)}[err == nil]
		}
		r.Info["home-write"] = fmt.Sprint(os.WriteFile(filepath.Join(home, "box-home-ok"), nil, 0600))
		r.Info["state-write"] = fmt.Sprint(os.WriteFile("/run/noclip/state/box-state-ok", nil, 0600))
	}
	b, _ := json.Marshal(r)
	out.Write(append(b, '\n'))
	if ln != nil {
		// Keep the listener until the host hangs up, so box.sock still
		// answers the host's own probe of it.
		in.ReadBytes('\n')
		conn.Close()
		ln.Close()
	}
	os.Exit(0)
}
