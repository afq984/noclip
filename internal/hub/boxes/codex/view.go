package codex

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

const (
	// spread is between the IDs of two rows that begin one byte apart, for what isn't in
	// the file and has its place between them.
	spread = 16
	// room is how many bytes can be filed before a live message's row while it has its ID.
	room = 1 << 26
	// readFor bounds a read, as only one conversation is parsed at a time.
	readFor = 5 * time.Second
	// holdFor is how long an answer waits for the row of the message that it answers. A hidden
	// answer is worse than one that's in the wrong place for as long.
	holdFor = 2 * time.Second
	// keepRows is about how many bytes of rows a View keeps. Older ones are read again.
	keepRows = 4 << 20
	// joinPages is how many pages a read goes back to find the last row it had.
	joinPages = 8
)

// View is one thread's conversation: the last rows of its file, and the messages that
// Codex has said and not filed. A message keeps its entry when it's filed, and a call when
// the finished command takes its place. Within one gen no ID stands for two things. The
// methods are as claude.View's.
type View struct {
	Now          func() time.Time // the clock, which a test can move
	home, thread string
	reading      sync.Mutex // held through a Refresh, and taken before mu

	mu        sync.Mutex
	file      History // of the last read
	gen       string
	fromStart bool             // the first of items is the conversation's first
	items     []*item          // those shown, by their IDs
	writing   map[string]*item // Codex's unfinished messages by its IDs, also those without text yet
	prompt    string           // the user's message that Codex took last in this turn, until its row is read
	ours      bool             // that one is noclip's, so its row names it
	until     time.Time        // when answers to it stop waiting for that row; zero while there is none
	taken     int64            // where that row ends, or until then where the file ended when Codex took it; 0 is unknown
	used      int64            // the last ID given to a live message
	shifts    []shift          // in order
	above     map[int64]int64  // the offsets of rows that aren't kept any more and have a call's ID
	count     int64            // of the changes
	left      int64            // the last change of the rows that aren't kept any more
	moves     []move           // when something was withdrawn, the last at the end
	keep      int              // about how many bytes of rows
	unsure    int64            // where the file ended when its last prompt was held back
	said      Said             // by Codex to noclip
	reviewing bool             // the reviewer writes, in a form that isn't for the user
}

// shift says that from the row at off on, the ID of a row is (offset+1)*spread + by. A live
// message's ID is above those of all rows that can still come before its own, and the rows
// after that go on from there.
type shift struct{ off, by int64 }

// ErrGone means that a reader's entry isn't in the conversation any more. What the View says
// next replaces all the reader has.
var ErrGone = errors.New("codex: the conversation was numbered anew")

type item struct {
	conv.Entry
	off   int64     // of its row, or -1
	key   string    // Codex's ID of the message or the call
	kind  string    // of a live message, as "agentMessage"
	text  []byte    // of a live message
	parts int       // of a summary, which it has begun
	late  bool      // the beginning was missed
	until time.Time // of a live message that waits for the row of the one it answers: how long
	over  bool      // its turn has ended, so a later read finds its row
	cut   bool      // Codex left it unfinished, so the file never has it
	// Where a live message goes if it's cut off: before the row at before, once that's known.
	// follows looks for it from from on, once the row of the prompt after has been read or the
	// turn is over.
	before, from int64
	after        string
	size         int // about how many bytes a filed one's events take
	changed      int64
}

// move says that at one count a reader could no longer go on with the entries from one ID on.
type move struct{ count, from int64 }

func newGen() string {
	b := make([]byte, 8)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func NewView(home, thread string) *View {
	return &View{Now: time.Now, home: home, thread: thread, keep: keepRows, gen: newGen(), shifts: []shift{{}}, writing: map[string]*item{}, above: map[int64]int64{}}
}

// Live takes a frame, and reports whether it added a message. Of what Codex does, the file
// tells: it has a call before app-server says that it began. Only what Codex writes comes
// from here, until it's filed.
func (v *View) Live(_ any, l adapter.Live) bool {
	switch l.Type {
	case "item/started", "item/completed", "item/agentMessage/delta", "item/reasoning/summaryTextDelta", "turn/completed":
	default:
		return false
	}
	var f struct {
		Params struct {
			ItemID, Delta string
			SummaryIndex  int
			Item          struct {
				ID, Type, Text, ClientID string
				Summary                  []string
			}
		}
	}
	if json.Unmarshal(l.Frame, &f) != nil {
		return false
	}
	p := f.Params
	v.mu.Lock()
	defer v.mu.Unlock()
	if l.Type == "turn/completed" {
		v.giveUp()
		return false
	}
	// What a review says is filed and told once more as it ends. Before that is only the reviewer's
	// prompt and draft, which the file doesn't have as the conversation's.
	switch p.Item.Type {
	case "enteredReviewMode":
		v.reviewing = true
	case "exitedReviewMode":
		v.reviewing = false
	}
	if v.reviewing {
		return false
	}
	if l.Type == "item/started" {
		if p.Item.Type == "userMessage" {
			v.cut() // Codex begins its answer anew with a message that goes into the turn
			v.prompt, v.taken = cmp.Or(p.Item.ClientID, p.Item.ID), v.file.end
			v.ours, v.until = p.Item.ClientID != "", time.Time{}
			last := int64(0)
			for _, m := range v.items {
				last = max(last, m.off)
			}
			if end := promptEnd(v.items, v.prompt, last); end > 0 {
				v.prompt, v.taken = "", end // the file was read before app-server said so
			}
		}
	}
	key, kind := cmp.Or(p.ItemID, p.Item.ID), cmp.Or(p.Item.Type, "agentMessage")
	if l.Type == "item/reasoning/summaryTextDelta" {
		kind = "reasoning"
	}
	if key == "" || kind != "agentMessage" && kind != "reasoning" {
		return false
	}
	m := v.writing[key]
	if m == nil {
		if slices.ContainsFunc(v.items, func(m *item) bool { return m.key == key }) {
			return false // filed, or finished before
		}
		for _, m := range v.writing { // after a lost connection Codex begins it anew
			v.withdraw(m)
		}
		clear(v.writing)
		m = &item{off: -1, key: key, kind: kind, Entry: conv.Entry{Writing: true}, late: l.Type != "item/started",
			from: cmp.Or(v.taken, v.file.end), after: v.prompt}
		v.writing[key] = m
	}
	switch l.Type {
	case "item/started":
		return false
	case "item/completed":
		m.text, m.late, m.Writing = []byte(p.Item.Text), false, false
		if kind == "reasoning" {
			m.text = []byte(strings.Join(p.Item.Summary, "\n"))
		}
		delete(v.writing, key)
		if len(m.text) == 0 {
			v.withdraw(m)
			return false
		}
	default:
		if p.SummaryIndex > m.parts {
			m.text, m.parts = append(m.text, '\n'), p.SummaryIndex
		}
		m.text = append(m.text, p.Delta...)
	}
	if len(m.text) == 0 {
		return false
	}
	v.count++
	m.changed, m.Events = v.count, nil // made as someone reads it
	if m.ID != 0 {
		return false
	}
	m.ID = v.fresh()
	v.items = append(v.items, m)
	if v.ours && m.after != "" && m.after == v.prompt {
		if v.until.IsZero() { // the first of the answer that there is to show
			v.until = v.Now().Add(holdFor)
		}
		if v.Now().Before(v.until) {
			m.until = v.until
		}
	}
	return true
}

// Ended says that the process has exited and all its output was given to Live.
func (v *View) Ended(any) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.giveUp()
}

// held says that a live message answers one of the user's whose row isn't read yet. Nobody is
// shown it before that, or before its time is up: it would stand above the message, which the app
// still has on its way. A turn that's over holds nothing back.
func (m *item) held() bool { return !m.until.IsZero() && m.off < 0 && m.after != "" && !m.over }

// Due is when Release has something to show, or zero.
func (v *View) Due() (at time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, m := range v.items {
		if m.held() && (at.IsZero() || m.until.Before(at)) {
			at = m.until
		}
	}
	return at
}

// Release shows what has waited long enough, and reports whether there was any.
func (v *View) Release(now time.Time) (shown bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, m := range v.items {
		if m.held() && !now.Before(m.until) {
			v.count++
			m.until, m.changed, shown = time.Time{}, v.count, true
		}
	}
	return shown
}

// cut ends what Codex left unfinished, which its file won't have. The message it was writing
// stays as long as the View does. What it thought goes, and so does a message whose beginning
// was missed.
func (v *View) cut() {
	for _, m := range v.writing {
		if m.kind != "agentMessage" || m.late || len(bytes.TrimSpace(m.text)) == 0 {
			v.withdraw(m)
			continue
		}
		v.count++
		m.cut, m.Writing, m.Events, m.size, m.changed = true, false, nil, len(m.text), v.count
	}
	clear(v.writing)
}

// giveUp ends the turn.
func (v *View) giveUp() {
	v.cut()
	v.prompt, v.taken, v.reviewing = "", 0, false
	for _, m := range v.items {
		if m.held() {
			v.count++
			m.changed = v.count
		}
		m.over = true
	}
}

func (v *View) withdraw(m *item) {
	if i := slices.Index(v.items, m); i >= 0 {
		v.items = slices.Delete(v.items, i, i+1)
		v.count++
		v.moved(m.ID)
	}
}

// moved says that this change withdraws the ID from.
func (v *View) moved(from int64) {
	v.moves = append(slices.DeleteFunc(v.moves, func(m move) bool { return m.from >= from }), move{v.count, from})
}

// fresh is an ID for a live message after all that are shown.
func (v *View) fresh() int64 {
	id := v.id(v.file.end)
	if n := len(v.items); n > 0 {
		id = max(id, v.items[n-1].ID/spread*spread)
	}
	v.used = max(id+room*spread, v.used+spread)
	return v.used
}

// id is that of the row at off.
func (v *View) id(off int64) int64 {
	i := len(v.shifts) - 1
	for v.shifts[i].off > off {
		i--
	}
	return (off+1)*spread + v.shifts[i].by
}

// off is where the row with this ID begins.
func (v *View) off(id int64) (int64, bool) {
	if off, ok := v.above[id]; ok {
		return off, true
	}
	i := len(v.shifts) - 1
	for i > 0 && (v.shifts[i].off+1)*spread+v.shifts[i].by > id {
		i--
	}
	id -= v.shifts[i].by
	return id/spread - 1, id > 0 && id%spread == 0
}

// Refresh reads the end of the file again. It reports whether to look again though nothing
// new happens: a live message waits for its row, or a prompt for the row that names it.
// After an error everything stands.
func (v *View) Refresh(ctx context.Context, said Said) (waiting, unfinished bool, err error) {
	v.reading.Lock()
	defer v.reading.Unlock()
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	v.mu.Lock()
	was, over := v.file, map[*item]bool{}
	for _, m := range v.items {
		over[m] = m.off < 0 && m.over && !m.cut
	}
	v.mu.Unlock()
	again := was.gen != ""
	if again {
		r, err := was.open(ctx)
		if err == nil {
			r.Close()
		} else if again = false; !errors.Is(err, ErrReplaced) {
			return false, false, err
		}
	}
	h, u, err := ReadHistory(ctx, v.home, v.thread)
	if err != nil {
		return false, false, err
	}
	rows, fromStart := u.Entries, u.FromStart
	for range joinPages {
		if !again || fromStart || len(rows) == 0 || rows[0].ID <= was.end {
			break
		}
		more, top, err := h.Before(ctx, rows[0].ID)
		if err != nil {
			return false, false, err
		}
		rows, fromStart = append(more, rows...), top
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !again && was.gen != "" { // another file
		v.gen, v.items, v.moves, v.above, v.used, v.taken = newGen(), nil, nil, map[int64]int64{}, 0, 0
		v.shifts = []shift{{}}
		v.count++
		v.moved(0)
	}
	if n := len(rows); n > 0 && rows[n-1].Writing && v.unsure != h.end {
		rows, v.unsure, unfinished = rows[:n-1], h.end, true
	}
	v.file, v.said = h, said
	v.merge(v.begun(said.with(rows), fromStart), fromStart, was.end, over)
	return slices.ContainsFunc(v.items, func(m *item) bool { return m.off < 0 && !m.Writing && !m.cut || m.held() }), unfinished, nil
}

// begun has the notice for the top above rows that go back to the conversation's start. It takes
// the place of the file's first line, which has the thread's own details and shows nothing.
func (v *View) begun(rows []conv.Entry, fromStart bool) []conv.Entry {
	if v.said.Top == nil || !fromStart {
		return rows
	}
	return slices.Insert(rows, 0, conv.Entry{ID: 1, Events: []transcript.Event{{UID: v.said.Top.Code, Kind: "notice", Notice: v.said.Top}}})
}

// merge puts the last rows of the file, which had ended at end before, in place of those it
// had from the first of them on, and of the live messages that they hold. Those in over
// have no place any more either way.
func (v *View) merge(rows []conv.Entry, fromStart bool, end int64, over map[*item]bool) {
	was, now, from := v.items, v.count+1, int64(math.MaxInt64)
	first, calls := int64(math.MaxInt64), map[string]bool{}
	if len(rows) > 0 {
		first = rows[0].ID - 1
	}
	for _, e := range rows {
		calls[callOf(e)] = true
	}
	delete(calls, "")
	filed, named, kept := map[int64]*item{}, map[string]*item{}, map[*item]bool{}
	var next []*item
	for _, m := range was {
		switch {
		case m.before > 0:
			continue // place puts it back
		case m.off >= 0 && m.off < first && (first <= end || fromStart || len(rows) == 0) && !calls[m.key]:
			next, kept[m] = append(next, m), true
			continue
		case m.off >= first:
			filed[m.off] = m
		}
		if m.key != "" {
			named[m.key] = m
		}
	}
	last := func() int64 {
		if len(next) == 0 {
			return 0
		}
		return next[len(next)-1].ID
	}
	if len(next) == 0 {
		v.fromStart = fromStart
	}
	for _, e := range rows {
		off, key := e.ID-1, keyOf(e)
		m := filed[off]
		if m == nil && key != "" {
			m = named[key]
		}
		if m == nil || kept[m] || m.ID <= last() {
			m = &item{Entry: conv.Entry{ID: v.id(off)}}
		} else if by := m.ID - v.id(off); m.off < 0 && by > 0 {
			v.shifts = append(v.shifts, shift{off, v.shifts[len(v.shifts)-1].by + by})
		}
		if len(e.Events) < len(m.Events) {
			from = min(from, m.ID)
		}
		if m.off != off || !reflect.DeepEqual(m.Events, e.Events) {
			if m.off < 0 {
				delete(v.writing, m.key) // a later frame of it says nothing new
			}
			b, _ := json.Marshal(e.Events)
			*m = item{Entry: conv.Entry{ID: m.ID, Events: e.Events}, off: off, key: key, size: len(b), changed: now}
		}
		next, kept[m] = append(next, m), true
	}
	if end := promptEnd(next, v.prompt, v.taken); end > 0 {
		v.prompt, v.taken = "", end
	} else if v.prompt != "" && v.taken == 0 { // the first read
		v.taken = v.file.end
	}
	for _, m := range was {
		if m.off >= 0 || kept[m] || over[m] || m.before > 0 {
			continue
		}
		if end := promptEnd(next, m.after, m.from); end > 0 {
			if m.held() {
				m.changed = now
			}
			m.from, m.after = end, ""
		} else if m.from == 0 {
			m.from = v.file.end
		}
		if kept[m] = true; m.ID <= last() {
			from = min(from, m.ID)
			m.ID, m.changed = v.fresh(), now
		}
		next = append(next, m)
	}
	for _, m := range was {
		if m.cut {
			next, kept[m] = m.place(next, now, &from)
		}
	}
	for _, m := range was {
		if !kept[m] {
			from = min(from, m.ID)
		}
	}
	changed := from < math.MaxInt64 || slices.ContainsFunc(next, func(m *item) bool { return m.changed == now })
	if v.items = next; changed {
		v.count = now
	}
	if from < math.MaxInt64 {
		v.moved(from)
	}
	v.trim()
}

// place puts a message that was cut off before the row that comes next in the file, once that
// is there, and reports whether it's among next then. Until then it's last. from is the first
// ID that a reader has to get anew.
func (m *item) place(next []*item, now int64, from *int64) ([]*item, bool) {
	at := slices.IndexFunc(next, m.follows)
	if at < 0 {
		return next, m.before == 0
	}
	id := next[at].ID - spread + 1
	if at > 0 {
		id = max(id, next[at-1].ID+1) // another that was cut off there
	}
	if m.ID != id {
		next = slices.DeleteFunc(next, func(n *item) bool { return n == m }) // from after at
		*from = min(*from, m.ID, id)
		m.ID, m.changed = id, now
	}
	m.before = next[at].off
	return slices.Insert(next, at, m), true
}

// follows says whether the row n is what comes next after the message m that was cut off: how
// its turn ended, or else the user's next message. What the turn did before m can be filed
// late, and comes before it.
func (m *item) follows(n *item) bool {
	if m.before > 0 {
		return n.off == m.before
	}
	return (m.after == "" || m.over) && n.off >= m.from && slices.ContainsFunc(n.Events, func(e transcript.Event) bool {
		return e.User != nil || e.Notice != nil && (e.Notice.Code == "interrupted" || e.Notice.Code == "failed")
	})
}

// promptEnd is where the row of the user's message with this ID ends, or 0 if it isn't there. If
// Codex's file doesn't name it, as with a picture, it's the first such row from from on; with
// from 0 that can't be told.
func promptEnd(rows []*item, id string, from int64) (end int64) {
	if id == "" {
		return 0
	}
	for _, m := range rows {
		for _, e := range m.Events {
			if e.User == nil {
				continue
			}
			if slices.Contains(e.User.Sends, id) {
				return m.off + 1
			}
			if end == 0 && len(e.User.Sends) == 0 && from > 0 && m.off >= from {
				end = m.off + 1
			}
		}
	}
	return end
}

// trim lets go of the oldest rows that are too many.
func (v *View) trim() {
	size, n := 0, len(v.items)
	for ; n > 0 && (size < v.keep || n == len(v.items)); n-- {
		size += v.items[n-1].size
	}
	for _, m := range v.items[:n] {
		if m.off < 0 && m.before == 0 {
			break // a live message has nowhere else to be
		}
		if v.left = max(v.left, m.changed); m.off >= 0 && m.ID != v.id(m.off) {
			v.above[m.ID] = m.off
		}
		v.items, v.fromStart = v.items[1:], false
	}
}

// keyOf is Codex's ID of what a row holds, as its first event has it.
func keyOf(e conv.Entry) string {
	if len(e.Events) == 0 {
		return ""
	}
	return e.Events[0].UID
}

// callOf is that of a row with a call.
func callOf(e conv.Entry) string {
	if len(e.Events) > 0 && e.Events[0].Call != nil {
		return e.Events[0].UID
	}
	return ""
}

// Held is about how many bytes the live messages take.
func (v *View) Held() (n int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, m := range v.items {
		if m.off < 0 {
			n += 512 + 2*len(m.text)
		}
	}
	return n
}

// copied is a reader's own copy.
func (m *item) copied() conv.Entry {
	if m.off < 0 && m.Events == nil {
		clip := transcript.Clip{Text: string(m.text)}
		e := transcript.Event{UID: m.key, Kind: "text", Text: &transcript.Text{Clip: clip}}
		if m.kind == "reasoning" {
			e = transcript.Event{UID: m.key, Kind: "thinking", Thinking: &transcript.Thinking{Clip: clip}}
		}
		if m.late {
			e = transcript.Event{UID: m.key, Kind: "notice", Notice: &transcript.Notice{Code: "joined-late",
				Clip: transcript.Clip{Text: "Reconnected partway through this message. The rest shows when it's finished."}}}
		}
		m.Events = []transcript.Event{e}
		if m.cut {
			m.Events = append(m.Events, transcript.Event{Kind: "notice", Notice: &transcript.Notice{Code: "cut-off",
				Clip: transcript.Clip{Text: "Cut off. Codex doesn't remember this part. It's gone once you leave this conversation."}}})
		}
	}
	return shown(conv.Entry{ID: m.ID, Events: m.Events, Writing: m.Writing})
}

// shown is a copy of an entry as readers get it, with its events' lasting names.
func shown(e conv.Entry) conv.Entry {
	name := keyOf(e)
	e.Events = transcript.Copy(e.Events)
	for i := range e.Events {
		if t := e.Events[i].Text; t != nil {
			t.Row = 0 // the hub reads no pictures by a place in Codex's file yet
		}
		e.Events[i].ID, e.Events[i].UID = transcript.EventID{Off: e.ID, N: i}, ""
		if name != "" {
			e.Events[i].UID = fmt.Sprintf("%s:%d", adapter.UID(name), i)
		}
	}
	return e
}

func (v *View) Since(count int64) (conv.Update, int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	u := conv.Update{Gen: v.gen, Whole: count == 0 || count < v.left, FromStart: v.fromStart}
	if i := slices.IndexFunc(v.moves, func(m move) bool { return m.count > count }); i >= 0 && !u.Whole {
		u.Whole, u.Same = true, v.moves[i].from
	}
	if !slices.ContainsFunc(v.items, func(m *item) bool { return !m.held() }) {
		u.State = conv.Empty
	}
	for _, m := range v.items {
		if m.held() {
			continue
		}
		if m.changed > count {
			u.Same = min(u.Same, m.ID)
		}
		if u.Whole || m.changed > count {
			u.Entries = append(u.Entries, m.copied())
		}
	}
	return u, v.count
}

func (v *View) Before(gen string, id int64) (out []conv.Entry, fromStart, ok bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, m := range v.items {
		if m.ID < id && !m.held() {
			out = append(out, m.copied())
		}
	}
	return out, v.fromStart, gen == v.gen
}

func (v *View) Entry(gen string, id int64) (conv.Entry, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	i := slices.IndexFunc(v.items, func(m *item) bool { return m.ID == id && !m.held() })
	if i < 0 || gen != v.gen {
		return conv.Entry{}, false
	}
	return v.items[i].copied(), true
}

// row is where the row with this ID begins, or for ID 0 the first that is kept.
func (v *View) row(gen string, id int64) (History, int64, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if gen != v.gen {
		return History{}, 0, ErrGone
	}
	for _, m := range v.items {
		if m.off >= 0 && (id == 0 || m.ID == id) {
			return v.file, m.off, nil
		}
	}
	if id == 0 { // with live messages alone
		return v.file, v.file.end, nil
	}
	off, ok := v.off(id)
	if !ok {
		return History{}, 0, ErrGone
	}
	return v.file, off, nil
}

// Older reads what comes before the entry id and isn't kept.
func (v *View) Older(ctx context.Context, gen string, id int64) ([]conv.Entry, bool, error) {
	// What was cut off has its ID between two rows, and is read on from the second.
	h, off, err := v.row(gen, (id+spread-1)/spread*spread)
	if err != nil || off == 0 {
		return nil, err == nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	entries, fromStart, err := h.Before(ctx, off+1)
	v.mu.Lock()
	defer v.mu.Unlock()
	if gen != v.gen {
		return nil, false, ErrGone
	}
	entries = v.begun(v.said.with(entries), fromStart && err == nil)
	for i, e := range entries {
		e.ID = v.id(e.ID - 1)
		entries[i] = shown(e)
	}
	return entries, fromStart, err
}

// OlderEntry reads one entry that isn't kept.
func (v *View) OlderEntry(ctx context.Context, gen string, id int64) (conv.Entry, error) {
	h, off, err := v.row(gen, id)
	if err != nil {
		return conv.Entry{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	e, err := h.Entry(ctx, off+1)
	if err != nil {
		return conv.Entry{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	e = v.said.with([]conv.Entry{e})[0]
	e.ID = id
	return shown(e), nil
}
