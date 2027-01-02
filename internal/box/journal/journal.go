// Package journal keeps one seekable file per output pipe for this instance.
package journal

import (
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

// StreamLimit is the most unconfirmed output one stream may hold, so that it
// can't fill the space that all streams share. The hub ends a suspended agent at
// its own limit, which must not be above this one.
const StreamLimit = 64 << 20

type Budget struct {
	dir       string
	space     *sync.Cond // protects the counter, budget and all streams
	free      int64
	perStream int64
	counter   uint64
	splice    func(int, int, int) (int64, error)
	fallocate func(int, uint32, int64, int64) error
}

func New(dir string, limit int64) *Budget {
	return &Budget{
		dir: dir, free: limit, perStream: StreamLimit, space: sync.NewCond(new(sync.Mutex)),
		splice: transfer, fallocate: unix.Fallocate,
	}
}

func (b *Budget) advance() {
	b.counter++
	b.space.Broadcast()
}

// Changed includes process and input changes in the same sequence as output.
func (b *Budget) Changed() {
	b.space.L.Lock()
	defer b.space.L.Unlock()
	b.advance()
}

func (b *Budget) Wait(since uint64, timeout time.Duration) uint64 {
	b.space.L.Lock()
	defer b.space.L.Unlock()
	if timeout > 0 && b.counter <= since {
		deadline := time.Now().Add(timeout)
		timer := time.AfterFunc(timeout, func() {
			b.space.L.Lock()
			b.space.Broadcast()
			b.space.L.Unlock()
		})
		defer timer.Stop()
		for b.counter <= since && time.Now().Before(deadline) {
			b.space.Wait()
		}
	}
	return b.counter
}

type Stream struct {
	*Budget
	file, reader                   *os.File
	first, end                     int64
	done, full, discarded, retryIO bool
	gap                            error
}

func transfer(src, dst, size int) (int64, error) {
	return unix.Splice(src, nil, dst, nil, size, unix.SPLICE_F_NONBLOCK)
}

var errRetry = errors.New("retry journal transfer")

const punch = unix.FALLOC_FL_PUNCH_HOLE | unix.FALLOC_FL_KEEP_SIZE

// Probe the actual state filesystem before starting any children.
func (b *Budget) Probe() error {
	f, r, w, err := b.open()
	if err != nil {
		return err
	}
	defer f.Close()
	defer r.Close()
	defer w.Close()
	if _, err := w.Write([]byte{1}); err != nil {
		return err
	}
	if n, err := b.splice(int(r.Fd()), int(f.Fd()), 1); err != nil {
		return os.NewSyscallError("splice", err)
	} else if n != 1 {
		return io.ErrShortWrite
	}
	return os.NewSyscallError("fallocate", b.fallocate(int(f.Fd()), punch, 0, 1))
}

func (b *Budget) open() (f, r, w *os.File, err error) {
	f, err = os.CreateTemp(b.dir, "stream-")
	if err != nil {
		return
	}
	// The last close removes the data, including on box death.
	if err = os.Remove(f.Name()); err == nil {
		r, w, err = os.Pipe()
	}
	if err != nil {
		f.Close()
	}
	return
}

// Pipe returns the journal and the writer to pass to the child.
func (b *Budget) Pipe() (*Stream, *os.File, error) {
	f, r, w, err := b.open()
	if err != nil {
		return nil, nil, err
	}
	s := &Stream{Budget: b, file: f, reader: r}
	go s.drain(r)
	return s, w, nil
}

// Wake a reader waiting for space before closing its pipe outside the lock.
func (s *Stream) Forget() {
	s.space.L.Lock()
	if !s.discarded {
		s.discarded = true
		s.free += s.end - s.first
		s.file.Close()
		s.advance()
	}
	s.space.L.Unlock()
	s.reader.Close()
}

// splice(2) consumes only the bytes transferred. Wait for readable pipes
// outside the lock so idle children reserve none of the shared budget.
func (s *Stream) drain(r *os.File) {
	defer r.Close()
	raw, err := r.SyscallConn()
	for err == nil {
		var n int64
		var cause error
		err = raw.Read(func(fd uintptr) bool {
			n, cause = s.appendFrom(int(fd))
			return cause != unix.EAGAIN
		})
		if err != nil {
			break
		}
		switch {
		case n > 0, cause == unix.EINTR:
			continue
		case cause == errRetry:
			time.Sleep(time.Second)
			continue
		}
		err = cause
		break
	}
	s.space.L.Lock()
	defer s.space.L.Unlock()
	if s.discarded {
		return
	}
	s.done = true
	if err != nil {
		s.gap = err
	}
	s.advance()
	if s.first == s.end {
		s.file.Close()
	}
}

// paused says that the stream is at its own limit. Call it with the lock held.
func (s *Stream) paused() bool { return s.end-s.first >= s.perStream }

func (s *Stream) appendFrom(fd int) (int64, error) {
	s.space.L.Lock()
	defer s.space.L.Unlock()
	for (s.free == 0 || s.paused()) && !s.discarded {
		// Notice EOF even at a cap. Wait for space only if bytes remain.
		p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(p, 0); err != nil {
			return 0, err
		}
		switch p[0].Revents {
		case 0:
			return 0, unix.EAGAIN
		case unix.POLLHUP:
			return 0, nil
		}
		s.space.Wait()
	}
	if s.discarded {
		return 0, nil
	}
	n, err := s.splice(fd, int(s.file.Fd()), int(min(s.free, s.perStream-(s.end-s.first), 65536)))
	full := err == unix.ENOSPC || err == unix.EDQUOT || err == unix.ENOMEM || err == unix.EIO && !s.retryIO
	s.retryIO = err == unix.EIO
	if n > 0 {
		s.end += n
		s.free -= n
	}
	if n > 0 || full != s.full {
		s.full = full
		s.advance()
	}
	if full {
		return 0, errRetry
	}
	return n, err
}

func (s *Stream) Status() wire.Stream {
	s.space.L.Lock()
	defer s.space.L.Unlock()
	return wire.Stream{End: s.end, EOF: s.done && s.gap == nil, Gap: s.gap != nil,
		Full: s.free == 0 || s.full, Paused: s.paused()}
}

func (s *Stream) Read(offset, consumed int64) wire.Reply {
	s.space.L.Lock()
	defer s.space.L.Unlock()
	if s.discarded {
		return wire.Reply{Error: "unknown process"}
	}
	if offset < s.first {
		return wire.Reply{Error: "gap", First: s.first}
	}
	if offset > s.end || consumed < 0 || consumed > offset {
		return wire.Reply{Error: "invalid offset"}
	}
	if consumed > s.first {
		if err := s.fallocate(int(s.file.Fd()), punch, s.first, consumed-s.first); err != nil {
			return wire.Reply{Error: err.Error()}
		}
		if s.free == 0 || s.paused() {
			s.advance()
		}
		s.free += consumed - s.first
		s.first = consumed
		if s.done && s.first == s.end {
			s.file.Close()
		}
	}
	out := wire.Reply{First: s.first, Full: s.free == 0 || s.full}
	if offset == s.end {
		out.EOF = s.done && s.gap == nil
		if s.gap != nil {
			out.Error = "gap: " + s.gap.Error()
		}
		return out
	}
	out.Data = make([]byte, min(65536, s.end-offset))
	if _, err := s.file.ReadAt(out.Data, offset); err != nil {
		if s.gap == nil {
			s.gap = err
			s.advance()
		}
		return wire.Reply{Error: "gap: " + err.Error()}
	}
	return out
}
