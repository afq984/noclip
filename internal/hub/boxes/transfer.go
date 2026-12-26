package boxes

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
)

// Each pool gives at most two of its four places to any one box.
// A transfer holds its path until the response ends. Page lookups
// (empty path) use a separate pool and share a connection per page.
type fileSlots struct {
	mu    sync.Mutex
	used  [4]struct{ box, path string }
	freed chan struct{}
}

func (s *fileSlots) take(ctx context.Context, id, path string) (func(), string) {
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		free, held, same := -1, 0, false
		for i, v := range s.used {
			if v.box == "" {
				free = i
			}
			if v.box == id {
				held++
				if path != "" && v.path == path {
					same = true
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, fileFailure(err)
		}
		if free >= 0 && held < 2 && !same {
			slot := &s.used[free]
			slot.box, slot.path = id, path
			return func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				slot.box, slot.path = "", ""
				if s.freed != nil {
					close(s.freed)
					s.freed = nil
				}
			}, ""
		}
		if wait.Err() != nil {
			if same {
				return nil, "read_pending"
			}
			return nil, "busy"
		}
		if s.freed == nil {
			s.freed = make(chan struct{})
		}
		freed := s.freed
		s.mu.Unlock()
		select {
		case <-freed:
		case <-wait.Done():
		}
		s.mu.Lock()
	}
}

func fileFailure(err error) string {
	if e, ok := errors.AsType[*client.ReplyError](err); ok {
		if e.Message == "unknown process" {
			return "box_old"
		}
		return e.Message // client.Files allows only fixed error codes
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, errStale) || errors.Is(err, context.Canceled) {
		return "box_offline"
	}
	return "box_reply"
}

type fileSession struct {
	read     func(context.Context, string, int64, int) (*wire.FileChunk, string)
	instance string
	close    func()
}

const fileWait = 5 * time.Second

// Use only a router already admitted for this box. Register the dial and
// each read separately so shutdown never waits for a slow HTTP writer.
func (m *Manager) filesFrom(ctx context.Context, id, path string) (*fileSession, string) {
	if !launch.ValidID(id) || id == launch.HostID {
		return nil, "box_offline"
	}
	m.mu.Lock()
	r := m.routers[id]
	m.mu.Unlock()
	if r == nil {
		return nil, "box_offline"
	}
	pool := &m.transfers
	if path == "" {
		pool = &m.probes
	}
	start, cancel := context.WithTimeout(ctx, fileWait)
	defer cancel()
	call, done, err := r.begin(start, true)
	if err != nil {
		return nil, "box_offline"
	}
	defer done()
	release, code := pool.take(call, id, path)
	if code != "" {
		return nil, code
	}
	files, err := r.client.Files(call)
	if err != nil {
		release()
		return nil, fileFailure(err)
	}
	closeFiles := sync.OnceFunc(func() { files.Close(); release() })
	stop := context.AfterFunc(r.ctx, closeFiles)
	leave := context.AfterFunc(ctx, closeFiles)
	session := &fileSession{instance: r.client.Instance(), close: func() { stop(); leave(); closeFiles() }}
	session.read = func(ctx context.Context, name string, offset int64, count int) (*wire.FileChunk, string) {
		call, done, err := r.begin(ctx, true)
		if err != nil {
			return nil, "box_offline"
		}
		defer done()
		turn, cancel := context.WithTimeout(call, fileWait)
		defer cancel()
		c, err := files.Read(turn, name, offset, count)
		if err != nil {
			if r.ctx.Err() != nil {
				return nil, "box_offline"
			}
			return nil, fileFailure(err)
		}
		return c, ""
	}
	return session, ""
}
