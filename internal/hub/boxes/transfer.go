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

type fileSlot struct {
	box, path string
	download  bool
}

// Each pool gives at most two of its four places to any one box.
// Previews and pictures take turns on a path. One download can stream
// alongside them, even on that same path. Keep one place in the hub
// available for previews and pictures. Page lookups use their own pool.
type fileSlots struct {
	pool slotPool
	used [4]fileSlot
}

func (s *fileSlots) take(ctx context.Context, want fileSlot) (func(), string) {
	return s.pool.take(ctx, s.used[:], want)
}

// PreviewSlots bounds the pictures and texts kept for browsers, independently
// of connections to boxes. A buffered response no longer needs the path.
type PreviewSlots struct {
	pool slotPool
	used [8]fileSlot
}

// Take reserves space from before the read until the browser is done.
func (s *PreviewSlots) Take(ctx context.Context, box string) (func(), string) {
	return s.pool.take(ctx, s.used[:], fileSlot{box: box})
}

// Each box can use up to half of a pool.
type slotPool struct {
	mu    sync.Mutex
	freed chan struct{}
}

func (s *slotPool) take(ctx context.Context, used []fileSlot, want fileSlot) (func(), string) {
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		free, held, downloads := -1, 0, 0
		blocked := ""
		for i, v := range used {
			if v.box == "" {
				free = i
			}
			if v.download {
				downloads++
			}
			if v.box == want.box {
				held++
				if want.download && v.download {
					blocked = "box_downloading"
				} else if want.path != "" && v == want {
					blocked = "read_pending"
				}
			}
		}
		if want.download && downloads >= 3 && blocked == "" {
			blocked = "downloads_full"
		}
		if err := ctx.Err(); err != nil {
			return nil, fileFailure(err)
		}
		if free >= 0 && held < len(used)/2 && blocked == "" {
			slot := &used[free]
			*slot = want
			return func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				*slot = fileSlot{}
				if s.freed != nil {
					close(s.freed)
					s.freed = nil
				}
			}, ""
		}
		if wait.Err() != nil {
			if blocked != "" {
				return nil, blocked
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
func (m *Manager) filesFrom(ctx context.Context, id string, q FileRequest) (*fileSession, string) {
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
	if q.Path == "" {
		pool = &m.probes
	}
	start, cancel := context.WithTimeout(ctx, fileWait)
	defer cancel()
	call, done, err := r.begin(start, true)
	if err != nil {
		return nil, "box_offline"
	}
	defer done()
	release, code := pool.take(call, fileSlot{box: id, path: q.Path, download: q.Download})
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
