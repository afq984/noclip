package agy

import (
	"context"
	"crypto/rand"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/transcript/conv"
)

const (
	readApart = 100 * time.Millisecond
	recheck   = 500 * time.Millisecond
	lookFor   = 2 * time.Minute
)

// Reader follows one process's conversation, including after exit. One
// goroutine drives it. On restart make a new Reader with the saved links.
// The caller supplies Links before reading, and owns the wake-up timer.
type Reader struct {
	Links           map[int64]Link
	source          Source
	gen, trajectory string
	now             func() time.Time
	next, earliest  time.Time
	watch           map[int64]time.Time // entry ID -> deadline, also for rows above the page
	tail            map[int64]step
	last            int64
}

func NewReader(s Source) *Reader {
	return &Reader{source: s, now: time.Now, watch: map[int64]time.Time{}}
}

// NextRead returns zero if nothing needs another look. A result asks
// for a read, but cannot finish or discard any entry.
func (r *Reader) NextRead() time.Time { return r.next }
func (r *Reader) Result()             { r.wake(r.now()) }
func (r *Reader) Ended()              { r.source.Running = false; r.wake(r.now()) }

func (r *Reader) wake(at time.Time) {
	if at.Before(r.earliest) {
		at = r.earliest
	}
	if r.next.IsZero() || r.next.After(at) {
		r.next = at
	}
}

type page struct {
	trajectory string
	rows       []step
	top        bool
}

func (r *Reader) page(ctx context.Context, lo, hi int64) (page, error) {
	var p page
	single := hi-lo == 1
	for {
		b, err := r.source.copy(ctx, lo, hi)
		if err != nil {
			return p, err
		}
		if p.trajectory != "" && p.trajectory != b.trajectory {
			return p, ErrReplaced
		}
		p.trajectory, p.top = b.trajectory, b.top
		visible := false
		for _, raw := range b.rows {
			if err := ctx.Err(); err != nil {
				return p, err
			}
			hi = raw.idx
			s := raw.decode(r.source.Running)
			if len(s.Events) == 0 && !s.active && !single {
				continue
			}
			if len(s.Events) > 0 {
				s.Entry = s.shown(b.trajectory, r.Links)
				visible = true
			}
			p.rows = append(p.rows, s)
		}
		if visible || p.top || lo >= hi {
			slices.Reverse(p.rows)
			return p, ctx.Err()
		}
	}
}

func (r *Reader) track(s step) {
	if !s.active {
		delete(r.watch, s.ID)
		return
	}
	now := r.now()
	until, ok := r.watch[s.ID]
	if !ok {
		until = now.Add(lookFor)
		r.watch[s.ID] = until
	}
	if now.Before(until) {
		r.wake(now.Add(recheck))
	}
}

func (r *Reader) single(ctx context.Context, trajectory string, id int64) (step, error) {
	if id <= 0 || id%spacing != 0 || id > endStep*spacing {
		return step{}, ErrInput
	}
	hi := id / spacing
	p, err := r.page(ctx, hi-1, hi)
	if err != nil {
		return step{}, err
	}
	if trajectory != p.trajectory || len(p.rows) != 1 {
		return step{}, ErrReplaced
	}
	return p.rows[0], nil
}

// Refresh gives conv.Pages.Take the newest page, then just changes.
// Calls before the minimum interval do no I/O. Use NextRead to arrange
// a trailing read even if no more frames arrive.
func (r *Reader) Refresh(ctx context.Context) (conv.Update, error) {
	u := conv.Update{Session: r.source.Session, Gen: r.gen}
	if err := ctx.Err(); err != nil {
		return u, err
	}
	if r.now().Before(r.earliest) {
		return u, nil
	}
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	r.next = time.Time{}
	defer func() { r.earliest = r.now().Add(readApart) }()
	p, err := r.page(ctx, 0, endStep)
	if err != nil {
		return u, err
	}
	tail := map[int64]step{}
	var last int64
	reset := r.trajectory != p.trajectory
	for _, s := range p.rows {
		if old, ok := r.tail[s.ID]; ok && (old.key != s.key || len(old.Events) > len(s.Events)) {
			reset = true
		}
		last = s.ID
		tail[s.ID] = s
	}
	reset = reset || last < r.last || r.last > 0 && len(p.rows) > 0 && p.rows[0].ID > r.last+spacing
	if reset {
		var b [8]byte
		rand.Read(b[:])
		r.gen = fmt.Sprintf("%x", b)
		clear(r.watch)
		r.tail = nil
		u.Whole, u.Gen = true, r.gen
	}
	u.FromStart = p.top
	// A daemon or late frame can change an entry above the newest page.
	for id, until := range r.watch {
		if _, ok := tail[id]; ok || !r.now().Before(until) {
			continue
		}
		s, err := r.single(ctx, p.trajectory, id)
		if err != nil {
			return conv.Update{}, err
		}
		p.rows = append(p.rows, s)
	}
	slices.SortFunc(p.rows, func(a, b step) int { return int(a.ID - b.ID) })
	for _, s := range p.rows {
		r.track(s)
		if len(s.Events) > 0 && !reflect.DeepEqual(s.Entry, r.tail[s.ID].Entry) {
			u.Entries = append(u.Entries, s.shown(p.trajectory, r.Links))
		}
	}
	if last == 0 {
		u.State = conv.Empty
	}
	r.trajectory, r.tail, r.last = p.trajectory, tail, last
	return u, nil
}

// Before and Entry reread just the requested range, including for
// versioned text fetch. IDs are stable across appends and status changes.
func (r *Reader) Before(ctx context.Context, gen string, id int64) ([]conv.Entry, bool, error) {
	if gen == "" || gen != r.gen {
		return nil, false, ErrReplaced
	}
	if id <= 0 || id > endStep*spacing {
		return nil, false, ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	p, err := r.page(ctx, 0, (id-1)/spacing)
	if err != nil {
		return nil, false, err
	}
	if p.trajectory != r.trajectory {
		return nil, false, ErrReplaced
	}
	var out []conv.Entry
	for _, s := range p.rows {
		r.track(s)
		if len(s.Events) > 0 {
			out = append(out, s.Entry)
		}
	}
	return out, p.top, nil
}

func (r *Reader) Entry(ctx context.Context, gen string, id int64) (conv.Entry, error) {
	if gen == "" || gen != r.gen {
		return conv.Entry{}, ErrReplaced
	}
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	s, err := r.single(ctx, r.trajectory, id)
	if err == nil && len(s.Events) == 0 {
		err = ErrReplaced
	}
	return s.Entry, err
}
