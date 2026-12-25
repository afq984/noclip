package claude

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// pastRow is a prompt that shows "m N", size bytes long or a little more.
func pastRow(n, size int) string {
	return userRow(uuid(n), `,"pad":"`+strings.Repeat("x", size)+`"`, piece{text: fmt.Sprint("m ", n)})
}

func (r *reader) first() int64 {
	first := int64(0)
	for id := range r.have {
		if first == 0 || id.Off < first {
			first = id.Off
		}
	}
	return first
}

// before is a step back from the entry id, as boxes.Reader makes it.
func (f *feed) before(t *testing.T, gen string, id int64) (out []conv.Entry, fromStart bool) {
	t.Helper()
	out, fromStart, ok := f.Before(gen, id)
	if !ok {
		t.Fatal("a gen is over that isn't")
	}
	if len(out) == 0 && !fromStart {
		var err error
		if out, fromStart, err = f.Older(t.Context(), gen, id, f.file.read); err != nil {
			t.Fatal(err)
		}
	}
	if len(out) == 0 && !fromStart {
		t.Fatalf("nothing before %d, and yet it isn't the start", id)
	}
	last := int64(0)
	for _, e := range out {
		if e.ID <= last || id > 0 && e.ID >= id {
			t.Fatalf("before %d: ID %d after %d", id, e.ID, last)
		}
		last = e.ID
		for i, x := range e.Events {
			if x.ID != (transcript.EventID{Off: e.ID, N: i}) {
				t.Fatalf("event %d of entry %d has ID %v", i, e.ID, x.ID)
			}
		}
	}
	return out, fromStart
}

// back takes a step back from all that r has.
func (r *reader) back(t *testing.T, f *feed) (added int, fromStart bool) {
	t.Helper()
	out, fromStart := f.before(t, r.gen, r.first())
	for _, e := range out {
		for _, x := range e.Events {
			r.have[x.ID] = x
		}
	}
	return len(out), fromStart
}

// app is a reader that gets the pages of api.md §2.9, and does with them what that
// says. An old one doesn't know Reset.Joins.
type app struct {
	reader
	old       bool
	pages     conv.Pages
	start     string
	fromStart bool
}

func (a *app) take(page conv.Reply, earlier bool) {
	joins := page.Reset != nil && page.Reset.Joins && !a.old
	if page.Reset != nil {
		maps.DeleteFunc(a.have, func(id transcript.EventID, _ transcript.Event) bool { return !joins || id.Off >= page.Start.Off })
	}
	for _, x := range page.Events {
		a.have[x.ID] = x
	}
	if joins {
		a.joined++
	} else if page.Reset != nil || earlier {
		a.start, a.fromStart = page.Start.String(), page.FromStart
	}
}

func (a *app) follow(f *feed) {
	if a.have == nil {
		a.have = map[transcript.EventID]transcript.Event{}
	}
	u, count := f.Since(a.count)
	a.gen, a.count = u.Gen, count
	for _, page := range a.pages.Take(u, conv.Liveness{State: "live"}, "replaced", 300) {
		a.take(page, false)
	}
}

func (a *app) earlier(t *testing.T, f *feed) {
	t.Helper()
	var entries []conv.Entry
	first, err := a.pages.From(a.start)
	if err != nil {
		t.Fatal(err)
	}
	fromStart := false
	for !fromStart && !a.pages.Full(entries, 300) {
		var more []conv.Entry
		if more, fromStart = f.before(t, a.gen, first); len(more) > 0 {
			entries, first = append(more, entries...), more[0].ID
		}
	}
	page, err := a.pages.Earlier(a.start, entries, fromStart, conv.Liveness{State: "live"}, 300)
	if err != nil {
		t.Fatal(err)
	}
	a.take(page, true)
}

// says is what r has, in order.
func (r *reader) says() (out []string) {
	for _, id := range slices.SortedFunc(maps.Keys(r.have), func(a, b transcript.EventID) int { return cmp.Or(cmp.Compare(a.Off, b.Off), cmp.Compare(a.N, b.N)) }) {
		switch e := r.have[id]; {
		case e.User != nil:
			out = append(out, e.User.Text)
		case e.Text != nil:
			out = append(out, e.Text.Text)
		case e.Notice != nil:
			out = append(out, e.Notice.Code)
		case e.Boundary != nil:
			out = append(out, e.Boundary.Type)
		}
	}
	return out
}

// Going back reaches the first message of a file much longer than the window,
// from a compaction to before it too, and holds nothing of it.
func TestOlderReachesTheStart(t *testing.T) {
	f, data, want := newFeed(), silent(500)+silent(2*mib), []string{}
	for i := range 60 {
		data += pastRow(i, 0) + silent(100<<10)
		want = append(want, fmt.Sprint("m ", i))
		if i == 20 {
			data += `{"type":"system","subtype":"compact_boundary","uuid":` + quoted(uuid(1000)) + `,"content":"Conversation compacted"}` + "\n"
			want = append(want, "compaction")
		}
	}
	f.refresh(t, data)
	var r reader
	r.ask(t, "opened", f.View)
	held := len(f.entries)
	for fromStart := false; !fromStart; {
		_, fromStart = r.back(t, f)
	}
	if got := r.says(); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if len(f.entries) != held || len(f.window.Rows) != held || len(f.above) != 0 {
		t.Errorf("the view holds %d entries and %d rows, not %d, and notes %d", len(f.entries), len(f.window.Rows), held, len(f.above))
	}
	if added, fromStart := r.back(t, f); added != 0 || !fromStart {
		t.Errorf("before the first message: %d, from the start %t", added, fromStart)
	}
	// Another view names the events the same, wherever its window starts.
	other, late := newFeed(), reader{}
	other.refresh(t, data+pastRow(100, 0)+silent(3*mib)+pastRow(101, 0))
	late.ask(t, "opened later", other.View)
	for fromStart := false; !fromStart; {
		_, fromStart = late.back(t, other)
	}
	uids := func(r reader) map[string]string {
		out := map[string]string{}
		for _, x := range r.have {
			out[x.UID] = quoted(x.User)
		}
		return out
	}
	mine, theirs := uids(r), uids(late)
	if len(mine) != len(want) || len(theirs) != len(want)+2 {
		t.Errorf("%d and %d uids of %d messages", len(mine), len(theirs), len(want))
	}
	for uid, says := range mine {
		if theirs[uid] != says || uid == "" {
			t.Errorf("%q is %s, and in another view %s", uid, says, theirs[uid])
		}
	}
}

// While readers go back, the agent writes on, and rows leave the window. Whoever
// goes on to the start has every message once, in the order of the file.
func TestOlderWhileItGrows(t *testing.T) {
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 1))
	sizes := []int{0, 0, 500, 40 << 10, 300 << 10, mib + 5}
	defer func() {
		if t.Failed() {
			t.Log("seed ", seed)
		}
	}()
	joined := 0
	for range 4 {
		f, data, n := newFeed(), "", 0
		var filed, unfiled []string
		readers, phones := make([]reader, 3), []*app{{}, {old: true}}
		write := func(rows int, live bool) {
			for range rows {
				if n++; rnd.IntN(3) == 0 {
					data += silent(max(100, sizes[rnd.IntN(len(sizes))]))
				}
				row := pastRow(n, sizes[rnd.IntN(len(sizes))])
				if live && rnd.IntN(2) == 0 {
					f.send(row)
				}
				if live && rnd.IntN(4) == 0 { // a text that is given up
					f.send(begins(fmt.Sprint("g", n)), starts(fmt.Sprint("g", n), 0, "given up"))
					readers[rnd.IntN(3)].ask(t, "asked while a text is written", f.View)
					f.send(`{"type":"result"}` + "\n")
				}
				data, filed = data+row, append(filed, fmt.Sprint("m ", n))
				if live && rnd.IntN(8) == 0 { // a prompt that never gets a row
					n++
					f.send(pastRow(n, 0))
					unfiled = append(unfiled, fmt.Sprint("m ", n))
				}
			}
		}
		write(5+rnd.IntN(40), false)
		f.refresh(t, data)
		for step := range 60 {
			for _, phone := range phones {
				if phone.follow(f); rnd.IntN(3) == 0 {
					phone.earlier(t, f)
				}
			}
			switch r := &readers[rnd.IntN(3)]; rnd.IntN(4) {
			case 0:
				write(rnd.IntN(3), true)
				f.refresh(t, data)
			case 1:
				r.ask(t, "asked", f.View)
			default:
				if r.gen == "" || step < 4 {
					break
				}
				r.ask(t, "asked before going back", f.View)
				r.back(t, f)
			}
		}
		for _, phone := range phones {
			for phone.follow(f); !phone.fromStart; {
				phone.earlier(t, f)
			}
		}
		for i := range readers {
			r := &readers[i]
			r.ask(t, "at last", f.View)
			for fromStart := false; !fromStart; {
				_, fromStart = r.back(t, f)
			}
		}
		for i, r := range append(readers, phones[0].reader, phones[1].reader) {
			joined += r.joined
			var got, extra []string
			for _, s := range r.says() {
				if slices.Contains(unfiled, s) {
					extra = append(extra, s)
				} else {
					got = append(got, s)
				}
			}
			if !slices.Equal(got, filed) || !slices.Equal(extra, unfiled) {
				t.Fatalf("reader %d has %d messages of %d, and %d of %d without a row:\n%q\nwant\n%q\nand\n%q\nwant\n%q", i, len(got), len(filed), len(extra), len(unfiled), got, filed, extra, unfiled)
			}
		}
	}
	t.Logf("%d times a reader kept what it had before a change", joined)
}

// Rows left the window, and then the file grows by so much that the window goes on
// past all it had. What nobody saw in between comes in its place.
func TestOlderAfterAJump(t *testing.T) {
	f, data, r := newFeed(), "", reader{}
	var want []string
	for i := range 6 {
		data += pastRow(i, 600<<10)
		want = append(want, fmt.Sprint("m ", i))
		f.refresh(t, data)
		r.ask(t, "it grows", f.View)
	}
	if len(f.above) == 0 {
		t.Fatal("nothing left the window")
	}
	for i := range 4 {
		name := fmt.Sprint("d", i)
		data += dense(name, valueBound-100)
		want = append(want, name)
	}
	f.refresh(t, data)
	if u := r.ask(t, "a jump", f.View); !u.Whole || u.Same != 0 || len(r.have) != 1 {
		t.Fatalf("whole %t, up to %d as it was, %q", u.Whole, u.Same, r.says())
	}
	for fromStart := false; !fromStart; {
		_, fromStart = r.back(t, f)
	}
	if got := r.says(); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// Rows over the bounds: a notice stands for each, once, and what comes before it
// still shows.
func TestOlderPastLargeRows(t *testing.T) {
	f := newFeed()
	f.refresh(t, pastRow(1, 0)+pastRow(2, RowBound+3*mib)+pastRow(3, 5*mib)+dense("d", valueBound+10)+pastRow(4, 0)+silent(2*mib)+pastRow(5, 0))
	var r reader
	r.ask(t, "opened", f.View)
	for fromStart := false; !fromStart; {
		_, fromStart = r.back(t, f)
	}
	if got, want := r.says(), []string{"m 1", "row-too-large", "m 3", "row-too-large", "m 4", "m 5"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// One entry is read again by its ID, before the window and where that has been.
func TestOlderEntry(t *testing.T) {
	f, data := newFeed(), pastRow(1, 0)+pastRow(2, 2*mib)+pastRow(3, 0)+silent(mib)+pastRow(4, 0)+pastRow(5, 0)
	f.refresh(t, data)
	var r reader
	r.ask(t, "opened", f.View)
	for fromStart := false; !fromStart; {
		_, fromStart = r.back(t, f)
	}
	for _, more := range []string{pastRow(6, 0) + silent(2*mib), pastRow(7, 0), silent(500)} {
		data += more
		f.refresh(t, data)
		r.ask(t, "it grew", f.View)
	}
	if len(f.above) == 0 || len(r.have) != 7 {
		t.Fatalf("%d rows left the window, and the reader has %q", len(f.above), r.says())
	}
	for id, want := range r.have {
		e, ok := f.Entry(r.gen, id.Off)
		if !ok {
			var err error
			if e, err = f.OlderEntry(t.Context(), r.gen, id.Off, f.file.read); err != nil {
				t.Errorf("%s: %v", want.User.Text, err)
				continue
			}
		}
		if e.ID != id.Off || quoted(e.Events) != quoted([]transcript.Event{want}) {
			t.Errorf("%s is %s", quoted(want), quoted(e))
		}
	}
	for what, err := range map[string]error{
		"an ID that no row has": func() error { _, err := f.OlderEntry(t.Context(), r.gen, 7, f.file.read); return err }(),
		"one that never was":    func() error { _, err := f.OlderEntry(t.Context(), r.gen, idBase+7, f.file.read); return err }(),
		"another gen":           func() error { _, err := f.OlderEntry(t.Context(), "x", r.first(), f.file.read); return err }(),
		"before another gen":    func() error { _, _, err := f.Older(t.Context(), "x", r.first(), f.file.read); return err }(),
		"before what never was": func() error { _, _, err := f.Older(t.Context(), r.gen, idBase+7, f.file.read); return err }(),
	} {
		if !errors.Is(err, ErrReplaced) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// A file that isn't the window's any more is refused, until the window is read
// again. So is one that can't be read. Neither changes anything.
func TestOlderOfAnotherFile(t *testing.T) {
	f, data := newFeed(), pastRow(1, 0)+silent(2*mib)+pastRow(2, 0)
	f.refresh(t, data)
	var r reader
	r.ask(t, "opened", f.View)
	older := func(read func(off, n int64) (Range, error)) ([]conv.Entry, error) {
		out, _, err := f.Older(t.Context(), r.gen, r.first(), read)
		return out, err
	}
	broken := errors.New("broken")
	for what, test := range map[string]struct {
		read func(off, n int64) (Range, error)
		want error
	}{
		"moved in":  {func(off, n int64) (Range, error) { got, err := f.file.read(off, n); got.ID = "1:3"; return got, err }, ErrOtherFile},
		"gone":      {func(off, n int64) (Range, error) { return Range{}, nil }, ErrOtherFile},
		"cut short": {func(off, n int64) (Range, error) { return (&rowFile{data: data[:mib]}).read(off, n) }, ErrOtherFile},
		"unread":    {func(off, n int64) (Range, error) { return Range{}, broken }, broken},
	} {
		if out, err := older(test.read); !errors.Is(err, test.want) || len(out) > 0 {
			t.Errorf("%s: %d entries, %v", what, len(out), err)
		}
	}
	if out, err := older(f.file.read); err != nil || len(out) != 1 {
		t.Errorf("the file itself: %d entries, %v", len(out), err)
	}
}
