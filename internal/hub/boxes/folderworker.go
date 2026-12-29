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

	"github.com/afq984/noclip/internal/hub/store"
)

const (
	FolderWorkerArg = "--internal-folder"
	folderWorkers   = 4
	folderTimeout   = 3 * time.Second
)

// FolderBrowser owns slots independent of file previews. A filesystem can
// block even a killed process. Keep both reservations until Wait returns,
// but never join a worker on the request or hub shutdown path.
type FolderBrowser struct {
	db      *store.Store
	current roots
	mu      sync.Mutex
	paths   map[string]bool
	opened  map[folderID]bool
}

func NewFolderBrowser(db *store.Store, home, data, config, state string) *FolderBrowser {
	if !filepath.IsAbs(home) {
		return nil
	}
	return &FolderBrowser{
		db:      db,
		current: roots{Home: home, DataHome: data, ConfigHome: config, StateDir: state},
		paths:   map[string]bool{}, opened: map[folderID]bool{},
	}
}

type folderJob struct {
	Request FolderRequest
	Paths   folderRoots
}

type folderReply struct {
	ID      *folderID
	Page    FolderPage
	Refused *FolderError
	Failure string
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
	page, err := job.Request.run(job.Paths, func(id folderID) bool {
		var ok bool
		return out.Encode(folderReply{ID: &id}) == nil && in.Decode(&ok) == nil && ok
	})
	reply.Page = page
	if err != nil && !errors.As(err, &reply.Refused) {
		reply.Failure = err.Error()
	}
	out.Encode(reply)
}

func (b *FolderBrowser) run(ctx context.Context, q FolderRequest) (folderReply, error) {
	paths, err := (records{b.db}).folderRoots(ctx, b.current)
	if err != nil {
		return folderReply{}, err
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe", FolderWorkerArg)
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
	var reply folderReply
	out, in := json.NewEncoder(w), json.NewDecoder(r)
	if err = out.Encode(folderJob{q, paths}); err == nil {
		err = in.Decode(&reply)
	}
	if err == nil && reply.ID != nil {
		id := *reply.ID
		b.mu.Lock()
		ok := !b.opened[id]
		if ok {
			b.opened[id] = true
		}
		b.mu.Unlock()
		if ok {
			defer func() { b.mu.Lock(); delete(b.opened, id); b.mu.Unlock() }()
		}
		reply = folderReply{}
		if err = out.Encode(ok); err == nil {
			err = in.Decode(&reply)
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
	b.mu.Lock()
	if b.paths[path] || len(b.paths) >= folderWorkers {
		b.mu.Unlock()
		return refuse("busy")
	}
	b.paths[path] = true
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, folderTimeout)
	defer cancel()
	done := make(chan folderReply, 1)
	go func() {
		reply, err := b.run(ctx, q)
		b.mu.Lock()
		delete(b.paths, path)
		b.mu.Unlock()
		if err != nil {
			reply.Failure = err.Error()
		}
		done <- reply
	}()
	select {
	case <-ctx.Done():
		return refuse("slow")
	case reply := <-done:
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
}
