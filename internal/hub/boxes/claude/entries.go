package claude

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

const (
	idGap = 1 << 20   // between two new IDs, for what comes between them later
	idEnd = 1<<53 - 1 // the most a browser holds exactly
)

// numbered is one of Items as the View's readers know it. A row takes over the
// entry of its live message.
type numbered struct {
	Row
	id      int64
	used    int64 // the highest ID ever given out from this one to the next entry
	changed int64 // the count of the View when it last changed
	uid     string
	joined  []string // the uids of the prompts that it holds before its own
	writing bool
}

// numbering is what a View's readers know of it. IDs rise in the order shown,
// and within one gen none ever stands for a second thing.
type numbering struct {
	gen     string
	entries []*numbered
	used    int64   // the highest ID ever given out before the first entry, from idBase on
	above   []above // since all was last replaced, in order
	count   int64   // of the changes
	moves   []move  // when something was withdrawn or moved, the last at the end
	left    int64   // the last change of the rows that have left at the top
}

// move says that at one count a reader could no longer go on with the entries from
// one ID on, or from 0 with none. A list of them leaves out those that a later one
// covers, so both numbers rise.
type move struct{ count, from int64 }

// UID names what Claude Code gave the ID id, a prompt's line for example, on the
// screen. An event's uid has its number after it.
func UID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%x", sum[:8])
}

// Since is what a reader lacks who last got count, and the count now. Its State
// says only whether anything is there.
func (v *View) Since(count int64) (conv.Update, int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.number()
	u := conv.Update{Gen: v.gen, Whole: count < v.left, FromStart: v.window.start == 0}
	if i := slices.IndexFunc(v.moves, func(m move) bool { return m.count > count }); i >= 0 && !u.Whole {
		u.Whole, u.Same = true, v.moves[i].from
	}
	if len(v.entries) == 0 {
		u.State = conv.Empty
	}
	for _, e := range v.entries {
		if e.changed > count {
			u.Same = min(u.Same, e.id)
		}
		if e.id > v.edge() && (u.Whole || e.changed > count) {
			u.Entries = append(u.Entries, e.copied())
		}
	}
	return u, v.count
}

// Before is what the View holds before the entry id, or nothing for ID 0, and
// whether the conversation starts with that. If not, Older has the rest. It isn't
// ok once gen is over.
func (v *View) Before(gen string, id int64) (out []conv.Entry, fromStart, ok bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.number()
	for _, e := range v.entries {
		if e.id < id && e.id > v.edge() {
			out = append(out, e.copied())
		}
	}
	return out, v.window.start == 0, gen == v.gen
}

// Entry is one entry as it is now, if the View still holds it.
func (v *View) Entry(gen string, id int64) (conv.Entry, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.number()
	i, held := v.find(id)
	if !held || gen != v.gen {
		return conv.Entry{}, false
	}
	return v.entries[i].copied(), true
}

func (v *View) find(id int64) (i int, held bool) {
	return slices.BinarySearchFunc(v.entries, id, func(e *numbered, id int64) int { return cmp.Compare(e.id, id) })
}

// joined are the IDs of the prompts before a message's own, if it keeps all apart.
func (r Row) joined() []string {
	if len(r.Events) == 1 && r.Events[0].User != nil {
		if u := r.Events[0].User; len(u.Parts) > 1 && len(u.Parts) == len(u.Sends) {
			return u.Sends[:len(u.Sends)-1]
		}
	}
	return nil
}

func (e *numbered) copied() conv.Entry {
	out := conv.Entry{ID: e.id, Events: transcript.Copy(e.Events), Writing: e.writing}
	for i := range out.Events {
		out.Events[i].ID = transcript.EventID{Off: e.id, N: i}
		if e.uid != "" {
			out.Events[i].UID = e.uid + ":" + strconv.Itoa(i)
		}
	}
	if len(e.joined) > 0 {
		u := out.Events[0].User
		u.Parts = slices.Clone(u.Parts)
		for i, uid := range append(slices.Clip(e.joined), e.uid) {
			if uid != "" {
				u.Parts[i].UID = uid + ":0"
			}
		}
	}
	return out
}

// number brings the entries up to Items. An entry keeps its ID as long as that
// fits the order, and passes it on once: from a live message that still shows
// to the row that holds it.
func (v *View) number() {
	items, now := v.items(), v.count+1
	if v.gen == "" || !v.follows() {
		v.numbering = numbering{count: v.count, used: idBase}
		v.gen = newGen()
	}
	known, heirs, uids := map[int64]*numbered{}, map[int64]*numbered{}, map[string]bool{}
	rows, met := false, false // whether there were rows, and one of them stays
	for _, e := range v.entries {
		known[e.Off], uids[e.uid] = e, true
		for _, uid := range e.joined {
			uids[uid] = true
		}
		if rows = rows || e.Off >= 0; e.Off < 0 {
			if m := v.live[-1-e.Off]; m.heir >= 0 {
				heirs[m.heir] = e
			}
		}
	}
	next, stays, last := make([]*numbered, len(items)), map[*numbered]bool{}, int64(0)
	for i, r := range items {
		e := known[r.Off]
		if met = met || e != nil && r.Off >= 0; e == nil && r.Off >= 0 {
			e = heirs[r.Off]
		}
		if e != nil && e.id > last {
			next[i], stays[e], last = e, true, e.id
		}
	}
	from := int64(math.MaxInt64) // the lowest ID of what is withdrawn or moved
	if len(v.moves) == 0 || rows && !met || len(next) > 0 && next[0] == nil && (len(stays) > 0 || v.window.start > 0) {
		from = 0 // No reader knows what was between, or what comes before all it has.
	}
	first := int64(math.MaxInt64)
	if len(v.window.Rows) > 0 {
		first = v.window.Rows[0].Off
	}
	used, left := &v.used, []above(nil)
	for _, e := range v.entries {
		if stays[e] {
			used = &e.used
			continue
		}
		*used = max(*used, e.used)
		for _, uid := range e.joined {
			delete(uids, uid)
		}
		if delete(uids, e.uid); e.Off >= 0 && e.Off < first {
			v.left = max(v.left, e.changed)
			left = append(left, above{e.id, e.Off})
		} else {
			from = min(from, e.id)
		}
	}
	claim := func(name string) string { // so that no two events have one uid
		uid := UID(name)
		if name == "" || uids[uid] {
			return ""
		}
		uids[uid] = true
		return uid
	}
	change := false
	for i, r := range items {
		e := next[i]
		if e == nil {
			e = &numbered{changed: now, uid: claim(cmp.Or(r.block, r.id))}
			next[i] = e
		}
		writing := false
		if r.Off < 0 {
			m := v.live[-1-r.Off]
			if writing = m.frame != nil; m.grown {
				e.changed, m.grown = now, false
			}
		}
		if e.Off != r.Off {
			e.changed = now
		}
		if e.changed == now {
			for _, uid := range e.joined {
				delete(uids, uid)
			}
			ids := r.joined()
			if len(ids) < len(e.joined) { // as with fewer events
				from = min(from, e.id)
			}
			e.joined = nil
			for _, id := range ids {
				e.joined = append(e.joined, claim(id))
			}
		}
		if len(r.Events) < len(e.Events) {
			from = min(from, e.id)
		}
		change = change || e.changed == now
		e.Row, e.writing = r, writing
	}
	if v.entries = next; !v.place() {
		v.gen, v.used, from = newGen(), idBase, 0
		for i, e := range next {
			e.id = idBase + int64(i+1)*idGap
			e.used = e.id
		}
	}
	if v.above = append(v.above, left...); from == 0 {
		v.above = nil
	}
	if from < math.MaxInt64 {
		change = true
		v.moves = append(slices.DeleteFunc(v.moves, func(m move) bool { return m.from >= from }), move{now, from})
	}
	if change {
		v.count = now
	}
}

// place gives the entries without an ID one between their neighbours', above
// all that were ever given out there. It fails where no room is left.
func (v *View) place() bool {
	used := v.used
	for i := 0; i < len(v.entries); {
		n := i
		for n < len(v.entries) && v.entries[n].id == 0 {
			n++
		}
		gap := int64(idGap)
		if n < len(v.entries) {
			gap = min(gap, (v.entries[n].id-used)/int64(n-i+1))
		}
		for ; i < n; i++ {
			if used += gap; gap == 0 || used > idEnd {
				return false
			}
			v.entries[i].id, v.entries[i].used = used, used
		}
		if n < len(v.entries) {
			used = v.entries[n].used
			i++
		}
	}
	return true
}

// follows reports whether the window can be of the file that the entries came
// from. An offset alone doesn't identify a row: the rows that both should have
// must be equal.
func (v *View) follows() bool {
	rows := v.window.Rows
	for _, e := range v.entries {
		switch {
		case e.Off < 0:
		case len(rows) == 0 || rows[0].Off < e.Off:
			return false
		case rows[0].Off == e.Off:
			if !reflect.DeepEqual(rows[0].Events, e.Events) {
				return false
			}
			rows = rows[1:]
		case len(rows) < len(v.window.Rows): // a row is missing
			return false
		}
	}
	return true
}

func newGen() string {
	b := make([]byte, 8)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}
