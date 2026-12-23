package agentcli

// A wake hook waits for weeks, and the hub ends it when a newer one connects.
// With no hub that is nobody's, so the hook ends itself.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const waiterCheck = time.Second

var errAgentGone = errors.New("the agent that ran the hook is gone")

// whileAgentLives is ctx, canceled once the process that ran the hook is gone.
// The kernel then gives the hook another parent, so no later process that gets
// the same number can be taken for it.
func whileAgentLives(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	agent := os.Getppid()
	go func() {
		tick := time.NewTicker(waiterCheck)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if os.Getppid() != agent {
					cancel(errAgentGone)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// waiter is this hook's place as the one that waits for its agent's process: a
// file naming the last hook to say it does. A hook that can't write it waits on
// as if it were alone.
type waiter struct {
	path, name string
	said       bool
}

func newWaiter() *waiter {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		var err error
		if dir, err = os.UserCacheDir(); err != nil {
			return &waiter{}
		}
	}
	// Not beside the socket: a change there reads as a hub that just restarted.
	return &waiter{path: filepath.Join(dir, "noclip-wake", strconv.Itoa(os.Getppid())),
		name: strconv.Itoa(os.Getpid()) + " " + strconv.FormatInt(time.Now().UnixNano(), 10)}
}

// say tells older hooks of this agent that this one waits, once: it is called
// only when this one is sure to go on waiting.
func (w *waiter) say() {
	if w.said || w.path == "" || os.MkdirAll(filepath.Dir(w.path), 0700) != nil {
		return
	}
	next := w.path + "." + strconv.Itoa(os.Getpid())
	if os.WriteFile(next, []byte(w.name), 0600) != nil || os.Rename(next, w.path) != nil {
		os.Remove(next)
		return
	}
	w.said = true
}

// replaced reports that a later hook waits. One that ended, as after the hub
// refused it, leaves the place to this one again.
func (w *waiter) replaced() bool {
	if !w.said {
		return false
	}
	name, err := os.ReadFile(w.path)
	if err != nil || string(name) == w.name {
		return false
	}
	later, _, _ := strings.Cut(string(name), " ")
	if waitsBeside(later) {
		return true
	}
	w.said = false
	w.say()
	return false
}

// waitsBeside reports whether the process pid runs, with the same parent as this one.
func waitsBeside(pid string) bool {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return false
	}
	// After the name in brackets: the state and the parent.
	f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(f) > 1 && f[0] != "Z" && f[0] != "X" && f[1] == strconv.Itoa(os.Getppid())
}

// pause waits before the next try to connect, and reports whether to make it.
func (w *waiter) pause(ctx context.Context, d time.Duration) bool {
	next, tick := time.After(d), time.NewTicker(waiterCheck)
	defer tick.Stop()
	for !w.replaced() {
		select {
		case <-ctx.Done():
			return false
		case <-next:
			return !w.replaced()
		case <-tick.C:
		}
	}
	return false
}
