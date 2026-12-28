// Command noclip-box owns the child processes and their pipes for one box.
package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/journal"
	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func main() {
	state := flag.String("state", "/run/noclip/state", "journal directory")
	limit := flag.Int64("journal-bytes", 256<<20, "maximum unconsumed bytes across all streams")
	flag.Parse()
	if *limit <= 0 || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	f := os.NewFile(3, "box.sock")
	l, err := net.FileListener(f)
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	if _, ok := l.(*net.UnixListener); !ok {
		log.Fatal("expected Unix listener on fd 3")
	}
	if err := unix.CloseRange(4, 1<<32-1, unix.CLOSE_RANGE_CLOEXEC); err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*state, 0700); err != nil {
		log.Fatal(err)
	}
	b := &box{instance: rand.Text(), budget: journal.New(*state, *limit), children: make(map[int]*child)}
	if err := b.budget.Probe(); err != nil {
		log.Fatalf("journal probe in %s: %v", *state, err)
	}
	self, err := os.ReadFile("/proc/self/cgroup")
	if err == nil {
		b.cgroups = hostCgroup(cgroupMount, string(self), os.Getpid())
	}
	for {
		c, err := l.Accept()
		if err != nil {
			log.Print(err)
			time.Sleep(time.Second)
			continue
		}
		go b.serve(c)
	}
}

type box struct {
	fileSlots  [4]sync.Mutex // independent of agent starts and control
	instance   string
	budget     *journal.Budget
	mu         sync.Mutex
	next       int
	children   map[int]*child
	startID    uint64
	startReply wire.Reply
	// cgroups is where each process gets a cgroup of its own, or "".
	cgroups string
	// forgotten are the cgroups of forgotten processes that still have some.
	forgotten map[int]string
	attached  attached
}

type child struct {
	process     *os.Process
	group       int
	groupErr    error
	input       input
	streams     map[string]*journal.Stream
	exit        *int
	exitUnknown bool
	cgroup      string // "" without one of its own
}

func (b *box) serve(c net.Conn) {
	defer c.Close()
	hello := wire.Hello{Version: wire.Version, Instance: b.instance, Can: []string{wire.CanAttach}}
	var h wire.Hello
	if wire.Write(c, hello) != nil || wire.Read(c, &h) != nil {
		return
	}
	if h.Version != wire.Version {
		wire.Write(c, wire.Reply{Error: "version mismatch"})
		return
	}
	if h.Instance != "" && h.Instance != b.instance {
		wire.Write(c, wire.Reply{Error: "instance changed"})
		return
	}
	for {
		var q wire.Request
		if err := wire.Read(c, &q); err != nil {
			if q.Op == "attach" {
				wire.Write(c, wire.Reply{Error: wire.AttachInvalid})
			}
			return
		}
		if q.Op == "attach" {
			b.attach(c, q) // the connection is the process's from here
			return
		}
		if q.Op == "stop" {
			wire.Write(c, wire.Reply{})
			os.Exit(0) // Exiting ends the box's PID namespace.
		}
		if q.Op == "file" {
			if wire.Write(c, b.file(q)) != nil {
				return
			}
			continue
		}
		reply := b.handle(q)
		if len(q.Data) >= 1<<20 {
			debug.FreeOSMemory() // Release the JSON frame and decoded input before going idle.
		}
		if wire.Write(c, reply) != nil {
			return
		}
	}
}

func (b *box) handle(q wire.Request) wire.Reply {
	switch q.Op {
	case "start", "queryStart":
		return b.start(q)
	case "list":
		return b.list(q)
	case "left":
		return b.left(q)
	case "endLeft":
		return b.endLeft(q)
	case "signal", "forget", "write", "query", "close", "read": // of a process
	default:
		return wire.Reply{Error: "unknown request"}
	}
	b.mu.Lock()
	p := b.children[q.Process]
	if p == nil {
		b.mu.Unlock()
		return wire.Reply{Error: "unknown process"}
	}
	if q.Op == "signal" && q.Signal > 0 && q.Signal <= 64 {
		defer b.mu.Unlock() // Keep forget from closing the pidfd during the signal.
		if err := p.signal(unix.Signal(q.Signal), q.Group); err != nil {
			return wire.Reply{Error: err.Error()}
		}
		return wire.Reply{}
	}
	if q.Op == "forget" {
		defer b.mu.Unlock()
		if p.exit == nil && !p.exitUnknown {
			return wire.Reply{Error: "process running"}
		}
		delete(b.children, q.Process)
		if p.cgroup != "" {
			if populated(p.cgroup) {
				if b.forgotten == nil {
					b.forgotten = map[int]string{}
				}
				b.forgotten[q.Process] = p.cgroup
			} else {
				removeCgroup(p.cgroup)
			}
		}
		if p.groupErr == nil {
			unix.Close(p.group)
		}
		for _, s := range p.streams {
			s.Forget()
		}
		return wire.Reply{}
	}
	b.mu.Unlock()
	switch q.Op {
	case "write", "query", "close":
		return p.input.request(q)
	case "read":
		if s := p.streams[q.Stream]; s != nil {
			return s.Read(q.Offset, q.Consumed)
		}
	}
	return wire.Reply{Error: "invalid request"}
}

func (p *child) signal(sig unix.Signal, group bool) error {
	if !group {
		return p.process.Signal(sig)
	}
	if p.groupErr != nil {
		return os.NewSyscallError("pidfd_open", p.groupErr)
	}
	// Our pidfd still names the original group after Wait reaps its leader.
	const pidfdSignalProcessGroup = 1 << 2 // linux/pidfd.h
	return unix.PidfdSendSignal(p.group, sig, nil, pidfdSignalProcessGroup)
}

func (b *box) list(q wire.Request) wire.Reply {
	if q.After < 0 || q.TimeoutMS < 0 || q.TimeoutMS > 60000 {
		return wire.Reply{Error: "invalid cursor or timeout"}
	}
	if q.After != 0 {
		q.TimeoutMS = 0
	}
	// Take the counter before scanning. Later changes wake the next wait.
	reply := wire.Reply{Counter: b.budget.Wait(q.Since, time.Duration(q.TimeoutMS)*time.Millisecond)}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, number := range slices.Sorted(maps.Keys(b.children)) {
		if number <= q.After {
			continue
		}
		if len(reply.Processes) == 256 {
			reply.More = true
			break
		}
		p := b.children[number]
		p.input.mu.Lock()
		reply.Processes = append(reply.Processes, wire.Process{
			Number: number, Exit: p.exit, ExitUnknown: p.exitUnknown, LastID: p.input.last, Stopped: p.input.stopped,
			Stdout: p.streams["stdout"].Status(), Stderr: p.streams["stderr"].Status(),
		})
		p.input.mu.Unlock()
	}
	return reply
}

func (b *box) start(q wire.Request) wire.Reply {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case q.ID == 0:
		return wire.Reply{Error: "missing start ID"}
	case q.ID <= b.startID:
		if q.Op == "start" {
			return wire.Reply{Error: "start ID reused"}
		}
		if q.ID < b.startID {
			return wire.Reply{Outcome: "unknown"}
		}
		return b.startReply
	case b.startReply.Outcome == "pending":
		return wire.Reply{Error: "start busy"}
	}
	b.startID = q.ID
	if q.Op == "queryStart" {
		b.startReply = wire.Reply{Outcome: "notStarted"}
		return b.startReply
	}
	b.startReply = wire.Reply{Outcome: "pending"}
	b.mu.Unlock()
	p, cmd, err := b.spawn(q)
	b.mu.Lock()
	if err != nil {
		msg := err.Error()
		if len(msg) > 4096 { // Even six JSON bytes per byte fit easily in MaxFrame.
			msg = msg[:2048] + "..." + msg[len(msg)-2048:]
		}
		b.startReply = wire.Reply{Outcome: "notStarted", Error: msg}
		return b.startReply
	}
	b.next++
	b.children[b.next] = p
	b.startReply = wire.Reply{Outcome: "started", Process: b.next}
	b.budget.Changed()
	go b.wait(p, cmd)
	return b.startReply
}

func (b *box) spawn(q wire.Request) (*child, *exec.Cmd, error) {
	if len(q.Args) == 0 {
		return nil, nil, errors.New("missing command")
	}
	// The process gets a cgroup of its own where it can; else it starts as it
	// would without.
	if b.cgroups != "" {
		dir := filepath.Join(b.cgroups, fmt.Sprintf("run-%d", q.ID))
		if fd, err := makeCgroup(dir); err != nil {
			log.Printf("cgroup %s: %v", dir, err)
		} else {
			p, cmd, err := b.run(q, &syscall.SysProcAttr{Setpgid: true, UseCgroupFD: true, CgroupFD: fd})
			unix.Close(fd)
			if err == nil {
				p.cgroup = dir
				return p, cmd, nil
			}
			os.Remove(dir)
			log.Printf("start in cgroup %s: %v", dir, err)
		}
	}
	return b.run(q, &syscall.SysProcAttr{Setpgid: true})
}

func makeCgroup(dir string) (int, error) {
	if err := os.Mkdir(dir, 0700); err != nil {
		return -1, err
	}
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		os.Remove(dir)
	}
	return fd, err
}

func (b *box) run(q wire.Request, attr *syscall.SysProcAttr) (_ *child, _ *exec.Cmd, err error) {
	cmd := exec.Command(q.Args[0], q.Args[1:]...)
	cmd.Dir, cmd.Env = q.Dir, q.Env
	cmd.SysProcAttr = attr
	p := &child{streams: make(map[string]*journal.Stream)}
	defer func() {
		if err != nil {
			for _, s := range p.streams {
				s.Forget()
			}
		}
	}()
	// Own the readers separately so Wait cannot cut off trailing output.
	for name, dst := range map[string]*io.Writer{"stdout": &cmd.Stdout, "stderr": &cmd.Stderr} {
		s, w, err := b.budget.Pipe()
		if err != nil {
			return nil, nil, err
		}
		defer w.Close()
		p.streams[name], *dst = s, w
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	p.group, p.groupErr = unix.PidfdOpen(cmd.Process.Pid, 0)
	p.process, p.input.pipe, p.input.changed = cmd.Process, stdin, b.budget.Changed
	return p, cmd, nil
}

func (b *box) wait(p *child, cmd *exec.Cmd) {
	cmd.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	if cmd.ProcessState == nil {
		p.exitUnknown = true
	} else {
		code := cmd.ProcessState.ExitCode()
		if status := cmd.ProcessState.Sys().(syscall.WaitStatus); status.Signaled() {
			code = -int(status.Signal())
		}
		p.exit = &code
	}
	b.budget.Changed()
}
