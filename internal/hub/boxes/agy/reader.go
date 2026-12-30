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
// The caller supplies Links, Sent and Refused before reading, and owns the wake-up timer.
type Reader struct {
	stream
	retryUntil      time.Time
	failed          error
	Links           map[int64]Link
	Sent            []Sent              // in the order written
	guessed         map[[2]string]int64 // by the trajectory and the line of one of Sent, its row
	Refused         map[string]Refused  // by the call that asked
	source          Source
	gen, trajectory string
	now             func() time.Time
	timeout         time.Duration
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
	return &Reader{source: s, stream: newStream(), now: time.Now, timeout: readFor, watch: map[int64]watch{}, guessed: map[[2]string]int64{}}
}

// NextRead returns zero if nothing needs another look. A result asks
// for a read, but cannot finish or discard any entry.
func (r *Reader) NextRead() time.Time { return r.next }
func (r *Reader) Result()             { r.wake(r.now()) }

// Failed is why the last read did, or nil. Refresh itself goes on with what it has.
func (r *Reader) Failed() error { return r.failed }

func (r *Reader) Ended() {
	r.source.Running = false
	r.recheckCalls("")
	r.wake(r.now())
}

// InUse is for a conversation of which no process tells: whether one may still write it, by File.
func (r *Reader) InUse(on bool) {
	if r.source.Running && !on {
		r.Ended()
	}
	r.source.Running = on
}

// Exit gives all unfinished calls one last look. A live update names one.
func (r *Reader) recheckCalls(call string) {
	for id, w := range r.watch {
		if w.call != "" && (call == "" || w.call == call) {
			w.until = r.now().Add(lookFor)
			r.watch[id] = w
		}
	}
}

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
		r.guess(b)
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
				s.Entry = r.shown(s, b.trajectory)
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
	if !s.active && r.samples[s.ID] == nil {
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
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	r.next = time.Time{}
	defer func() { r.earliest = r.now().Add(readApart) }()
	p, err := r.page(ctx, 0, endStep)
	rows := map[int64]step{}
	if err == nil {
		if r.trajectory != "" && p.trajectory != r.trajectory {
			r.stream = newStream()
			clear(r.watch)
		}
		for _, s := range p.rows {
			rows[s.ID] = s
		}
		err = r.revisit(ctx, p.trajectory, rows, p.last)
	}
	if r.failed = err; err != nil {
		if errors.Is(err, ErrInput) {
			return u, err
		}
		first := r.retryUntil.IsZero()
		if first {
			r.retryUntil = r.now().Add(lookFor)
		}
		if r.now().Before(r.retryUntil) {
			r.wake(r.now().Add(recheck))
		}
		if ctx.Err() != nil {
			return u, ctx.Err()
		}
		// One missed read is common while the file is being created.
		// Keep the page intact. Only repeated failures need live text.
		if first || r.removed || len(r.samples) == 0 && len(r.waiting) == 0 {
			if r.gen == "" {
				u.State = conv.Unread
				if errors.Is(err, ErrNotReady) && !r.next.IsZero() {
					u.State = conv.Reading
				}
			}
			return u, nil
		}
		p = page{trajectory: r.trajectory, last: r.last}
		clear(rows)
		maps.Copy(rows, r.tail)
	} else {
		r.retryUntil = time.Time{}
	}
	for _, ev := range r.waiting {
		r.place(p.last, ev)
	}
	r.waiting = nil
	for id, m := range r.samples {
		s, ok := rows[id]
		switch {
		case err != nil:
			r.showLive(id, m)
		case ok:
			r.compare(s)
		case id > p.last && !r.now().Before(r.watch[id].until):
			r.showLive(id, m)
		}
	}
	gap := !p.top && p.first > r.last+spacing
	reset := gap || r.removed || r.gen == "" || r.trajectory != p.trajectory || p.last < r.last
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
		r.removed = false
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
			u.Entries = append(u.Entries, r.shown(s, p.trajectory))
		}
	}
	if len(rows) == 0 {
		u.State = conv.Empty
	}
	r.trajectory, r.tail, r.last = p.trajectory, rows, p.last
	return u, nil
}

// A daemon or late frame can change an entry above the newest page.
func (r *Reader) revisit(ctx context.Context, trajectory string, rows map[int64]step, last int64) error {
	for id, w := range r.watch {
		if _, ok := rows[id]; ok {
			continue
		}
		if !r.now().Before(w.until) {
			// Stop polling, but a late tool update still names this step.
			if w.call == "" || !r.source.Running {
				delete(r.watch, id)
			}
			continue
		}
		if id > last {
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
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	p, err := r.page(ctx, 0, (id-1)/spacing)
	if err != nil {
		return nil, false, err
	}
	if p.trajectory != r.trajectory {
		return nil, false, ErrReplaced
	}
	for _, s := range p.rows {
		r.compare(s)
		r.track(s)
	}
	if r.removed {
		r.wake(r.now())
	}
	var out []conv.Entry
	for n, extra := range r.extras {
		if n < id && (p.top || n > p.first) {
			p.rows = append(p.rows, extra)
		}
	}
	slices.SortFunc(p.rows, func(a, b step) int { return int(a.ID - b.ID) })
	for _, s := range p.rows {
		if len(s.Events) > 0 {
			out = append(out, r.shown(s, r.trajectory))
		}
	}
	return out, p.top, nil
}

func (r *Reader) Entry(ctx context.Context, gen string, id int64) (conv.Entry, error) {
	if gen == "" || gen != r.gen {
		return conv.Entry{}, ErrReplaced
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	if extra, ok := r.extras[id]; ok {
		return r.shown(extra, r.trajectory), nil
	}
	s, err := r.single(ctx, r.trajectory, id)
	if errors.Is(err, ErrNotReady) || err == nil && len(s.Events) == 0 {
		err = ErrReplaced
	}
	if err == nil {
		r.compare(s)
		if r.removed {
			r.wake(r.now())
		}
	}
	return s.Entry, err
}
