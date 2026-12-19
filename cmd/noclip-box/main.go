// Command noclip-box owns the child processes and their pipes for one box.
package main

import (
	"crypto/rand"
	"flag"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"os/exec"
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
	instance string
	budget   *journal.Budget
	mu       sync.Mutex
	next     int
	children map[int]*child
}

type child struct {
	process     *os.Process
	group       int
	input       input
	streams     map[string]*journal.Stream
	exit        *int
	exitUnknown bool
}

func (b *box) serve(c net.Conn) {
	defer c.Close()
	hello := wire.Hello{Version: wire.Version, Instance: b.instance}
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
		if wire.Read(c, &q) != nil {
			return
		}
		if q.Op == "stop" {
			wire.Write(c, wire.Reply{})
			os.Exit(0) // Exiting ends the box's PID namespace.
		}
		if wire.Write(c, b.handle(q)) != nil {
			return
		}
	}
}

func (b *box) handle(q wire.Request) wire.Reply {
	switch q.Op {
	case "start":
		return b.start(q)
	case "list":
		return b.list(q)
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
		unix.Close(p.group)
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
	if len(q.Args) == 0 {
		return wire.Reply{Error: "missing command"}
	}
	cmd := exec.Command(q.Args[0], q.Args[1:]...)
	cmd.Dir, cmd.Env = q.Dir, q.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &child{streams: make(map[string]*journal.Stream)}
	// Own the readers separately so Wait cannot cut off trailing output.
	for name, dst := range map[string]*io.Writer{"stdout": &cmd.Stdout, "stderr": &cmd.Stderr} {
		s, w, err := b.budget.Pipe()
		if err != nil {
			return wire.Reply{Error: err.Error()}
		}
		defer w.Close()
		p.streams[name], *dst = s, w
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return wire.Reply{Error: err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return wire.Reply{Error: err.Error()}
	}
	p.group, _ = unix.PidfdOpen(cmd.Process.Pid, 0)
	p.process, p.input.pipe, p.input.changed = cmd.Process, stdin, b.budget.Changed
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	b.children[b.next] = p
	b.budget.Changed()
	go b.wait(p, cmd)
	return wire.Reply{Process: b.next}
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
