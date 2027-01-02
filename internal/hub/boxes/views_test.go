package boxes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// movedClock is time that only a test moves.
type movedClock struct {
	mu     sync.Mutex
	now    time.Time
	timers map[chan time.Time]time.Time
}

func (c *movedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *movedClock) After(d time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers[ch] = c.now.Add(d)
	}
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.timers, ch)
	}
}

func (c *movedClock) move(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for ch, at := range c.timers {
		if !at.After(c.now) {
			ch <- c.now
			delete(c.timers, ch)
		}
	}
}

// world stands in for the boxes and the records.
type world struct {
	t     *testing.T
	m     *Manager
	clock *movedClock

	stall  sync.Mutex // held, it makes a record slow
	mu     sync.Mutex
	files  map[string]string // by session
	recs   map[viewKey]viewRecord
	reads  map[string]int           // by box
	hang   map[string]chan struct{} // a box's reads wait for it
	broken bool
	deaf   bool   // a read that hangs doesn't end with its context
	disk   string // the ID of every file
	end    int64
	row    int
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, clock: &movedClock{now: time.Unix(1e9, 0), timers: map[chan time.Time]time.Time{}},
		files: map[string]string{}, recs: map[viewKey]viewRecord{}, disk: "1:2", reads: map[string]int{}, hang: map[string]chan struct{}{}}
	ctx, cancel := context.WithCancel(context.Background())
	w.m = &Manager{ctx: ctx, cancel: cancel}
	w.m.convs = newConvs(w.record, w.read)
	w.m.convs.clock = w.clock
	t.Cleanup(w.close)
	return w
}

// onHost has the views read files themselves, beside a store that knows of nothing.
func (w *world) onHost() {
	db, err := store.OpenWithBoxes(filepath.Join(w.t.TempDir(), "state"))
	check(w.t, err)
	w.t.Cleanup(func() { w.close(); db.Close() })
	w.m.store = db
	w.m.convs.m, w.m.convs.place = w.m, func(_, home string) ops.Place { return ops.Host(home) }
}

// close ends the views as Manager.Close does, and must return.
func (w *world) close() {
	w.m.mu.Lock()
	w.m.cancel()
	w.m.mu.Unlock()
	done := make(chan struct{})
	go func() { w.m.actions.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Minute):
		w.t.Error("the views didn't end")
	}
}

func (w *world) record(_ context.Context, k viewKey) (viewRecord, error) {
	w.stall.Lock()
	w.stall.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	got, ok := w.recs[k]
	if !ok {
		return got, errors.New("no record")
	}
	got.harness = cmp.Or(got.harness, "claude")
	return got, nil
}

func (w *world) read(ctx context.Context, box, session string, off, n int64) (claude.Range, error) {
	w.mu.Lock()
	hang, deaf := w.hang[box], w.deaf
	w.reads[box]++
	w.mu.Unlock()
	if hang != nil && deaf {
		<-hang
	}
	if hang != nil {
		select {
		case <-hang:
		case <-ctx.Done():
			return claude.Range{}, ctx.Err()
		}
	}
	w.mu.Lock()
	file, filed := w.files[session]
	broken, disk := w.broken, w.disk
	w.mu.Unlock()
	if broken {
		return claude.Range{}, errors.New("broken")
	}
	if !filed {
		return claude.Range{}, nil
	}
	off = min(off, int64(len(file)))
	return claude.Range{ID: disk, Size: int64(len(file)), Data: []byte(file[off:min(off+n, int64(len(file)))])}, nil
}

func (w *world) count(box string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reads[box]
}

// agent has a record on session "s-"+box+agent, and its run is "r-"+agent.
func (w *world) agent(box, agent string) AgentRun {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recs[viewKey{box: box, agent: agent}] = viewRecord{session: "s-" + box + agent, run: "r-" + agent}
	return AgentRun{box, agent, "r-" + agent}
}

func (w *world) add(a AgentRun, line string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files[w.recs[viewKey{box: a.Box, agent: a.Agent}].session] += line + "\n"
}

func rowID(n int) string { return claude.LineID("test", "row", fmt.Sprint(n)) }

func promptLine(n int, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":%q}}`, rowID(n), text)
}

func answerLine(n int, message, text string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"apiBlockIndex":0,"message":{"id":%q,"content":[{"type":"text","text":%q}]}}`, rowID(n), message, text)
}

func (w *world) frame(a AgentRun, typ, line string) {
	w.mu.Lock()
	w.end += 1000
	end := w.end
	w.mu.Unlock()
	w.m.convs.live(a, claude.Live{End: end, Type: typ, Frame: []byte(line)})
}

func (w *world) stream(a AgentRun, message, event string) {
	w.frame(a, "stream_event", fmt.Sprintf(`{"type":"stream_event","api_message_id":%q,"event":%s}`, message, event))
}

func (w *world) starts(a AgentRun, message, text string) {
	w.stream(a, message, `{"type":"message_start","message":{}}`)
	w.stream(a, message, fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":%q}}`, text))
}

func (w *world) grows(a AgentRun, message, text string) {
	w.stream(a, message, fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text))
}

// eyes is what a reader has been given.
type eyes struct {
	r     *Reader
	have  map[int64]conv.Entry
	gen   string
	state conv.State
	of    string // the session
	wipes int
}

func (w *world) open(a AgentRun) *eyes {
	w.t.Helper()
	r, err := w.m.Converse(a.Box, a.Agent)
	check(w.t, err)
	return &eyes{r: r, have: map[int64]conv.Entry{}, state: conv.Reading}
}

func (e *eyes) look() string {
	u := e.r.Next()
	e.state, e.of = u.State, u.Session
	if u.Whole {
		maps.DeleteFunc(e.have, func(id int64, _ conv.Entry) bool { return id >= u.Same })
		e.gen = u.Gen
		e.wipes++
	}
	for _, x := range u.Entries {
		e.have[x.ID] = x
	}
	var out []string
	for _, id := range slices.Sorted(maps.Keys(e.have)) {
		for _, x := range e.have[id].Events {
			switch {
			case x.User != nil:
				out = append(out, "user:"+x.User.Text)
			case x.Text != nil:
				out = append(out, "text:"+x.Text.Text)
			case x.Notice != nil:
				out = append(out, "notice")
			}
		}
	}
	return strings.TrimSpace(fmt.Sprint(e.state, " ", strings.Join(out, "|")))
}

// sees moves time on until the reader has this.
func (w *world) sees(e *eyes, want string) {
	w.t.Helper()
	got := ""
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); w.clock.move(500 * time.Millisecond) {
		if got = e.look(); got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	w.t.Fatalf("the reader has %q, want %q", got, want)
}

// settle waits for the goroutines to do what they can without time.
func settle() { time.Sleep(30 * time.Millisecond) }

// A box that isn't open, then a new agent, then a prompt and a text that grows,
// and its row. One entry has one ID and uid all along.
func TestViewsFollow(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	e := w.open(a)
	w.sees(e, "away")
	w.m.convs.box("b", true)
	w.sees(e, "empty")
	w.add(a, promptLine(1, "hi"))
	w.frame(a, "user", promptLine(1, "hi"))
	w.sees(e, "user:hi")
	wipes := e.wipes
	w.starts(a, "m1", "I'll")
	w.sees(e, "user:hi|text:I'll")
	var id int64
	for i := range e.have {
		id = max(id, i)
	}
	uid := e.have[id].Events[0].UID
	w.grows(a, "m1", " run")
	w.sees(e, "user:hi|text:I'll run")
	w.add(a, answerLine(2, "m1", "I'll run it."))
	w.frame(a, "assistant", answerLine(2, "m1", "I'll run it."))
	w.frame(a, "result", `{"type":"result"}`)
	w.sees(e, "user:hi|text:I'll run it.")
	if got := e.have[id]; len(got.Events) == 0 || got.Events[0].UID != uid || e.wipes != wipes {
		t.Error("the row has", got, "wipes", e.wipes)
	}
	// Once shown, it stays when the box stops.
	w.m.convs.box("b", false)
	settle()
	if got := e.look(); got != "user:hi|text:I'll run it." {
		t.Error("stopped, the reader has", got)
	}
	if entries, fromStart, err := e.r.Before(t.Context(), id); err != nil || !fromStart || len(entries) != 1 {
		t.Error("before:", entries, fromStart, err)
	}
	if x, err := e.r.Entry(t.Context(), id); err != nil || x.ID != id {
		t.Error("entry:", x, err)
	}
}

// Another program's rows come without a frame. They are read when the hub sees
// that the file grew.
func TestViewsFiled(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.add(a, promptLine(1, "hi"))
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "user:hi")
	w.clock.move(time.Minute)
	w.add(a, answerLine(2, "m1", "from elsewhere"))
	settle()
	if got := e.look(); got != "user:hi" {
		t.Fatal("untold, the reader has", got)
	}
	w.m.convs.filed(a)
	w.sees(e, "user:hi|text:from elsewhere")
}

// The user goes on with an ended host agent in a terminal. An open page shows
// that, one that is opened again has it at once, and so has one after a Resume.
func TestViewsEnded(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	home := t.TempDir()
	session := "83dfa1a1-68f1-420b-b258-e1698e6c53cf"
	path := filepath.Join(home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	is := func(r viewRecord) {
		w.mu.Lock()
		defer w.mu.Unlock()
		r.session = session
		w.recs[viewKey{box: "b", agent: "a"}] = r
	}
	filed := 0
	file := func(line string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		filed += len(line) + 1
		w.files[session] += line + "\n"
		check(t, os.WriteFile(path, make([]byte, filed), 0600)) // only its size counts
	}
	reads := func() int {
		settle()
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.reads["b"]
	}
	is(viewRecord{run: "r-a", exited: true, home: home})
	file(promptLine(1, "hi"))
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "user:hi")
	w.clock.move(glances)
	before := reads()
	for range 5 {
		w.clock.move(glances)
		settle()
	}
	if got := reads(); got != before {
		t.Fatalf("%d reads of a file that didn't change", got-before)
	}
	file(answerLine(2, "m1", "from the terminal"))
	w.clock.move(glances)
	w.sees(e, "user:hi|text:from the terminal")

	// Nobody reads it for a while.
	e.r.Close()
	settle()
	file(answerLine(3, "m2", "more"))
	before = reads()
	w.clock.move(2 * glances)
	if got := reads(); got != before {
		t.Fatal("it is read for nobody")
	}
	e = w.open(a)
	w.sees(e, "user:hi|text:from the terminal|text:more")

	// The agent is resumed before anybody looked again.
	settle()
	file(answerLine(4, "m3", "the last"))
	is(viewRecord{run: "r-b"})
	w.m.convs.changed(a)
	w.clock.move(readApart)
	w.sees(e, "user:hi|text:from the terminal|text:more|text:the last")
	file(answerLine(5, "m4", "while it runs"))
	before = reads()
	w.clock.move(2 * glances)
	if got := reads(); got != before {
		t.Error("the file of a running agent is looked at")
	}

	// It goes on in another session and ends: that one's file is looked at.
	session, filed = "11111111-2222-4333-8444-555555555555", 0
	path = filepath.Join(filepath.Dir(path), session+".jsonl")
	file(promptLine(6, "/clear"))
	is(viewRecord{run: "r-b", begun: true})
	w.m.convs.changed(a)
	w.sees(e, "user:/clear")
	is(viewRecord{run: "r-b", exited: true, home: home})
	w.m.convs.changed(a)
	settle()
	w.clock.move(2 * glances)
	settle()
	file(answerLine(7, "m5", "from the terminal"))
	w.sees(e, "user:/clear|text:from the terminal")
}

// What a run left unfinished goes when its box opens again, and when its record
// says that it exited, which is all a faulted agent gives.
func TestViewsUnfinished(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	e := w.open(a)
	w.sees(e, "user:hi")
	w.starts(a, "m1", "half")
	w.sees(e, "user:hi|text:half")
	w.m.convs.box("b", false)
	settle()
	w.m.convs.box("b", true)
	w.sees(e, "user:hi")
	w.starts(a, "m2", "again")
	w.sees(e, "user:hi|text:again")
	w.mu.Lock()
	w.recs[viewKey{box: "b", agent: "a"}] = viewRecord{session: "s-ba", run: "r-a", exited: true}
	w.mu.Unlock()
	w.m.convs.changed(a)
	w.sees(e, "user:hi")
	w.starts(a, "m3", "last")
	w.sees(e, "user:hi|text:last")
	w.m.convs.ended(a)
	w.sees(e, "user:hi")
}

// Frames that don't fit in the queue are dropped with all that wait, so that a
// text never has a hole.
func TestViewsOverflow(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "empty")
	w.starts(a, "m1", "one ")
	w.sees(e, "text:one")
	w.stall.Lock() // the view takes nothing while it waits for a record
	w.m.convs.changed(a)
	settle()
	for _, x := range []string{strings.Repeat("x", queueRoom/2), strings.Repeat("y", queueRoom/2), "two"} {
		w.grows(a, "m1", x)
	}
	w.stall.Unlock()
	w.sees(e, "notice") // neither the start nor any piece that came after the gap
}

// A view goes 30 s after its last reader, and not before.
func TestViewsLinger(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	settle()
	running := runtime.NumGoroutine()
	views := func() int {
		w.m.convs.mu.Lock()
		defer w.m.convs.mu.Unlock()
		return len(w.m.convs.views)
	}
	e := w.open(a)
	w.sees(e, "user:hi")
	e.r.Close()
	e.r.Close()
	settle()
	w.clock.move(29 * time.Second)
	settle()
	e = w.open(a)
	select {
	case <-e.r.News():
	default:
		t.Error("a reader that comes later isn't told")
	}
	if got := e.look(); got != "user:hi" || w.count("b") != 1 {
		t.Error("after 29 s:", got, w.count("b"), "reads")
	}
	e.r.Close()
	settle()
	w.clock.move(31 * time.Second)
	until(t, "the view and its goroutine to go", func() bool { return views() == 0 && runtime.NumGoroutine() <= running })
	select {
	case <-e.r.News():
		t.Error("told after Close")
	default:
	}
	e = w.open(a)
	w.sees(e, "user:hi")
}

// A ninth view ends the one that has been without a reader longest, and is
// refused if all are being read.
func TestViewsEight(t *testing.T) {
	w := newWorld(t)
	var all []*eyes
	for i := range maxViews {
		all = append(all, w.open(w.agent("b", fmt.Sprint(i))))
	}
	ninth := w.agent("b", "ninth")
	if _, err := w.m.Converse("b", "ninth"); err != ErrTooManyOpen {
		t.Fatal("a ninth:", err)
	}
	all[5].r.Close()
	w.clock.move(time.Second)
	all[2].r.Close()
	w.open(ninth)
	w.m.convs.mu.Lock()
	defer w.m.convs.mu.Unlock()
	if w.m.convs.views[viewKey{box: "b", agent: "5"}] != nil || w.m.convs.views[viewKey{box: "b", agent: "2"}] == nil || len(w.m.convs.views) != maxViews {
		t.Error("open", slices.Collect(maps.Keys(w.m.convs.views)))
	}
}

// A read that hangs keeps another view's waiting for 2 s, not until it ends.
func TestViewsSlowRead(t *testing.T) {
	w := newWorld(t)
	w.hang["slow"] = make(chan struct{})
	w.m.convs.box("slow", true)
	w.m.convs.box("b", true)
	w.open(w.agent("slow", "a"))
	until(t, "the slow read", func() bool { return w.count("slow") == 1 })
	a := w.agent("b", "a")
	w.add(a, promptLine(1, "hi"))
	e := w.open(a)
	settle()
	w.clock.move(time.Second)
	settle()
	if w.count("b") != 0 {
		t.Fatal("two reads at once")
	}
	w.clock.move(time.Second)
	w.sees(e, "user:hi")
}

// back goes one step back from the oldest entry that the reader has.
func (e *eyes) back(ctx context.Context) (fromStart bool, err error) {
	first := slices.Min(slices.Collect(maps.Keys(e.have)))
	entries, fromStart, err := e.r.Before(ctx, first)
	for _, x := range entries {
		e.have[x.ID] = x
	}
	return fromStart, err
}

// Going back reads the file as far as it goes, while the agent writes on. No two
// events that a reader has share a uid, though two rows of a file can.
func TestViewsBack(t *testing.T) {
	w := newWorld(t)
	w.m.convs.box("b", true)
	a := w.agent("b", "a")
	pad := `{"type":"mode","pad":"` + strings.Repeat("x", 700<<10) + `"}`
	var want []string
	for i, message := range []int{0, 1, 2, 3, 1, 5, 6, 0} { // two IDs are there twice
		w.add(a, answerLine(i, fmt.Sprint("m", message), fmt.Sprint("answer ", i)))
		w.add(a, pad)
		want = append(want, fmt.Sprint("text:answer ", i))
	}
	e := w.open(a)
	w.sees(e, "text:answer 7")
	for i, fromStart := 0, false; !fromStart; i++ {
		var err error
		if fromStart, err = e.back(t.Context()); err != nil || i == 20 {
			t.Fatal("going back:", err)
		}
		if i == 2 { // it has all from answer 4 on
			w.starts(a, "gone", "a text that is given up")
			until(t, "the text", func() bool { return strings.HasSuffix(e.look(), "given up") })
			w.frame(a, "result", `{"type":"result"}`)
			until(t, "the text goes", func() bool { return e.look() == strings.Join(want[4:], "|") })
			w.add(a, promptLine(100, "go on"))
			w.frame(a, "user", promptLine(100, "go on"))
			settle()
		}
	}
	want = append(want, "user:go on")
	w.sees(e, strings.Join(want, "|"))
	uids, ids := map[string]bool{}, slices.Sorted(maps.Keys(e.have))
	for i, id := range ids {
		uid := e.have[id].Events[0].UID
		if uid != "" && uids[uid] || (uid == "") != (i < 2) {
			t.Errorf("entry %d has the uid %q", i, uid)
		}
		uids[uid] = true
		if x, err := e.r.Entry(t.Context(), id); err != nil || !reflect.DeepEqual(x, e.have[id]) {
			t.Errorf("entry %d by itself: %+v, %v", i, x, err)
		}
	}
	if e.wipes != 2 {
		t.Errorf("the reader was given all %d times", e.wipes)
	}
}

// Two prompts change places as the file gets them. The one that moves has another
// ID, and keeps its uid.
func TestViewsMovedKeepsUID(t *testing.T) {
	w := newWorld(t)
	w.m.convs.box("b", true)
	a := w.agent("b", "a")
	w.add(a, promptLine(0, "first"))
	e := w.open(a)
	w.sees(e, "user:first")
	w.frame(a, "user", promptLine(1, "one"))
	w.frame(a, "user", promptLine(2, "two"))
	w.sees(e, "user:first|user:one|user:two")
	one := func() (int64, string) {
		for id, x := range e.have {
			if x.Events[0].User.Text == "one" {
				return id, x.Events[0].UID
			}
		}
		return 0, ""
	}
	id, uid := one()
	w.add(a, promptLine(2, "two"))
	w.add(a, promptLine(1, "one"))
	w.frame(a, "result", `{"type":"result"}`)
	w.sees(e, "user:first|user:two|user:one")
	if moved, kept := one(); moved == id || kept != uid || uid == "" {
		t.Errorf("entry %d with the uid %q is now %d with %q", id, uid, moved, kept)
	}
}

// A file that was replaced is refused and read again, so that the next try works.
// A box that doesn't answer keeps others waiting for 2 s, and the reader who asked
// until they give up. One that isn't open says so.
func TestViewsBackRefused(t *testing.T) {
	w := newWorld(t)
	w.m.convs.box("b", true)
	a := w.agent("b", "a")
	w.add(a, promptLine(1, "one"))
	w.add(a, `{"type":"mode","pad":"`+strings.Repeat("x", 2<<20)+`"}`)
	w.add(a, promptLine(2, "two"))
	e := w.open(a)
	w.sees(e, "user:two")
	w.mu.Lock()
	w.disk = "1:3"
	w.mu.Unlock()
	if _, err := e.back(t.Context()); !errors.Is(err, claude.ErrOtherFile) {
		t.Fatal("another file:", err)
	}
	until(t, "the file is read again", func() bool {
		w.clock.move(time.Second)
		_, err := e.back(t.Context())
		return err == nil
	})
	if got := e.look(); got != "user:one|user:two" {
		t.Error("then the reader has", got)
	}

	w.mu.Lock()
	hang := make(chan struct{})
	w.hang["b"], w.deaf = hang, true
	reads := w.reads["b"]
	w.mu.Unlock()
	defer close(hang)
	late := w.open(a)
	w.sees(late, "user:two")
	ctx, cancel := context.WithCancel(t.Context())
	gone := make(chan error)
	go func() {
		_, err := late.back(ctx)
		gone <- err
	}()
	until(t, "the hanging read", func() bool { return w.count("b") > reads })
	w.m.convs.box("other", true)
	b := w.agent("other", "a")
	w.add(b, promptLine(3, "hi"))
	o := w.open(b)
	settle()
	w.clock.move(2 * time.Second)
	w.sees(o, "user:hi")
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Error("given up:", err)
	}
	if _, err := w.m.readSession(t.Context(), "b", "s", 0, 1); !errors.Is(err, ErrAway) {
		t.Error("a box that isn't open:", err)
	}
}

// Closing doesn't wait for a read, and nothing is signalled afterwards. The
// manager's close ends views whose reads are running.
func TestViewsCloseDuringRead(t *testing.T) {
	w := newWorld(t)
	w.hang["b"] = make(chan struct{})
	w.m.convs.box("b", true)
	e := w.open(w.agent("b", "a"))
	until(t, "the read", func() bool { return w.count("b") == 1 })
	if got := e.look(); got != "reading" {
		t.Error("before the first read ends:", got)
	}
	e.r.Close()
	e.r.Close()
	settle()
	select {
	case <-e.r.News():
		t.Error("told after Close")
	default:
	}
	w.close()
	if _, err := w.m.Converse("b", "other"); err == nil {
		t.Error("opened after the manager closed")
	}
}

// After a move that the hub doesn't follow, the run's frames are another session's:
// none reaches the view, which is built again from the old file, though a read of
// it is under way.
func TestViewsMoved(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	e := w.open(a)
	w.sees(e, "user:hi")
	w.starts(a, "m1", "old")
	w.sees(e, "user:hi|text:old")
	hang := make(chan struct{})
	w.mu.Lock()
	w.hang["b"] = hang
	before := w.reads["b"]
	w.mu.Unlock()
	w.frame(a, "result", `{"type":"result"}`)
	w.clock.move(20 * time.Second)
	until(t, "a read", func() bool { return w.count("b") == before+1 })
	w.mu.Lock()
	w.recs[viewKey{box: "b", agent: "a"}] = viewRecord{session: "s-ba", run: "r-a", moved: true}
	w.mu.Unlock()
	w.m.convs.changed(a)
	settle()
	w.starts(a, "m2", "another session's")
	w.mu.Lock()
	delete(w.hang, "b")
	w.mu.Unlock()
	close(hang)
	w.sees(e, "user:hi")
}

// After /clear the view is the new session's: nothing of the old one is in it, though
// a read of its file is under way, or the record says so before the frames do. Until
// the new file is read, a reader has the old conversation, told as such.
func TestViewsCleared(t *testing.T) {
	for _, first := range []string{"frame", "record"} {
		t.Run(first, func(t *testing.T) {
			w := newWorld(t)
			a := w.agent("b", "a")
			w.m.convs.box("b", true)
			w.add(a, promptLine(1, "hi"))
			e := w.open(a)
			w.sees(e, "user:hi")
			w.starts(a, "m1", "old")
			w.sees(e, "user:hi|text:old")
			hang := make(chan struct{})
			w.mu.Lock()
			w.hang["b"] = hang
			before := w.reads["b"]
			w.mu.Unlock()
			w.frame(a, "result", `{"type":"result"}`)
			w.clock.move(20 * time.Second)
			until(t, "a read", func() bool { return w.count("b") == before+1 })
			w.mu.Lock()
			w.recs[viewKey{box: "b", agent: "a"}] = viewRecord{session: "new", run: "r-a", begun: true}
			w.mu.Unlock()
			w.add(a, promptLine(2, "/clear"))
			if first == "record" {
				w.m.convs.changed(a)
				settle()
				w.starts(a, "m1", "older")
			}
			w.frame(a, claude.NowIn, `{"type":"system","subtype":"init"}`)
			w.starts(a, "m2", "of the new one")
			settle()
			if e.look(); e.of != "s-ba" {
				t.Fatalf("%q before its file is read", e.of)
			}
			w.mu.Lock()
			delete(w.hang, "b")
			w.mu.Unlock()
			close(hang)
			w.sees(e, "user:/clear|text:of the new one")
			if e.of != "new" {
				t.Errorf("the conversation is %q", e.of)
			}
			late := w.open(a)
			w.sees(late, "user:/clear|text:of the new one")
		})
	}
}

// Within a turn the file is read every 15 s at most, and a missing row is looked
// for ever later, for two minutes.
func TestViewsPace(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "empty")
	pass := func(d time.Duration) (reads int) {
		before := w.count("b")
		for range d / (500 * time.Millisecond) {
			w.clock.move(500 * time.Millisecond)
			time.Sleep(2 * time.Millisecond)
		}
		return w.count("b") - before
	}
	w.add(a, answerLine(1, "m1", "with its row"))
	w.frame(a, "assistant", answerLine(1, "m1", "with its row"))
	if n := pass(11 * time.Second); n != 0 {
		t.Error(n, "reads within 15 s of the one at opening")
	}
	if n := pass(5 * time.Second); n != 1 {
		t.Error(n, "reads of new messages after 15 s")
	}
	w.frame(a, "assistant", answerLine(2, "m2", "no row yet"))
	// The row is missing: 1, 2, 4 ... s apart, for two minutes.
	pass(16 * time.Second)
	if n := pass(150 * time.Second); n < 4 || n > 9 {
		t.Error(n, "looks for a row")
	}
	if n := pass(5 * time.Minute); n != 0 {
		t.Error("it looks for ever:", n)
	}
	// Growing text doesn't start it again, a turn's end reads at once.
	w.starts(a, "m3", "x")
	pass(time.Minute)
	w.frame(a, "result", `{"type":"result"}`)
	if n := pass(time.Second); n != 1 {
		t.Error(n, "reads at a turn's end")
	}
}

// A read that fails with nothing to show says so, and is tried again, ever later.
func TestViewsUnread(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.add(a, promptLine(1, "hi"))
	w.broken = true
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "unread")
	for range 600 {
		w.clock.move(500 * time.Millisecond)
		time.Sleep(time.Millisecond)
	}
	if n := w.count("b"); n < 5 || n > 14 {
		t.Error(n, "reads in five minutes")
	}
	w.mu.Lock()
	w.broken = false
	w.mu.Unlock()
	w.sees(e, "user:hi")
}

// A view over its limit drops its live messages, says so, and shows the file
// only until the turn ends.
func TestViewsLimit(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	e := w.open(a)
	w.sees(e, "user:hi")
	w.starts(a, "m1", "kept")
	w.sees(e, "user:hi|text:kept")
	big := strings.Repeat("x", viewLive/8/10)
	for range 9 {
		w.grows(a, "m1", big)
		settle()
	}
	w.sees(e, "limited user:hi")
	w.starts(a, "m2", "not shown")
	settle()
	if got := e.look(); got != "limited user:hi" {
		t.Errorf("limited, it has %.60q", got)
	}
	w.frame(a, "result", `{"type":"result"}`)
	w.sees(e, "user:hi")
	w.starts(a, "m3", "back")
	w.sees(e, "user:hi|text:back")
}

// Random events, and in the end each reader has what a new one gets.
func TestViewsRandom(t *testing.T) {
	seed := rand.Uint64()
	t.Log("seed", seed)
	rnd := rand.New(rand.NewPCG(seed, 1))
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	readers := []*eyes{w.open(a), w.open(a)}
	open, row, message := true, 0, ""
	for step := range 600 {
		switch n := rnd.IntN(20); {
		case n == 0:
			open = !open
			w.m.convs.box("b", open)
		case n == 1:
			w.m.convs.ended(a)
			message = ""
		case n == 2:
			w.frame(a, "result", `{"type":"result"}`)
		case n < 5 && open:
			row++
			message = fmt.Sprint("m", row)
			w.starts(a, message, "a")
		case n < 9 && open && message != "":
			w.grows(a, message, "b")
		case n < 11 && message != "":
			row++
			w.add(a, answerLine(row, message, "whole "+message))
			w.frame(a, "assistant", answerLine(row, message, "whole "+message))
			message = ""
		case n == 11:
			row++
			w.add(a, promptLine(row, fmt.Sprint("p", row)))
			w.frame(a, "user", promptLine(row, fmt.Sprint("p", row)))
		case n == 12:
			i := rnd.IntN(len(readers))
			readers[i].r.Close()
			readers[i] = w.open(a)
		case n == 13:
			w.m.convs.changed(a)
		default:
			w.clock.move(time.Duration(rnd.IntN(8000)) * time.Millisecond)
		}
		if step%3 == 0 {
			time.Sleep(time.Millisecond)
		}
		for _, e := range readers {
			if rnd.IntN(4) == 0 {
				e.look()
			}
		}
	}
	if !open {
		w.m.convs.box("b", true)
	}
	w.m.convs.ended(a)
	w.frame(a, "result", `{"type":"result"}`)
	for range 100 {
		w.clock.move(2 * time.Second)
		time.Sleep(time.Millisecond)
	}
	settle()
	fresh := w.open(a)
	settle()
	want := fresh.look()
	for i, e := range readers {
		if got := e.look(); got != want {
			t.Errorf("reader %d has\n%s\nand a new one\n%s", i, got, want)
		}
	}
}

// limit brings a view over its limit, within a turn.
func (w *world) limit(a AgentRun, e *eyes) {
	w.t.Helper()
	w.starts(a, "big", "kept")
	for range 9 {
		w.grows(a, "big", strings.Repeat("x", viewLive/80))
		settle()
	}
	w.sees(e, "limited user:hi")
}

// limitedView is a view of one prompt, over its limit.
func limitedView(t *testing.T) (*world, AgentRun, *eyes) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	e := w.open(a)
	w.sees(e, "user:hi")
	w.limit(a, e)
	return w, a, e
}

// Over its limit a view still shows what the file has as the turn goes on.
func TestViewsLimitedReads(t *testing.T) {
	w, a, e := limitedView(t)
	for range 20 { // the reads that the start over asked for are done
		w.clock.move(500 * time.Millisecond)
		time.Sleep(2 * time.Millisecond)
	}
	w.add(a, answerLine(2, "m", "a step"))
	w.frame(a, "assistant", answerLine(2, "m", "a step"))
	w.sees(e, "limited user:hi|text:a step")
}

// The end of a run lifts the limit, also when only its record says so.
func TestViewsLimitedThenEnds(t *testing.T) {
	for _, how := range []string{"ended", "record"} {
		t.Run(how, func(t *testing.T) {
			w, a, e := limitedView(t)
			w.add(a, answerLine(2, "big", "the row"))
			if how == "ended" {
				w.m.convs.ended(a)
			} else {
				w.mu.Lock()
				w.recs[viewKey{box: "b", agent: "a"}] = viewRecord{session: "s-ba", run: "r-a", exited: true}
				w.mu.Unlock()
				w.m.convs.changed(a)
			}
			w.sees(e, "user:hi|text:the row")
		})
	}
}

// A row filed just after the read that a start over asks for still comes.
func TestViewsLateRow(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	e := w.open(a)
	w.sees(e, "user:hi")
	w.clock.move(time.Minute)
	before := w.count("b")
	w.stall.Lock()
	w.m.convs.changed(a)
	settle()
	w.frame(a, "assistant", answerLine(2, "m", "the answer"))
	w.frame(a, "user", strings.Repeat("x", queueRoom+1)) // it and the answer are lost
	w.stall.Unlock()
	until(t, "the read that the start over asks for", func() bool { return w.count("b") == before+1 })
	settle()
	w.add(a, answerLine(2, "m", "the answer"))
	w.sees(e, "user:hi|text:the answer")
}

// A read that fails as its box closes says that the box is stopped.
func TestViewsClosedWhileFailing(t *testing.T) {
	w := newWorld(t)
	hang := make(chan struct{})
	w.hang["b"] = hang
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	e := w.open(a)
	until(t, "the read", func() bool { return w.count("b") == 1 })
	w.mu.Lock()
	w.broken = true
	w.mu.Unlock()
	w.m.convs.box("b", false)
	w.sees(e, "away")
	close(hang)
	settle()
	if got := e.look(); got != "away" {
		t.Error("after the read failed:", got)
	}
}

// A new agent has no file yet, which is no fault: it's empty, and fills later.
func TestViewsNoFile(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	e := w.open(a)
	until(t, "the first read", func() bool { return e.look() != "reading" })
	if got := e.look(); got != "empty" {
		t.Fatal("a new agent's is", got)
	}
	w.frame(a, "user", promptLine(1, "hi")) // before the file is there
	w.sees(e, "user:hi")
	w.add(a, promptLine(1, "hi"))
	w.add(a, answerLine(2, "m", "hello"))
	w.sees(e, "user:hi|text:hello")
}

// A file that should be there and isn't, as one Claude Code deleted for its age,
// is a fault: what was shown stays, and an agent opened then isn't called empty.
// The records say when it should be there.
func TestViewsFileGone(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	begun := func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.recs[viewKey{box: "b", agent: "a"}] = viewRecord{session: "s-ba", run: "r-a", begun: true}
	}
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	begun()
	e := w.open(a)
	w.sees(e, "user:hi")
	w.mu.Lock()
	delete(w.files, "s-ba")
	w.mu.Unlock()
	before := w.count("b")
	w.m.convs.box("b", false)
	w.m.convs.box("b", true)
	until(t, "a read of the reopened box", func() bool { w.clock.move(time.Second); return w.count("b") > before })
	settle()
	if got := e.look(); got != "user:hi" {
		t.Error("after the box opened again:", got)
	}
	e.r.Close()
	w.clock.move(time.Minute)
	until(t, "the view to go", func() bool {
		w.m.convs.mu.Lock()
		defer w.m.convs.mu.Unlock()
		return len(w.m.convs.views) == 0
	})
	w.sees(w.open(a), "unread")
}

// A page opens before anything is known of its agent. What the agent writes until then is in its
// file, and shows once the record can be read, if this hub knows the harness.
func TestViewsUnknown(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	k := viewKey{box: "b", agent: "a"}
	is := func(r *viewRecord) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if delete(w.recs, k); r != nil {
			w.recs[k] = *r
		}
	}
	is(nil)
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "unread")
	if _, _, err := e.r.Before(t.Context(), 0); !errors.Is(err, adapter.ErrReplaced) {
		t.Error("before:", err)
	}
	w.starts(a, "m1", "half")
	settle()
	w.sees(e, "unread")

	is(&viewRecord{session: "s-ba", run: a.Run, harness: "another"})
	w.m.convs.changed(a)
	settle()
	w.clock.move(time.Minute)
	w.sees(e, "unread")
	if n := w.count("b"); n != 0 {
		t.Error(n, "reads for a harness that isn't known")
	}

	w.mu.Lock()
	w.files["s-ba"] = promptLine(1, "hi") + "\n"
	w.mu.Unlock()
	is(&viewRecord{session: "s-ba", run: a.Run})
	w.m.convs.changed(a)
	w.sees(e, "user:hi")
	w.starts(a, "m2", "more")
	w.sees(e, "user:hi|text:more")
}

// A record that can't be read is tried again while someone looks at an open box, ever later,
// though nothing else happens.
func TestViewsRecordRetried(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.add(a, promptLine(1, "hi"))
	record := w.m.convs.record
	var tries atomic.Int64
	var fixed atomic.Bool
	w.m.convs.record = func(ctx context.Context, k viewKey) (viewRecord, error) {
		tries.Add(1)
		if !fixed.Load() {
			return viewRecord{}, errors.New("the records are busy")
		}
		return record(ctx, k)
	}
	after := func(d time.Duration) int64 {
		settle()
		before := tries.Load()
		w.clock.move(d)
		settle()
		return tries.Load() - before
	}
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "unread")
	w.starts(a, "m1", "half") // it's lost, and wakes the view for the last time
	for range 8 {
		if after(maxRetry) != 1 {
			t.Fatal("not tried once after the longest wait")
		}
	}
	if n := after(maxRetry / 2); n != 0 {
		t.Error("tried", n, "times though it failed so often")
	}
	w.m.convs.box("b", false)
	if n := after(2 * maxRetry); n != 0 {
		t.Error("tried", n, "times in a closed box")
	}
	w.m.convs.box("b", true)
	e.r.Close()
	settle()
	if n := after(linger / 2); n != 0 {
		t.Error("tried", n, "times for nobody")
	}
	e = w.open(a)
	settle()
	if got := e.look(); got != "unread" {
		t.Fatal("before it can be read:", got)
	}
	fixed.Store(true)
	w.sees(e, "user:hi") // by the clock alone
}

// Claude Code's frames count from the first, though its session has no ID yet.
func TestViewsBeforeSession(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	record := w.m.convs.record
	var known atomic.Bool
	w.m.convs.record = func(ctx context.Context, k viewKey) (viewRecord, error) {
		if got, err := record(ctx, k); err != nil || known.Load() {
			return got, err
		}
		return viewRecord{harness: "claude"}, errors.New("no session")
	}
	w.m.convs.box("b", true)
	e := w.open(a)
	w.sees(e, "unread")
	w.starts(a, "m1", "first words")
	w.sees(e, "text:first words")
	if e.of != "" {
		t.Errorf("of the session %q, which nobody knows yet", e.of)
	}
	wipes := e.wipes
	known.Store(true)
	w.m.convs.changed(a)
	w.add(a, answerLine(1, "m1", "first words, and the last"))
	w.frame(a, "assistant", answerLine(1, "m1", "first words, and the last"))
	w.frame(a, "result", `{"type":"result"}`)
	// The words can come live, before the read that tells the session.
	until(t, "the session's words", func() bool {
		w.clock.move(500 * time.Millisecond)
		return e.look() == "text:first words, and the last" && e.of == "s-ba"
	})
	if e.wipes == wipes {
		t.Error("what came before the session was known wasn't sent again")
	}
}

// A file may be missing only until the first turn has ended, and never for a
// resumed agent.
func TestViewsRecordBegun(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	const result = `echo '{"type":"command_lifecycle","command_uuid":"0b5fc1de-3a77-4c0e-9d55-6f2a41b7e913","state":"started"}'; ` +
		`echo '{"type":"result","subtype":"success","is_error":false}'; `
	dir := f.agent(t, id, "a", "wait go; "+result+"wait quit")
	begun := func() bool {
		got, err := f.m.viewRecord(t.Context(), viewKey{box: id, agent: "a"})
		check(t, err)
		return got.begun
	}
	until(t, "ready", func() bool { return strings.HasPrefix(f.run(t, id, "a"), "ready") })
	if begun() {
		t.Error("begun before a turn ended")
	}
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	for end := time.Now().Add(5 * time.Second); !begun(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			var kinds string
			check(t, f.db.DB.QueryRow("SELECT coalesce(group_concat(kind||' '||decision||' '||process),'none') FROM box_events").Scan(&kinds))
			t.Fatal("events:", kinds, f.run(t, id, "a"))
		}
	}
	f.exec(t, "DELETE FROM box_events WHERE kind='result'")
	f.exec(t, "PRAGMA ignore_check_constraints=1") // a resume has columns of its own
	f.exec(t, "UPDATE box_starts SET operation='resume' WHERE agent='a'")
	if !begun() {
		t.Error("a resumed agent isn't begun")
	}
}
