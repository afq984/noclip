package agy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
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
	stream
	retryUntil      time.Time
	Links           map[int64]Link
	source          Source
	gen, trajectory string
	now             func() time.Time
	next, earliest  time.Time
	watch           map[int64]watch // includes unfinished rows above the page
	tail            map[int64]step
	last            int64
}

type watch struct {
	until time.Time
	call  string
}

func NewReader(s Source) *Reader {
	return &Reader{source: s, now: time.Now, watch: map[int64]watch{}}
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
	trajectory  string
	rows        []step
	top         bool
	first, last int64 // actual batch bounds, including hidden steps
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
			p.first = (raw.idx + 1) * spacing
			p.last = max(p.last, p.first)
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
	w, ok := r.watch[s.ID]
	if !ok {
		w.until = now.Add(lookFor)
	}
	if len(s.Events) > 0 && s.Events[0].Call != nil {
		w.call = s.Events[0].Call.CallID
	}
	r.watch[s.ID] = w
	if now.Before(w.until) {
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
	if trajectory == p.trajectory && len(p.rows) == 0 {
		return step{}, ErrNotReady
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
		if ctx.Err() != nil {
			return u, ctx.Err()
		}
		if errors.Is(err, ErrInput) {
			return u, err
		}
		if r.retryUntil.IsZero() {
			r.retryUntil = r.now().Add(lookFor)
		}
		if r.now().Before(r.retryUntil) {
			r.wake(r.now().Add(recheck))
			if errors.Is(err, ErrNotReady) && len(r.samples) == 0 && r.gen == "" {
				u.State = conv.Reading
				return u, nil
			}
		}
		// Preserve the last successful read. A file error mustn't blank
		// the page or stop the caller from draining stdout.
		r.fallback = true
		p = page{trajectory: r.trajectory, last: r.last, rows: slices.Collect(maps.Values(r.tail))}
		if len(r.samples) == 0 && r.extras[r.last+1].ID == 0 {
			r.place(r.last, notice("unreadable", "The conversation file could not be read."))
		}
	} else {
		r.retryUntil = time.Time{}
	}
	if r.trajectory != "" && p.trajectory != r.trajectory {
		r.stream = stream{}
		clear(r.watch)
	}
	rows := map[int64]step{}
	last := p.last
	for _, s := range p.rows {
		rows[s.ID] = s
	}
	reset := r.gen == "" || r.trajectory != p.trajectory || last < r.last
	if r.last != 0 && err == nil && p.first > r.last+spacing {
		reset = true
	}
	if e := r.revisit(ctx, p.trajectory, rows, last, err != nil); e != nil {
		return u, e
	}
	r.compare(rows, last)
	if r.fallback {
		for id := range r.samples {
			s := rows[id]
			s.ID = id
			rows[id] = r.supplement(s)
		}
	}
	maps.Copy(rows, r.extras)
	for id, s := range rows {
		if old, ok := r.tail[id]; ok && (old.key != s.key || len(old.Events) > len(s.Events)) {
			reset = true
		}
	}
	if reset {
		var b [8]byte
		rand.Read(b[:])
		r.gen = fmt.Sprintf("%x", b)
		r.tail = nil
		u.Whole, u.Gen = true, r.gen
	}
	u.FromStart = p.top
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		s := rows[id]
		r.track(s)
		// Only the SQLite batch sets a whole page's start. Older changes
		// belong to readers that already have that part of the file.
		if reset && !p.top && id < p.first {
			continue
		}
		if len(s.Events) > 0 && !reflect.DeepEqual(s.Entry, r.tail[id].Entry) {
			u.Entries = append(u.Entries, s.shown(p.trajectory, r.Links))
		}
	}
	if len(rows) == 0 {
		u.State = conv.Empty
	}
	r.trajectory, r.tail, r.last = p.trajectory, rows, last
	return u, nil
}

// A daemon or late frame can change an entry above the newest page.
func (r *Reader) revisit(ctx context.Context, trajectory string, rows map[int64]step, last int64, unavailable bool) error {
	for id, w := range r.watch {
		if _, ok := rows[id]; ok {
			continue
		}
		if !r.now().Before(w.until) && (r.source.Running || w.call == "") {
			if r.samples[id] != nil {
				r.fallback = true
			}
			// Stop polling, but a late tool update still names this step.
			if w.call == "" {
				delete(r.watch, id)
			}
			continue
		}
		if id > last || unavailable {
			r.wake(r.now().Add(recheck))
			continue
		}
		s, e := r.single(ctx, trajectory, id)
		if errors.Is(e, ErrNotReady) {
			r.wake(r.now().Add(recheck))
			continue
		}
		if e != nil {
			return e
		}
		rows[id] = s
	}
	return nil
}

// Before and Entry reread just the requested range, including for
// versioned text fetch. IDs are stable across appends and status changes.
func (r *Reader) Before(ctx context.Context, gen string, id int64) ([]conv.Entry, bool, error) {
	if gen == "" || gen != r.gen {
		return nil, false, ErrReplaced
	}
	if id <= 0 || id >= (endStep+1)*spacing {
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
	for n, extra := range r.extras {
		if n < id && (p.top || n > p.first) {
			p.rows = append(p.rows, extra)
		}
	}
	slices.SortFunc(p.rows, func(a, b step) int { return int(a.ID - b.ID) })
	for _, s := range p.rows {
		r.track(s)
		if len(s.Events) > 0 {
			out = append(out, r.supplement(s).shown(r.trajectory, r.Links))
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
	if extra, ok := r.extras[id]; ok {
		return extra.shown(r.trajectory, r.Links), nil
	}
	if s, ok := r.tail[id]; ok && r.fallback && r.samples[id] != nil {
		return s.shown(r.trajectory, r.Links), nil
	}
	s, err := r.single(ctx, r.trajectory, id)
	if errors.Is(err, ErrNotReady) || err == nil && len(s.Events) == 0 {
		err = ErrReplaced
	}
	return s.Entry, err
}
