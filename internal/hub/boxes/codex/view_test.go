package codex

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// page is a View with its thread's file, and a reader that takes each change.
type page struct {
	t       *testing.T
	v       *View
	path    string
	entries []conv.Entry // the reader's
	count   int64
	whole   bool // the last update replaced something
	asked   []Asked
	same    int64
}

func newPage(t *testing.T) *page {
	home := t.TempDir()
	return &page{t: t, v: NewView(home, thread), path: rollout(t, home, thread, "")}
}

func (p *page) file(rows ...string) {
	p.t.Helper()
	f, err := os.OpenFile(p.path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		p.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(rows, "")); err != nil {
		p.t.Fatal(err)
	}
}

func (p *page) read() (waiting, unfinished bool) {
	p.t.Helper()
	waiting, unfinished, err := p.v.Refresh(p.t.Context(), p.asked)
	if err != nil {
		p.t.Fatal(err)
	}
	p.next()
	return waiting, unfinished
}

func (p *page) live(method, params string) {
	p.t.Helper()
	p.v.Live(1, adapter.Live{Type: method, Frame: []byte(`{"method":"` + method + `","params":` + params + `}`)})
	p.next()
}

func (p *page) delta(id, text string) {
	p.t.Helper()
	p.live("item/agentMessage/delta", fmt.Sprintf(`{"itemId":%q,"delta":%q}`, id, text))
}

func (p *page) item(what, id, text string) {
	p.t.Helper()
	p.live("item/"+what, fmt.Sprintf(`{"item":{"type":"agentMessage","id":%q,"text":%q}}`, id, text))
}

// next is what the app does with an update.
func (p *page) next() {
	p.t.Helper()
	u, count := p.v.Since(p.count)
	if p.whole, p.same = u.Whole, u.Same; u.Whole {
		p.entries = nil
	}
	for _, e := range u.Entries {
		i := slices.IndexFunc(p.entries, func(had conv.Entry) bool { return had.ID >= e.ID })
		if i < 0 {
			p.entries = append(p.entries, e)
		} else if p.entries[i].ID == e.ID {
			p.entries[i] = e
		} else {
			p.entries = slices.Insert(p.entries, i, e)
		}
	}
	p.count = count
	all, _ := p.v.Since(0)
	held := p.entries
	for len(held) > 0 && len(all.Entries) > 0 && held[0].ID < all.Entries[0].ID {
		held = held[1:] // the View let go of it
	}
	if got, want := wire(p.t, held), wire(p.t, all.Entries); got != want {
		p.t.Fatalf("a reader has\n%s\nof\n%s", got, want)
	}
	if slices.ContainsFunc(all.Entries, func(e conv.Entry) bool { return len(e.Events) == 0 }) {
		p.t.Fatal("an entry has nothing")
	}
	if !slices.IsSortedFunc(all.Entries, func(a, b conv.Entry) int { return int(a.ID - b.ID) }) {
		p.t.Fatal("the entries aren't in order")
	}
}

func wire(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// says is the page in short: a prompt's or message's text, a call, a call with its result,
// and … after what is still written.
func says(entries []conv.Entry) string {
	var out []string
	for _, e := range entries {
		s := ""
		for _, ev := range e.Events {
			switch {
			case ev.User != nil:
				s += "> " + ev.User.Text
			case ev.Text != nil:
				s += ev.Text.Text
			case ev.Thinking != nil:
				s += "(" + ev.Thinking.Text + ")"
			case ev.Call != nil:
				s += "$" + ev.Call.CallID
			case ev.Result != nil:
				s += "=" + ev.Result.Text
			case ev.Notice != nil:
				s += "!" + ev.Notice.Code
			}
		}
		if e.Writing {
			s += "…"
		}
		out = append(out, s)
	}
	return strings.Join(out, " | ")
}

func (p *page) is(want string) {
	p.t.Helper()
	if got := says(p.entries); got != want {
		p.t.Errorf("shows %q, want %q", got, want)
	}
}

func filedMessage(id, text string) string {
	return fmt.Sprintf(`{"type":"response_item","payload":{"type":"message","id":%q,"role":"assistant","content":[{"type":"output_text","text":%q}]}}`+"\n", id, text)
}

// A turn as it's measured: what Codex writes is there at once, and keeps its place as it's
// filed. The reader is never given all of it again.
func TestView(t *testing.T) {
	p := newPage(t)
	p.is("")
	p.file(promptRow)
	if _, more := p.read(); !more {
		t.Error("a prompt is complete before the row that names it")
	}
	p.is("")
	p.file(fmt.Sprintf(completedRow, id(1)))
	p.read()
	p.is("> Again")
	if uid := p.entries[0].Events[0].UID; uid != adapter.UID(id(1))+":0" {
		t.Error("the prompt's name", uid)
	}
	still := func(what string) {
		t.Helper()
		if p.whole {
			t.Error("all of it again:", what)
		}
	}
	p.item("started", "m1", "")
	p.is("> Again")
	p.delta("m1", "He")
	p.delta("m1", "llo")
	p.is("> Again | Hello…")
	at, uid := p.entries[1].ID, p.entries[1].Events[0].UID
	p.item("completed", "m1", "Hello.")
	p.is("> Again | Hello.")
	if waiting, _ := p.read(); !waiting {
		t.Error("the message's row isn't waited for")
	}
	p.is("> Again | Hello.")
	p.file(filedMessage("m1", "Hello."), callRow)
	if waiting, _ := p.read(); waiting {
		t.Error("still waits")
	}
	still("filed")
	p.is("> Again | Hello. | $print")
	if e := p.entries[1]; e.ID != at || e.Events[0].UID != uid {
		t.Error("the message moved")
	}
	at = p.entries[2].ID
	p.item("started", "m2", "") // and the command's rows aren't read yet
	p.delta("m2", "Do")
	p.file(fmt.Sprintf(commandRow, "hello"), outputRow, filedMessage("n", "Quick."))
	p.read()
	still("what is filed before a live message")
	p.is("> Again | Hello. | $print=hello | Quick. | Do…")
	if p.entries[2].ID != at {
		t.Error("the command moved")
	}
	p.delta("m2", "ne.")
	p.file(filedMessage("m2", "Done."))
	p.read()
	p.is("> Again | Hello. | $print=hello | Quick. | Done.")
	p.item("completed", "m2", "Done.") // its row was there first
	p.is("> Again | Hello. | $print=hello | Quick. | Done.")
	p.live("turn/completed", `{"turn":{"status":"completed"}}`)
	p.read()
	still("the turn's end")
	p.is("> Again | Hello. | $print=hello | Quick. | Done.")
}

// A read goes back to the last row it had, but not for ever: then the end of the file is
// all there is, and the rest is read as someone asks for it.
func TestViewBehind(t *testing.T) {
	p := newPage(t)
	many := func(n int, name string) {
		for i := range n {
			p.file(filedMessage(fmt.Sprint(name, i), name))
		}
	}
	p.file(filedMessage("m", "First."))
	p.read()
	many(200, "a")
	if p.read(); p.whole || len(p.entries) != 201 {
		t.Error("200 rows later it has", len(p.entries), "of 201, whole", p.whole)
	}
	at := p.entries[200].ID
	many(64*(joinPages+2), "b")
	if p.read(); !p.whole || p.entries[0].ID <= at || says(p.entries[:1]) != "b" {
		t.Error("there is a hole that nobody is told of")
	}
	older, top, err := p.v.Older(t.Context(), p.v.gen, p.entries[0].ID)
	if err != nil || top || says(older[:1]) != "b" {
		t.Error(says(older), top, err)
	}

	// A call that is far above when its command ends isn't shown beside it.
	p = newPage(t)
	p.file(callRow)
	p.read()
	long := strings.Repeat("x", 60<<10)
	p.file(filedMessage("m1", long), filedMessage("m2", long), filedMessage("m3", long), fmt.Sprintf(commandRow, "hello"))
	if p.read(); strings.Count(says(p.entries), "$print") != 1 || !strings.HasSuffix(says(p.entries), "$print=hello") {
		t.Errorf("shows %.200q", strings.ReplaceAll(says(p.entries), long, "long"))
	}
}

// A command's row has its call's ID, also once the View has let go of it.
func TestViewLetsGo(t *testing.T) {
	p := newPage(t)
	p.file(filedMessage("m0", "Before."), callRow)
	p.read()
	p.file(fmt.Sprintf(commandRow, "hello"))
	p.read()
	p.file(filedMessage("m1", "After."))
	p.v.keep = 1
	p.read()
	kept, _ := p.v.Since(0)
	if p.is("Before. | $print=hello | After."); says(kept.Entries) != "After." {
		t.Fatal("keeps", says(kept.Entries))
	}
	at := p.entries[len(p.entries)-2].ID
	e, err := p.v.OlderEntry(t.Context(), kept.Gen, at)
	if err != nil || says([]conv.Entry{e}) != "$print=hello" || e.ID != at {
		t.Error(e, err)
	}
	older, top, err := p.v.Older(t.Context(), kept.Gen, at)
	if err != nil || !top || says(older) != "Before." {
		t.Error(says(older), top, err)
	}
}

// What Codex doesn't finish isn't in its file, so it goes at the end of the turn or of the
// process. A message finished in the turn stays until its row is read, and not after that.
func TestViewCut(t *testing.T) {
	p := newPage(t)
	p.file(filedMessage("m0", "Before."))
	p.read()
	for _, end := range []func(){func() { p.live("turn/completed", `{}`) }, func() { p.v.Ended(1); p.next() }} {
		p.item("started", "m1", "")
		p.delta("m1", "Hel")
		at := p.entries[1].ID
		if end(); !p.whole || p.same != at {
			t.Error("the rest isn't kept", p.whole, p.same, at)
		}
		p.is("Before.")
		p.delta("m2", "lo") // another, whose beginning was missed
		if p.is("Before. | !joined-late…"); p.entries[1].ID <= at {
			t.Error("an ID stands for a second thing")
		}
		p.item("completed", "m2", "Hello")
		p.is("Before. | Hello")
		end()
		p.is("Before. | Hello")
		p.read()
		p.is("Before.")
	}
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"r","delta":"One","summaryIndex":0}`)
	p.live("item/started", `{"item":{"type":"reasoning","id":"s"}}`)
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"s","delta":"Two","summaryIndex":0}`)
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"s","delta":"three","summaryIndex":1}`)
	p.is("Before. | !joined-late… | (Two\nthree)…")
}

// A message that goes into a turn has Codex begin its answer anew. What it had begun isn't in
// the file, and mustn't stand as an answer. What it had finished stays.
func TestViewSteered(t *testing.T) {
	p := newPage(t)
	p.item("started", "m1", "")
	p.item("completed", "m1", "I look.")
	p.item("started", "m2", "")
	p.delta("m2", "The answer is n")
	p.live("item/started", `{"item":{"type":"reasoning","id":"r"}}`)
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"r","delta":"Hm","summaryIndex":0}`)
	p.is("I look. | The answer is n… | (Hm)…")
	p.live("item/started", `{"item":{"type":"userMessage","id":"u"}}`)
	p.is("I look.")
	p.file(filedMessage("m1", "I look."), promptRow, fmt.Sprintf(completedRow, id(1)))
	p.item("started", "m3", "")
	p.delta("m3", "Ye")
	p.read()
	p.is("I look. | > Again | Ye…")
	p.item("completed", "m3", "Yes.")
	p.live("item/completed", `{"item":{"type":"userMessage","id":"u"}}`)
	p.is("I look. | > Again | Yes.")
}

// Whatever comes when, a reader has what the View has, in the file's order, and at the end
// what another View reads. Every entry can be read again by its ID, and all before it.
func TestViewReaders(t *testing.T) {
	for seed := range uint64(12) {
		r := rand.New(rand.NewPCG(seed, 1))
		p := newPage(t)
		p.v.keep = 1 << (12 + seed)
		waits, open, n := []string(nil), "", 0
		row := func(s string) { // Codex files in order, sometimes a little later
			waits = append(waits, s)
			if r.IntN(3) > 0 {
				p.file(waits...)
				waits = nil
			}
		}
		for range 150 {
			switch k := r.IntN(8); {
			case k < 2 && open == "":
				n++
				open = fmt.Sprint("m", n)
				p.item("started", open, "")
			case k < 4 && open != "":
				p.delta(open, "x")
			case k == 4 && open != "":
				text := strings.Repeat("y", r.IntN(9000))
				early := r.IntN(2) == 0 // the file is read before app-server has said so
				if early {
					row(filedMessage(open, text+open))
					p.read()
				}
				p.item("completed", open, text+open)
				if !early {
					row(filedMessage(open, text+open))
				}
				open = ""
			case k == 5:
				n++
				turn := strings.NewReplacer(`"print"`, fmt.Sprintf(`"c%d"`, n))
				row(turn.Replace(callRow))
				if r.IntN(2) == 0 {
					p.read()
				}
				row(turn.Replace(fmt.Sprintf(commandRow, "hello") + outputRow))
			case k == 6:
				row(promptRow + fmt.Sprintf(completedRow, id(n)))
			default:
				p.read()
			}
		}
		p.file(waits...)
		p.live("turn/completed", `{}`)
		p.read()
		kept, _ := p.v.Since(0)
		half := kept.Entries[len(kept.Entries)/2:] // of a reader who has no more
		all, top, ok := p.v.Before(kept.Gen, half[0].ID)
		if all = append(all, half...); !ok || wire(t, all) != wire(t, kept.Entries) || top != kept.FromStart {
			t.Fatal(seed, "the kept entries before one")
		}
		for !top {
			more, fromStart, err := p.v.Older(t.Context(), kept.Gen, all[0].ID)
			if err != nil || len(more) == 0 {
				t.Fatal(seed, err, "nothing before", all[0].ID)
			}
			all, top = append(more, all...), fromStart
		}
		// What the reader has from before is the same, but for the ID that a command's row
		// can have from its call.
		if had := len(all) - len(p.entries); had < 0 || says(all[had:]) != says(p.entries) {
			t.Fatalf("%d: a reader has\n%s\nof\n%s", seed, says(p.entries), says(all))
		}
		for _, e := range all {
			got, ok := p.v.Entry(p.v.gen, e.ID)
			if !ok {
				var err error
				if got, err = p.v.OlderEntry(t.Context(), p.v.gen, e.ID); err != nil {
					t.Fatal(seed, err)
				}
			}
			if wire(t, got) != wire(t, e) {
				t.Fatalf("%d: %d reads\n%s, not\n%s", seed, e.ID, wire(t, got), wire(t, e))
			}
		}
		var want []conv.Entry
		h, u, err := ReadHistory(t.Context(), p.v.home, thread)
		for want = u.Entries; err == nil && !u.FromStart; {
			u.Entries, u.FromStart, err = h.Before(t.Context(), want[0].ID)
			want = append(u.Entries, want...)
		}
		if err != nil || says(all) != says(want) {
			t.Fatalf("%d: %v shows\n%s\nof\n%s", seed, err, says(all), says(want))
		}
	}
}

// A thread's file can be another one, as after a rewind: then all of it is new.
func TestViewReplaced(t *testing.T) {
	p := newPage(t)
	p.file(filedMessage("m0", "Before."))
	p.read()
	gen, at := p.v.gen, p.entries[0].ID
	rollout(t, p.v.home, thread, filedMessage("m1", "Instead of that."))
	p.read()
	if p.is("Instead of that."); !p.whole || p.same != 0 || p.v.gen == gen {
		t.Error("the reader keeps what was replaced")
	}
	if _, _, err := p.v.Older(t.Context(), gen, at); err != ErrGone {
		t.Error(err)
	}
}
