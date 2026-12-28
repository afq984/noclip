package conv

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
)

// The messages of a box's conversation (api.md §2.9, "Conversations"). The hub
// holds its entries; there is no file here and no clock.

const (
	boxPV = "box"
	maxID = 1<<53 - 1
)

// Pages makes the messages of one open conversation, and remembers which of it
// the app has. One goroutine uses it.
type Pages struct {
	Key   string
	gen   string
	first int64    // the oldest entry the app has, or 0 for none
	page  int64    // the same for an app that doesn't know Reset.Joins
	last  int64    // the newest
	top   bool     // it has all that the hub held then
	live  Liveness // as last sent
}

// From is the ID of the entry that the app's page starts with, or 0, as conv.before
// names it. An app that doesn't know Reset.Joins has nothing before a page that
// joins, and goes on from there.
func (p *Pages) From(before string) (int64, error) {
	at, err := transcript.ParsePos(before)
	if err != nil || at != p.pos(p.first) && at != p.pos(p.page) {
		return 0, fmt.Errorf("the page was replaced")
	}
	return at.Off, nil
}

// Take gives the messages for an update. With u.Whole that is one page of the
// newest entries, reset for the given reason. It joins what the app has before it
// if nothing there has changed. Else it is as many conv.events,
// which have no Reset, as the new and changed entries need, and none if there
// is nothing to say. envelope is what the sender adds to each.
func (p *Pages) Take(u Update, live Liveness, reason string, envelope int) []Reply {
	if u.Whole {
		same, first := u.Gen == p.gen, p.first
		p.gen, p.first, p.last = u.Gen, 0, 0
		if n := len(u.Entries); n > 0 {
			p.last = u.Entries[n-1].ID
		}
		out := p.reply(live)
		out.Reset = &Reset{reason, true} // the longer of the two, for the page's size
		out = p.fill(out, u.Entries, u.FromStart, envelope)
		p.page = p.first
		if out.Reset.Joins = same && first > 0 && first < p.first && p.first <= u.Same; out.Reset.Joins {
			p.first = first
		}
		return []Reply{out}
	}
	told := p.live
	base := p.reply(live)
	base.Start, base.Cursor = p.pos(maxID), p.cursor(maxID)
	empty := replyBytes(base)
	page, size := base, empty
	var out []Reply
	flush := func() {
		page.Start, page.Cursor = p.pos(p.first), p.cursor(p.last)
		out = append(out, page)
		page, size = base, empty
	}
	for _, e := range u.Entries {
		// The app lacks what is between an older entry and its first one.
		if e.ID < p.first && (!p.top || e.Apart) {
			continue
		}
		events := p.preview(e)
		n := replyBytes(events) - 1
		if size+n > 64<<10-envelope && len(page.Events) > 0 {
			flush()
		}
		if p.first == 0 || e.ID < p.first {
			p.first = e.ID
		}
		p.last = max(p.last, e.ID)
		page.Events, size = append(page.Events, events...), size+n
	}
	if len(page.Events) > 0 || live != told {
		flush()
	}
	return out
}

// Full reports whether a page has no room for all of entries.
func (p *Pages) Full(entries []Entry, envelope int) bool {
	return len(p.newest(p.reply(p.live), entries, envelope)) < len(entries)
}

// Earlier answers conv.before with the newest of entries, which come right
// before From. fromStart says that the conversation starts with them.
func (p *Pages) Earlier(before string, entries []Entry, fromStart bool, live Liveness, envelope int) (Reply, error) {
	from, err := p.From(before)
	if err != nil {
		return Reply{}, err
	}
	whole := from == p.page // else an app that doesn't know Reset.Joins may have the page by now
	out := p.fill(p.reply(live), entries, fromStart, envelope)
	if whole {
		p.page = p.first
	}
	// The page ends where the app's began, or it sees a gap and drops it.
	out.Cursor = p.cursor(from)
	return out, nil
}

// fill puts into a page the newest entries that fit, at least one if there is
// any.
func (p *Pages) fill(out Reply, entries []Entry, fromStart bool, envelope int) Reply {
	kept := p.newest(out, entries, envelope)
	for _, events := range slices.Backward(kept) {
		out.Events = append(out.Events, events...)
	}
	oldest := len(entries) - len(kept)
	if len(kept) > 0 {
		p.first = entries[oldest].ID
	}
	p.top = oldest == 0
	out.FromStart = p.top && fromStart
	out.Start, out.Cursor = p.pos(p.first), p.cursor(p.last)
	return out
}

// newest is what page would show of the newest entries that fit into it, the last
// one first.
func (p *Pages) newest(page Reply, entries []Entry, envelope int) (kept [][]transcript.Event) {
	// Measured with the longest positions; each entry adds its bytes.
	page.Start, page.Cursor = p.pos(maxID), p.cursor(maxID)
	size := replyBytes(page)
	for _, e := range slices.Backward(entries) {
		events := p.preview(e)
		size += replyBytes(events) - 1
		if size > 64<<10-envelope && len(kept) > 0 {
			break
		}
		kept = append(kept, events)
	}
	return kept
}

func (p *Pages) reply(live Liveness) Reply {
	p.live = live
	return Reply{Stream: Stream{p.Key, p.gen, boxPV}, Liveness: live, Events: []transcript.Event{}}
}
func (p *Pages) pos(id int64) transcript.Pos {
	return transcript.Pos{KeyH: transcript.KeyHash(p.Key), Gen: p.gen, Off: id}
}
func (p *Pages) cursor(id int64) transcript.Cursor {
	return transcript.Cursor{KeyH: transcript.KeyHash(p.Key), Gen: p.gen, PV: boxPV, Off: id}
}

// preview is an entry as a page shows it: texts cut as a terminal agent's are,
// each with a handle that names the version of its text. e keeps the whole texts.
func (p *Pages) preview(e Entry) []transcript.Event {
	noChannel(e.Events)
	events := transcript.Copy(e.Events)
	handle := func(id transcript.EventID, name string) string {
		text, diff, _ := field(e.Events, id.N, name)
		return transcript.Handle{Pos: p.pos(e.ID), N: id.N, Field: name}.String() + "@" + version(text, diff)
	}
	transcript.TrimWith(events, handle)
	// Keep the agent's words ahead of optional file hints.
	if slices.ContainsFunc(events, func(e transcript.Event) bool { return e.Text != nil && len(e.Text.BoxLinks) > 0 }) && replyBytes(events) > 40<<10 {
		for _, e := range events {
			if e.Text != nil {
				e.Text.BoxLinks = nil
			}
		}
	}
	if !shrink(events, handle, func() int { return replyBytes(events) }) {
		whole, _ := json.Marshal(e.Events)
		notice := overflow(e.ID, len(whole), handle(transcript.EventID{Off: e.ID}, "row"))
		notice.UID, notice.TS = events[0].UID, events[0].TS
		events = []transcript.Event{notice}
	}
	// Only a message's text and thinking are written piece by piece.
	for _, ev := range events {
		if t := ev.Text; t != nil && t.More != nil {
			t.More.Writing = e.Writing
		}
		if t := ev.Thinking; t != nil && t.More != nil {
			t.More.Writing = e.Writing
		}
	}
	return events
}

// field is the whole text that a handle names among an entry's events. A "row"
// is all of them, as for a transcript row that no preview makes small enough.
func field(events []transcript.Event, n int, name string) (string, *transcript.Diff, bool) {
	if name == "row" {
		data, err := json.Marshal(events)
		return string(data), nil, n == 0 && err == nil
	}
	if n < 0 || n >= len(events) {
		return "", nil, false
	}
	return transcript.Field(events[n], name)
}

// Handle gives the entry that a handle of this page's generation names.
func (p *Pages) Handle(handle string) (int64, error) {
	h, _, err := p.parse(handle)
	return h.Off, err
}

// Text answers conv.fetch from the entry that Handle named, as it is now. It
// refuses a handle whose text has changed since.
func (p *Pages) Text(handle string, e Entry, offset, limit, envelope int) (FetchReply, error) {
	h, want, err := p.parse(handle)
	if err != nil {
		return FetchReply{}, err
	}
	noChannel(e.Events)
	text, diff, found := field(e.Events, h.N, h.Field)
	if h.Off != e.ID || !found || version(text, diff) != want {
		return FetchReply{}, fmt.Errorf("the text has changed")
	}
	return fetchField(text, diff, offset, limit, 20<<10-envelope)
}

func (p *Pages) parse(handle string) (transcript.Handle, string, error) {
	plain, version, ok := strings.Cut(handle, "@")
	h, err := transcript.ParseHandle(plain)
	if err != nil || !ok || h.KeyH != transcript.KeyHash(p.Key) || h.Gen != p.gen {
		return transcript.Handle{}, "", fmt.Errorf("foreign or replaced handle")
	}
	return h, version, nil
}

func version(text string, diff *transcript.Diff) string {
	data := []byte(text)
	if diff != nil {
		data, _ = json.Marshal(diff)
	}
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE(data))
}

// The box writes its own transcript, so a message ID in it proves nothing: no
// agent messages are shown for boxes.
func noChannel(events []transcript.Event) {
	for _, ev := range events {
		if ev.Call != nil {
			ev.Call.Channel = nil
		}
		if ev.Result != nil {
			ev.Result.Channel = nil
		}
	}
}
