package boxes

// Open views: the conversations that someone is reading. Each has one goroutine,
// which takes what the live loop saw of its agent, reads the session's file, and
// tells its readers. Nothing of a conversation is logged.
//
// One rule covers what breaks the run of frames, as a reopened box, a lost frame
// or a move to another session does: start over with a new View, which the
// readers get, whole, once the file is read into it.

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// ErrTooManyOpen means that eight conversations are being read.
var ErrTooManyOpen = errors.New("too many open conversations")

// ErrAway means that a conversation's box isn't open, so its file can't be read.
var ErrAway = errors.New("the box isn't open")

// The team's limits (hub-13c-design.md, section 2).
const (
	maxViews  = 8
	linger    = 30 * time.Second // a view stays without a reader
	queueRoom = 4 << 20          // of frames a view hasn't taken yet
	// Of live messages in one view. While it starts over there are the old and
	// the new one, and the queue: at worst 28 MiB a view, and 224 MiB for eight.
	viewLive = 96 << 20 / maxViews

	readApart = time.Second      // between the end of a read and the next
	readRest  = 20               // and at least this many times as long as it took
	inTurn    = 15 * time.Second // between reads within a turn
	readAfter = 4 << 20          // of frames with new messages, which don't wait for that
	slowRead  = 2 * time.Second  // then the next read starts beside it
	lookFor   = 2 * time.Minute  // for a row that's missing
	maxRetry  = time.Minute      // between reads that fail
	glances   = 2 * time.Second  // between looks whether the file of an ended host agent grew
	// For a file that has a text as soon as it comes.
	liveApart = 100 * time.Millisecond
)

// clock is time, so that a test can move it.
type clock interface {
	Now() time.Time
	After(time.Duration) (<-chan time.Time, func())
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) After(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// past is "", or the session of a conversation that the agent left behind at a /clear.
type viewKey struct{ box, agent, past string }

// convs is a manager's open views.
type convs struct {
	clock  clock
	record func(context.Context, viewKey) (viewRecord, error)
	read   readFile
	turn   readTurn
	mark   func(viewKey, []conv.Entry, map[string]promptRecord) // says which messages aren't the user's
	// What the views of a harness are made with.
	m     *Manager
	place func(box, home string) ops.Place
	// name completes the steps of a session that don't say which subagent they started.
	name func(box, session string, entries []conv.Entry)

	mu    sync.Mutex // taken before a view's
	views map[viewKey]*openView
	open  map[string]bool // boxes
}

// readFile reads n bytes at off of a session's file in its box.
type readFile func(ctx context.Context, box, session string, off, n int64) (adapter.Range, error)

func newConvs(record func(context.Context, viewKey) (viewRecord, error), read readFile) *convs {
	return &convs{clock: wallClock{}, record: record, read: read, views: map[viewKey]*openView{}, open: map[string]bool{}}
}

// releaser is a view that holds something back for a time, and shows it then without more.
type releaser interface {
	Due() time.Time
	Release(now time.Time) bool
}

// release shows what the views have held long enough, and says when to come again, or zero.
func (v *openView) release(s *viewState, now time.Time) (next time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, w := range []view{v.view, s.next} {
		r, ok := w.(releaser)
		if !ok {
			continue
		}
		if r.Release(now) && w == v.view {
			v.tell()
		}
		if at := r.Due(); !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next
}

type viewEvent struct {
	kind byte
	run  string
	live adapter.Live
}

// view is one conversation as its readers get it.
type view interface {
	Live(child any, l adapter.Live) bool
	Ended(child any)
	Refresh(ctx context.Context, read rangeReader) (waiting, unfinished bool, err error)
	Held() int
	Since(count int64) (conv.Update, int64)
	Before(gen string, id int64) (out []conv.Entry, fromStart, ok bool)
	Entry(gen string, id int64) (conv.Entry, bool)
	Older(ctx context.Context, gen string, id int64, read rangeReader) (out []conv.Entry, fromStart bool, err error)
	OlderEntry(ctx context.Context, gen string, id int64, read rangeReader) (conv.Entry, error)
}

const (
	evLive    byte = iota
	evLost         // frames were dropped
	evEnded        // the run's process is gone
	evChanged      // the record changed
	evFiled        // the session's file got rows that no frame tells of
	evOpened       // the box
	evClosed
)

// openView is one conversation that is open.
type openView struct {
	viewKey
	c    *convs
	wake chan struct{}
	stop context.CancelFunc

	mu            sync.Mutex
	queue         []viewEvent
	queued        int
	view          view // the one readers see
	nameSubagents bool
	of            string // the session it's of
	// blank is why there's nothing to show, until a read succeeds: Reading,
	// before readers are first told, Away or Unread.
	blank   conv.State
	limited bool // it dropped its live messages
	readers map[*Reader]bool
	idle    time.Time // since when there's no reader
}

// Reader is one reader of a conversation. One goroutine uses it, but for Close.
type Reader struct {
	v             *openView
	news          chan struct{}
	view          view // of the last Next
	nameSubagents bool
	of            string // the session that is of
	gen           string
	count         int64
	known         map[string]promptRecord // what the records said of its messages, by line
	uids          map[string]int64        // of all events it has, and in which entry
}

// Converse opens an agent's conversation. It doesn't wait for anything.
func (m *Manager) Converse(box, agent string) (*Reader, error) {
	return m.converse(viewKey{box: box, agent: agent})
}

// ConversePast opens the conversation that an agent of the box had in session, before a /clear.
func (m *Manager) ConversePast(box, agent, session string) (*Reader, error) {
	return m.converse(viewKey{box: box, agent: agent, past: session})
}

func (m *Manager) converse(k viewKey) (*Reader, error) {
	c, box := m.convs, k.box
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.views[k]
	if v == nil {
		if len(c.views) == maxViews && !c.evict() {
			return nil, ErrTooManyOpen
		}
		m.mu.Lock() // Close takes it before it waits for the actions
		defer m.mu.Unlock()
		if m.ctx.Err() != nil {
			return nil, errStale
		}
		ctx, stop := context.WithCancel(m.ctx)
		v = &openView{viewKey: k, c: c, wake: make(chan struct{}, 1), stop: stop, view: noView{},
			blank: conv.Reading, readers: map[*Reader]bool{}}
		open := c.open[box]
		if !open {
			v.blank = conv.Away // there's nothing to wait for
		}
		c.views[k] = v
		m.actions.Go(func() { v.run(ctx, open) })
	}
	r := &Reader{v: v, news: make(chan struct{}, 1), known: map[string]promptRecord{}, uids: map[string]int64{}}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.readers[r] = true
	if v.blank != conv.Reading {
		r.news <- struct{}{}
	}
	v.poke() // what nobody looked at may be old
	return r, nil
}

// evict ends the view that has been without a reader longest, if there is one.
func (c *convs) evict() bool {
	var oldest *openView
	var since time.Time
	for _, v := range c.views {
		v.mu.Lock()
		if len(v.readers) == 0 && (oldest == nil || v.idle.Before(since)) {
			oldest, since = v, v.idle
		}
		v.mu.Unlock()
	}
	if oldest != nil {
		delete(c.views, oldest.viewKey)
		oldest.stop()
	}
	return oldest != nil
}

// News signals once the first read has ended, and after every change.
func (r *Reader) News() <-chan struct{} { return r.news }

// Next is all that changed since the last Next.
func (r *Reader) Next() conv.Update {
	r.v.mu.Lock()
	view, of, blank, limited := r.v.view, r.v.of, r.v.blank, r.v.limited
	r.nameSubagents = r.v.nameSubagents
	r.v.mu.Unlock()
	if blank == conv.Reading {
		return conv.Update{State: blank}
	}
	if view != r.view || of != r.of {
		r.view, r.of, r.count = view, of, 0 // all of a new one, or of one whose session is known now
	}
	u, count := view.Since(r.count)
	u.Session = r.of
	if r.gen, r.count = u.Gen, count; u.Whole {
		maps.DeleteFunc(r.uids, func(_ string, id int64) bool { return id >= u.Same })
	}
	if u.State == conv.Empty && blank != "" {
		r.count = 0 // what comes is all there is
		return conv.Update{Gen: u.Gen, State: blank, Whole: true, Session: u.Session}
	}
	if limited {
		u.State = conv.Limited
	}
	r.mark(u.Entries)
	return u
}

// mark reads the records, as Next, Before and Entry do for their entries. All
// three must, so that a text is the same in a page and fetched. It also takes
// away a uid that the reader has already, as another row of the file can have it.
func (r *Reader) mark(entries []conv.Entry) {
	mine := func(uid *string, id int64) {
		if had, ok := r.uids[*uid]; *uid != "" && ok && had != id {
			*uid = ""
		} else if *uid != "" {
			r.uids[*uid] = id
		}
	}
	placeRows(r.of, entries)
	for _, e := range slices.Backward(entries) { // the newest keeps it, as it's always loaded first
		for i := range e.Events {
			mine(&e.Events[i].UID, e.ID)
			if u := e.Events[i].User; u != nil {
				for n := range u.Parts {
					mine(&u.Parts[n].UID, e.ID)
				}
			}
		}
	}
	if r.v.c.mark != nil {
		r.v.c.mark(r.v.viewKey, entries, r.known)
	}
	if r.nameSubagents && r.v.c.name != nil {
		r.v.c.name(r.v.box, r.of, entries)
	}
}

// Before gives entries that come right before the entry id, or for ID 0 before
// all that Next gave, and whether the conversation starts with them. They are
// what the hub holds, and once that's done, what it reads in the file. There are
// none only at the start. The error is adapter.ErrReplaced if the next Next
// replaces all the reader has, ErrAway, or why the file can't be read.
func (r *Reader) Before(ctx context.Context, id int64) (entries []conv.Entry, fromStart bool, err error) {
	if r.view == nil {
		return nil, false, adapter.ErrReplaced
	}
	entries, fromStart, ok := r.view.Before(r.gen, id)
	if !ok {
		return nil, false, adapter.ErrReplaced
	}
	if len(entries) == 0 && !fromStart {
		view, gen := r.view, r.gen
		entries, fromStart, err = r.read(ctx, func(read rangeReader) ([]conv.Entry, bool, error) { return view.Older(ctx, gen, id, read) })
	}
	r.mark(entries)
	return entries, fromStart, err
}

// Entry is one entry as it is now. The errors are those of Before.
func (r *Reader) Entry(ctx context.Context, id int64) (entry conv.Entry, err error) {
	if r.view == nil {
		return entry, adapter.ErrReplaced
	}
	entry, ok := r.view.Entry(r.gen, id)
	entries := []conv.Entry{entry}
	if !ok {
		view, gen := r.view, r.gen
		entries, _, err = r.read(ctx, func(read rangeReader) ([]conv.Entry, bool, error) {
			entry, err := view.OlderEntry(ctx, gen, id, read)
			return []conv.Entry{entry}, false, err
		})
	}
	if err != nil {
		return entry, err
	}
	r.mark(entries)
	return entries[0], nil
}

type rangeReader = func(off, n int64) (adapter.Range, error)

// read has f read the file of the conversation, before the reads of other views:
// someone waits for it. Once ctx has ended it doesn't wait for the box, which can
// take a while to let go of a read.
func (r *Reader) read(ctx context.Context, f func(rangeReader) ([]conv.Entry, bool, error)) ([]conv.Entry, bool, error) {
	type result struct {
		entries   []conv.Entry
		fromStart bool
		err       error
	}
	v, session, done := r.v, r.of, make(chan result, 1)
	go func() {
		var got result
		if err := v.c.inTurn(ctx, true, func() {
			got.entries, got.fromStart, got.err = f(func(off, n int64) (adapter.Range, error) { return v.c.read(ctx, v.box, session, off, n) })
		}); err != nil {
			got.err = err
		}
		done <- got
	}()
	select {
	case got := <-done:
		if errors.Is(got.err, adapter.ErrOtherFile) {
			v.push(viewEvent{kind: evFiled}) // so that it can be tried again
		}
		return got.entries, got.fromStart, got.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

// Close may be called from anywhere, and twice.
func (r *Reader) Close() {
	v := r.v
	v.mu.Lock()
	if v.readers[r] {
		delete(v.readers, r)
		v.idle = v.c.clock.Now()
	}
	select {
	case <-r.news:
	default:
	}
	v.mu.Unlock()
	v.poke()
}

func (v *openView) poke() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// leave ends a view that nobody has read for long enough.
func (v *openView) leave() bool {
	v.c.mu.Lock()
	defer v.c.mu.Unlock()
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.readers) > 0 || v.c.clock.Now().Before(v.idle.Add(linger)) {
		return false
	}
	if v.c.views[v.viewKey] == v { // not another of the same conversation
		delete(v.c.views, v.viewKey)
	}
	v.stop()
	return true
}

// tell signals every reader. It holds mu, so a closed reader gets nothing.
func (v *openView) tell() {
	if v.blank == conv.Reading {
		return
	}
	for r := range v.readers {
		select {
		case r.news <- struct{}{}:
		default:
		}
	}
}

// push queues an event, and never waits. Frames that don't fit are dropped, all
// that are queued, so that no text has a hole.
func (v *openView) push(e viewEvent) {
	v.mu.Lock()
	if v.queued += len(e.live.Frame); v.queued > queueRoom {
		kept := v.queue[:0]
		for _, q := range v.queue {
			if q.kind != evLive {
				kept = append(kept, q)
			}
		}
		v.queue, v.queued, e = kept, 0, viewEvent{kind: evLost}
	}
	v.queue = append(v.queue, e)
	v.mu.Unlock()
	v.poke()
}

// The live loop and the supervisors say what happens. None of these waits. A
// test of the loop alone has no views.

func (c *convs) push(a AgentRun, e viewEvent) {
	if c == nil {
		return
	}
	c.mu.Lock()
	v := c.views[viewKey{box: a.Box, agent: a.Agent}]
	c.mu.Unlock()
	if v != nil {
		e.run = a.Run
		v.push(e)
	}
}

func (c *convs) live(a AgentRun, l adapter.Live) { c.push(a, viewEvent{kind: evLive, live: l}) }
func (c *convs) ended(a AgentRun)                { c.push(a, viewEvent{kind: evEnded}) }
func (c *convs) changed(a AgentRun)              { c.push(a, viewEvent{kind: evChanged}) }
func (c *convs) filed(a AgentRun)                { c.push(a, viewEvent{kind: evFiled}) }

func (c *convs) box(id string, open bool) {
	c.mu.Lock() // only a manager's supervisors call it
	defer c.mu.Unlock()
	c.open[id] = open
	kind := evClosed
	if open {
		kind = evOpened
	}
	for k, v := range c.views {
		if k.box == id {
			v.push(viewEvent{kind: kind})
		}
	}
}

// viewState is what a view's goroutine alone uses.
type viewState struct {
	hooks       *viewHooks
	v           *openView
	open        bool
	stale       bool      // read the record again
	recheck     time.Time // when to, if it couldn't be read
	recheckStep time.Duration
	session     string
	run         string // as recorded
	user        string // the box user's home
	begun       bool   // the session must have a file
	dead        string // a run whose frames are another session's
	next        view   // started over, and not read yet
	limited     bool   // takes no live messages until the turn ends

	reading     bool
	want        bool // read the file at once
	again       bool // and once more a little later
	opening     bool // and before other views'
	added       bool // there are new messages since the last read began
	fresh       int  // bytes of frames since then
	began       time.Time
	ended       time.Time
	took, retry time.Duration
	look, until time.Time // when to look again for a missing row, and no longer
	step        time.Duration

	// The user can go on with an ended host agent in a terminal, and nothing tells
	// of that. So the file is looked at while there's a reader.
	home   string // the user's, if it's such an agent
	path   string
	size   int64     // of the file as the last read began
	glance time.Time // when to look next
}

// glanced looks at the file if it's time to, and says when to look again.
func (s *viewState) glanced(now time.Time) time.Time {
	if !s.reading && !now.Before(s.glance) {
		s.glance = now.Add(glances)
		s.want = s.want || s.hooks.fileFirst || s.fileSize() != s.size
	}
	return s.glance
}

// fileSize is how big the conversation's file is in the user's home, or 0.
func (s *viewState) fileSize() int64 {
	size, _ := sizeOf(s.hooks.find, s.home, s.session, &s.path)
	return size
}

// nextLook is when to look again though nothing happens, or zero.
func (s *viewState) nextLook() time.Time {
	at := s.look
	if v, ok := s.v.target(s).(interface{ NextRead() time.Time }); ok {
		if next := v.NextRead(); at.IsZero() || !next.IsZero() && next.Before(at) {
			at = next
		}
	}
	return at
}

// due is when the next read should start, if one should.
func (s *viewState) due(now time.Time) (at time.Time, ok bool) {
	look := s.nextLook()
	switch {
	case s.want || s.added && s.fresh >= readAfter:
		at = now
	case s.added:
		at = s.began.Add(inTurn)
	case !look.IsZero():
		at = look
	default:
		return at, false
	}
	wait := max(readApart, readRest*s.took, s.retry)
	if s.hooks.fileFirst {
		wait = min(max(liveApart, readRest*s.took, s.retry), glances)
	}
	if rest := s.ended.Add(wait); !s.ended.IsZero() && rest.After(at) {
		at = rest
	}
	return at, true
}

type readDone struct {
	into                view
	waiting, unfinished bool
	took                time.Duration
	err                 error
}

func (v *openView) run(ctx context.Context, open bool) {
	s := &viewState{open: open, stale: true, want: true, opening: true}
	s.v, s.hooks = v, &unknown
	done := make(chan readDone, 1)
	defer func() {
		if s.reading {
			<-done
		}
	}()
	for {
		v.take(ctx, s)
		if s.stale {
			v.look(ctx, s)
		}
		now := v.c.clock.Now()
		held := v.release(s, now)
		v.mu.Lock()
		alone, idle := len(v.readers) == 0, v.idle
		v.mu.Unlock()
		var glance time.Time
		if (s.home != "" || s.hooks.fileFirst) && s.open && !alone {
			glance = s.glanced(now)
		}
		at, due := s.due(now)
		if due = due && !s.reading && s.open && s.session != ""; due && !at.After(now) {
			v.start(ctx, s, done)
			due = false
		}
		if !glance.IsZero() && !s.reading && (!due || glance.Before(at)) {
			at, due = glance, true
		}
		if end := idle.Add(linger); alone && (!due || end.Before(at)) {
			if !end.After(now) {
				if v.leave() {
					return
				}
				continue // someone just came
			}
			at, due = end, true
		}
		if !s.recheck.IsZero() && s.open && !alone && (!due || s.recheck.Before(at)) {
			at, due = s.recheck, true // nothing else may happen
		}
		if !held.IsZero() && (!due || held.Before(at)) {
			at, due = held, true
		}
		var timer <-chan time.Time
		stop := func() {}
		if due {
			timer, stop = v.c.clock.After(at.Sub(now))
		}
		select {
		case <-v.wake:
		case <-timer:
		case got := <-done:
			v.took(s, got)
		case <-ctx.Done():
			stop()
			return
		}
		stop()
	}
}

// target is the View that takes what's new. The caller holds mu, or is the view's goroutine,
// which alone changes it.
func (v *openView) target(s *viewState) view {
	if s.next != nil {
		return s.next
	}
	return v.view
}

// A View started over doesn't know which rows are still to come, so the file is
// read once more a little later.
func (s *viewState) startOver() {
	s.next = s.hooks.newView(s.v.c, s.v.viewKey, s.user, s.session, s.run)
	s.want, s.again = true, true
}

// moved gives up on a run that may be on another session: its frames would be
// that session's.
func (s *viewState) moved(run string) {
	if s.dead != run {
		s.dead = run
		s.startOver()
	}
}

// take handles what was queued.
func (v *openView) take(ctx context.Context, s *viewState) {
	v.mu.Lock()
	queue := v.queue
	v.queue, v.queued = nil, 0
	v.mu.Unlock()
	for _, e := range queue {
		switch e.kind {
		case evLive:
			if s.stale && s.session == "" {
				v.look(ctx, s) // a session can get its ID as it starts
				s.stale = true // if the run is over, that's to be seen after its frames too
			} else if s.hooks.fileFirst && e.run != s.run { // the first of a new run, or what was left of the last
				v.look(ctx, s)
				s.stale = true
			}
			action := s.hooks.frame(e.live)
			switch {
			case e.run == s.dead:
			case action.moved: // the record has the new session already
				s.startOver()
				s.stale, s.limited, s.session = true, false, ""
			case s.limited && !action.over: // the file is all there is
				s.added = s.added || action.added
				s.fresh += len(e.live.Frame)
			default:
				v.mu.Lock()
				into := v.target(s)
				v.mu.Unlock()
				added := into.Live(e.run, e.live)
				if added {
					s.added, s.until = true, time.Time{}
				}
				s.fresh += len(e.live.Frame)
				s.want = s.want || action.over || action.read || added && action.prompt
				s.again = s.again || s.limited // its last rows may not be filed yet
				s.limited = s.limited && !action.over
			}
		case evLost:
			s.stale = true // the new one has to know if the run is over
			s.startOver()
		case evEnded:
			s.stale, s.want, s.limited = true, true, false
			v.target(s).Ended(e.run) // not under mu, which the live loop takes
		case evChanged:
			s.stale = true
			s.want = s.want || s.hooks.fileFirst // no frame tells of a turn's end
		case evFiled:
			s.want = true
		case evOpened:
			// What the old opening left unfinished goes, and the records and file may have changed.
			s.open, s.stale, s.retry, s.opening, s.limited = true, true, 0, true, false
			s.recheck, s.recheckStep = time.Time{}, 0
			s.startOver()
		case evClosed:
			s.open = false
		}
	}
	if len(queue) == 0 {
		return
	}
	if !s.limited && v.target(s).Held() > viewLive {
		s.limited, s.stale = !s.hooks.fileFirst, true
		s.startOver() // without them
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.limited = s.limited
	if v.blank != "" {
		if !s.open {
			v.blank = conv.Away
		} else if v.blank == conv.Away {
			v.blank = conv.Reading
		}
	}
	v.tell()
}

// look reads the record again.
func (v *openView) look(ctx context.Context, s *viewState) {
	got, err := v.c.record(ctx, v.viewKey)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err == nil || errors.Is(err, sql.ErrNoRows) { // what changes that is told
		s.recheck, s.recheckStep = time.Time{}, 0
	} else if now := v.c.clock.Now(); !now.Before(s.recheck) {
		s.recheckStep = min(max(2*s.recheckStep, readApart), maxRetry)
		s.recheck = now.Add(s.recheckStep)
	}
	hooks := codecs[got.harness].view
	if s.hooks == &unknown && hooks != nil && !hooks.bind {
		s.hooks, v.nameSubagents = hooks, hooks.nameSubagents
		if s.next != nil || s.fresh > 0 { // frames went by
			s.startOver()
		} else {
			v.view = hooks.newView(v.c, v.viewKey, got.user, got.session, got.run)
		}
	}
	if s.stale = err != nil || hooks == nil; s.stale { // the next wake tries again, or recheck
		if v.blank == conv.Reading {
			v.blank = conv.Unread
			v.tell()
		}
		return
	}
	run := s.run
	if was := s.session; got.session != was {
		s.session, s.run, s.user, s.path = got.session, got.run, got.user, ""
		s.hooks = hooks
		if was != "" || s.hooks.bind {
			s.startOver()
		}
	} else if s.run = got.run; s.run != run && s.hooks.fileFirst {
		s.startOver()
	}
	s.begun = got.begun
	s.want = s.want || s.home != "" && got.home == "" // it was resumed, and nobody looks any more
	s.home = got.home
	if got.moved {
		s.moved(got.run)
	}
	if got.exited { // a faulted agent gets no Ended
		if s.limited { // nor a result, so the limit ends here
			s.limited, s.want, v.limited = false, true, false
		}
		v.mu.Unlock()
		v.target(s).Ended(got.run)
		v.mu.Lock()
		v.tell()
	}
}

// start reads the file beside the view's goroutine, which goes on taking frames.
func (v *openView) start(ctx context.Context, s *viewState, done chan<- readDone) {
	v.mu.Lock()
	into := v.target(s)
	v.mu.Unlock()
	c, box, session, opening := v.c, v.box, s.session, s.opening
	if s.home != "" && !s.hooks.fileFirst {
		s.size = s.fileSize()
	}
	s.reading, s.want, s.opening, s.added, s.fresh, s.look, s.began = true, false, false, false, 0, time.Time{}, c.clock.Now()
	go func() {
		got := readDone{into: into}
		if err := c.inTurn(ctx, opening, func() {
			began := c.clock.Now()
			got.waiting, got.unfinished, got.err = into.Refresh(ctx, func(off, n int64) (adapter.Range, error) {
				return c.read(ctx, box, session, off, n)
			})
			got.took = c.clock.Now().Sub(began)
		}); err != nil {
			got.err = err
		}
		done <- got
	}()
}

// inTurn runs a read once it's its turn, ahead of the others if first. The error
// is only that ctx ended before that.
func (c *convs) inTurn(ctx context.Context, first bool, read func()) error {
	if err := c.turn.take(ctx, first); err != nil {
		return err
	}
	slow, stop := c.clock.After(slowRead)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		read()
	}()
	select {
	case <-done:
		c.turn.give()
	case <-slow: // it goes on, but holds up nobody
		c.turn.give()
		<-done
	}
	return nil
}

// took takes the result of a read.
func (v *openView) took(s *viewState, got readDone) {
	s.reading, s.ended, s.took = false, v.c.clock.Now(), got.took
	v.mu.Lock()
	defer v.mu.Unlock()
	if got.into != v.target(s) {
		return // started over while it ran
	}
	switch {
	// A new agent's session has no file until its first turn. Later that's a
	// fault: Claude Code deletes old files, for one.
	case got.err == nil || !s.begun && errors.Is(got.err, adapter.ErrNoFile):
		s.retry, s.next = 0, nil
		v.view, v.of, v.blank = got.into, s.session, ""
		v.nameSubagents = s.hooks.nameSubagents
		if s.again {
			s.again, s.look = false, s.ended.Add(slowRead)
		}
		// Look again while a row is missing, ever later, but not for ever.
		if got.waiting || got.unfinished {
			if s.until.IsZero() {
				s.until, s.step = s.ended.Add(lookFor), readApart
			}
			if s.ended.Before(s.until) {
				s.look, s.step = s.ended.Add(s.step), 2*s.step
			}
		}
	default:
		s.want, s.retry = true, min(max(2*s.retry, readApart), maxRetry) // while the box is open
		if !s.open || errors.Is(got.err, ErrAway) {
			if v.blank != "" {
				v.blank = conv.Away
			}
		} else if v.blank != "" {
			v.blank = conv.Unread
		}
	}
	v.tell()
}

// readTurn lets one read run at a time.
type readTurn struct {
	mu      sync.Mutex
	busy    bool
	waiting []chan struct{}
}

// take waits for the turn, ahead of the others if first.
func (t *readTurn) take(ctx context.Context, first bool) error {
	t.mu.Lock()
	if !t.busy {
		t.busy = true
		t.mu.Unlock()
		return nil
	}
	mine := make(chan struct{})
	if first {
		t.waiting = slices.Insert(t.waiting, 0, mine)
	} else {
		t.waiting = append(t.waiting, mine)
	}
	t.mu.Unlock()
	select {
	case <-mine:
		return nil
	case <-ctx.Done():
	}
	t.mu.Lock()
	i := slices.Index(t.waiting, mine)
	if i >= 0 {
		t.waiting = slices.Delete(t.waiting, i, i+1)
	}
	t.mu.Unlock()
	if i < 0 {
		t.give() // it came meanwhile
	}
	return ctx.Err()
}

func (t *readTurn) give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.waiting) == 0 {
		t.busy = false
		return
	}
	close(t.waiting[0])
	t.waiting = t.waiting[1:]
}

// viewRecord is what the records say of an agent's conversation.
type viewRecord struct {
	session, run string
	harness      string
	user         string // the home of the box's user
	moved        bool   // the run may be on another session than the record's
	exited       bool
	begun        bool   // it was resumed, or a turn has ended
	home         string // the user's, of a host agent that ended
}

func (m *Manager) viewRecord(ctx context.Context, k viewKey) (got viewRecord, err error) {
	if k.past != "" { // nothing writes it any more; only Claude Code has a /clear
		got = viewRecord{session: k.past, harness: "claude", exited: true, begun: true}
		return got, m.store.DB.QueryRowContext(ctx, "SELECT home FROM boxes WHERE id=?", k.box).Scan(&got.user)
	}
	err = m.store.DB.QueryRowContext(ctx, `SELECT coalesce(s.session,''),d.job,d.harness,(SELECT home FROM boxes WHERE id=d.box),
		coalesce(p.bad_move OR EXISTS (SELECT 1 FROM box_stream_ranges f WHERE f.box=p.box AND f.instance=p.instance
			AND f.process=p.process AND f.kind='fault' AND f.code IN ('reset','session_change')),0),
		d.disposition='ended' OR coalesce(p.exit_code IS NOT NULL OR p.exit_unknown,0),
		s.operation<>'create' OR EXISTS (SELECT 1 FROM box_events e WHERE e.box=p.box AND e.instance=p.instance
			AND e.process=p.process AND e.kind='result'),
		CASE WHEN d.box='`+launch.HostID+`' AND d.disposition='ended' THEN (SELECT home FROM boxes WHERE id=d.box) ELSE '' END
		FROM box_drivers d JOIN `+starts+` s USING(box,job) LEFT JOIN box_processes p USING(box,instance,process)
		WHERE d.box=? AND d.agent=?`, k.box, k.agent).
		Scan(&got.session, &got.run, &got.harness, &got.user, &got.moved, &got.exited, &got.begun, &got.home)
	if err == nil && got.session == "" {
		return viewRecord{harness: got.harness}, sql.ErrNoRows // its first frames can come all the same
	}
	return got, err
}
