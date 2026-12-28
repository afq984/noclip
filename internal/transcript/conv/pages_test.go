package conv

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

const testGen, testEnvelope = "4f1c09ab77de2053", 300

var live = Liveness{State: "live"}

func entry(id int64, events ...transcript.Event) Entry {
	for i := range events {
		events[i].ID = transcript.EventID{Off: id, N: i}
	}
	return Entry{ID: id, Events: events}
}
func said(text string) transcript.Event {
	return transcript.Event{Kind: "text", Text: &transcript.Text{Clip: transcript.Clip{Text: text}}}
}
func result(text string) transcript.Event {
	return transcript.Event{Kind: "result", Result: &transcript.ToolResult{CallID: "c", Status: "ok", Clip: transcript.Clip{Text: text}}}
}
func command(text string) transcript.Event {
	return transcript.Event{Kind: "call", Call: &transcript.ToolCall{CallID: "c", Name: "Bash", Command: &transcript.Clip{Text: text}}}
}

// others are the other events that carry a text which a preview cuts.
func others(text string) []transcript.Event {
	clip := transcript.Clip{Text: text}
	return []transcript.Event{
		{Kind: "user", User: &transcript.UserMsg{Clip: clip, Source: "typed"}},
		{Kind: "thinking", Thinking: &transcript.Thinking{Clip: clip}},
		{Kind: "task", Task: &transcript.TaskUpdate{Status: "completed", Clip: clip}},
		{Kind: "notice", Notice: &transcript.Notice{Code: "summary", Clip: clip}},
		{Kind: "notice", Notice: &transcript.Notice{Code: "other", Clip: clip}},
		{Kind: "call", Call: &transcript.ToolCall{CallID: "a", Name: "Task", Agent: &transcript.AgentRef{Prompt: &clip}}},
		{Kind: "call", Call: &transcript.ToolCall{CallID: "b", Name: "ExitPlanMode", Proposal: transcript.NewProposal(text)}},
		{Kind: "result", Result: &transcript.ToolResult{CallID: "b", Approved: transcript.NewProposal(text)}},
		{Kind: "result", Result: &transcript.ToolResult{CallID: "b", Said: &transcript.Clip{Text: text}}},
	}
}
func edited(line string, lines int) transcript.Event {
	hunk := transcript.Hunk{Lines: slices.Repeat([]string{line}, lines)}
	return transcript.Event{Kind: "call", Call: &transcript.ToolCall{CallID: "c", Name: "Edit",
		Diff: &transcript.Diff{Files: []transcript.FileDiff{{Path: "a.go", Op: "update", Hunks: []transcript.Hunk{hunk}}}}}}
}

// fetched puts a cut text together from its pieces.
func fetched(t *testing.T, p *Pages, e Entry, handle string) string {
	t.Helper()
	id, err := p.Handle(handle)
	if err != nil || id != e.ID {
		t.Fatalf("handle %q names %d: %v", handle, id, err)
	}
	var all strings.Builder
	for {
		reply, err := p.Text(handle, e, all.Len(), 0, testEnvelope)
		if err != nil {
			t.Fatalf("%q: %v", handle, err)
		}
		if n := replyBytes(reply) + testEnvelope; n > 20<<10 {
			t.Fatalf("%q: a reply of %d bytes", handle, n)
		}
		if reply.Diff != nil {
			data, _ := json.Marshal(reply.Diff)
			return string(data)
		}
		all.WriteString(reply.Text)
		if all.Len() >= reply.Total {
			return all.String()
		}
	}
}

func TestPagesStayInTheirFrames(t *testing.T) {
	// JSON spends six bytes on each of these.
	for _, char := range []string{"a", "<", "\u2028", "é\n"} {
		for _, size := range []int{0, 1, 100, 3000, 5000, 17 << 10, 45 << 10, 90 << 10} {
			text := strings.Repeat(char, size/len(char))
			many := slices.Repeat([]transcript.Event{result(text[:len(text)/len(char)/300*len(char)])}, 300)
			for i, e := range []Entry{
				entry(10, said(text)), entry(10, result(text)), entry(10, command(text), said(text)),
				entry(10, edited(text[:len(text)/len(char)/100*len(char)], 100)), entry(10, many...),
				entry(10, others(text)...),
			} {
				name := fmt.Sprintf("%q %d kind %d", char, size, i)
				p := &Pages{Key: "claude/a"}
				page := p.Take(Update{Gen: testGen, Whole: true, Entries: []Entry{e}}, live, "opened", testEnvelope)[0]
				if n := replyBytes(page) + testEnvelope; n > 64<<10 {
					t.Fatalf("%s: a page of %d bytes", name, n)
				}
				for _, ev := range page.Events {
					for _, more := range cuts(t, ev) {
						field := more[strings.LastIndexByte(more, '/')+1 : strings.LastIndexByte(more, '@')]
						var want string
						if field == "row" {
							data, _ := json.Marshal(e.Events)
							want = string(data)
						} else if text, diff, ok := transcript.Field(e.Events[ev.ID.N], field); !ok {
							t.Fatalf("%s: no field %q", name, field)
						} else if want = text; diff != nil {
							data, _ := json.Marshal(diff)
							want = string(data)
						}
						if got := fetched(t, p, e, more); got != want {
							t.Fatalf("%s %s: fetched %d bytes of %d", name, field, len(got), len(want))
						}
					}
				}
			}
		}
	}
}

// cuts are the handles in an event as the app reads it.
func cuts(t *testing.T, e transcript.Event) (handles []string) {
	t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if h, ok := v["h"].(string); ok {
				handles = append(handles, h)
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	walk(v)
	return handles
}

// A new page joins what the app has before it only if nothing there has changed,
// and conv.before goes on from there.
func TestPagesJoin(t *testing.T) {
	var all []Entry
	for i := range 200 {
		all = append(all, entry(int64(i+1), said(strings.Repeat("word ", 200))))
	}
	take := func(p *Pages, gen string, same int64) Reply {
		return p.Take(Update{Gen: gen, Whole: true, Entries: slices.Clone(all), Same: same}, live, "replaced", testEnvelope)[0]
	}
	first := take(&Pages{Key: "claude/a"}, testGen, 0).Start.Off
	if first < 100 || first > 190 {
		t.Fatal("a page starts at", first)
	}
	for i, test := range []struct {
		what   string
		back   bool
		gen    string
		same   int64
		joined bool
	}{
		{"after the page's start", true, testGen, 200, true},
		{"for an app that doesn't know it", true, testGen, 200, true},
		{"at the page's start", true, testGen, first, true},
		{"just before it", true, testGen, first - 1, false},
		{"anywhere", true, testGen, 0, false},
		{"another gen", true, "00000000000000ff", 200, false},
		{"nothing before the page", false, testGen, 200, false},
	} {
		p := &Pages{Key: "claude/a"}
		page := take(p, testGen, 0)
		if page.Reset.Joins {
			t.Errorf("%s: the first page joins one", test.what)
		}
		if test.back {
			var err error
			if page, err = p.Earlier(page.Start.String(), slices.Clone(all[:first-1]), false, live, testEnvelope); err != nil {
				t.Fatal(err)
			}
		}
		old := page.Start
		page = take(p, test.gen, test.same)
		if page.Reset.Joins != test.joined || page.Start.Off != first || page.Reset.Reason != "replaced" {
			t.Errorf("%s: %+v from %d on", test.what, *page.Reset, page.Start.Off)
		}
		if n := replyBytes(page) + testEnvelope; n > 64<<10 {
			t.Errorf("%s: %d bytes", test.what, n)
		}
		if !test.joined || i == 1 { // it has only the last page
			old = page.Start
		}
		if _, err := p.Earlier(old.String(), slices.Clone(all[:old.Off-1]), false, live, testEnvelope); err != nil {
			t.Errorf("%s: before what the app has now: %v", test.what, err)
		}
		if _, err := p.From(p.pos(old.Off - 1).String()); err == nil {
			t.Errorf("%s: before an entry that starts no page of the app's", test.what)
		}
	}
}

// An app that doesn't know the mark asks for more just before it gets a page that
// joins. It drops the answer, which has a gap to that page, and then asks again.
func TestPagesJoinWhileAsked(t *testing.T) {
	var all []Entry
	for i := range 400 {
		all = append(all, entry(int64(i+1), said(strings.Repeat("word ", 200))))
	}
	p := &Pages{Key: "claude/a"}
	earlier := func(before Reply) Reply {
		t.Helper()
		page, err := p.Earlier(before.Start.String(), slices.Clone(all[:before.Start.Off-1]), false, live, testEnvelope)
		if err != nil || len(page.Events) == 0 || page.Cursor.Off != before.Start.Off {
			t.Fatalf("before %d: %v, %d events up to %d", before.Start.Off, err, len(page.Events), page.Cursor.Off)
		}
		return page
	}
	update := Update{Gen: testGen, Whole: true, Entries: slices.Clone(all), Same: 400}
	old := earlier(p.Take(update, live, "opened", testEnvelope)[0])
	joining := p.Take(update, live, "replaced", testEnvelope)[0]
	if !joining.Reset.Joins {
		t.Fatal("the page doesn't join")
	}
	earlier(old)
	earlier(earlier(joining))
}

// The mark that a page joins has its room, in one that is full to the last byte.
func TestPagesJoinInAFullPage(t *testing.T) {
	const base = 1 << 52 // an ID as long as they get
	var all []Entry
	for i := range int64(80) {
		all = append(all, entry(base+i, said(strings.Repeat("x", 900))))
	}
	size := func(longer int) int {
		all[79] = entry(base+79, said("joins"+strings.Repeat("x", longer)))
		p := &Pages{Key: "claude/a", gen: testGen, first: 1}
		page := p.Take(Update{Gen: testGen, Whole: true, Entries: slices.Clone(all), Same: base + 79}, live, "replaced", testEnvelope)[0]
		if !page.Reset.Joins {
			t.Fatal("the page doesn't join")
		}
		return replyBytes(page) + testEnvelope
	}
	room, fullest := 64<<10-size(0), 0
	for n := room - 20; n < room+20; n++ {
		fullest = max(fullest, size(n))
	}
	if fullest > 64<<10 || fullest < 64<<10-3 {
		t.Errorf("the fullest page has %d bytes", fullest)
	}
}

func TestPagesEarlierReachesEveryEntryOnce(t *testing.T) {
	rand := rand.New(rand.NewPCG(1, 2))
	for _, fromStart := range []bool{true, false} {
		var all []Entry
		for i := range 400 {
			all = append(all, entry(int64(i+1)<<20, said(strings.Repeat("<", rand.IntN(1500)))))
		}
		p := &Pages{Key: "claude/a"}
		page := p.Take(Update{Gen: testGen, Whole: true, Entries: slices.Clone(all), FromStart: fromStart}, live, "opened", testEnvelope)[0]
		var got []int64
		for pages := 1; ; pages++ {
			var ids []int64
			for _, ev := range page.Events {
				ids = append(ids, ev.ID.Off)
			}
			got = append(ids, got...)
			if page.Start.Off != p.first || len(ids) == 0 || ids[0] != p.first {
				t.Fatalf("page %d starts at %d, First is %d", pages, page.Start.Off, p.first)
			}
			if n := replyBytes(page) + testEnvelope; n > 64<<10 {
				t.Fatalf("page %d has %d bytes", pages, n)
			}
			top := len(got) == len(all)
			if page.FromStart != (top && fromStart) {
				t.Fatalf("page %d: fromStart %v", pages, page.FromStart)
			}
			if top {
				break
			}
			before, former := page.Start.String(), p.first
			i := slices.IndexFunc(all, func(e Entry) bool { return e.ID == former })
			var err error
			page, err = p.Earlier(before, slices.Clone(all[:i]), fromStart, live, testEnvelope)
			if err != nil || page.Reset != nil || page.Cursor.Off != former {
				t.Fatalf("earlier: %v, reset %v, cursor %d of %d", err, page.Reset, page.Cursor.Off, former)
			}
			if _, err := p.Earlier(before, nil, fromStart, live, testEnvelope); err == nil {
				t.Fatal("a second request for the same earlier page was answered")
			}
		}
		want := make([]int64, len(all))
		for i, e := range all {
			want[i] = e.ID
		}
		if !slices.Equal(got, want) {
			t.Fatalf("reached %d of %d entries, or out of order", len(got), len(want))
		}
	}
}

// An app that merges by ID, as mergeEvents does, holds what a new one gets.
func TestPagesKeepAnAppCurrent(t *testing.T) {
	for run := range 20 {
		rand := rand.New(rand.NewPCG(3, uint64(run)))
		text := func() string { return strings.Repeat("x", rand.IntN(1<<uint(rand.IntN(16)))) }
		p := &Pages{Key: "claude/a"}
		app := map[transcript.EventID]string{}
		var hub []Entry
		apply := func(replies []Reply) {
			for i, r := range replies {
				if n := replyBytes(r) + testEnvelope; n > 64<<10 {
					t.Fatalf("run %d: %d bytes", run, n)
				}
				if r.Reset != nil {
					clear(app)
				}
				for _, ev := range r.Events {
					data, _ := json.Marshal(ev)
					app[ev.ID] = string(data)
				}
				// Of several frames, the last one reaches the newest entry.
				if i == len(replies)-1 && len(hub) > 0 && r.Cursor.Off != hub[len(hub)-1].ID {
					t.Fatalf("run %d: cursor %d, newest %d", run, r.Cursor.Off, hub[len(hub)-1].ID)
				}
			}
		}
		whole := func() {
			apply(p.Take(Update{Gen: testGen, Whole: true, Entries: slices.Clone(hub), FromStart: true}, live, "replaced", testEnvelope))
		}
		for i := range rand.IntN(150) {
			hub = append(hub, entry(int64(i+1)<<20, said(text())))
		}
		whole()
		for range 60 {
			changed := map[int64]bool{}
			for range 1 + rand.IntN(8) {
				var id int64
				switch at := rand.IntN(len(hub) + 1); {
				case at == len(hub) || rand.IntN(3) == 0: // a new entry
					id = 1 << 20
					if len(hub) > 0 {
						id = hub[len(hub)-1].ID + 1<<20
					}
					hub = append(hub, entry(id, said(text())))
				case rand.IntN(4) == 0: // one that belongs between two, or above all
					var above int64
					if at > 0 {
						above = hub[at-1].ID
					}
					id = (above + hub[at].ID) / 2
					if id == above || id == 0 {
						continue
					}
					hub = slices.Insert(hub, at, entry(id, said(text())))
				default: // a text that grew
					id = hub[at].ID
					hub[at] = entry(id, said(hub[at].Events[0].Text.Text+text()))
				}
				changed[id] = true
			}
			var entries []Entry
			for _, e := range hub {
				if changed[e.ID] {
					entries = append(entries, e)
				}
			}
			apply(p.Take(Update{Gen: testGen, Entries: entries}, live, "", testEnvelope))
			if rand.IntN(20) == 0 && len(hub) > 1 { // something was withdrawn
				hub = slices.Delete(hub, len(hub)/2, len(hub)/2+1)
				whole()
			}
		}
		fresh := &Pages{Key: "claude/a", gen: testGen}
		held := 0
		for _, e := range hub {
			if e.ID < p.first {
				continue
			}
			for _, ev := range fresh.preview(e) {
				data, _ := json.Marshal(ev)
				if app[ev.ID] != string(data) {
					t.Fatalf("run %d: the app has %.80q for %v, not %.80q", run, app[ev.ID], ev.ID, data)
				}
				held++
			}
		}
		if held != len(app) {
			t.Fatalf("run %d: the app holds %d events, the hub %d from its first", run, len(app), held)
		}
	}
}

func TestPagesDropWhatTheAppLacksAndSayLiveness(t *testing.T) {
	p := &Pages{Key: "claude/a"}
	big := strings.Repeat("y", 15<<10)
	var all []Entry
	for i := range 10 {
		all = append(all, entry(int64(i+1)*100, said(big)))
	}
	p.Take(Update{Gen: testGen, Whole: true, Entries: slices.Clone(all)}, live, "opened", testEnvelope)
	if p.first <= 100 {
		t.Fatal("the page was to leave entries out")
	}
	if got := p.Take(Update{Gen: testGen, Entries: []Entry{entry(100, said("changed"))}}, live, "", testEnvelope); len(got) != 0 {
		t.Fatalf("a change to an entry the app lacks: %v", got)
	}
	limited := Liveness{State: "live", Reason: "limited"}
	got := p.Take(Update{Gen: testGen}, limited, "", testEnvelope)
	if len(got) != 1 || len(got[0].Events) != 0 || got[0].Events == nil || got[0].Liveness != limited || got[0].Cursor.Off != 1000 || got[0].Reset != nil {
		t.Fatalf("liveness alone: %+v", got)
	}
	empty := (&Pages{Key: "claude/a"}).Take(Update{Gen: testGen, Whole: true, FromStart: true}, Liveness{State: "none"}, "opened", testEnvelope)
	want := `{"stream":{"key":"claude/a","gen":"4f1c09ab77de2053","pv":"box"},"liveness":{"state":"none"},"events":[],"start":"%08x:4f1c09ab77de2053:0","cursor":"c3:%08x:4f1c09ab77de2053:box:0:00000000","fromStart":true,"more":false,"reset":{"reason":"opened"}}`
	if data, _ := json.Marshal(empty[0]); string(data) != fmt.Sprintf(want, transcript.KeyHash("claude/a"), transcript.KeyHash("claude/a")) {
		t.Fatalf("an empty conversation: %s", data)
	}
	// While the file is read there is no entry, and nothing to say of earlier ones.
	reading := (&Pages{Key: "claude/a"}).Take(Update{Gen: testGen, Whole: true}, Liveness{State: "unknown"}, "opened", testEnvelope)[0]
	if reading.FromStart {
		t.Fatalf("an unread conversation: %+v", reading)
	}
}

// An app that has all the hub held gets what is filed above its first entry, as
// when two prompts start together. One that doesn't asks for it.
func TestPagesSendWhatIsFiledAboveTheFirst(t *testing.T) {
	p := &Pages{Key: "claude/a"}
	p.Take(Update{Gen: testGen, Whole: true, Entries: []Entry{entry(500, said("second"))}, FromStart: true}, live, "opened", testEnvelope)
	got := p.Take(Update{Gen: testGen, Entries: []Entry{entry(400, said("first")), entry(450, said("between"))}}, live, "", testEnvelope)
	if len(got) != 1 || len(got[0].Events) != 2 || got[0].Events[0].ID.Off != 400 || got[0].Start.Off != 400 ||
		got[0].Cursor.Off != 500 || p.first != 400 {
		t.Fatalf("filed above the first: %+v, First %d", got, p.first)
	}
}

// An older entry that changed goes to a page that reaches back to it. Any other would end up
// with a gap below it, also one with all that the hub held.
func TestPagesLeaveOutWhatIsApart(t *testing.T) {
	apart := entry(3, said("changed"))
	apart.Apart = true
	for first, want := range map[int64]int{500: 1, 3: 2} {
		p := &Pages{Key: "agy/a"}
		p.Take(Update{Gen: testGen, Whole: true, Entries: []Entry{entry(first, said("first")), entry(501, said("last"))}}, live, "opened", testEnvelope)
		got := p.Take(Update{Gen: testGen, Entries: []Entry{apart, entry(502, said("new"))}}, live, "", testEnvelope)
		if len(got) != 1 || len(got[0].Events) != want || got[0].Start.Off != first || p.first != first {
			t.Errorf("a page from %d on: %+v, first %d", first, got, p.first)
		}
	}
}

// A new agent's page is empty, and its first messages are then its first.
func TestPagesCountFromTheFirstMessageAfterAnEmptyPage(t *testing.T) {
	p := &Pages{Key: "claude/a"}
	p.Take(Update{Gen: testGen, Whole: true, FromStart: true}, Liveness{State: "none"}, "opened", testEnvelope)
	got := p.Take(Update{Gen: testGen, Entries: []Entry{entry(100, said("one")), entry(200, said("two"))}}, live, "", testEnvelope)
	if len(got) != 1 || got[0].Start.Off != 100 || p.first != 100 {
		t.Fatalf("the first messages: %+v, First %d", got, p.first)
	}
}

// conv.events has room for less by what the sender adds to it.
func TestPagesLeaveRoomForTheEnvelope(t *testing.T) {
	const envelope = 20 << 10
	p := &Pages{Key: "claude/a"}
	p.Take(Update{Gen: testGen, Whole: true, FromStart: true}, live, "opened", envelope)
	var entries []Entry
	for i := range 100 {
		entries = append(entries, entry(int64(i+1), said(strings.Repeat("y", 3000))))
	}
	got := p.Take(Update{Gen: testGen, Entries: entries}, live, "", envelope)
	if len(got) < 2 {
		t.Fatalf("%d frames", len(got))
	}
	for _, r := range got {
		if n := replyBytes(r) + envelope; n > 64<<10 {
			t.Fatalf("a frame of %d bytes", n)
		}
	}
}

func TestPagesHandlesNameTheTextTheyCut(t *testing.T) {
	p := &Pages{Key: "claude/a"}
	long := strings.Repeat("word ", 5000)
	writing := entry(7, said(long))
	writing.Writing = true
	first := p.Take(Update{Gen: testGen, Whole: true, Entries: []Entry{writing}}, live, "opened", testEnvelope)[0].Events[0].Text.More
	done := entry(7, said(long))
	second := p.Take(Update{Gen: testGen, Entries: []Entry{done}}, live, "", testEnvelope)[0].Events[0].Text.More
	if !first.Writing || second.Writing || first.Handle != second.Handle {
		t.Fatalf("writing %+v, then %+v", first, second)
	}
	grown := entry(7, said(long+"more"))
	if _, err := p.Text(first.Handle, grown, 0, 0, testEnvelope); err == nil {
		t.Fatal("a handle fetched a text that had changed")
	}
	for _, bad := range []string{strings.Split(first.Handle, "@")[0], strings.Replace(first.Handle, testGen, "0000000000000000", 1)} {
		if _, err := p.Handle(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	other := &Pages{Key: "claude/b", gen: testGen}
	if _, err := other.Handle(first.Handle); err == nil {
		t.Fatal("another conversation's handle was accepted")
	}
}

func TestPagesShowNoAgentMessages(t *testing.T) {
	call, answer := command("noclip msg"), result("sent")
	call.Call.Channel = &transcript.ChannelCall{}
	answer.Result.Channel = &transcript.ChannelResult{}
	// So many results that the entry is one notice, whose rest is all of them.
	huge := func() Entry {
		one := result("z")
		one.Result.Channel = &transcript.ChannelResult{}
		return entry(2, slices.Repeat([]transcript.Event{one}, 600)...)
	}
	p := &Pages{Key: "claude/a"}
	page := p.Take(Update{Gen: testGen, Whole: true, Entries: []Entry{entry(1, call, answer), huge()}}, live, "opened", testEnvelope)[0]
	data, _ := json.Marshal(page)
	if strings.Contains(string(data), "channel") || strings.Contains(string(data), "peerChat") {
		t.Fatalf("%.300s", data)
	}
	rows := 0
	for _, ev := range page.Events {
		for _, handle := range cuts(t, ev) {
			// The hub hands out a fresh copy for each fetch, channels and all.
			if id, _ := p.Handle(handle); id == 2 && strings.Contains(handle, "/row@") {
				rows++
				if strings.Contains(fetched(t, p, huge(), handle), `"channel"`) {
					t.Fatal("the rest of an entry names a channel")
				}
			}
		}
	}
	if rows != 1 {
		t.Fatalf("%d rows to fetch", rows)
	}
}

func TestBoxLinksBudget(t *testing.T) {
	p := &Pages{Key: "box/a"}
	e := said("words")
	e.Text.BoxLinks = []transcript.Link{{Path: "/tmp/name"}}
	got := p.preview(entry(1, e))
	got[0].Text.BoxLinks[0].Path = "/other"
	if e.Text.BoxLinks[0].Path != "/tmp/name" {
		t.Fatal("shared box link")
	}
	e.Text.BoxLinks[0].Path = strings.Repeat("<", 8000)
	got = p.preview(entry(1, e))
	if got[0].Text == nil || got[0].Text.Text != "words" || got[0].Text.BoxLinks != nil {
		t.Fatal("links displaced the text")
	}
}
