package input

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func lock(ctx context.Context, socket, terminal string) (func(), error) {
	return lockFor(ctx, socket, terminal, 3*time.Second)
}

// A zero wait performs a single LOCK_NB attempt, used by verification so that
// callers can distinguish an unfinished send from a transcript with no prompt.
func lockFor(ctx context.Context, socket, terminal string, wait time.Duration) (func(), error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base != "" {
		base = filepath.Join(base, "noclip/locks")
	} else {
		home, e := os.UserHomeDir()
		if e != nil {
			return nil, e
		}
		base = filepath.Join(home, ".cache/noclip/locks")
	}
	if e := os.MkdirAll(base, 0700); e != nil {
		return nil, e
	}
	sum := sha256.Sum256([]byte(socket + terminal))
	path := filepath.Join(base, fmt.Sprintf("term-%x.lock", sum[:8]))
	fd, e := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), path)
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			return func() { syscall.Flock(fd, syscall.LOCK_UN); f.Close() }, nil
		}
		if wait == 0 {
			f.Close()
			return nil, e
		}
		if e != syscall.EWOULDBLOCK && e != syscall.EAGAIN {
			f.Close()
			return nil, e
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
