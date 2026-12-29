package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
)

const (
	FolderWorkerArg = "--internal-folder"
	folderWorkers   = 4
	folderProcesses = 8 // active and still waiting for a filesystem
	folderTimeout   = 3 * time.Second
)

// FolderBrowser owns slots independent of file previews. A worker still
// stuck after a kill keeps its folder reservation but frees its active slot.
type FolderBrowser struct {
	db              *store.Store
	current         roots
	mu              sync.Mutex
	active          int
	paths           map[string]context.CancelFunc
	opened, lookups map[folderID]bool
	closed          bool
	stopping        sync.WaitGroup
	kill            func(*os.Process) error
	move            func([]int) error
}

func NewFolderBrowser(db *store.Store, home, data, config, state string) *FolderBrowser {
	if !filepath.IsAbs(home) {
		return nil
	}
	return &FolderBrowser{
		db: db, current: roots{Home: home, DataHome: data, ConfigHome: config, StateDir: state},
		paths: map[string]context.CancelFunc{}, opened: map[folderID]bool{}, lookups: map[folderID]bool{},
		kill: (*os.Process).Kill, move: launch.MoveAway,
	}
}

// Close waits only for killing or moving the workers, never the filesystem.
func (b *FolderBrowser) Close() {
	b.mu.Lock()
	b.closed = true
	for _, cancel := range b.paths {
		cancel()
	}
	b.mu.Unlock()
	b.stopping.Wait()
}

type folderGrant struct{ OK, SkipLookups bool }

type folderJob struct {
	Request FolderRequest
	Paths   folderRoots
}

type folderReply struct {
	ID          *folderID
	Page        FolderPage
	Refused     *FolderError
	Failure     string
	LookupsSlow bool
}

// FolderWorker runs in a fresh copy of noclip, with only pipes to the
// parent. Ask for the inode slot before reading anything in the directory.
func FolderWorker() {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var job folderJob
	if in.Decode(&job) != nil || len(job.Paths) == 0 {
		return
	}
	var reply folderReply
	page, err := job.Request.run(job.Paths, func(id folderID) folderGrant {
		var grant folderGrant
		if out.Encode(folderReply{ID: &id}) != nil || in.Decode(&grant) != nil {
			return folderGrant{}
		}
		return grant
	})
	reply.Page = page
	reply.LookupsSlow = page.lookupsSlow
	if err != nil && !errors.As(err, &reply.Refused) {
		reply.Failure = err.Error()
	}
	out.Encode(reply)
}

func (b *FolderBrowser) run(ctx context.Context, q FolderRequest, path string, started chan<- *os.Process, partial chan<- FolderPage) (folderReply, error) {
	paths, err := (records{b.db}).folderRoots(ctx, b.current)
	if err != nil {
		return folderReply{}, err
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe", FolderWorkerArg)
	cmd.Cancel = func() error { return b.kill(cmd.Process) }
	cmd.Env = []string{"GOMAXPROCS=1", "GORACE=atexit_sleep_ms=0"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	w, err := cmd.StdinPipe()
	if err != nil {
		return folderReply{}, err
	}
	defer w.Close()
	r, err := cmd.StdoutPipe()
	if err != nil {
		return folderReply{}, err
	}
	defer r.Close()
	if err := cmd.Start(); err != nil {
		return folderReply{}, err
	}
	started <- cmd.Process
	var reply folderReply
	out, in := json.NewEncoder(w), json.NewDecoder(r)
	if err = out.Encode(folderJob{q, paths}); err == nil {
		err = in.Decode(&reply)
	}
	if err == nil && reply.ID != nil {
		id := *reply.ID
		b.mu.Lock()
		grant := folderGrant{OK: !b.opened[id], SkipLookups: b.lookups[id]}
		if grant.OK {
			b.opened[id] = true
		}
		b.mu.Unlock()
		reply = folderReply{}
		if err = out.Encode(grant); err == nil {
			err = in.Decode(&reply)
		}
		if grant.OK {
			if reply.LookupsSlow {
				// The read itself finished. Until the lookup exits, further
				// listings can return ordinary entries and creation can proceed.
				b.mu.Lock()
				delete(b.paths, path)
				delete(b.opened, id)
				b.lookups[id] = true
				b.mu.Unlock()
				partial <- reply.Page
				defer func() { b.mu.Lock(); delete(b.lookups, id); b.mu.Unlock() }()
			} else {
				defer func() { b.mu.Lock(); delete(b.opened, id); b.mu.Unlock() }()
			}
		}
	}
	w.Close()
	if waitErr := cmd.Wait(); err == nil {
		err = waitErr
	}
	return reply, err
}

func (b *FolderBrowser) Do(ctx context.Context, q FolderRequest) (FolderPage, error) {
	path := filepath.Clean(q.path(b.current.Home))
	refuse := func(why string) (FolderPage, error) {
		return FolderPage{}, &FolderError{Folder: homeShort(path, b.current.Home), Why: why}
	}
	ctx, cancel := context.WithTimeout(ctx, folderTimeout)
	defer cancel()
	b.mu.Lock()
	if b.closed || b.paths[path] != nil || b.active >= folderWorkers || len(b.paths)+len(b.lookups) >= folderProcesses {
		b.mu.Unlock()
		return refuse("busy")
	}
	b.paths[path] = cancel
	b.active++
	b.stopping.Add(1)
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.active--; b.mu.Unlock() }()
	started := make(chan *os.Process, 1)
	partial := make(chan FolderPage, 1)
	done := make(chan struct{})
	var reply folderReply
	go func() {
		defer close(done)
		var err error
		reply, err = b.run(ctx, q, path, started, partial)
		if !reply.LookupsSlow {
			b.mu.Lock()
			delete(b.paths, path)
			b.mu.Unlock()
		}
		if err != nil {
			reply.Failure = err.Error()
		}
	}()
	select {
	case <-ctx.Done():
	case page := <-partial:
		cancel()
		go b.retire(started, done)
		return page, nil
	case <-done:
		b.stopping.Done()
		if ctx.Err() != nil {
			return refuse("slow")
		}
		if reply.Failure != "" {
			log.Printf("folder %q: %s", path, reply.Failure)
			return refuse("failed")
		}
		if reply.Refused != nil {
			return FolderPage{}, reply.Refused
		}
		return reply.Page, nil
	}
	go b.retire(started, done)
	return refuse("slow")
}

// CommandContext has sent (or is sending) SIGKILL. A silent filesystem
// can keep a process in the unit even after its hub has gone.
func (b *FolderBrowser) retire(started <-chan *os.Process, done <-chan struct{}) {
	defer b.stopping.Done()
	select {
	case <-done:
		return
	case <-time.After(200 * time.Millisecond):
	}
	select {
	case p := <-started:
		if err := b.move([]int{p.Pid}); err != nil {
			log.Printf("a stuck folder worker may delay hub shutdown: %v", err)
		}
	default:
	}
}
