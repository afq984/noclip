package boxes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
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
	end    int64
	row    int
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, clock: &movedClock{now: time.Unix(1e9, 0), timers: map[chan time.Time]time.Time{}},
		files: map[string]string{}, recs: map[viewKey]viewRecord{}, reads: map[string]int{}, hang: map[string]chan struct{}{}}
	ctx, cancel := context.WithCancel(context.Background())
	w.m = &Manager{ctx: ctx, cancel: cancel}
	w.m.convs = newConvs(w.record, w.read)
	w.m.convs.clock = w.clock
	t.Cleanup(w.close)
	return w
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
	case <-time.After(5 * time.Second):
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
	return got, nil
}

func (w *world) read(ctx context.Context, box, session string, v *claude.View) (bool, bool, error) {
	w.mu.Lock()
	hang := w.hang[box]
	w.reads[box]++
	w.mu.Unlock()
	if hang != nil {
		select {
		case <-hang:
		case <-ctx.Done():
			return false, false, ctx.Err()
		}
	}
	w.mu.Lock()
	file, broken := w.files[session], w.broken
	w.mu.Unlock()
	if broken {
		return false, false, errors.New("broken")
	}
	return v.Refresh(ctx, func(off, n int64) (claude.Range, error) {
		off = min(off, int64(len(file)))
		return claude.Range{ID: "1:2", Size: int64(len(file)), Data: []byte(file[off:min(off+n, int64(len(file)))])}, nil
	})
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
	w.recs[viewKey{box, agent}] = viewRecord{session: "s-" + box + agent, run: "r-" + agent}
	return AgentRun{box, agent, "r-" + agent}
}

func (w *world) add(a AgentRun, line string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files["s-"+a.Box+a.Agent] += line + "\n"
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
	e.state = u.State
	if u.Whole {
		e.have, e.gen = map[int64]conv.Entry{}, u.Gen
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
	if entries, fromStart, ok := e.r.Before(id); !ok || !fromStart || len(entries) != 1 {
		t.Error("before:", entries, fromStart, ok)
	}
	if x, ok := e.r.Entry(id); !ok || x.ID != id {
		t.Error("entry:", x, ok)
	}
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
	w.recs[viewKey{"b", "a"}] = viewRecord{session: "s-ba", run: "r-a", exited: true}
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

// A view goes with its last reader, and its goroutine with it.
func TestViewsClose(t *testing.T) {
	w := newWorld(t)
	a := w.agent("b", "a")
	w.m.convs.box("b", true)
	w.add(a, promptLine(1, "hi"))
	settle()
	running := runtime.NumGoroutine()
	one, two := w.open(a), w.open(a)
	w.sees(one, "user:hi")
	w.sees(two, "user:hi")
	one.r.Close()
	one.r.Close()
	w.starts(a, "m1", "more")
	w.sees(two, "user:hi|text:more")
	select {
	case <-one.r.News():
		t.Error("told after Close")
	default:
	}
	two.r.Close()
	until(t, "the view and its goroutine to go", func() bool {
		w.m.convs.mu.Lock()
		defer w.m.convs.mu.Unlock()
		return len(w.m.convs.views) == 0 && runtime.NumGoroutine() <= running
	})
	w.sees(w.open(a), "user:hi")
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

// After /clear the run's frames are another session's: none reaches the view,
// which is built again from the old file, though a read of it is under way.
func TestViewsMoved(t *testing.T) {
	for _, how := range []string{"frame", "record"} {
		t.Run(how, func(t *testing.T) {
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
			if how == "frame" {
				w.frame(a, "conversation_reset", `{"type":"conversation_reset"}`)
			} else {
				w.mu.Lock()
				w.recs[viewKey{"b", "a"}] = viewRecord{session: "s-ba", run: "r-a", moved: true}
				w.mu.Unlock()
				w.m.convs.changed(a)
			}
			settle()
			w.starts(a, "m2", "another session's")
			w.mu.Lock()
			delete(w.hang, "b")
			w.mu.Unlock()
			close(hang)
			w.sees(e, "user:hi")
		})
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
