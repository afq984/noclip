package claude

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// reader merges what a View gives it by the events' IDs, as the app does.
type reader struct {
	gen    string
	count  int64
	have   map[transcript.EventID]transcript.Event
	wholes int
	joined int // of the wholes, those that left some of what it had
}

func (r *reader) ask(t *testing.T, what string, v *View) conv.Update {
	t.Helper()
	u, count := v.Since(r.count)
	if u.Whole {
		r.keep(t, what, u)
		r.wholes++
	} else if u.Gen != r.gen {
		t.Fatalf("%s: a new gen without all of it", what)
	} else if len(u.Entries) > 0 {
		first := int64(idEnd)
		for id := range r.have {
			first = min(first, id.Off)
		}
		if u.Entries[0].ID < first && (len(r.have) > 0 || !u.FromStart) {
			t.Fatalf("%s: a reader from %d on isn't told that more comes before", what, first)
		}
	}
	r.gen, r.count = u.Gen, count
	for _, e := range u.Entries {
		for i, x := range e.Events {
			if x.ID != (transcript.EventID{Off: e.ID, N: i}) {
				t.Fatalf("%s: event %d of entry %d has ID %v", what, i, e.ID, x.ID)
			}
			r.have[x.ID] = x
			if x.User != nil && len(x.User.Parts) == len(x.User.Sends) { // the app gets an event for each
				for n, part := range x.User.Parts {
					r.have[transcript.EventID{Off: e.ID, N: 1 + n}] = transcript.Event{UID: part.UID, Kind: transcript.Kind(part.Text)}
				}
			}
		}
	}
	if again, same := v.Since(count); again.Whole || len(again.Entries) > 0 || same != count {
		t.Fatalf("%s: asked again, a reader gets %+v", what, again)
	}
	return u
}

// keep drops what u replaces. What stays must be all that u has from the first
// entry of the reader's on, up to Same.
func (r *reader) keep(t *testing.T, what string, u conv.Update) {
	t.Helper()
	first, given := r.first(), map[transcript.EventID]bool{}
	for _, e := range u.Entries {
		for _, x := range e.Events {
			if given[x.ID] = true; first > 0 && first <= e.ID && e.ID < u.Same && !reflect.DeepEqual(r.have[x.ID], x) {
				t.Fatalf("%s: up to %d all is as it was, and yet %d is %s, not %s", what, u.Same, e.ID, quoted(r.have[x.ID]), quoted(x))
			}
		}
	}
	for id := range r.have {
		if id.N == 0 && id.Off < u.Same && len(u.Entries) > 0 && id.Off >= u.Entries[0].ID && !given[id] {
			t.Fatalf("%s: up to %d all is as it was, and yet %d is gone", what, u.Same, id.Off)
		}
	}
	if maps.DeleteFunc(r.have, func(id transcript.EventID, _ transcript.Event) bool { return id.Off >= u.Same }); len(r.have) > 0 {
		r.joined++
	} else {
		r.have = map[transcript.EventID]transcript.Event{}
	}
}

// readers follow one View. The first asks after every step, the others now and
// then. All must have what a new reader gets, in the order of Items. They may
// also have rows that left at the top.
type readers struct {
	t       *testing.T
	v       *View
	rnd     *rand.Rand
	all     [3]reader
	gen     string
	offs    map[int64]int64  // of the entries last seen in this gen, by ID
	retired map[int64]int    // of those not seen any more, the step at which they left at the top, or 0
	uids    map[int64]string // of all
	step    int
	since   [3]int // when each reader last got everything
}

func follow(t *testing.T, v *View) *readers {
	return &readers{t: t, v: v, rnd: rand.New(rand.NewPCG(rand.Uint64(), 1))}
}

func (r *readers) look(what string) {
	r.t.Helper()
	r.step++
	spoiled, _ := r.v.Since(0) // What a reader does to its copy stays with it.
	for _, e := range spoiled.Entries {
		for _, x := range e.Events {
			switch {
			case x.User != nil:
				x.User.Text = "spoiled"
			case x.Text != nil:
				x.Text.Text = "spoiled"
			case x.Result != nil:
				x.Result.Text = "spoiled"
			}
		}
	}
	items, fresh := r.v.Items(), reader{}
	u := fresh.ask(r.t, what, r.v)
	for len(items) > 0 && r.v.entries[len(r.v.entries)-len(items)].id < r.v.edge() {
		items = items[1:] // It stands among the rows above the window, and comes with those.
	}
	if len(u.Entries) != len(items) || (u.State == conv.Empty) != (len(r.v.entries) == 0) || u.FromStart != (r.v.window.start == 0) {
		r.t.Fatalf("%s: %d entries of %d items, state %q, from the start %t", what, len(u.Entries), len(items), u.State, u.FromStart)
	}
	if u.Gen != r.gen {
		r.gen, r.offs, r.retired, r.uids = u.Gen, nil, map[int64]int{}, map[int64]string{}
	}
	last, offs, uids := int64(0), map[int64]int64{}, map[string]bool{}
	for i, e := range u.Entries {
		id, uid := e.ID, e.Events[0].UID
		if _, back := r.retired[id]; back || e.ID <= last || e.ID > idEnd {
			r.t.Fatalf("%s: ID %d after %d, used before: %t", what, e.ID, last, back)
		}
		if old, ok := r.uids[id]; ok && old != uid || uid != "" && uids[uid] {
			r.t.Fatalf("%s: entry %d has uid %q, and had %q; another has it: %t", what, e.ID, uid, old, uids[uid])
		}
		last, offs[id], r.uids[id], uids[uid] = e.ID, items[i].Off, uid, true
		want := transcript.Copy(items[i].Events)
		for n := range want {
			want[n].ID, want[n].UID = e.Events[n].ID, e.Events[n].UID
			if got := e.Events[n].User; got != nil && len(got.Parts) > 1 && len(got.Parts) == len(got.Sends) {
				parts := slices.Clone(got.Parts)
				for i, part := range parts {
					if last := i == len(parts)-1; last && part.UID != uid || !last && part.UID != "" && uids[part.UID] {
						r.t.Fatalf("%s: part %d of entry %d has uid %q", what, i, e.ID, part.UID)
					}
					uids[part.UID] = true
					if parts[i].UID = ""; want[n].User.Parts[i] != parts[i] {
						r.t.Fatalf("%s: part %d of entry %d is %+v", what, i, e.ID, part)
					}
				}
				want[n].User.Parts = got.Parts
			}
		}
		if e.Writing != (items[i].Off < 0 && r.v.live[-1-items[i].Off].frame != nil) {
			r.t.Fatalf("%s: entry %d is being written: %t", what, i, e.Writing)
		}
		if !reflect.DeepEqual(e.Events, want) {
			r.t.Fatalf("%s: entry %d is %s, want %s", what, i, quoted(e.Events), quoted(want))
		}
	}
	for id, off := range r.offs {
		if _, ok := offs[id]; !ok {
			_, held := r.v.find(id)
			if r.retired[id] = 0; held || off >= 0 && len(r.v.window.Rows) > 0 && off < r.v.window.Rows[0].Off {
				r.retired[id] = r.step
			}
		}
	}
	r.offs = offs
	for i := range r.all {
		if i > 0 && r.rnd.IntN(4*i) > 0 {
			continue
		}
		old := &r.all[i]
		if old.ask(r.t, what, r.v).Whole {
			r.since[i] = r.step
		}
		for id, e := range fresh.have {
			if !reflect.DeepEqual(old.have[id], e) {
				r.t.Fatalf("%s: reader %d has %s, want %s", what, i, quoted(old.have[id]), quoted(e))
			}
		}
		first := int64(idEnd)
		for id := range old.have {
			if _, ok := fresh.have[id]; !ok && r.retired[id.Off] == 0 {
				r.t.Fatalf("%s: reader %d still has %s", what, i, quoted(old.have[id]))
			}
			first = min(first, id.Off)
		}
		for id, left := range r.retired {
			if _, ok := old.have[transcript.EventID{Off: id}]; left > r.since[i] && id > first && !ok {
				r.t.Fatalf("%s: reader %d has a hole at %d", what, i, id)
			}
		}
	}
}

// ids are the entries' IDs and uids, by what they say.
func ids(v *View) map[string]string {
	u, _ := v.Since(0)
	out := map[string]string{}
	for i, s := range shown(v) {
		_, s, _ = strings.Cut(s, " ")
		out[s] = fmt.Sprint(u.Gen, " ", u.Entries[i].ID, " ", u.Entries[i].Events[0].UID)
	}
	return out
}

func toolCall(id int, call string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"id":"m-tools","content":[{"type":"tool_use","id":%q,"name":%q,"input":{}}]}}`+"\n", uuid(id), call, call)
}

func toolResult(id int, call string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}}`+"\n", uuid(id), call, call+" done")
}

// Each case: what a View knew, what comes then, whether a reader has to start
// over, and which messages keep their ID.
func TestEntriesKeepIDs(t *testing.T) {
	prompt := userRow(uuid(1), "", piece{text: "hi"})
	other := userRow(uuid(2), "", piece{text: "ho"})
	block := whole(3, "m", `,"apiBlockIndex":0`, "abc")
	calls, a, b := toolCall(4, "one")+toolCall(5, "two"), toolResult(6, "one"), toolResult(7, "two")
	old := dense("b", valueBound-100) // The window has no room for a second.
	lines := func(s string) []string { return strings.SplitAfter(strings.TrimSuffix(s, "\n"), "\n") }
	for _, test := range []struct {
		name         string
		file         string
		live         []string
		then         []string
		after        string // the file, if it changes
		whole, regen bool
		kept         []string
	}{
		{"a prompt gets its row", "", []string{prompt}, nil, prompt, false, false, []string{"user:hi"}},
		{"a text gets its row", prompt, []string{begins("m"), starts("m", 0, ""), grows("m", 0, "abc"), whole(3, "m", "", "abc")}, nil, prompt + block, false, false, []string{"user:hi", "text:abc"}},
		{"a text is finished", prompt, []string{begins("m"), starts("m", 0, ""), grows("m", 0, "abc")}, []string{whole(3, "m", "", "abc")}, "", false, false, []string{"user:hi", "text:abc"}},
		{"a text gets its row before it's finished", "", []string{begins("m"), starts("m", 0, ""), grows("m", 0, "abc")}, nil, block, false, false, []string{"text:abc"}},
		{"two tools, the second done first", "", append(lines(calls), b, a), nil, calls + b + a, false, false, []string{"call:one", "call:two", "result:one done", "result:two done"}},
		{"the file has them the other way round", "", append(lines(calls), b, a), nil, calls + a + b, true, false, []string{"call:one", "call:two", "result:one done"}},
		{"the first one's row comes before the second is done", calls, []string{b}, []string{a}, calls + b + a, false, false, []string{"call:one", "call:two", "result:two done"}},
		{"a prompt filed above a waiting one", "", []string{other, prompt}, nil, prompt, false, false, []string{"user:ho", "user:hi"}},
		{"joined partway", "", []string{grows("m", 0, "bc")}, nil, block, true, false, nil},
		{"given up", prompt, []string{begins("m"), starts("m", 0, "ab")}, []string{`{"type":"result"}` + "\n"}, "", true, false, []string{"user:hi"}},
		{"two prompts in one row", "", []string{prompt, other}, nil, userRow(uuid(2), `,"mergedSendUuids":`+quoted([]string{uuid(1)}), piece{text: "hi"}, piece{text: "ho"}), true, false, nil},
		{"a prompt joined to one that wasn't live", "", []string{prompt}, nil, userRow(uuid(2), `,"mergedSendUuids":`+quoted([]string{uuid(1)}), piece{text: "hi"}, piece{text: "ho"}), true, false, nil},
		{"a row with less than was live", "", []string{strings.Replace(whole(3, "m", "", "abc"), `}]`, `},{"type":"text","text":"d"}]`, 1)}, nil, whole(3, "m", "", "abc"), true, false, nil},
		{"the file grows", prompt, nil, nil, prompt + other, false, false, []string{"user:hi"}},
		{"first read with messages live", "unread", []string{prompt}, nil, other + prompt, true, false, []string{"user:hi"}},
		{"first read, with the live one's row", "unread", []string{prompt}, nil, prompt + other, false, false, []string{"user:hi"}},
		{"first read of a long file", "unread", nil, nil, old + dense("c", valueBound-100), true, false, nil},
		{"a long file where there was none", "", nil, nil, old + dense("c", valueBound-100), true, false, nil},
		{"a short file where there was none", "", nil, nil, prompt + other, false, false, nil},
		{"the file grows by more than a window", prompt, nil, nil, prompt + dense("b", valueBound-100) + dense("c", valueBound-100), true, false, nil},
		{"another row in the same place", prompt + other, nil, nil, strings.Replace(prompt, "hi", "oh", 1) + other, true, true, nil},
		{"the file is cut", prompt + other, nil, nil, prompt, true, true, nil},
		{"another file, seen from an earlier row", old + dense("c", valueBound-100), nil, nil, text(len(old)-len(text(1))+1) + prompt, true, true, nil},
		{"the file is emptied", prompt, []string{other}, nil, "nothing", true, true, nil},
	} {
		f := newFeed()
		f.readers = follow(t, f.View)
		if test.file != "unread" {
			f.refresh(t, test.file)
		}
		f.send(test.live...)
		before, r := ids(f.View), reader{}
		gen := r.ask(t, test.name, f.View).Gen
		f.send(test.then...)
		if test.after != "" {
			f.refresh(t, strings.TrimPrefix(test.after, "nothing"))
		}
		u, after := r.ask(t, test.name, f.View), ids(f.View)
		if u.Whole != test.whole || (u.Gen != gen) != test.regen {
			t.Errorf("%s: whole %t, a new gen %t", test.name, u.Whole, u.Gen != gen)
		}
		for s, was := range before {
			is := after[s]
			if slices.Contains(test.kept, s) != (is == was) || is != "" && is[strings.LastIndexByte(is, ' '):] != was[strings.LastIndexByte(was, ' '):] {
				t.Errorf("%s: %s was %q and is %q", test.name, s, was, is)
			}
		}
	}
}

// What the hub tells the app about a message names the event that shows it, live
// and from the file.
func TestPromptUID(t *testing.T) {
	f := newFeed()
	prompt := userRow(uuid(1), "", piece{text: "hi"})
	f.send(prompt)
	for _, from := range []string{"live", "the file"} {
		if u, _ := f.Since(0); len(u.Entries) != 1 || u.Entries[0].Events[0].UID != UID(uuid(1))+":0" {
			t.Errorf("%s: %+v", from, u.Entries)
		}
		f.refresh(t, prompt)
	}
}

// When no room is left between two entries, all are numbered anew.
func TestEntriesNumberAnew(t *testing.T) {
	for _, tail := range []bool{false, true} {
		f, a, b, c := newFeed(), userRow(uuid(1), "", piece{text: "a"}), userRow(uuid(2), "", piece{text: "b"}), userRow(uuid(3), "", piece{text: "c"})
		f.send(a, c)
		old, _ := f.Since(0)
		if tail {
			f.entries[1].id, f.entries[1].used = idEnd-idGap+1, idEnd-idGap+1
		} else {
			f.entries[0].used = f.entries[1].id - 1
		}
		f.refresh(t, a+b+c)
		if tail {
			f.send(userRow(uuid(4), "", piece{text: "d"}))
		}
		u, _ := f.Since(0)
		if u.Gen == old.Gen || !u.Whole {
			t.Errorf("at the end %t: the gen stayed", tail)
		}
		if !slices.IsSortedFunc(u.Entries, func(a, b conv.Entry) int { return cmp.Compare(a.ID, b.ID) }) || u.Entries[0].ID != idBase+idGap {
			t.Errorf("at the end %t: %+v", tail, u.Entries)
		}
		if _, _, ok := f.Before(old.Gen, u.Entries[1].ID); ok {
			t.Error("entries before an ID of an old gen")
		}
		if _, ok := f.Entry(old.Gen, u.Entries[1].ID); ok {
			t.Error("an entry of an old gen")
		}
		for i, e := range u.Entries {
			got, start, ok := f.Before(u.Gen, e.ID)
			one, held := f.Entry(u.Gen, e.ID)
			if len(got) != i || !start || !ok || !held || !reflect.DeepEqual(one, e) {
				t.Errorf("%d: %d before, from the start %t, ok %t, held %t", i, len(got), start, ok, held)
			}
		}
		if _, ok := f.Entry(u.Gen, u.Entries[0].ID+1); ok {
			t.Error("an entry that isn't there")
		}
	}
}
