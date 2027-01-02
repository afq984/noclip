package boxes

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// Reserve a whole line, room for the read crossing its end, and
// one incoming chunk. A visit never waits for space partway through.
const (
	lineSpace = adapter.MaxLine + 64<<10
	maxVisits = (256 << 20) / (lineSpace + 64<<10)
)

// callTimeout is how long a box may take to answer, and how long a visit may
// wait for its box altogether. Time in the database doesn't count: on a slow
// disk that would take a healthy box for one that doesn't answer.
var callTimeout = 10 * time.Second

// boxTime is what one job may still wait for its box, over all it asks.
type boxTime struct{ left time.Duration }

// call bounds one exchange with the box by what's left, and takes off what it
// took when done is called. A nil one bounds nothing.
func (b *boxTime) call(ctx context.Context) (context.Context, func()) {
	if b == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithTimeout(ctx, b.left)
	begun := time.Now()
	return ctx, func() {
		cancel()
		b.left -= time.Since(begun)
	}
}

// Queue only one waiter per box at the shared limit. After each
// handoff the next child in this box joins behind the other boxes.
func (r *router) reserveLine(ctx context.Context) error {
	select {
	case r.waiting <- struct{}{}:
		defer func() { <-r.waiting }()
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case r.pool <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// One pass per box. More requests an immediate follow-up watch.
// Keep only positions and status between passes on the same router.
type outputPass struct {
	owner   *router
	epoch   uint64 // set only on successful reconnect
	seen    map[child]readProgress
	status  map[child]wire.Process
	Counter uint64
	listed  int
	blocked bool // the shared journal stalled after an idle watch
	late    bool // the box opens although a line may be stuck in its full journal
	More    bool
	Stalled []child
	cut     bool // for a release: its output was still coming
	held    int  // ended agents left out of an opening, their release failing
}

// unsure says that the agent's stdout ends within a line, or isn't read on.
// With a full journal that may be stuck.
func (p readProgress) unsure() bool {
	return !p.Capped && !p.Failed && (p.Partial || p.Stdout.Stalled || p.Stderr.Stalled)
}

func (s streamProgress) current(w wire.Stream) bool {
	return s.Stalled || s.End == w.End && s.EOF == w.EOF && !w.Gap
}

// A release can win after enumeration, after Watch or before a read.
// Only a durable Forget for this exact binding explains a missing child.
func (r *router) released(ctx context.Context, k child) bool {
	var released bool
	return k.Box == r.local.id && k.Instance == r.client.Instance() &&
		r.local.db.DB.QueryRowContext(ctx, `SELECT p.forget_state<>'kept'`+agentBinding,
			k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime).Scan(&released) == nil && released
}

// failedVisit is what a pass saw of an agent whose visit failed: nothing to wait
// for now, and to be visited again. Admission holds it to what is saved.
func (r *router) failedVisit(ctx context.Context, k child) readProgress {
	p := readProgress{Failed: true, Stdout: streamProgress{Stalled: true}, Stderr: streamProgress{Stalled: true}}
	r.local.db.DB.QueryRowContext(ctx, `SELECT stdout_consumed,stderr_consumed FROM box_processes
		WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process).Scan(&p.savedOut, &p.savedErr)
	return p
}

// Visit each known child once. At a full journal, any read could
// release space on another pipe. Require a fresh, idle watch before
// reporting a stall, even if the last read still saw a full journal.
func (r *router) readBox(ctx context.Context, known []child, prev outputPass, commit commitOutput, publish func(child, adapter.Live)) (outputPass, error) {
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return outputPass{}, err
	}
	defer done()
	call, cancel := context.WithTimeout(ctx, callTimeout)
	snap, err := r.client.Watch(call, 0, 0)
	cancel()
	if err != nil {
		r.pause()
		return outputPass{}, err
	}
	pass := outputPass{owner: r, Counter: snap.Counter, listed: len(snap.Processes), seen: make(map[child]readProgress), status: make(map[child]wire.Process)}
	var full, visited bool
	for _, k := range known {
		i, ok := slices.BinarySearchFunc(snap.Processes, k.Process, func(p wire.Process, n int) int { return p.Number - n })
		if !ok || k.Instance != r.client.Instance() {
			if r.released(ctx, k) {
				continue
			}
			r.pause()
			return outputPass{}, refuse(k, "its process is gone from the box", errStale)
		}
		p := snap.Processes[i]
		last := prev.status[k]
		sameExit := p.ExitUnknown == last.ExitUnknown && (p.Exit == last.Exit ||
			p.Exit != nil && last.Exit != nil && *p.Exit == *last.Exit)
		if (p.Exit != nil || p.ExitUnknown) && (prev.owner != r || !sameExit) {
			if err := r.local.saveExit(ctx, k, p, false); err != nil {
				if err == errStale && r.released(ctx, k) {
					continue
				}
				r.pause()
				return outputPass{}, err
			}
		}
		pass.status[k] = p
		full = full || p.Stdout.Full || p.Stderr.Full
		old, seen := prev.seen[k]
		var unchanged int64
		if prev.owner == r && seen && !old.Failed && old.Stdout.current(p.Stdout) {
			if !old.More && old.Stderr.current(p.Stderr) {
				pass.seen[k] = old
				if p.Stdout.Full && old.unsure() {
					pass.Stalled = append(pass.Stalled, k)
				}
				continue
			}
			if old.Partial {
				unchanged = old.Stdout.End
			}
		}
		got, err := r.readOutput(ctx, k, unchanged, commit, func(item adapter.Live) { publish(k, item) })
		if err == sql.ErrNoRows && r.released(ctx, k) {
			delete(pass.status, k)
			continue
		}
		if err != nil {
			if r.setAside(ctx, k, "read", err) {
				pass.seen[k] = r.failedVisit(ctx, k)
				continue
			}
			return outputPass{}, err
		}
		r.failing.Delete(agentFailure{k, "read"})
		visited = true
		pass.seen[k] = got
		pass.More = pass.More || got.More
		full = full || got.Stdout.Full || got.Stderr.Full
	}
	for _, k := range known {
		got, p := pass.seen[k], pass.status[k]
		if got.automatic || !got.Capped {
			continue
		}
		// The box counts from the last confirmation, which can trail the saved
		// offset, and so can pause a stream before the limit here.
		early := p.Stdout.Paused && got.Stdout.first < got.savedOut || p.Stderr.Paused && got.Stderr.first < got.savedErr
		if !early && r.held(k, got, p) < unreadLimit {
			continue
		}
		sure := r.confirmSaved(ctx, k, &got, p)
		pass.seen[k] = got
		if !sure {
			continue // in doubt leave the agent suspended
		}
		if r.held(k, got, p) < unreadLimit {
			pass.More = pass.More || early
			continue
		}
		if err := r.limitUnread(ctx, k); err != nil {
			return outputPass{}, err
		}
		got.automatic = true
		pass.seen[k] = got
	}
	if full && r.setUnreadAside(ctx, known, pass) {
		pass.More = true
		pass.Stalled = nil
	}
	if visited && full {
		pass.More = true
		pass.Stalled = nil
	}
	if len(pass.Stalled) != 0 {
		pass.blocked = true
		r.pause()
	}
	for _, k := range known {
		if pass.seen[k].Capped {
			pass.Stalled = append(pass.Stalled, k)
		}
	}
	return pass, nil
}

// A suspended agent must not consume the shared journal indefinitely.
// Gaps and emergency acknowledgements can outrun the saved offsets.
// Keep those offsets intact for admission and loss accounting.
// The box stops reading a stream at journal.StreamLimit, never below this.
const unreadLimit = 64 << 20

// held is how much of a suspended agent's unread output the box has, as far as it has said.
func (r *router) held(k child, got readProgress, p wire.Process) int64 {
	left := func(name string, end, saved int64, stream streamProgress) int64 {
		if to, ok := r.dropped.Load(agentFailure{k, name}); ok {
			saved = max(saved, to.(int64))
		}
		return max(0, end-max(saved, stream.first))
	}
	return left("stdout", p.Stdout.End, got.savedOut, got.Stdout) + left("stderr", p.Stderr.End, got.savedErr, got.Stderr)
}

// confirmSaved confirms again what is saved of a suspended agent's output, and
// asks where the rest begins. Neither the watch nor the last visit can tell: a
// confirmation that seemed to fail can still have reached the box.
func (r *router) confirmSaved(ctx context.Context, k child, got *readProgress, p wire.Process) bool {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	confirm := func(name string, end, saved int64, stream *streamProgress) bool {
		if end == 0 {
			return true
		}
		out, err := r.client.Read(ctx, k.Process, name, end, saved)
		// A failed journal may not say where the rest begins, and then First is 0.
		if gap, ok := errors.AsType[*client.GapError](err); ok && gap.First > 0 {
			out.First, err = gap.First, nil
		}
		stream.first = max(stream.first, out.First)
		return err == nil
	}
	return confirm("stdout", p.Stdout.End, got.savedOut, &got.Stdout) && confirm("stderr", p.Stderr.End, got.savedErr, &got.Stderr)
}

func (r *router) limitUnread(ctx context.Context, k child) error {
	return r.local.db.Tx(ctx, func(c *sql.Conn) error {
		result, err := c.ExecContext(ctx, `UPDATE box_stream_ranges SET reason='auto:limit:'||substr(reason,1,900)
			WHERE box=? AND instance=? AND process=? AND kind='fault' AND reason NOT GLOB 'auto:*' AND `+canCutOff, k.Box, k.Instance, k.Process)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		return markClosing(ctx, c, k)
	})
}

// Recovery can still run user-directed cleanup. Recheck the exact
// binding before handing off to Stop, close, signal or explicit discard.
func (p outputPass) cleanup(ctx context.Context, k child, action func(context.Context, child) error) error {
	r := p.owner
	if !slices.Contains(p.Stalled, k) {
		return errStale
	}
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return err
	}
	defer done()
	if k.Box != r.local.id || k.Instance != r.client.Instance() {
		return errStale
	}
	if _, err := r.local.outputStart(ctx, k); err != nil {
		return err
	}
	return action(ctx, k)
}

// Several suspended agents below the individual limit can fill the shared
// journal. Only after a durable fault, acknowledge through the watched ends.
// Leave the saved offsets alone so release accounts for the entire loss.
func (r *router) setUnreadAside(ctx context.Context, known []child, pass outputPass) (made bool) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	for _, k := range known {
		if !pass.seen[k].Capped {
			continue
		}
		p := pass.status[k]
		for _, s := range []struct {
			name string
			end  int64
		}{{"stdout", p.Stdout.End}, {"stderr", p.Stderr.End}} {
			stream := agentFailure{k, s.name}
			if to, ok := r.dropped.Load(stream); s.end == 0 || ok && to.(int64) >= s.end {
				continue
			}
			if _, err := r.client.Read(ctx, k.Process, s.name, s.end, s.end); err == nil {
				r.dropped.Store(stream, s.end)
				made = true
			}
		}
	}
	return made
}
