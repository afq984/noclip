package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/uploads"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

const testGen = "4f1c09ab77de2053"

// reader stands in for boxes.Reader: a test says what comes next.
type reader struct {
	news   chan struct{}
	mu     sync.Mutex
	queue  []conv.Update
	held   []conv.Entry
	early  []conv.Entry                               // before the first entry of the page
	before func(id int64) ([]conv.Entry, bool, error) // instead of early
	fail   error                                      // of Before and Entry
	nexts  []time.Time
	slow   time.Duration
	closed bool
}

func newReader(first ...conv.Update) *reader {
	r := &reader{news: make(chan struct{}, 1)}
	for _, u := range first {
		r.tell(u)
	}
	return r
}

func (r *reader) tell(u conv.Update) {
	r.mu.Lock()
	r.queue = append(r.queue, u)
	r.mu.Unlock()
	r.signal()
}
func (r *reader) signal() {
	select {
	case r.news <- struct{}{}:
	default:
	}
}
func (r *reader) News() <-chan struct{} { return r.news }
func (r *reader) Next() conv.Update {
	r.mu.Lock()
	slow := r.slow
	r.nexts = append(r.nexts, time.Now())
	u := conv.Update{Gen: testGen}
	if len(r.queue) > 0 {
		u, r.queue = r.queue[0], r.queue[1:]
		if len(r.queue) > 0 {
			r.signal()
		}
	}
	r.mu.Unlock()
	time.Sleep(slow)
	return u
}
func (r *reader) Before(_ context.Context, id int64) ([]conv.Entry, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.before != nil && r.fail == nil {
		return r.before(id)
	}
	return r.early, true, r.fail
}
func (r *reader) Entry(_ context.Context, id int64) (conv.Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.held {
		if e.ID == id {
			return e, nil
		}
	}
	return conv.Entry{}, cmp.Or(r.fail, claude.ErrReplaced)
}
func (r *reader) Close() {
	time.Sleep(20 * time.Millisecond) // a reader takes a moment to be free
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
}
func (r *reader) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}
func (r *reader) read() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.nexts)
}

func said(id int64, text string) conv.Entry {
	return conv.Entry{ID: id, Events: []transcript.Event{{ID: transcript.EventID{Off: id}, Kind: "text",
		Text: &transcript.Text{Clip: transcript.Clip{Text: text}}}}}
}

func whole(entries ...conv.Entry) conv.Update {
	return conv.Update{Gen: testGen, Whole: true, Entries: entries, FromStart: true}
}

const boxM, boxKeyOf = "box:b-1", "claude/s-"

// boxAPI has a box with n agents, a-0 and on, whose readers open makes.
func boxAPI(t *testing.T, n int, open func(agent string) (Conversation, error)) *apiFixture {
	t.Helper()
	f := newAPI(t)
	f.s.Boxes = &Boxes{Converse: func(box, agent string) (Conversation, error) {
		if box != "b-1" {
			t.Error("box", box)
		}
		return open(agent)
	}}
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running"})
	var agents []hub.Agent
	for i := range n {
		term := "a-" + string(rune('0'+i))
		agents = append(agents, hub.Agent{M: boxM, Term: term, Box: &hub.BoxRef{Box: "b-1", Agent: term},
			Conv: &hub.Conv{Key: boxKeyOf + term, Liveness: "live"}})
	}
	f.s.State.BoxAgents("b-1", agents)
	return f
}

func ask(t *testing.T, c *websocket.Conn, typ, id, agent string, more map[string]any) {
	t.Helper()
	q := map[string]any{"t": typ, "m": boxM, "key": boxKeyOf + agent}
	if id != "" {
		q["id"] = id
	}
	for k, v := range more {
		q[k] = v
	}
	send(t, c, q)
}

type pageFrame struct {
	T, Re, Key, Code, Start, Text string
	FromStart                     bool
	Events                        []struct {
		ID, Text string
		More     *transcript.More
	}
	Liveness conv.Liveness
	Reset    *conv.Reset
	Detail   map[string]string
}

func nextFrame(t *testing.T, c *websocket.Conn) pageFrame {
	t.Helper()
	m := read(t, c)
	var p pageFrame
	if err := json.Unmarshal(raw(m), &p); err != nil {
		t.Fatal(err, string(raw(m)))
	}
	return p
}

func (p pageFrame) texts() string {
	var out []string
	for _, e := range p.Events {
		out = append(out, e.Text)
	}
	return strings.Join(out, ",")
}

// An agent that goes on in another session has another conversation: nothing of one
// is sent under the other's key, whichever the app and the reader learn of first.
func TestBoxConversationMoves(t *testing.T) {
	of := func(session, text string) conv.Update {
		u := whole(said(10, text))
		u.Session = session
		return u
	}
	first, late := newReader(of("s-a-0", "the old one")), newReader(of("s-a-0", "still the old one"))
	readers := []*reader{first, late}
	f := boxAPI(t, 1, func(string) (Conversation, error) {
		r := readers[0]
		readers = readers[1:]
		return r, nil
	})
	c, _ := connectWelcome(t, f)
	ask(t, c, "conv.open", "1", "a-0", nil)
	page := nextFrame(t, c)
	if page.T != "conv.page" || page.texts() != "the old one" {
		t.Fatalf("%+v", page)
	}
	first.tell(of("next", "the new one"))
	eventually(t, func() bool { return len(first.read()) == 2 })
	ask(t, c, "conv.before", "2", "a-0", map[string]any{"before": page.Start})
	if p := nextFrame(t, c); p.Re != "2" || p.Code != "not_found" {
		t.Fatalf("of the old one: %+v", p)
	}
	f.s.State.BoxAgents("b-1", []hub.Agent{{M: boxM, Term: "a-0", Box: &hub.BoxRef{Box: "b-1", Agent: "a-0"},
		Conv: &hub.Conv{Key: "claude/next", Liveness: "live"}}})
	ask(t, c, "conv.open", "3", "a-0", map[string]any{"key": "claude/next"})
	eventually(t, func() bool { return len(late.read()) == 1 })
	ask(t, c, "conv.before", "4", "a-0", map[string]any{"key": "claude/next", "before": page.Start})
	if p := nextFrame(t, c); p.Re != "4" || p.Code != "not_found" {
		t.Fatalf("before the new one is read: %+v", p)
	}
	late.tell(of("next", "the new one"))
	if p := nextFrame(t, c); p.Re != "3" || p.Key != "claude/next" || p.texts() != "the new one" || p.Reset == nil {
		t.Fatalf("%+v", p)
	}
}

func TestBoxConversation(t *testing.T) {
	long := strings.Repeat("word ", 5000)
	channel := conv.Entry{ID: 30, Events: []transcript.Event{{ID: transcript.EventID{Off: 30}, Kind: "call",
		Call: &transcript.ToolCall{CallID: "c", Name: "n", Channel: &transcript.ChannelCall{}}}}}
	r := newReader(whole(said(10, "one"), said(20, long), channel))
	r.held, r.early = []conv.Entry{said(20, long)}, []conv.Entry{said(5, "older")}
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	c, _ := connectWelcome(t, f)
	ask(t, c, "conv.open", "1", "a-0", map[string]any{"cursor": "c3:old"})
	first := read(t, c)
	if strings.Contains(string(raw(first)), "channel") || strings.Contains(string(raw(first)), "peerChat") {
		t.Fatalf("agent messages from a box's transcript: %s", raw(first))
	}
	var page pageFrame
	check(t, json.Unmarshal(raw(first), &page))
	if page.T != "conv.page" || page.Re != "1" || page.Key != boxKeyOf+"a-0" || page.Reset == nil || page.Reset.Reason != "opened" ||
		page.Liveness.State != "live" || len(page.Events) != 3 || page.Events[1].More == nil {
		t.Fatalf("%+v", page)
	}

	r.tell(conv.Update{Gen: testGen, Entries: []conv.Entry{said(40, "two")}})
	if p := nextFrame(t, c); p.T != "conv.events" || p.Re != "" || p.Reset != nil || p.texts() != "two" {
		t.Fatalf("%+v", p)
	}
	ask(t, c, "conv.before", "2", "a-0", map[string]any{"before": page.Start})
	if p := nextFrame(t, c); p.T != "conv.page" || p.Re != "2" || p.Reset != nil || p.texts() != "older" {
		t.Fatalf("%+v", p)
	}
	ask(t, c, "conv.before", "3", "a-0", map[string]any{"before": page.Start}) // no longer the page's start
	if p := nextFrame(t, c); p.Re != "3" || p.Code != "not_found" {
		t.Fatalf("%+v", p)
	}
	handle := page.Events[1].More.Handle
	ask(t, c, "conv.fetch", "4", "a-0", map[string]any{"handle": handle, "offset": 5, "limit": 10})
	if p := nextFrame(t, c); p.T != "conv.text" || p.Re != "4" || p.Text != long[5:15] {
		t.Fatalf("%+v", p)
	}
	for i, bad := range []string{"x", handle + "0"} {
		id := string(rune('5' + i))
		ask(t, c, "conv.fetch", id, "a-0", map[string]any{"handle": bad})
		if p := nextFrame(t, c); p.Re != id || p.Code != "not_found" {
			t.Fatalf("%q: %+v", bad, p)
		}
	}
	r.tell(whole(said(10, "one")))
	if p := nextFrame(t, c); p.T != "conv.page" || p.Re != "" || p.Reset == nil || p.Reset.Reason != "replaced" {
		t.Fatalf("%+v", p)
	}
	// Limited shows with no event of its own.
	r.tell(conv.Update{Gen: testGen, State: conv.Limited})
	if p := nextFrame(t, c); p.T != "conv.events" || p.Liveness.Reason != "limited" || len(p.Events) != 0 {
		t.Fatalf("%+v", p)
	}
	ask(t, c, "conv.close", "", "a-0", nil)
	ask(t, c, "conv.fetch", "7", "a-0", map[string]any{"handle": handle})
	if p := nextFrame(t, c); p.Code != "not_found" {
		t.Fatalf("%+v", p)
	}
	eventually(t, r.isClosed)
}

// A message's files have an address in every page that shows them.
func TestBoxConversationFiles(t *testing.T) {
	attached := func(id int64) conv.Entry {
		return conv.Entry{ID: id, Events: []transcript.Event{{ID: transcript.EventID{Off: id}, Kind: "user",
			User: &transcript.UserMsg{Clip: transcript.Clip{Text: "see"}, Source: "prompt",
				Files: []transcript.File{{Blob: "blb_aaaaaaaaaaaaaaaa", Name: "a.png"}}}}}}
	}
	r := newReader(whole(attached(10)))
	r.early = []conv.Entry{attached(5)}
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	c, _ := connectWelcome(t, f)
	linked := func(m map[string]json.RawMessage) {
		t.Helper()
		if !strings.Contains(string(raw(m)), `"url":"/v1/blob/blb_aaaaaaaaaaaaaaaa?t=`) {
			t.Fatalf("%s", raw(m))
		}
	}
	ask(t, c, "conv.open", "1", "a-0", nil)
	first := read(t, c)
	linked(first)
	var page pageFrame
	check(t, json.Unmarshal(raw(first), &page))
	r.tell(conv.Update{Gen: testGen, Entries: []conv.Entry{attached(20)}})
	linked(read(t, c))
	ask(t, c, "conv.before", "2", "a-0", map[string]any{"before": page.Start})
	linked(read(t, c))
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened")
		}
	}
}

func TestBoxConversationRefusals(t *testing.T) {
	var fail error
	f := boxAPI(t, 1, func(string) (Conversation, error) { return newReader(), fail })
	c, _ := connectWelcome(t, f)
	n := 0
	refused := func(typ, agent, code string, more map[string]any) {
		t.Helper()
		n++
		id := string(rune('A' + n))
		ask(t, c, typ, id, agent, more)
		if p := nextFrame(t, c); p.Re != id || p.Code != code {
			t.Errorf("%s of %s: %+v, want %s", typ, agent, p, code)
		}
	}
	refused("conv.open", "a-9", "not_found", nil)
	refused("conv.before", "a-0", "not_found", nil)
	refused("conv.fetch", "a-0", "not_found", nil)
	refused("conv.more", "a-0", "not_supported", nil)
	refused("conv.open", "a-0", "not_supported", map[string]any{"parent": "p"})
	fail = boxes.ErrTooManyOpen
	refused("conv.open", "a-0", "queue_full", nil)
	fail = errors.New("closing")
	refused("conv.open", "a-0", "not_found", nil)
	f.s.Boxes.Off = "no runtime folder"
	refused("conv.open", "a-0", "box_unavailable", nil)
	f.s.Boxes.Off, f.s.Boxes.Converse = "", nil
	refused("conv.open", "a-0", "not_supported", nil)
}

// A conversation that can't be read yet is refused, stays open, and its page
// follows by itself.
func TestBoxConversationLater(t *testing.T) {
	for state, want := range map[conv.State]map[string]string{
		conv.Away:   {"reason": "stopped"},
		conv.Unread: {"box": "b-1", "reason": "unread"},
	} {
		r := newReader()
		f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
		f.s.State.Box(hub.Box{Box: "b-1", Phase: "stopped"})
		c, _ := connectWelcome(t, f)
		ask(t, c, "conv.open", "1", "a-0", nil)
		r.tell(conv.Update{Gen: testGen, State: conv.Reading, Whole: true}) // nothing is said of it
		time.Sleep(3 * boxPace)
		r.tell(conv.Update{Gen: testGen, State: state, Whole: true})
		p := nextFrame(t, c)
		if p.Re != "1" || p.Code == "" || len(p.Detail) != len(want) || p.Detail["reason"] != want["reason"] || p.Detail["box"] != want["box"] {
			t.Fatalf("%s: %+v", state, p)
		}
		r.tell(conv.Update{Gen: testGen, State: state, Whole: true}) // told once
		time.Sleep(3 * boxPace)
		r.tell(whole(said(10, "here")))
		if p := nextFrame(t, c); p.T != "conv.page" || p.Re != "" || p.Reset.Reason != "opened" || p.texts() != "here" {
			t.Fatalf("%s: %+v", state, p)
		}
	}
}

// Each conv.before brings a full page, however little a read gives, until one
// says that the conversation starts there. That one can be empty. A refusal says
// why, and the same request works later.
func TestBoxConversationBack(t *testing.T) {
	r := newReader(conv.Update{Gen: testGen, Whole: true, Entries: []conv.Entry{said(1000, strings.Repeat("last ", 5000))}})
	r.before = func(id int64) ([]conv.Entry, bool, error) { // three at a time, from 999 down to 100
		var out []conv.Entry
		for i := max(100, id-3); i < id; i++ {
			out = append(out, said(i, strings.Repeat("word ", 100)))
		}
		return out, len(out) == 0, nil
	}
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	c, _ := connectWelcome(t, f)
	c.SetReadLimit(1 << 20)
	ask(t, c, "conv.open", "open", "a-0", nil)
	page := nextFrame(t, c)
	if len(page.Events) != 1 || page.Events[0].More == nil || page.FromStart {
		t.Fatalf("%+v", page)
	}
	handle := page.Events[0].More.Handle
	fails := func(err error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.fail = err
	}
	refused := func(id, code, reason string, err error) {
		t.Helper()
		fails(err)
		defer fails(nil)
		ask(t, c, "conv.before", id, "a-0", map[string]any{"before": page.Start})
		ask(t, c, "conv.fetch", id+"f", "a-0", map[string]any{"handle": handle})
		for _, re := range []string{id, id + "f"} {
			if p := nextFrame(t, c); p.Re != re || p.Code != code || p.Detail["reason"] != reason {
				t.Fatalf("%v: %+v", err, p)
			}
		}
	}
	refused("r1", "box_failed", "unread", errors.New("broken"))
	refused("r2", "box_unavailable", "recovering", boxes.ErrAway)
	refused("r3", "not_found", "", claude.ErrReplaced)
	var got []string
	pages := 0
	for ; !page.FromStart; pages++ {
		id := "p" + strconv.Itoa(pages)
		ask(t, c, "conv.before", id, "a-0", map[string]any{"before": page.Start})
		m := read(t, c)
		next := pageFrame{}
		check(t, json.Unmarshal(raw(m), &next))
		if next.T != "conv.page" || next.Re != id || next.Reset != nil || len(raw(m)) > 64<<10 ||
			!next.FromStart && len(raw(m)) < 48<<10 || strings.Contains(string(raw(m)), "stops") {
			t.Fatalf("page %d has %d bytes: %.300s", pages, len(raw(m)), raw(m))
		}
		var ids []string
		for _, e := range next.Events {
			ids = append(ids, e.ID)
		}
		got, page = append(ids, got...), next
	}
	if len(got) != 900 || got[0] != "100:0" || !slices.IsSorted(got) || pages > 20 {
		t.Errorf("%d events from %q on, in %d pages", len(got), got[0], pages)
	}
	ask(t, c, "conv.before", "z", "a-0", map[string]any{"before": page.Start})
	if p := nextFrame(t, c); p.Re != "z" || !p.FromStart || len(p.Events) != 0 || p.Start != page.Start {
		t.Errorf("before the first message: %+v", p)
	}
	// What could be read is shown, though the next read fails.
	r.tell(conv.Update{Gen: testGen, Whole: true, Entries: []conv.Entry{said(1000, "last")}})
	page = nextFrame(t, c)
	r.mu.Lock()
	before := r.before
	r.before = func(id int64) ([]conv.Entry, bool, error) {
		if id < 1000 {
			return nil, false, errors.New("broken")
		}
		return before(id)
	}
	r.mu.Unlock()
	ask(t, c, "conv.before", "part", "a-0", map[string]any{"before": page.Start})
	if p := nextFrame(t, c); p.T != "conv.page" || p.FromStart || len(p.Events) != 3 {
		t.Errorf("with one read of two: %+v", p)
	} else {
		page = p
	}
	// A new page can leave what was read. The next request goes on from there.
	r.tell(conv.Update{Gen: testGen, Whole: true, Entries: []conv.Entry{said(1000, "last"), said(1001, "new")}, Same: 1001})
	if p := nextFrame(t, c); p.Reset == nil || !p.Reset.Joins || p.texts() != "last,new" {
		t.Errorf("a page that joins: %+v", p)
	}
	r.mu.Lock()
	r.before = before
	r.mu.Unlock()
	ask(t, c, "conv.before", "on", "a-0", map[string]any{"before": page.Start})
	if p := nextFrame(t, c); p.T != "conv.page" || p.Re != "on" || len(p.Events) == 0 || p.Events[len(p.Events)-1].ID != "996:0" {
		t.Errorf("before a page that joined: %.300v", p)
	}
	// An app that doesn't know the mark has that page alone, and goes on from there.
	r.tell(conv.Update{Gen: testGen, Whole: true, Entries: []conv.Entry{said(1000, "last"), said(1001, "newer")}, Same: 1001})
	page = nextFrame(t, c)
	if page.Reset == nil || !page.Reset.Joins {
		t.Errorf("another page that joins: %+v", page)
	}
	ask(t, c, "conv.before", "old", "a-0", map[string]any{"before": page.Start})
	if p := nextFrame(t, c); p.T != "conv.page" || p.Re != "old" || len(p.Events) == 0 || p.Events[len(p.Events)-1].ID != "999:0" {
		t.Errorf("before the page itself: %.300v", p)
	}
}

// Where the messages are far apart a press brings what there is after a moment, and
// the next one goes on.
func TestBoxConversationBackSlowly(t *testing.T) {
	r := newReader(conv.Update{Gen: testGen, Whole: true, Entries: []conv.Entry{said(1000, "last")}})
	r.before = func(id int64) ([]conv.Entry, bool, error) {
		time.Sleep(boxFill * 2 / 5)
		return []conv.Entry{said(id-1, "far apart")}, false, nil
	}
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	c, _ := connectWelcome(t, f)
	ask(t, c, "conv.open", "open", "a-0", nil)
	page, newest := nextFrame(t, c), 999
	for i := range 2 {
		ask(t, c, "conv.before", fmt.Sprint(i), "a-0", map[string]any{"before": page.Start})
		page = nextFrame(t, c)
		n := len(page.Events)
		if page.T != "conv.page" || page.FromStart || n < 1 || n > 3 || page.Events[n-1].ID != fmt.Sprintf("%d:0", newest) {
			t.Fatalf("%d messages, to end with %d: %+v", n, newest, page)
		}
		newest -= n
	}
}

// A page read further back and conv.fetch give a message's files with addresses
// that the files can be read from. These count in the page's size.
func TestBoxConversationFilesBack(t *testing.T) {
	const data = "what the user attached"
	r := newReader(conv.Update{Gen: testGen, Whole: true, Entries: []conv.Entry{said(1000, "last")}})
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	files, err := uploads.New(t.Context(), f.s.Store, blob.DefaultLimits(), nil)
	check(t, err)
	f.s.Uploads = files
	upload, err := files.BeginBlob(t.Context(), f.device.ID, agentwire.BlobPut{Name: "notes.txt", Bytes: int64(len(data)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}, "text/plain")
	check(t, err)
	_, err = files.FinishBlob(t.Context(), upload, []byte(data))
	check(t, err)
	attached := func(id int64, messages int) conv.Entry {
		e := conv.Entry{ID: id}
		for n := range messages {
			u := &transcript.UserMsg{Clip: transcript.Clip{Text: "see"}, Source: "prompt"}
			for range 10 {
				u.Files = append(u.Files, transcript.File{Blob: upload.File.Blob, Name: "notes.txt", Media: "text/plain", Bytes: int64(len(data))})
			}
			e.Events = append(e.Events, transcript.Event{ID: transcript.EventID{Off: id, N: n}, Kind: "user", User: u})
		}
		return e
	}
	readable := func(events []transcript.Event) (n int) {
		t.Helper()
		for _, e := range events {
			for _, file := range e.User.Files {
				got := httptest.NewRecorder()
				if f.s.ServeHTTP(got, httptest.NewRequest(http.MethodGet, "https://hub.test"+file.URL, nil)); got.Code != 200 || got.Body.String() != data {
					t.Fatalf("message %v: a file at %q: %d", e.ID, file.URL, got.Code)
				}
				n++
			}
		}
		return n
	}
	// 70 messages, three to a read, and one row that is too large for a page.
	r.held = []conv.Entry{attached(100, 48)}
	r.before = func(id int64) (out []conv.Entry, fromStart bool, err error) {
		if id == 930 {
			return []conv.Entry{attached(100, 48)}, true, nil
		}
		for i := max(930, id-3); i < id; i++ {
			out = append(out, attached(i, 1))
		}
		return out, false, nil
	}

	c, _ := connectWelcome(t, f)
	c.SetReadLimit(1 << 20)
	ask(t, c, "conv.open", "open", "a-0", nil)
	page := struct {
		Start     string
		FromStart bool
		Events    []transcript.Event
	}{Start: nextFrame(t, c).Start}
	seen, pages := 0, 0
	for ; !page.FromStart; pages++ {
		ask(t, c, "conv.before", fmt.Sprint("b", pages), "a-0", map[string]any{"before": page.Start})
		m := raw(read(t, c))
		page.Events = nil
		if check(t, json.Unmarshal(m, &page)); len(m) > 64<<10 || pages == 20 {
			t.Fatalf("page %d has %d bytes: %.300s", pages, len(m), m)
		}
		if !page.FromStart {
			seen += readable(page.Events)
		}
	}
	large := page.Events[0].Notice
	if large == nil || large.More == nil {
		t.Fatalf("the large row: %+v", page.Events[0])
	}
	seen += readable(page.Events[1:])
	var text strings.Builder
	for {
		ask(t, c, "conv.fetch", fmt.Sprint("f", text.Len()), "a-0", map[string]any{"handle": large.More.Handle, "offset": text.Len()})
		p := nextFrame(t, c)
		if p.T != "conv.text" {
			t.Fatalf("%+v", p)
		}
		if p.Text == "" {
			break
		}
		text.WriteString(p.Text)
	}
	var row []transcript.Event
	check(t, json.Unmarshal([]byte(text.String()), &row))
	if whole := readable(row); seen != 700 || pages < 2 || whole != 480 {
		t.Errorf("%d files in %d pages, and %d in the large row", seen, pages, whole)
	}
}

// A new agent's page is empty and says so.
func TestBoxConversationEmpty(t *testing.T) {
	r := newReader(conv.Update{Gen: testGen, State: conv.Empty, Whole: true, FromStart: true})
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	c, _ := connectWelcome(t, f)
	ask(t, c, "conv.open", "1", "a-0", nil)
	if p := nextFrame(t, c); p.T != "conv.page" || p.Liveness.State != "none" || len(p.Events) != 0 {
		t.Fatalf("%+v", p)
	}
}

// A second open replaces the first, and a ninth the oldest: each closes its
// reader before the next one sends.
func TestBoxConversationsClose(t *testing.T) {
	var mu sync.Mutex
	var readers []*reader
	f := boxAPI(t, 9, func(string) (Conversation, error) {
		mu.Lock()
		defer mu.Unlock()
		if n := len(readers); (n == 1 || n == 10) && !readers[map[int]int{1: 0, 10: 9}[n]].isClosed() {
			t.Error("a reader came before the closed one was free:", n)
		}
		r := newReader(whole(said(10, "hi")))
		readers = append(readers, r)
		return r, nil
	})
	c, _ := connectWelcome(t, f)
	open := func(id, agent string) {
		t.Helper()
		ask(t, c, "conv.open", id, agent, nil)
		if p := nextFrame(t, c); p.Re != id || p.T != "conv.page" {
			t.Fatalf("%+v", p)
		}
	}
	get := func(i int) *reader { mu.Lock(); defer mu.Unlock(); return readers[i] }
	open("1", "a-0")
	open("2", "a-0")
	for i := 1; i < 8; i++ {
		open(string(rune('b'+i)), "a-"+string(rune('0'+i)))
	}
	if get(1).isClosed() {
		t.Fatal("closed with eight open")
	}
	open("9", "a-8")
	eventually(t, get(1).isClosed)
	if get(2).isClosed() {
		t.Fatal("not the oldest")
	}
	ask(t, c, "conv.close", "", "a-8", nil)
	open("z", "a-1") // another agent's than the one just closed
	c.CloseNow()
	for i := range 11 {
		eventually(t, get(i).isClosed)
	}
}

// Updates come at most every boxPace, and one that is slow to make rests in
// proportion.
func TestBoxConversationPace(t *testing.T) {
	for name, c := range map[string]struct{ slow, gap time.Duration }{
		"quick": {0, boxPace},
		"slow":  {60 * time.Millisecond, 60*time.Millisecond + boxRest*60*time.Millisecond},
	} {
		r := newReader(whole(said(10, "x")))
		r.slow = c.slow
		f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
		conn, _ := connectWelcome(t, f)
		ask(t, conn, "conv.open", "1", "a-0", nil)
		nextFrame(t, conn)
		for i := range 4 {
			r.tell(conv.Update{Gen: testGen, Entries: []conv.Entry{said(int64(20+i), "y")}})
		}
		for range 4 {
			nextFrame(t, conn)
		}
		times := r.read()
		for i := 1; i < len(times); i++ {
			if gap := times[i].Sub(times[i-1]); gap < c.gap {
				t.Errorf("%s: %s between updates, want %s", name, gap, c.gap)
			}
		}
	}
}

// Nothing more is read while the last update waits for the socket, however much
// news there is, and other requests go on.
func TestBoxConversationSlowPhone(t *testing.T) {
	r := newReader(whole(said(10, "x")))
	f := boxAPI(t, 1, func(string) (Conversation, error) { return r, nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A connection whose writer the test is.
	x := &connection{s: f.s, ctx: ctx, out: newOutbound(nil), watches: map[string]context.CancelFunc{}}
	req := map[string]json.RawMessage{"key": json.RawMessage(`"` + boxKeyOf + `a-0"`)}
	x.conversation("conv.open", "1", boxM, req)
	queued := func() int { x.out.mu.Lock(); defer x.out.mu.Unlock(); return len(x.out.items) }
	eventually(t, func() bool { return queued() == 1 })
	for i := range 5 {
		r.tell(conv.Update{Gen: testGen, Entries: []conv.Entry{said(int64(20+i), "y")}})
		time.Sleep(boxPace)
	}
	if n := len(r.read()); n != 1 || queued() != 1 {
		t.Fatalf("%d reads, %d queued", n, queued())
	}
	page, _ := x.out.pop()
	page.done <- nil
	eventually(t, func() bool { return queued() == 1 && len(r.read()) == 2 })
}

// A client opens a conversation only of an agent that says it has one to read
// (api.md §2.9), so what the records give the list has to say so.
func TestBoxConversationFromTheList(t *testing.T) {
	r := newReader(whole(said(10, "hi")))
	f := newAPI(t)
	f.s.Boxes = &Boxes{Converse: func(string, string) (Conversation, error) { return r, nil }}
	check(t, f.s.Store.InstallBoxes())
	for _, q := range []string{
		`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
			create_device,create_key,create_label,create_harnesses)
			VALUES('b-1','one',1,'creating','/h','/c','/d','/r','/s','phone','k','one','["claude"]')`,
		`INSERT INTO box_settings VALUES('b-1',1,'program','["claude"]','[]','/s','[]')`,
		`UPDATE boxes SET desired_revision=1,launch_revision=1,phase='running' WHERE id='b-1'`,
		`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('b-1','i',1,1,1)`,
		`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,
			operation,folder,mode,model,starter,stock_version,snapshot_policy,accept_incomplete_scan)
			VALUES('b-1','i',1,'j-1','agent','device','k','a-1','claude',1,'s-1','create','/h','m','m','owner',1,'default',0)`,
		`INSERT INTO box_drivers(box,agent,job,harness,disposition) VALUES('b-1','a-1','j-1','claude','starting')`,
	} {
		_, err := f.s.Store.DB.Exec(q)
		check(t, err)
	}
	agents, bad, err := boxes.Agents(t.Context(), f.s.Store, "b-1", f.s.State.Get)
	check(t, errors.Join(bad, err))
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running"})
	f.s.State.BoxAgents("b-1", agents)
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "resume", "id": "r"})
	opened := false
	for _, a := range get[[]hub.Agent](read(t, c), "agents") {
		if a.Box == nil || !a.Transcript || a.Conv == nil {
			continue
		}
		opened = true
		send(t, c, map[string]any{"t": "conv.open", "id": "1", "m": a.M, "key": a.Conv.Key})
	}
	if !opened {
		t.Fatal("no box agent to open")
	}
	for {
		if p := nextFrame(t, c); p.Re == "1" {
			if p.T != "conv.page" || p.texts() != "hi" {
				t.Fatalf("%+v", p)
			}
			return
		}
	}
}

// An update too large to queue closes nothing: one page takes its place.
func TestBoxConversationLargeUpdate(t *testing.T) {
	large := conv.Update{Gen: testGen}
	for i := range 300 {
		large.Entries = append(large.Entries, said(int64(20+i), strings.Repeat("x", 16<<10)))
	}
	first, second := newReader(whole(said(10, "start"))), newReader(whole(said(400, "the end")))
	readers := []*reader{first, second}
	f := boxAPI(t, 1, func(string) (Conversation, error) {
		r := readers[0]
		readers = readers[1:]
		return r, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x := &connection{s: f.s, ctx: ctx, out: newOutbound(nil), watches: map[string]context.CancelFunc{}}
	x.conversation("conv.open", "1", boxM, map[string]json.RawMessage{"key": json.RawMessage(`"` + boxKeyOf + `a-0"`)})
	queued := func() int { x.out.mu.Lock(); defer x.out.mu.Unlock(); return len(x.out.items) }
	written := func() pageFrame {
		t.Helper()
		// Longer than eventually: making 5 MiB of frames is slow here, and the
		// conversation then rests in proportion.
		began := time.Now()
		for queued() == 0 {
			if time.Since(began) > 30*time.Second {
				t.Fatal("never happened")
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Log("after", time.Since(began))
		if n := queued(); n != 1 {
			t.Fatal(n, "frames queued")
		}
		item, _ := x.out.pop()
		var p pageFrame
		check(t, json.Unmarshal(item.data, &p))
		item.done <- nil
		return p
	}
	written()
	first.tell(large)
	if p := written(); p.T != "conv.page" || p.Reset == nil || p.Reset.Reason != "replaced" || p.texts() != "the end" {
		t.Fatalf("%+v", p)
	}
	if !first.isClosed() {
		t.Error("the first reader is still open")
	}
}
