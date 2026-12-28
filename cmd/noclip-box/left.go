package main

// What still runs after a process of the host box has ended. Each one starts in
// a cgroup of its own, which its descendants can't leave by detaching or by
// clearing their environment. Nothing here ends a process unless asked.

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

const (
	cgroupMount = "/sys/fs/cgroup"
	hostUnit    = "noclip-host.service"
	// A reply holds maxLeftRuns runs of maxLeftRows rows of a command and a
	// folder of so many bytes, which is under MaxFrame however JSON escapes
	// them.
	maxLeftRuns    = 12
	maxLeftRows    = 32
	maxLeftCommand = 200
	maxLeftFolder  = 200
)

// endGrace is how long a process has to end on SIGTERM.
var endGrace = 10 * time.Second

// hostCgroup is the folder in which to make a cgroup per process, or "" for
// none: only as the main process of the host's unit, alone in it at its start.
// An agent's own test box, started inside that unit, makes none there.
func hostCgroup(mount, self string, pid int) string {
	path, ok := strings.CutPrefix(strings.TrimSpace(self), "0::")
	if !ok || filepath.Base(path) != hostUnit {
		return ""
	}
	dir := filepath.Join(mount, path)
	procs, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil || strings.TrimSpace(string(procs)) != strconv.Itoa(pid) {
		return ""
	}
	return dir
}

// populated says whether the cgroup or one below it has a live process. A
// cgroup that can't be read counts as populated, to be asked again.
func populated(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	return !os.IsNotExist(err) && !strings.Contains(string(b), "populated 0")
}

// removeCgroup removes an empty cgroup and those a command made below it.
func removeCgroup(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			removeCgroup(filepath.Join(dir, e.Name()))
		}
	}
	os.Remove(dir)
}

type proc struct {
	pid, parent int
	// start is in clock ticks since boot: with pid, it names one process.
	start uint64
}

// readProc reads a process that hasn't exited.
func readProc(pid int) (proc, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return proc{}, false
	}
	// The command, in parentheses, may hold spaces and parentheses.
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return proc{}, false
	}
	parent, err1 := strconv.Atoi(f[1])
	start, err2 := strconv.ParseUint(f[19], 10, 64)
	return proc{pid, parent, start}, err1 == nil && err2 == nil
}

// members are the live processes of a cgroup and of those below it, the oldest
// first.
func members(dir string) []proc {
	var all []proc
	filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.Name() != "cgroup.procs" {
			return nil
		}
		b, _ := os.ReadFile(path)
		for _, s := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(s); err == nil {
				if p, ok := readProc(pid); ok {
					all = append(all, p)
				}
			}
		}
		return nil
	})
	slices.SortFunc(all, func(a, b proc) int {
		if a.start != b.start {
			return int(int64(a.start) - int64(b.start))
		}
		return a.pid - b.pid
	})
	return all
}

// roots are the processes whose parent isn't among them: one per command left.
func roots(all []proc) []proc {
	in := map[int]bool{}
	for _, p := range all {
		in[p.pid] = true
	}
	return slices.DeleteFunc(slices.Clone(all), func(p proc) bool { return in[p.parent] })
}

// has says whether all holds the process that pid and start name. Its parent
// may be another one by now: a child passes on when its parent ends.
func has(all []proc, pid int, start uint64) bool {
	return slices.ContainsFunc(all, func(p proc) bool { return p.pid == pid && p.start == start })
}

// tree is root and every process of all under it.
func tree(all []proc, root int) []proc {
	in := map[int]bool{root: true}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			if !in[p.pid] && in[p.parent] {
				in[p.pid], grew = true, true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(all), func(p proc) bool { return !in[p.pid] })
}

func argv(pid int) []string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

// takesCommand says whether a shell's argument is -c, alone or with others as
// in -lc.
func takesCommand(arg string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.HasSuffix(arg, "c")
}

// command is what a row shows, and so what End on it ends, and the processes
// whose folder the row says. A shell given -c, such as the one a harness starts
// commands through, says less than what runs under it: the row names that, all
// of it, as End ends all.
func command(all []proc, root proc) (string, []int) {
	args := argv(root.pid)
	s, shown := strings.Join(args, " "), []int{root.pid}
	switch filepath.Base(args[0]) {
	case "sh", "bash", "dash", "zsh", "fish":
		if slices.ContainsFunc(args[1:], takesCommand) {
			var under []string
			var pids []int
			for _, p := range all {
				if p.parent == root.pid {
					under, pids = append(under, strings.Join(argv(p.pid), " ")), append(pids, p.pid)
				}
			}
			if len(under) > 0 {
				shown = pids
			}
			switch n := len(under); {
			case n == 1:
				s = under[0]
			case n > 1:
				// The count first: it stays when the rest is cut. Not "commands", which
				// is what the app counts rows as.
				s = strconv.Itoa(n) + " together: " + strings.Join(under, ", ")
			}
		}
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	for len(s) > maxLeftCommand {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s, shown
}

// folder is where the processes run, the end of it if it is long, or "" if they
// aren't all in one or it can't be read.
func folder(pids []int) string {
	cwd := func(pid int) string {
		s, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
		if err != nil {
			return ""
		}
		return s
	}
	s := cwd(pids[0])
	if slices.ContainsFunc(pids[1:], func(pid int) bool { return cwd(pid) != s }) {
		return ""
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) > maxLeftFolder {
		from := len(s) - maxLeftFolder + len("…")
		for from < len(s) && !utf8.RuneStart(s[from]) {
			from++
		}
		s = "…" + s[from:]
	}
	return s
}

// leftRuns are the cgroups of the processes that have ended, by their number.
func (b *box) leftRuns() map[int]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	runs := maps.Clone(b.forgotten)
	for number, p := range b.children {
		if p.cgroup != "" && (p.exit != nil || p.exitUnknown) {
			if runs == nil {
				runs = map[int]string{}
			}
			runs[number] = p.cgroup
		}
	}
	return runs
}

// left answers with the ended processes that left something running, a page at
// a time after the number q.After.
func (b *box) left(q wire.Request) wire.Reply {
	var boot unix.Timespec
	unix.ClockGettime(unix.CLOCK_BOOTTIME, &boot)
	// /proc counts in USER_HZ, which is 100 on every machine noclip is built for.
	booted := time.Now().Add(-time.Duration(boot.Nano()))
	runs := b.leftRuns()
	var reply wire.Reply
	for _, number := range slices.Sorted(maps.Keys(runs)) {
		if number <= q.After {
			continue
		}
		dir := runs[number]
		if !populated(dir) {
			b.drop(number)
			continue
		}
		all := members(dir)
		found := roots(all)
		if len(found) == 0 {
			continue
		}
		if len(reply.Left) == maxLeftRuns {
			reply.More = true
			break
		}
		run := wire.Left{Process: number}
		if n := len(found) - maxLeftRows; n > 0 {
			run.More, found = n, found[:maxLeftRows]
		}
		for _, p := range found {
			words, shown := command(all, p)
			run.Rows = append(run.Rows, wire.LeftRow{PID: p.pid, Start: p.start, Command: words, Folder: folder(shown),
				Since: booted.Add(time.Duration(p.start) * (time.Second / 100)).UnixMilli()})
		}
		reply.Left = append(reply.Left, run)
	}
	return reply
}

// drop removes the empty cgroup of a forgotten process.
func (b *box) drop(number int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if dir, ok := b.forgotten[number]; ok && !populated(dir) {
		removeCgroup(dir)
		delete(b.forgotten, number)
	}
}

// endLeft ends one row of an ended process: its process and all under it, each
// held by a pidfd from the check of its cgroup and start time on. SIGTERM goes
// to them now, and SIGKILL after endGrace to those still there. The outcome is
// signalled, or gone if the row's process is no longer there.
func (b *box) endLeft(q wire.Request) wire.Reply {
	dir, ok := b.leftRuns()[q.Process]
	if !ok {
		return wire.Reply{Outcome: "gone"}
	}
	all := members(dir)
	if !has(all, q.PID, q.Start) {
		return wire.Reply{Outcome: "gone"}
	}
	under := tree(all, q.PID)
	fds := make([]int, len(under))
	for i, p := range under {
		fd, err := unix.PidfdOpen(p.pid, 0)
		if err != nil {
			fd = -1
		}
		fds[i] = fd
	}
	// A pidfd holds whatever had the PID when it was opened: is that still the
	// member seen? One reading of the cgroup, taken after all of them, tells.
	now := members(dir)
	var held []int
	for i, p := range under {
		switch {
		case fds[i] < 0:
		case has(now, p.pid, p.start):
			held = append(held, fds[i])
		default:
			unix.Close(fds[i])
		}
	}
	for _, fd := range held {
		unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0)
	}
	time.AfterFunc(endGrace, func() {
		for _, fd := range held {
			unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
			unix.Close(fd)
		}
	})
	return wire.Reply{Outcome: "signalled"}
}
