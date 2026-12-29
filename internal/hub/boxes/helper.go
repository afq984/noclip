package boxes

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/client"
)

var helperTimeout = 30 * time.Second

// runHelper runs a Claude Code helper, the command made for the box's home,
// and returns its whole stdout: at most limit bytes, from a run that ended
// with status zero within helperTimeout. It saves both positions
// before the box can drop what it read, and forgets the helper only through
// cleanHelper, so cleanHelper can take over after a restart at any point.
// Output stays out of the store and out of errors.
func (r *router) runHelper(ctx context.Context, kind string, limit int, command func(home string) (client.Command, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return nil, err
	}
	defer done()
	b, err := (records{r.local.db}).load(ctx, r.local.id)
	cmd, err2 := command(b.Home)
	if err = cmp.Or(err, err2); err != nil {
		return nil, err
	}
	s, err := r.issueStart(ctx, startIntent{Source: "hub", Key: kind + ":" + rand.Text(), Kind: kind, Harness: "claude"},
		func(*start) (client.Command, error) { return cmd, nil })
	if err == nil && s.Outcome != "started" {
		err = fmt.Errorf("%s helper %s", kind, s.Outcome)
	}
	if err != nil {
		return nil, err
	}
	k := child{s.startKey, s.Process}
	var out []byte
	err = whileWaiting(ctx, nil, func() error {
		if err := r.drainHelper(ctx, k, nil, func(at int64, data []byte) error {
			if at != int64(len(out)) || len(data) > limit-len(out) {
				return errStale
			}
			out = append(out, data...)
			return nil
		}); err != nil {
			return err
		}
		p, err := r.helperExit(ctx, k)
		if err == nil && (p.Exit == nil || *p.Exit != 0) {
			err = errHelperFailed
		}
		return err
	})
	// The caller can leave now. Cleanup has its own time with the box, since
	// one cut short closes the box to new work until recovery.
	clean, box := context.WithoutCancel(ctx), &boxTime{5 * time.Second}
	if err != nil && err != errHelperFailed {
		call, done := box.call(clean)
		r.client.Signal(call, k.Process, syscall.SIGKILL, true)
		done()
		err = cmp.Or(ctx.Err(), errHelperFailed) // The cause can hold box data.
	}
	if err = cmp.Or(err, whileWaiting(clean, box, func() error { return r.cleanHelper(clean, k, box) })); err != nil {
		return nil, fmt.Errorf("%s helper: %w", kind, err)
	}
	return out, nil
}

var errHelperFailed = errors.New("failed, or its output is unusable")

func whileWaiting(ctx context.Context, box *boxTime, step func() error) error {
	for {
		if err := step(); err != errHelperWaiting {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
		if box != nil { // the wait for its exit is for the box too
			if box.left -= 20 * time.Millisecond; box.left <= 0 {
				return context.DeadlineExceeded
			}
		}
	}
}
