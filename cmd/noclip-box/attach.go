package main

// A process on a connection of its own, which ends when the connection does:
// no record, start ID or journal. The box doesn't read what passes.

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

const (
	maxAttached = 32 // open streams
	stderrTail  = 2 << 10
)

// attachGrace is how long a process has after SIGTERM, once the hub has hung up.
var attachGrace = time.Second

type attached struct {
	mu   sync.Mutex
	open int
	seq  uint64 // names cgroups
}

// claim takes a place, which release gives back once the stream has ended and
// the kill is sent, whether or not the process is gone by then.
func (a *attached) claim() (uint64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.open >= maxAttached {
		return 0, false
	}
	a.open++
	a.seq++
	return a.seq, true
}

func (a *attached) release() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open--
}

// attachCommand is what q asks for, if it can be seen that it would start;
// else the word to refuse it with.
func attachCommand(q wire.Request) (*exec.Cmd, string) {
	nul := func(s string) bool { return strings.ContainsRune(s, 0) }
	if len(q.Args) == 0 || slices.ContainsFunc(q.Args, nul) || slices.ContainsFunc(q.Env, nul) || nul(q.Dir) {
		return nil, wire.AttachInvalid
	}
	if q.Dir != "" {
		if info, err := os.Stat(q.Dir); err != nil || !info.IsDir() || unix.Access(q.Dir, unix.X_OK) != nil {
			return nil, wire.AttachBadFolder
		}
	}
	cmd := exec.Command(q.Args[0], q.Args[1:]...)
	cmd.Dir, cmd.Env = q.Dir, q.Env
	if cmd.Err != nil {
		return nil, wire.AttachNotFound
	}
	path := cmd.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(q.Dir, path)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || unix.Access(path, unix.X_OK) != nil {
		return nil, wire.AttachNotFound
	}
	return cmd, ""
}

// attach answers q on c and, if it accepts, runs the process to the end of the
// stream.
func (b *box) attach(c net.Conn, q wire.Request) {
	cmd, refused := attachCommand(q)
	if refused != "" {
		wire.Write(c, wire.Reply{Error: refused})
		return
	}
	n, ok := b.attached.claim()
	if !ok {
		wire.Write(c, wire.Reply{Error: wire.AttachBusy})
		return
	}
	release := sync.OnceFunc(b.attached.release)
	defer release()
	// The answer goes first: the program may write as soon as it runs.
	if wire.Write(c, wire.Reply{Outcome: "accepted"}) != nil {
		return
	}
	// The process gets the socket itself, so what passes doesn't go through
	// here. The box keeps it to see the hub hang up, and to shut it down.
	f, err := c.(*net.UnixConn).File()
	if err != nil {
		log.Printf("attach: %v", err)
		return
	}
	defer f.Close()
	c.Close()
	fd := int(f.Fd())
	if err := unix.SetNonblock(fd, false); err != nil {
		log.Printf("attach: %v", err)
		return
	}
	// stderr has a pipe read here, so that Wait doesn't wait for whatever a
	// descendant keeps open.
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		log.Printf("attach: %v", err)
		return
	}
	defer errRead.Close()
	defer errWrite.Close()
	cgroup := ""
	start := func(attr *syscall.SysProcAttr) error {
		cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = f, f, errWrite, attr
		return cmd.Start()
	}
	if b.cgroups != "" {
		// To end all of it by, with no limits of its own.
		dir := filepath.Join(b.cgroups, fmt.Sprintf("attach-%d", n))
		if folder, err := makeCgroup(dir); err != nil {
			log.Printf("cgroup %s: %v", dir, err)
		} else {
			err = start(&syscall.SysProcAttr{Setpgid: true, UseCgroupFD: true, CgroupFD: folder})
			unix.Close(folder)
			if err == nil {
				cgroup = dir
			} else {
				log.Printf("start in cgroup %s: %v", dir, err)
				os.Remove(dir)
				if cmd, refused = attachCommand(q); refused != "" { // a Cmd starts once
					unix.Shutdown(fd, unix.SHUT_RDWR)
					return
				}
			}
		}
	}
	if cgroup == "" {
		if err := start(&syscall.SysProcAttr{Setpgid: true}); err != nil {
			log.Printf("attach %s: %v", q.Args[0], err)
			unix.Shutdown(fd, unix.SHUT_RDWR)
			return
		}
	}
	errWrite.Close()
	var stderr tail
	read := make(chan struct{})
	go func() { io.Copy(&stderr, errRead); close(read) }()
	group, groupErr := unix.PidfdOpen(cmd.Process.Pid, 0)
	signal := func(sig unix.Signal) {
		err := groupErr
		if err == nil {
			const pidfdSignalProcessGroup = 1 << 2 // linux/pidfd.h
			err = unix.PidfdSendSignal(group, sig, nil, pidfdSignalProcessGroup)
		}
		if err == nil || err == unix.ESRCH {
			return
		}
		// A kernel before 6.9. The group keeps its number while it has members;
		// with none left and the leader reaped, the number is free, and in the
		// microseconds after an exit this could meet a new group. No guarantee.
		if err := unix.Kill(-cmd.Process.Pid, sig); err != nil && err != unix.ESRCH {
			log.Printf("attached %s (pid %d): can't signal its group: %v", q.Args[0], cmd.Process.Pid, err)
		}
	}
	hung, exited := make(chan struct{}), make(chan struct{})
	go func() { hangup(fd); close(hung) }()
	go func() { cmd.Wait(); close(exited) }()
	hungUp := false
	select {
	case <-exited:
	case <-hung:
		hungUp = true
		signal(unix.SIGTERM)
		select {
		case <-exited:
		case <-time.After(attachGrace):
		}
	}
	// End what is left of it, then the stream, which a descendant may hold.
	if cgroup != "" {
		if err := os.WriteFile(filepath.Join(cgroup, "cgroup.kill"), []byte("1"), 0); err != nil {
			log.Printf("end cgroup %s: %v", cgroup, err)
		}
	}
	signal(unix.SIGKILL)
	unix.Shutdown(fd, unix.SHUT_RDWR)
	<-hung
	release()
	stuck := time.AfterFunc(5*time.Second, func() {
		log.Printf("attached %s (pid %d): not gone after it was killed", q.Args[0], cmd.Process.Pid)
	})
	<-exited
	// Briefly, unless something won't die.
	for pause, waited := 10*time.Millisecond, time.Duration(0); cgroup != "" && populated(cgroup); waited += pause {
		if waited >= 5*time.Second {
			pause = time.Second
		}
		time.Sleep(pause)
	}
	stuck.Stop()
	if cgroup != "" {
		removeCgroup(cgroup)
	}
	if groupErr == nil {
		unix.Close(group)
	}
	// One that left the group may keep stderr for ever.
	select {
	case <-read:
	case <-time.After(100 * time.Millisecond):
		errRead.Close()
		<-read
	}
	// One ended because the hub hung up is as usual.
	if code := cmd.ProcessState.ExitCode(); code != 0 && !hungUp {
		log.Printf("attached %s ended with %d: %q", q.Args[0], code, stderr.b)
	}
}

// hangup returns once the peer of the socket has closed it, or it is shut down.
// The hub never closes one half only.
func hangup(fd int) {
	for {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP}}, -1)
		if err != unix.EINTR && (err != nil || n > 0) {
			return
		}
	}
}

// tail keeps the end of what is written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p[max(0, len(p)-stderrTail):]...)
	t.b = t.b[max(0, len(t.b)-stderrTail):]
	return len(p), nil
}
