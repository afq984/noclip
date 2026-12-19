package conv

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/transcript"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchIdleMinuteReadsAndAppend(t *testing.T) {
	r, home, _ := fixtureResolver(t, "sh")
	path := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	put(t, path, "{}\n")
	f, e := os.OpenFile(path, os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Seek(33<<20, 0); e != nil {
		t.Fatal(e)
	}
	f.WriteString("\n" + `{"type":"user","message":{"content":"last"}}` + "\n")
	f.Close()
	old, e := r.Service(r.ByKey("claude/" + sid)).Tail(Budget{Turns: 1})
	if e != nil {
		t.Fatal(e)
	}
	var reads atomic.Int64
	r.readBytes = func(n int64) { reads.Add(n) }
	clock := &fakeClock{ticks: map[time.Duration]*fakeTicker{}}
	out := make(chan any, 8)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- r.Watch(ctx, "claude/"+sid, old.Cursor, clock, func(v any) error { out <- v; return nil })
	}()
	select {
	case <-out:
	case <-time.After(time.Second):
		t.Fatal("initial reply")
	}
	reads.Store(0)
	for tick := 0; tick < 120; tick++ {
		clock.tick(500 * time.Millisecond)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("idle minute read %d transcript bytes", n)
	}
	f, e = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	f.WriteString(`{"type":"user","message":{"content":"new"}}` + "\n")
	f.Close()
	clock.tick(500 * time.Millisecond)
	select {
	case v := <-out:
		page := v.(Reply)
		if len(page.Events) != 1 || page.Events[0].User == nil || page.Events[0].User.Text != "new" || page.Reset != nil {
			t.Fatal(page)
		}
	case <-time.After(time.Second):
		t.Fatal("append missed after idle")
	}
	if n := reads.Load(); n > 100<<10 {
		t.Fatalf("append read %d transcript bytes", n)
	}
	cancel()
	<-done
}

type fakeTicker struct{ ch chan time.Time }

func (f *fakeTicker) C() <-chan time.Time { return f.ch }
func (f *fakeTicker) Stop()               {}

type fakeClock struct {
	mu    sync.Mutex
	ticks map[time.Duration]*fakeTicker
}

func (f *fakeClock) Ticker(d time.Duration) Ticker {
	f.mu.Lock()
	defer f.mu.Unlock()
	tick := &fakeTicker{make(chan time.Time, 1)}
	f.ticks[d] = tick
	return tick
}
func (f *fakeClock) tick(d time.Duration) {
	f.mu.Lock()
	tick := f.ticks[d]
	f.mu.Unlock()
	tick.ch <- time.Time{}
}
func TestWatchMoved(t *testing.T) {
	r, home, proc := fixtureResolver(t, "claude")
	session(t, home, proc, sid, 100)
	put(t, filepath.Join(home, ".claude/projects/p", sid+".jsonl"), "{}\n")
	put(t, filepath.Join(home, ".claude/projects/p", sid2+".jsonl"), "{}\n")
	r.Panes = func(context.Context) ([]Pane, error) { return []Pane{{ID: "pane", Agent: "claude"}}, nil }
	old, _ := r.Service(r.ByKey("claude/" + sid)).Tail(Budget{})
	clock := &fakeClock{ticks: map[time.Duration]*fakeTicker{}}
	out := make(chan any, 8)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- r.Watch(ctx, "claude/"+sid, old.Cursor, clock, func(v any) error { out <- v; return nil })
	}()
	select {
	case v := <-out:
		if v.(Reply).Liveness.State != "live" {
			t.Fatal(v)
		}
	case <-time.After(time.Second):
		t.Fatal("initial reply")
	}
	session(t, home, proc, sid2, 100)
	clock.tick(2 * time.Second)
	select {
	case v := <-out:
		move, ok := v.(Moved)
		if !ok || move.Key != "claude/"+sid2 {
			t.Fatal(v)
		}
	case <-time.After(time.Second):
		t.Fatal("moved reply")
	}
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}
func TestWatchAppendAndCancel(t *testing.T) {
	r, home, _ := fixtureResolver(t, "sh")
	path := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	put(t, path, "{}\n")
	old, _ := r.Service(r.ByKey("claude/" + sid)).Tail(Budget{})
	clock := &fakeClock{ticks: map[time.Duration]*fakeTicker{}}
	out := make(chan any, 8)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		done <- r.Watch(ctx, "claude/"+sid, old.Cursor, clock, func(v any) error { out <- v; return nil })
	}()
	<-out
	put(t, path, "{}\n{\"type\":\"user\",\"message\":{\"content\":\"new\"}}\n")
	clock.tick(500 * time.Millisecond)
	select {
	case v := <-out:
		page := v.(Reply)
		if len(page.Events) != 1 || page.Events[0].Kind != "user" || page.Cursor.Off <= old.Cursor.Off {
			t.Fatal(page)
		}
	case <-time.After(time.Second):
		t.Fatal("append reply")
	}
	cancel()
	select {
	case e := <-done:
		if e != context.Canceled {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel")
	}
}
func TestWatchStaleSuppressesText(t *testing.T) {
	r, home, proc := fixtureResolver(t, "claude")
	session(t, home, proc, sid, 100)
	path := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	put(t, path, "{}\n")
	r.Panes = func(context.Context) ([]Pane, error) { return []Pane{{ID: "p", Agent: "claude"}}, nil }
	var agent atomic.Value
	agent.Store("claude")
	r.ProcessInfo = func(context.Context, string) ([]Process, error) {
		return []Process{{PID: 42, Name: agent.Load().(string)}}, nil
	}
	old, _ := r.Service(r.ByKey("claude/" + sid)).Tail(Budget{})
	clock := &fakeClock{ticks: map[time.Duration]*fakeTicker{}}
	out := make(chan any, 8)
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- r.Watch(ctx, "claude/"+sid, old.Cursor, clock, func(v any) error { out <- v; return nil })
	}()
	<-out
	agent.Store("codex")
	clock.tick(2 * time.Second)
	select {
	case v := <-out:
		page := v.(Reply)
		if page.Liveness.State != "stale" || len(page.Events) != 0 {
			t.Fatal(page)
		}
	case <-time.After(time.Second):
		t.Fatal("missing stale")
	}
	put(t, path, "{}\n{\"type\":\"user\",\"message\":{\"content\":\"held while stale\"}}\n")
	agent.Store("claude")
	clock.tick(2 * time.Second)
	select {
	case v := <-out:
		page := v.(Reply)
		if page.Liveness.State != "live" || len(page.Events) != 1 {
			t.Fatal(page)
		}
	case <-time.After(time.Second):
		t.Fatal("missing recovered text")
	}
	cancel()
	<-done
}

// legacyCursor writes c in the older seven-field form and decodes it the way
// transcript.read and transcript.watch decode their params.
func legacyCursor(t *testing.T, c transcript.Cursor) transcript.Cursor {
	t.Helper()
	raw := fmt.Sprintf(`{"cursor":"c2:%08x:%s:%s:identity1:%d:%08x"}`, c.KeyH, c.Gen, c.PV, c.Off, c.Anchor)
	var p struct {
		Cursor transcript.Cursor `json:"cursor"`
	}
	if e := json.Unmarshal([]byte(raw), &p); e != nil || !p.Cursor.Legacy {
		t.Fatal(raw, p.Cursor, e)
	}
	return p.Cursor
}

func TestLegacyCursorResetsToFreshTail(t *testing.T) {
	r, home, _ := fixtureResolver(t, "sh")
	key := "claude/" + sid
	path := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	put(t, path, `{"type":"user","message":{"content":"first"}}`+"\n"+`{"type":"user","message":{"content":"last"}}`+"\n")
	svc := r.Service(r.ByKey(key))
	tail, e := svc.Tail(Budget{})
	if e != nil {
		t.Fatal(e)
	}
	// The legacy cursor matches the stream in every other field.
	old := legacyCursor(t, tail.Cursor)
	check := func(what string, got Reply) {
		t.Helper()
		if got.Reset == nil || got.Reset.Reason != "version" || got.Cursor != tail.Cursor || got.Cursor.Legacy || len(got.Events) != len(tail.Events) {
			t.Fatalf("%s: %+v", what, got)
		}
		if s := got.Cursor.String(); !strings.HasPrefix(s, "c3:") {
			t.Fatalf("%s: cursor %s", what, s)
		}
	}
	read, e := svc.Since(old, Budget{})
	if e != nil {
		t.Fatal(e)
	}
	check("read", read)

	clock := &fakeClock{ticks: map[time.Duration]*fakeTicker{}}
	out := make(chan any, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = r.Watch(ctx, key, old, clock, func(v any) error { out <- v; return nil }) }()
	select {
	case v := <-out:
		check("watch", v.(Reply))
	case <-time.After(time.Second):
		t.Fatal("initial watch reply")
	}

	// Without a transcript file the reply is empty, still with a version reset
	// and a current cursor.
	empty := svc.Empty(old)
	if empty.Reset == nil || empty.Reset.Reason != "version" || empty.Cursor.Legacy || empty.Cursor.Off != 0 || len(empty.Events) != 0 {
		t.Fatalf("empty: %+v", empty)
	}
	// A pending session can change the open key while the client keeps its
	// cursor. With no file, the reset is foreign and the new cursor belongs to
	// the requested stream, so its watch can start.
	other := "claude/22222222-2222-2222-2222-222222222222"
	pending := r.Service(r.ByKey(other))
	if pending.Path != "" {
		t.Fatal("pending session has a file")
	}
	moved := pending.Empty(old)
	if moved.Reset == nil || moved.Reset.Reason != "foreign" || moved.Cursor.Legacy || moved.Cursor.KeyH != transcript.KeyHash(other) || moved.Cursor.Off != 0 {
		t.Fatalf("foreign empty: %+v", moved)
	}
	watched := make(chan any, 1)
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- r.Watch(ctx, other, moved.Cursor, &fakeClock{ticks: map[time.Duration]*fakeTicker{}}, func(v any) error { watched <- v; return nil })
	}()
	select {
	case v := <-watched:
		if page := v.(Reply); page.Reset != nil || page.Cursor != moved.Cursor {
			t.Fatalf("watch from the new cursor: %+v", page)
		}
	case e := <-watchErr:
		t.Fatal("watch refused the new cursor:", e)
	case <-time.After(time.Second):
		t.Fatal("watch from the new cursor did not reply")
	}
	// A current cursor resumes without a reset.
	if got, e := svc.Since(tail.Cursor, Budget{}); e != nil || got.Reset != nil {
		t.Fatal(got.Reset, e)
	}
}
