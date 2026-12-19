package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/testherdr"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

type session struct {
	enc    *json.Encoder
	frames chan proto.Frame
	done   chan error
	write  *io.PipeWriter
	read   *io.PipeReader
}

func startServer(t *testing.T, s *server) *session {
	t.Helper()
	in, w := io.Pipe()
	r, out := io.Pipe()
	s.writer = proto.Writer{Encoder: json.NewEncoder(out)}
	s.active = map[string]context.CancelFunc{}
	s.screenChecks = make(chan coordapi.AgentScreenCheck, 64)
	v := &session{enc: json.NewEncoder(w), frames: make(chan proto.Frame, 128), done: make(chan error, 1), write: w, read: r}
	go func() { v.done <- s.serve(t.Context(), in); out.Close() }()
	go func() {
		defer close(v.frames)
		dec := json.NewDecoder(r)
		for {
			var f proto.Frame
			if dec.Decode(&f) != nil {
				return
			}
			v.frames <- f
		}
	}()
	t.Cleanup(func() {
		w.Close()
		r.Close()
		select {
		case e := <-v.done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(12 * time.Second):
			t.Error("server failed to close")
		}
	})
	return v
}
func (v *session) request(t *testing.T, id, method string, p any) {
	t.Helper()
	if e := v.enc.Encode(proto.Request{ID: id, Method: method, Params: proto.JSON(p)}); e != nil {
		t.Fatal(e)
	}
}
func (v *session) until(t *testing.T, match func(proto.Frame) bool) proto.Frame {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case f, ok := <-v.frames:
			if !ok {
				t.Fatal("coordinator EOF")
			}
			if f.Error != nil {
				t.Fatalf("frame %+v: %v", f, f.Error)
			}
			if match(f) {
				return f
			}
		case <-timer.C:
			t.Fatal("coordinator frame timeout")
		}
	}
}
func TestV2HelloAndDebugGating(t *testing.T) {
	s := &server{build: "test"}
	v := startServer(t, s)
	// A hub from before protocol 3 offers only 2 and is refused.
	for i, params := range []map[string]any{{"protocols": []int{1, 2}}, {"protocols": []int{2}}, {"protocol": 2}} {
		id := fmt.Sprint("older", i)
		v.request(t, id, "hello", params)
		select {
		case f := <-v.frames:
			if f.ID != id || f.Error == nil || f.Error.Code != "incompatible_protocol" || f.Error.Message != "requires protocol 3" {
				t.Fatal(params, f)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("hello timeout")
		}
	}
	v.request(t, "hello", "hello", map[string]any{"protocols": []int{2, proto.Version}})
	f := v.until(t, func(f proto.Frame) bool { return f.ID == "hello" })
	var hello coordapi.Hello
	if e := json.Unmarshal(f.Result, &hello); e != nil || hello.Protocol != 3 || hello.Profiles == "" || len(hello.Parsers) != 2 || hello.Arch == "" {
		t.Fatal(hello, e)
	}
	for _, method := range []string{"herdr.call", "herdr.watch", "file.tail"} {
		v.request(t, method, method, struct{}{})
		select {
		case f := <-v.frames:
			if f.Error == nil || f.Error.Code != "forbidden" {
				t.Fatal(f)
			}
		case <-time.After(time.Second):
			t.Fatal("debug gate timeout")
		}
	}
	v.request(t, "old", "hello", map[string]int{"protocol": 1})
	f = <-v.frames
	if f.Error == nil || f.Error.Code != "incompatible_protocol" {
		t.Fatal(f)
	}
}
func TestV2IsolatedHerdrStreams(t *testing.T) {
	m := testherdr.New(t)
	t.Setenv("HOME", m.Home)
	t.Setenv("XDG_RUNTIME_DIR", m.Home+"/runtime_dir")
	b, e := os.ReadFile("../../testdata/collie/codex/exec-two.txt")
	if e != nil {
		t.Fatal(e)
	}
	m.Replay(t, string(b))
	m.Report(t, "codex", "working")
	v := startServer(t, &server{client: m.Client})
	v.request(t, "agents", "agents.watch", struct{}{})
	snapshot := v.until(t, func(f proto.Frame) bool { return f.Stream == "agents" })
	var first coordapi.AgentsEvent
	if e = json.Unmarshal(snapshot.Data, &first); e != nil || first.Type != "snapshot" || len(first.Agents) != 1 || first.Agents[0].Dialog != nil {
		t.Fatal(first, e)
	}
	m.Report(t, "codex", "blocked")
	f := v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"status":"blocked"`)
	})
	var blocked coordapi.AgentsEvent
	json.Unmarshal(f.Data, &blocked)
	if blocked.Agent.Dialog == nil || !blocked.Agent.Dialog.Parsed || blocked.Agent.StateSeq == 0 {
		t.Fatal(blocked)
	}
	// A hold ending must get a current observation even when nothing changed.
	v.request(t, "check", "agents.check_screen", coordapi.AgentScreenCheck{Terminal: m.Terminal, ID: "ended-hold"})
	f = v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"screenCheck":"ended-hold"`)
	})
	var checked coordapi.AgentsEvent
	json.Unmarshal(f.Data, &checked)
	if checked.Agent.Dialog == nil || checked.Agent.Dialog.Exact != blocked.Agent.Dialog.Exact ||
		checked.Agent.Dialog.Hash != blocked.Agent.Dialog.Hash || checked.Agent.ScreenClear {
		t.Fatalf("unchanged on-screen dialog not re-sent: %+v", checked.Agent)
	}
	// A blocked dialog is re-read without requiring a herdr status event.
	changed := strings.ReplaceAll(string(b), "following command?", "following command?") // Preserve grammar; change the subject only.
	changed = strings.ReplaceAll(changed, "$ ", "$ changed ")
	m.Paint(t, changed)
	oldHash := blocked.Agent.Dialog.Hash
	f = v.until(t, func(f proto.Frame) bool {
		if f.Stream != "agents" {
			return false
		}
		var ev coordapi.AgentsEvent
		json.Unmarshal(f.Data, &ev)
		return ev.Agent != nil && ev.Agent.Dialog != nil && ev.Agent.Dialog.Hash != oldHash
	})
	var next coordapi.AgentsEvent
	json.Unmarshal(f.Data, &next)
	v.request(t, "read", "screen.read", coordapi.TerminalParams{Terminal: m.Terminal})
	f = v.until(t, func(f proto.Frame) bool { return f.ID == "read" })
	var frame coordapi.CFrame
	json.Unmarshal(f.Result, &frame)
	if frame.Analysis.Dialog == nil || frame.Analysis.Dialog.Hash != next.Agent.Dialog.Hash || len(frame.Styles) < 2 {
		t.Fatal(frame)
	}
	v.request(t, "screen", "screen.watch", coordapi.TerminalParams{Terminal: m.Terminal, IntervalMS: 5000})
	v.until(t, func(f proto.Frame) bool { return f.Stream == "screen" })
	// The next screen update must be prompted by status, before the 5 s poll.
	m.Paint(t, "\x1b[31ma new live screen\x1b[0m\r\n")
	start := time.Now()
	m.Report(t, "codex", "idle")
	f = v.until(t, func(f proto.Frame) bool {
		return f.Stream == "screen" && strings.Contains(string(f.Data), "a new live screen")
	})
	if time.Since(start) > 3*time.Second {
		t.Fatal("status read waited for poll")
	}
	m.Report(t, "codex", "working")
	v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"status":"working"`)
	})
	m.Report(t, "codex", "idle")
	f = v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"status":"idle"`)
	})
	var ended coordapi.AgentsEvent
	json.Unmarshal(f.Data, &ended)
	if ended.Agent.CompletionSeq <= first.Agents[0].CompletionSeq || ended.Agent.Dialog != nil {
		t.Fatal("turn-end sequence missing", ended.Agent)
	}
	m.Report(t, "codex", "blocked")
	f = v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"status":"blocked"`)
	})
	var unknown coordapi.AgentsEvent
	json.Unmarshal(f.Data, &unknown)
	if unknown.Agent.Dialog == nil || unknown.Agent.Dialog.Parsed || unknown.Agent.Dialog.Hash == "" {
		t.Fatal("unparsed fallback missing", unknown.Agent)
	}
	composer, err := os.ReadFile("../../testdata/collie/codex/empty.txt")
	if err != nil {
		t.Fatal(err)
	}
	m.Paint(t, string(composer))
	m.Report(t, "codex", "idle")
	f = v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"screenClear":true`)
	})
	var cleared coordapi.AgentsEvent
	json.Unmarshal(f.Data, &cleared)
	if cleared.Agent.ScreenCheck != "ended-hold" || cleared.Agent.Dialog != nil {
		t.Fatalf("fresh composer read did not confirm the ended prompt: %+v", cleared.Agent)
	}
	// A modal can become visible before herdr reports a block.
	m.Report(t, "codex", "working")
	v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"status":"working"`)
	})
	m.Paint(t, string(b))
	v.request(t, "next-check", "agents.check_screen", coordapi.AgentScreenCheck{Terminal: m.Terminal, ID: "next-hold"})
	f = v.until(t, func(f proto.Frame) bool {
		return f.Stream == "agents" && strings.Contains(string(f.Data), `"screenCheck":"next-hold"`)
	})
	var visible coordapi.AgentsEvent
	json.Unmarshal(f.Data, &visible)
	if visible.Agent.Status != "blocked" || visible.Agent.Dialog == nil || visible.Agent.ScreenClear {
		t.Fatalf("working status hid a visible modal: %+v", visible.Agent)
	}
	v.request(t, "stop-screen", "cancel", map[string]string{"id": "screen"})
	v.until(t, func(f proto.Frame) bool { return f.Stream == "screen" && f.Done })
	v.request(t, "stop-agents", "cancel", map[string]string{"id": "agents"})
	v.until(t, func(f proto.Frame) bool { return f.Stream == "agents" && f.Done })
}

func TestScreenWatchStopsPolling(t *testing.T) {
	m := testherdr.New(t)
	m.Replay(t, "hello\r\n")
	m.Report(t, "codex", "idle")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	received := make(chan coordapi.CFrame, 8)
	go func() {
		done <- (&server{client: m.Client}).watchScreen(ctx, coordapi.TerminalParams{Terminal: m.Terminal, IntervalMS: 250}, func(v any) error { received <- v.(coordapi.CFrame); return nil })
	}()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("initial screen missing")
	}
	m.Paint(t, "after poll\r\n")
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("hash polling missed update")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watch outlived cancellation")
	}
	// With the watch gone, closing herdr cannot trigger any more callbacks.
	m.Paint(t, "closed watch\r\n")
	select {
	case <-received:
		t.Fatal("screen callback after cancellation")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestV2EOFStopsStreams(t *testing.T) {
	m := testherdr.New(t)
	m.Replay(t, "hello\r\n")
	m.Report(t, "codex", "idle")
	v := startServer(t, &server{client: m.Client})
	v.request(t, "screen", "screen.watch", coordapi.TerminalParams{Terminal: m.Terminal})
	v.until(t, func(f proto.Frame) bool { return f.Stream == "screen" })
	v.write.Close()
	select {
	case e := <-v.done:
		if e != nil {
			t.Fatal(e)
		}
		v.done <- nil
	case <-time.After(time.Second):
		t.Fatal("EOF leaked screen watch")
	}
}

func TestWatchFallbackExactOnStatusOnlyChange(t *testing.T) {
	m := testherdr.New(t)
	m.Replay(t, "unrecognized dialog\r\n")
	m.Report(t, "codex", "working")
	v := startServer(t, &server{client: m.Client})
	v.request(t, "screen", "screen.watch", coordapi.TerminalParams{Terminal: m.Terminal, IntervalMS: 5000})
	f := v.until(t, func(f proto.Frame) bool { return f.Stream == "screen" })
	var before coordapi.CFrame
	json.Unmarshal(f.Data, &before)
	if before.DialogExact != "" {
		t.Fatal(before)
	}
	m.Report(t, "codex", "blocked")
	f = v.until(t, func(f proto.Frame) bool { return f.Stream == "screen" })
	var after coordapi.CFrame
	json.Unmarshal(f.Data, &after)
	if after.Hash != before.Hash || after.DialogExact != after.Hash || after.Analysis.Dialog == nil || after.Analysis.Dialog.Parsed {
		t.Fatal(after)
	}
}
