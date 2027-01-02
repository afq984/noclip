package claude

import (
	"bytes"
	"cmp"
	"context"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// What comes before a View's window. The View holds none of it: whoever goes
// back has the file read again, by the offset of the oldest entry they have.

// idBase is where the numbering of a window starts. The ID of a row before it is
// its offset and one, which is always less.
const idBase = 1 << 52

// above is a row that left the window at the top. It keeps its ID.
type above struct{ id, off int64 }

// ErrReplaced means that a reader's entry isn't in the conversation any more, or
// not under that ID. What the View says next replaces all the reader has.
var ErrReplaced = adapter.ErrReplaced

// edge is the highest ID above the window. An entry that has a lower one, and
// yet is held, is a live message without a row: its place is among those rows.
func (v *View) edge() int64 {
	if len(v.above) == 0 {
		return 0
	}
	return v.above[len(v.above)-1].id
}

// offset is where in the file the rows before the entry id end, or for ID 0
// those before the window. For a row above the window that's where it begins.
func (v *View) offset(gen string, id int64) (int64, error) {
	i, above := slices.BinarySearchFunc(v.above, id, func(a above, id int64) int { return cmp.Compare(a.id, id) })
	_, held := v.find(id)
	switch {
	case gen != v.gen || id >= idBase && !above && !held:
		return 0, ErrReplaced
	case id > 0 && id < idBase:
		return id - 1, nil
	case id > 0 && i < len(v.above):
		return v.above[i].off, nil
	}
	return v.window.start, nil
}

// older gives the rows of an older window their IDs, and adds the live
// messages whose place is among them, as far as they come before the entry id.
func (v *View) older(gen string, id int64, w Window) (out []conv.Entry, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.number(); gen != v.gen {
		return nil, ErrReplaced
	}
	for _, r := range w.Rows {
		e := numbered{Row: r, id: r.Off + 1}
		if i, ok := slices.BinarySearchFunc(v.above, r.Off, func(a above, off int64) int { return cmp.Compare(a.off, off) }); ok {
			e.id = v.above[i].id
		}
		if name := cmp.Or(r.block, r.id); name != "" {
			e.uid = UID(name)
		}
		for _, id := range r.joined() {
			e.joined = append(e.joined, UID(id))
		}
		out = append(out, e.copied())
	}
	for _, e := range v.entries {
		if e.id >= min(id, v.edge()) {
			break
		}
		if off, err := v.offset(gen, e.id); err == nil && off >= w.start {
			out = append(out, e.copied())
		}
	}
	slices.SortFunc(out, func(a, b conv.Entry) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// Older reads what comes before the entry id and isn't held: the last rows there
// that show something, with read as for Refresh. There are none only if the
// conversation starts with id.
func (v *View) Older(ctx context.Context, gen string, id int64, read func(off, n int64) (Range, error)) (out []conv.Entry, fromStart bool, err error) {
	v.mu.Lock()
	v.number()
	end, err := v.offset(gen, id)
	w := v.window
	v.mu.Unlock()
	for err == nil && end > 0 && len(out) == 0 {
		var older Window
		if older, err = w.older(ctx, read, end); err == nil {
			end = older.start
			out, err = v.older(gen, cmp.Or(id, idEnd), older)
		}
	}
	return out, err == nil && end == 0, err
}

// OlderEntry reads one entry that isn't held.
func (v *View) OlderEntry(ctx context.Context, gen string, id int64, read func(off, n int64) (Range, error)) (conv.Entry, error) {
	v.mu.Lock()
	v.number()
	off, err := v.offset(gen, id)
	w := v.window
	v.mu.Unlock()
	for _, n := range []int64{usualWindow, RangeBound} {
		var r Range
		if err == nil {
			r, err = read(off, n)
		}
		if err == nil && !w.sameFile(r) {
			err = ErrOtherFile
		}
		if err != nil {
			return conv.Entry{}, err
		}
		if end := bytes.IndexByte(r.Data, '\n') + 1; end > 0 {
			row, err := parseWindow(ctx, r.Data[:end], off, false)
			if err != nil {
				return conv.Entry{}, err
			}
			out, err := v.older(gen, id+1, row)
			if n := len(out); err == nil && n > 0 && out[n-1].ID == id {
				return out[n-1], nil
			}
			return conv.Entry{}, cmp.Or(err, ErrReplaced)
		}
	}
	return conv.Entry{}, ErrReplaced
}
