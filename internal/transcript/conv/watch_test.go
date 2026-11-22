package conv

import (
	"context"
	"github.com/afq984/noclip/internal/transcript"
	"os"
	"path/filepath"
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
	r.Redactor = transcript.Identity{}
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
