package boxes

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// keepSteps is about how many bytes of steps a view keeps. Older ones are read again.
const keepSteps = 4 << 20

var stepView = viewHooks{
	newView: func(c *convs, k viewKey, user, session, run string) view {
		v := newAgyView(c.place(k.box, user), session, run)
		v.known = func(ctx context.Context, r *agy.Reader) (err error) {
			if r.Links, r.Sent, err = c.m.agyLinks(ctx, k, session); err == nil {
				r.Refused, err = c.m.agyRefused(ctx, k)
			}
			return err
		}
		return v
	},
	bind:      true,
	fileFirst: true,
	hasRecord: func(ctx context.Context, place ops.Place, session string) (bool, error) {
		return filed(ctx, agy.Filed, place, session)
	},
	last: func(ctx context.Context, place ops.Place, folder, session string) (adapter.Activity, time.Time, map[string]time.Time, error) {
		entries, err := agy.Recent.At(ctx, place, session)
		what, at, calls := lastIn(entries, folder)
		return what, at, calls, agyViewError(err)
	},
	frame: func(l adapter.Live) frameAction {
		switch l.Type {
		case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update":
			return frameAction{read: true}
		}
		return frameAction{read: l.Unrecognized}
	},
}

// agyView is an Antigravity agent's conversation, for one of its runs. An
// agy.Reader is for one goroutine, and tells each change once. So frames wait here for the
// next read, which holds up nobody, and what the reader told is kept for all who look.
type agyView struct {
	run     string
	reading sync.Mutex // held while reader is used, and taken before mu
	reader  *agy.Reader
	known   func(context.Context, *agy.Reader) error // tells it what the hub's records say, or is nil

	mu     sync.Mutex
	frames []adapter.Live // that reader hasn't had
	queued int            // their bytes
	ended  bool           // the process is gone
	told   bool           // and reader knows
	held   int            // what reader holds of live messages
	next   time.Time      // when it wants to read again

	gen       string
	fromStart bool // the first of items that isn't Apart is the conversation's first
	items     []agyItem
	count     int64 // of the changes
	left      int64 // who has seen fewer gets everything
}

type agyItem struct {
	conv.Entry
	size    int
	changed int64
}

func newAgyView(at ops.Place, session, run string) *agyView {
	b := make([]byte, 8)
	rand.Read(b)
	return &agyView{run: run, reader: agy.NewReader(agy.Source{Place: at, Session: session, Running: true}),
		gen: fmt.Sprintf("%x", b), fromStart: true, count: 1}
}

// Live never says that it added a message: the step has the text, and is read at once.
func (v *agyView) Live(run any, l adapter.Live) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if run == v.run { // what another run said is in the file
		v.frames, v.queued = append(v.frames, l), v.queued+len(l.Frame)
	}
	return false
}

func (v *agyView) Ended(run any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if run == v.run && !v.ended {
		v.ended, v.next = true, time.Now()
	}
}

func (v *agyView) Held() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.held + v.queued
}

// NextRead is when to read again though nothing happens, or zero.
func (v *agyView) NextRead() time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.next
}

// Refresh says when to look again by NextRead, not by its result.
func (v *agyView) Refresh(ctx context.Context, _ rangeReader) (waiting, unfinished bool, err error) {
	v.reading.Lock()
	defer v.reading.Unlock()
	v.mu.Lock()
	frames, end := v.frames, v.ended && !v.told
	v.frames, v.queued, v.told = nil, 0, v.ended
	v.mu.Unlock()
	for _, l := range frames {
		v.reader.Live(l)
	}
	if end {
		v.reader.Ended()
	}
	if v.known != nil {
		if err := v.known(ctx, v.reader); err != nil {
			return false, false, err
		}
	}
	u, err := v.reader.Refresh(ctx)
	if err == nil && u.Gen == "" { // it has nothing to show yet, and says so by its state
		err = cmp.Or(v.reader.Failed(), agy.ErrNotReady)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.follow()
	if err == nil {
		v.merge(u)
	}
	return false, false, agyViewError(err)
}

// follow is due after each use of the reader. The caller holds both locks.
func (v *agyView) follow() {
	v.held, v.next = v.reader.Held(), v.reader.NextRead()
	if v.ended && !v.told {
		v.next = time.Now()
	}
}

func (v *agyView) merge(u conv.Update) {
	if !u.Whole && len(u.Entries) == 0 {
		return
	}
	v.count++
	if u.Whole {
		v.gen, v.fromStart, v.items, v.left = u.Gen, u.FromStart, nil, v.count
	}
	first := slices.IndexFunc(v.items, func(m agyItem) bool { return !m.Apart })
	var from int64
	if first >= 0 && !v.fromStart {
		from = v.items[first].ID
	}
	for _, e := range u.Entries {
		b, _ := json.Marshal(e.Events)
		e.Apart = e.ID < from // an older one that changed
		m := agyItem{Entry: e, size: len(b), changed: v.count}
		i, had := v.find(e.ID)
		if had {
			v.items[i] = m
		} else {
			v.items = slices.Insert(v.items, i, m)
		}
	}
	// Let go of the oldest that are too many.
	size, n := 0, len(v.items)
	for ; n > 0 && (size < keepSteps || n == len(v.items)); n-- {
		size += v.items[n-1].size
	}
	for _, m := range v.items[:n] {
		v.left = max(v.left, m.changed)
		v.fromStart = v.fromStart && m.Apart
	}
	v.items = slices.Delete(v.items, 0, n)
}

func (v *agyView) find(id int64) (int, bool) {
	return slices.BinarySearchFunc(v.items, id, func(m agyItem, id int64) int { return cmp.Compare(m.ID, id) })
}

// copied is a reader's own copy.
func (m agyItem) copied() conv.Entry {
	e := m.Entry
	e.Events = transcript.Copy(e.Events)
	return e
}

func (v *agyView) Since(count int64) (conv.Update, int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	u := conv.Update{Gen: v.gen, Whole: count == 0 || count < v.left, FromStart: v.fromStart}
	if len(v.items) == 0 {
		u.State = conv.Empty
	}
	for _, m := range v.items {
		if u.Whole && !m.Apart || !u.Whole && m.changed > count {
			u.Entries = append(u.Entries, m.copied())
		}
	}
	return u, v.count
}

func (v *agyView) Before(gen string, id int64) (out []conv.Entry, fromStart, ok bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, m := range v.items {
		if m.ID < id && !m.Apart {
			out = append(out, m.copied())
		}
	}
	return out, v.fromStart, gen == v.gen
}

func (v *agyView) Entry(gen string, id int64) (conv.Entry, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	i, ok := v.find(id)
	if !ok || v.items[i].Apart || gen != v.gen {
		return conv.Entry{}, false // the file may have a newer one
	}
	return v.items[i].copied(), true
}

// use has f read the file. The reader itself refuses what it no longer has.
func (v *agyView) use(f func() error) error {
	v.reading.Lock()
	defer v.reading.Unlock()
	err := f()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.follow()
	return agyViewError(err)
}

func (v *agyView) Older(ctx context.Context, gen string, id int64, _ rangeReader) (out []conv.Entry, fromStart bool, err error) {
	if id == 0 { // before all that is kept
		v.mu.Lock()
		if i := slices.IndexFunc(v.items, func(m agyItem) bool { return !m.Apart }); i >= 0 {
			id = v.items[i].ID
		}
		v.mu.Unlock()
	}
	err = v.use(func() (err error) {
		out, fromStart, err = v.reader.Before(ctx, gen, id)
		return err
	})
	return out, fromStart, err
}

func (v *agyView) OlderEntry(ctx context.Context, gen string, id int64, _ rangeReader) (e conv.Entry, err error) {
	err = v.use(func() (err error) {
		e, err = v.reader.Entry(ctx, gen, id)
		return err
	})
	return e, err
}

// agyViewError is err as the shared adapter errors that readers know.
func agyViewError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, agy.ErrNotReady):
		return adapter.ErrNoFile
	case errors.Is(err, agy.ErrReplaced):
		return adapter.ErrReplaced
	}
	return err
}
