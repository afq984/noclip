package codex

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// page is a View with its thread's file, and a reader that takes each change.
type page struct {
	t       *testing.T
	v       *View
	home    string
	path    string
	entries []conv.Entry // the reader's
	count   int64
	whole   bool // the last update replaced something
	asked   []Asked
	begun   map[string]Begun
	same    int64
}

func newPage(t *testing.T) *page {
	home := t.TempDir()
	return &page{t: t, v: NewView(at(home), thread), home: home, path: rollout(t, home, thread, "")}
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
	waiting, unfinished, err := p.v.Refresh(p.t.Context(), Said{Asked: p.asked, Begun: p.begun})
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
// and … after what is still written. @ is before a message with the mark ToUser.
func says(entries []conv.Entry) string {
	var out []string
	for _, e := range entries {
		s := ""
		for _, ev := range e.Events {
			switch {
			case ev.User != nil:
				s += "> " + ev.User.Text
			case ev.Text != nil:
				if ev.Text.ToUser {
					s += "@"
				}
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

// sent is a message to the user as 0.180.0 files it, for which Codex called a tool.
func sent(id, tool, text string) string {
	const in = `"internal_chat_message_metadata_passthrough":{"turn_id":"a"}`
	return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","name":%q,"call_id":%q,"id":"fc","arguments":"{}",%s}}
{"type":"event_msg","payload":{"type":"item_completed","turn_id":"a","item":{"type":"AgentMessage","id":%q,"content":[{"type":"Text","text":%q}],"phase":"final_answer","delivery":"async"}}}
{"type":"response_item","payload":{"type":"function_call_output","id":"fco","call_id":%q,"output":"{\"accepted\":true}",%s}}
`, tool, id, in, id, text, id, in)
}

// Such a message is there at once, stands there once, and has its mark both before and after it's filed.
func TestViewToUser(t *testing.T) {
	p := newPage(t)
	live := func(what string) {
		p.live("item/"+what, `{"item":{"type":"agentMessage","id":"c1","text":"Halfway.","phase":"final_answer","delivery":"async"}}`)
	}
	p.item("started", "m1", "")
	p.delta("m1", "Fir")
	live("started")
	live("completed")
	p.is("Fir… | @Halfway.")
	p.delta("m1", "st.")
	p.item("completed", "m1", "First.")
	p.is("First. | @Halfway.")
	was := p.entries[1]
	p.file(filedMessage("m1", "First."), sent("c1", "send_message_to_user_async", "Halfway."))
	if waiting, _ := p.read(); waiting {
		t.Error("still waits")
	}
	p.is("First. | @Halfway.")
	if e := p.entries[1]; e.ID != was.ID || e.Events[0].UID != was.Events[0].UID {
		t.Error("the message moved")
	}
	const question = "Which branch?\n- main\n- the *new* one"
	p.file(sent("c2", "request_user_input_async", question))
	p.read()
	p.is("First. | @Halfway. | @" + question)
	call, _, _ := strings.Cut(sent("c3", "request_user_input_async", ""), "\n")
	p.file(call + "\n") // and Codex says nothing of a message
	p.read()
	p.is("First. | @Halfway. | @" + question + " | $c3")
	// Nor does an item count that isn't shown.
	p.file(sent("c4", "send_message_to_user_async", ""), strings.Replace(sent("c5", "send_message_to_user_async", "Done."), `"async"`, `"other"`, 1))
	p.read()
	p.is("First. | @Halfway. | @" + question + ` | $c3 | $c4 | ={"accepted":true} | $c5 | ={"accepted":true}`)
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

const abortedRow = `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"a","reason":"interrupted"}}
`
const failedRow = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"a","error":{"message":"No."}}}
`

// says is the user's message n as Codex takes it, with its rows.
func (p *page) says(n int) string {
	p.t.Helper()
	p.live("item/started", fmt.Sprintf(`{"item":{"type":"userMessage","id":"u%d","clientId":"%s"}}`, n, id(n)))
	return filedPrompt(n)
}

func filedPrompt(n int) string { return promptRow + fmt.Sprintf(completedRow, id(n)) }

// What Codex leaves half-written stays, marked as cut off, and stands before what came next,
// however the turn ended and whenever its rows are read.
func TestViewCut(t *testing.T) {
	const half = "Hel!cut-off"
	over := func(p *page) { p.live("turn/completed", `{}`) }
	exits := func(p *page) { p.v.Ended(1); p.next() }
	for name, c := range map[string]struct {
		end        func(p *page)
		row, shows string
	}{
		"Interrupt":     {over, abortedRow, " | !interrupted"},
		"error":         {over, failedRow, " | !failed"},
		"no word of it": {exits, "", ""},
	} {
		for _, early := range []bool{false, true} { // the file is read before app-server says so
			p := newPage(t)
			p.file(filedMessage("m0", "Before."))
			p.read()
			prompt := filedPrompt(1)
			if early {
				p.file(prompt)
				p.read()
				prompt = ""
			}
			p.says(1)
			p.item("started", "m1", "")
			p.delta("m1", "Hel")
			at := p.v.items[len(p.v.items)-1].ID // not shown yet, unless the prompt has been read
			// What came before it is filed late.
			p.file(prompt, callRow, c.row)
			if early {
				p.read()
			}
			c.end(p)
			if e := p.entries[len(p.entries)-1]; !early && (e.ID != at || p.whole) || e.Writing {
				t.Error(name, early, "it isn't the same one", e, at)
			}
			want := "Before. | > Again | $print | " + half + c.shows
			for range 3 {
				if waits, _ := p.read(); waits {
					t.Error(name, early, "waits for a row")
				}
				p.is(want)
			}
			p.file(p.says(2))
			if early {
				p.read()
			}
			p.item("started", "m2", "")
			p.delta("m2", "Yes")
			for range 2 {
				p.read()
				p.is(want + " | > Again | Yes…")
			}
			c.end(p)
			p.file(p.says(3))
			p.read()
			p.is(want + " | > Again | Yes!cut-off | > Again")
			// Whoever comes now sees it too.
			kept, _ := p.v.Since(0)
			for _, e := range kept.Entries {
				if got, ok := p.v.Entry(kept.Gen, e.ID); !ok || wire(t, got) != wire(t, e) {
					t.Error(name, early, "one alone is", got, ok)
				}
				before, _, _ := p.v.Before(kept.Gen, e.ID)
				if older, top, err := p.v.Older(t.Context(), kept.Gen, e.ID); err != nil || !top || !strings.HasPrefix(
					strings.ReplaceAll(says(before), " | "+half, ""), says(older)) {
					t.Errorf("%s: before %s there's %s (%v)", name, says([]conv.Entry{e}), says(older), err)
				}
			}
		}
	}
}

// The View finds the place whatever it has read of the file by then: more than the prompt, as
// when the hub was away while the turn began, or nothing yet.
func TestViewCutPlace(t *testing.T) {
	const old = "> Again | One. | > Again | Two. | " // prompts that the file doesn't name
	unnamed := promptRow + filedMessage("a1", "One.") + promptRow + filedMessage("a2", "Two.")
	writes := func(p *page) { p.item("started", "m1", ""); p.delta("m1", "Hel") }
	over := func(p *page) { p.live("turn/completed", `{}`) }
	for name, c := range map[string]struct {
		do   func(p *page)
		want string
	}{
		"calls read before": {func(p *page) {
			p.file(filedPrompt(1), callRow)
			p.read()
			p.says(1)
			writes(p)
			p.file(p.says(2))
		}, "> Again | $print | Hel!cut-off | > Again"},
		"the end read before": {func(p *page) {
			p.file(filedPrompt(1), callRow, abortedRow)
			p.read()
			p.says(1)
			writes(p)
			over(p)
		}, "> Again | $print | Hel!cut-off | !interrupted"},
		"a turn put into it read before": {func(p *page) {
			p.file(filedPrompt(1), callRow, filedPrompt(2))
			p.read()
			p.says(1)
			writes(p)
			p.says(2)
		}, "> Again | $print | Hel!cut-off | > Again"},
		"nothing read before": {func(p *page) {
			p.file(unnamed)
			p.file(p.says(1))
			writes(p)
			over(p)
			p.read()
			p.is(old + "> Again | Hel!cut-off")
			p.file(abortedRow)
		}, old + "> Again | Hel!cut-off | !interrupted"},
		"its prompt filed after the first read": {func(p *page) {
			p.file(unnamed)
			prompt := p.says(1)
			writes(p)
			p.read()
			p.is(strings.TrimSuffix(old, " | ")) // the answer waits for it
			p.file(prompt, callRow, abortedRow)
			p.read()
			over(p)
		}, old + "> Again | $print | Hel!cut-off | !interrupted"},
		"its prompt never named": {func(p *page) {
			p.file(unnamed)
			p.says(1)
			writes(p)
			over(p)
			p.read()
			p.is(old + "Hel!cut-off")
			p.file(filedPrompt(2))
		}, old + "Hel!cut-off | > Again"},
		"a prompt without a name read before": {func(p *page) {
			p.file(filedMessage("m0", "Before."), promptRow)
			p.read()
			p.read() // the first holds it back, as its name may still come
			p.says(1)
			writes(p)
			p.file(p.says(2))
		}, "Before. | > Again | Hel!cut-off | > Again"},
		"the end of the turn before filed late": {func(p *page) {
			p.file(p.says(1))
			p.read()
			over(p)
			prompt := p.says(2)
			writes(p)
			steered := p.says(3)
			p.file(abortedRow)
			p.read()
			p.is("> Again | !interrupted")
			p.file(prompt, steered)
		}, "> Again | !interrupted | > Again | Hel!cut-off | > Again"},
		"no prompt": {func(p *page) {
			p.file(p.says(1), abortedRow)
			p.read()
			over(p)
			writes(p)
			over(p)
			p.file(filedPrompt(2))
		}, "> Again | !interrupted | Hel!cut-off | > Again"},
		"another file": {func(p *page) {
			p.file(unnamed, p.says(1))
			p.read()
			rollout(t, p.home, thread, callRow)
			p.read()
			writes(p)
			over(p)
			p.file(filedPrompt(2))
		}, "$print | Hel!cut-off | > Again"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPage(t)
			c.do(p)
			p.read()
			p.is(c.want)
			p.file(filedMessage("m9", "Later."), filedPrompt(3))
			for range 2 {
				p.read()
				p.is(c.want + " | Later. | > Again")
			}
		})
	}
}

// What isn't text to read goes, as before: a thought, nothing yet, one whose beginning was
// missed and one that Codex began anew.
func TestViewCutGoes(t *testing.T) {
	p := newPage(t)
	p.file(filedMessage("m0", "Before."))
	p.read()
	for _, end := range []func(){func() { p.live("turn/completed", `{}`) }, func() { p.v.Ended(1); p.next() }} {
		p.delta("m1", "lo")
		p.is("Before. | !joined-late…")
		at := p.entries[1].ID
		if end(); !p.whole || p.same != at {
			t.Error("the rest isn't kept", p.whole, p.same, at)
		}
		p.is("Before.")
		p.item("started", "m2", "")
		p.delta("m2", "\n")
		if p.entries[1].ID <= at {
			t.Error("an ID stands for a second thing")
		}
		end()
		p.is("Before.")
		p.item("started", "m3", "")
		p.delta("m3", "The answ")
		p.item("started", "m4", "")
		p.is("Before.")
		p.delta("m4", "The an")
		p.is("Before. | The an…")
		p.item("completed", "m4", "The answer.")
		end()
		p.is("Before. | The answer.")
		p.read()
		p.is("Before.")
	}
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"r","delta":"One","summaryIndex":0}`)
	p.live("item/started", `{"item":{"type":"reasoning","id":"s"}}`)
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"s","delta":"Two","summaryIndex":0}`)
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"s","delta":"three","summaryIndex":1}`)
	p.is("Before. | (Two\nthree)…")
	p.live("turn/completed", `{}`)
	p.is("Before.")
}

// A message that goes into a turn has Codex begin its answer anew. What it had begun isn't in
// the file, and mustn't stand as an answer. What it had finished stays.
func TestViewSteered(t *testing.T) {
	p := newPage(t)
	p.file(p.says(1))
	p.read()
	p.item("started", "m1", "")
	p.item("completed", "m1", "I look.")
	p.live("item/started", `{"item":{"type":"reasoning","id":"r"}}`)
	p.live("item/reasoning/summaryTextDelta", `{"itemId":"r","delta":"Hm","summaryIndex":0}`)
	p.item("started", "m2", "")
	p.delta("m2", "The answer is n")
	p.is("> Again | I look. | The answer is n…")
	steered := p.says(2)
	p.is("> Again | I look. | The answer is n!cut-off")
	p.file(filedMessage("m1", "I look."), steered)
	p.item("started", "m3", "")
	p.delta("m3", "Ye")
	p.read()
	p.is("> Again | I look. | The answer is n!cut-off | > Again | Ye…")
	p.item("completed", "m3", "Yes.")
	p.live("item/completed", `{"item":{"type":"userMessage","id":"u2"}}`)
	p.is("> Again | I look. | The answer is n!cut-off | > Again | Yes.")
}

// An answer doesn't show before the message that it answers, or the app, which still has the
// message on its way, would have the answer above it.
func TestViewAnswerWaits(t *testing.T) {
	p := newPage(t)
	p.file(filedMessage("m0", "Before."))
	p.read()
	rows := p.says(1)
	p.item("started", "m1", "")
	p.delta("m1", "He")
	p.is("Before.")
	if waiting, _ := p.read(); !waiting {
		t.Error("the message's row isn't waited for")
	}
	p.item("completed", "m1", "Hello.")
	p.is("Before.")
	older, _, ok := p.v.Before(p.v.gen, 1<<62)
	if !ok || says(older) != "Before." {
		t.Error("before the end there is", says(older))
	}
	p.file(rows)
	p.read()
	p.is("Before. | > Again | Hello.")

	// Its row is filed, and not yet read.
	rows = p.says(2)
	p.item("started", "m2", "")
	p.delta("m2", "Ye")
	p.is("Before. | > Again | Hello.")
	p.file(filedMessage("m1", "Hello."), rows)
	p.read()
	p.is("Before. | > Again | Hello. | > Again | Ye…")

	// The turn is over, and the row never came: the answer shows all the same.
	p = newPage(t)
	p.says(1)
	p.item("started", "m1", "")
	p.item("completed", "m1", "Hello.")
	p.is("")
	p.live("turn/completed", `{"turn":{"status":"completed"}}`)
	p.is("Hello.")
}

// But not for long: with no row in sight the answer shows all the same, 2 s after there was one to
// show, and what follows it isn't held again.
func TestViewAnswerShowsAllTheSame(t *testing.T) {
	p := newPage(t)
	now := time.Now()
	p.v.Now = func() time.Time { return now }
	p.says(1)
	p.live("item/started", `{"item":{"type":"reasoning","id":"r"}}`)
	if at := p.v.Due(); !at.IsZero() {
		t.Error("there is nothing to show yet, and it's due at", at)
	}
	now = now.Add(time.Minute) // the wait counts from the answer
	p.item("started", "m1", "")
	p.delta("m1", "He")
	if at := p.v.Due(); at != now.Add(holdFor) {
		t.Error("due", at.Sub(now))
	}
	now = now.Add(holdFor - time.Millisecond)
	p.delta("m1", "llo")
	if p.v.Release(now) {
		t.Error("released early")
	}
	p.next()
	p.is("")
	now = now.Add(time.Millisecond)
	if !p.v.Release(now) || !p.v.Due().IsZero() {
		t.Error("not released")
	}
	p.next()
	p.is("Hello…")
	p.item("completed", "m1", "Hello.")
	p.item("started", "m2", "")
	p.delta("m2", "And.")
	p.is("Hello. | And.…")
}

// filed are the entries that aren't cut off.
func filed(entries []conv.Entry) []conv.Entry {
	return slices.DeleteFunc(slices.Clone(entries), func(e conv.Entry) bool { return strings.HasSuffix(says([]conv.Entry{e}), "!cut-off") })
}

// Whatever comes when, a reader has what the View has, in the file's order, and at the end
// what another View reads. Every entry can be read again by its ID, and all before it.
func TestViewReaders(t *testing.T) {
	whole := 0
	for seed := range uint64(12) {
		r := rand.New(rand.NewPCG(seed, 1))
		p := newPage(t)
		p.v.keep = 1 << (12 + seed)
		waits, open, n := []string(nil), "", 0
		begun, cuts := false, 0 // whether the open one has text, and how many were cut off
		cut := func() {
			if begun {
				cuts++
			}
			open, begun = "", false
		}
		row := func(s string) { // Codex files in order, sometimes a little later
			waits = append(waits, s)
			if r.IntN(3) > 0 {
				p.file(waits...)
				waits = nil
			}
		}
		for range 150 {
			switch k := r.IntN(9); {
			case k < 2 && open == "":
				n++
				open = fmt.Sprint("m", n)
				p.item("started", open, "")
			case k < 4 && open != "":
				p.delta(open, "x")
				begun = true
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
				open, begun = "", false
			case k == 5 && open == "":
				n++
				turn := strings.NewReplacer(`"print"`, fmt.Sprintf(`"c%d"`, n))
				row(turn.Replace(callRow))
				if r.IntN(2) == 0 {
					p.read()
				}
				row(turn.Replace(fmt.Sprintf(commandRow, "hello") + outputRow))
			case k == 6:
				n++
				rows := p.says(n)
				cut()
				row(rows)
			case k == 7 && r.IntN(3) == 0:
				p.file(waits...)
				if waits = nil; r.IntN(2) == 0 { // read before app-server has said so
					p.file(abortedRow)
					p.read()
				} else {
					waits = []string{abortedRow}
				}
				p.live("turn/completed", `{}`)
				cut()
			default:
				p.read()
			}
		}
		p.file(waits...)
		p.live("turn/completed", `{}`)
		cut()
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
		has, now := filed(p.entries), filed(all)
		if had := len(now) - len(has); had < 0 || says(now[had:]) != says(has) {
			t.Fatalf("%d: a reader has\n%s\nof\n%s", seed, says(has), says(now))
		}
		// What was cut off is there as long as nothing is let go, and stands before the next
		// prompt or the end of its turn.
		if n := len(p.entries) - len(has); kept.FromStart && (n != cuts || len(all)-len(now) != cuts) {
			t.Errorf("%d: %d cut off, a reader has %d and the View %d", seed, cuts, n, len(all)-len(now))
		}
		for i, e := range all[:len(all)-1] {
			if next := says(all[i+1 : i+2]); len(filed([]conv.Entry{e})) == 0 && !strings.HasPrefix(next, "> ") && next != "!interrupted" && !strings.HasSuffix(next, "!cut-off") {
				t.Errorf("%d: %s stands before %s", seed, says([]conv.Entry{e}), next)
			}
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
		if kept.FromStart {
			whole++
		}
		var want []conv.Entry
		h, u, err := readHistory(t.Context(), p.home, thread)
		for want = u.Entries; err == nil && !u.FromStart; {
			u.Entries, u.FromStart, err = h.Before(t.Context(), want[0].ID)
			want = append(u.Entries, want...)
		}
		if err != nil || says(now) != says(want) {
			t.Fatalf("%d: %v shows\n%s\nof\n%s", seed, err, says(now), says(want))
		}
	}
	if whole < 4 {
		t.Error("only", whole, "Views kept all")
	}
}

// A thread's file can be another one, as after a rewind: then all of it is new.
func TestViewReplaced(t *testing.T) {
	p := newPage(t)
	p.file(filedMessage("m0", "Before."))
	p.read()
	gen, at := p.v.gen, p.entries[0].ID
	rollout(t, p.home, thread, filedMessage("m1", "Instead of that."))
	p.read()
	if p.is("Instead of that."); !p.whole || p.same != 0 || p.v.gen == gen {
		t.Error("the reader keeps what was replaced")
	}
	if _, _, err := p.v.Older(t.Context(), gen, at); err != ErrGone {
		t.Error(err)
	}
}
