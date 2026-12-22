package agentsock

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/herdrsock"
)

func socketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "agent")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c.(*net.UnixConn)
	}
	return conn(fds[0]), conn(fds[1])
}

// Messages, chat question labels and hints, and the Stop hook's last message
// reach the hub as the agent wrote them.
func TestSocketRelaysTokenShapedTextUnchanged(t *testing.T) {
	pid := claudeProcess(t)
	token := "sk-" + strings.Repeat("a", 40)
	server, client := socketPair(t)
	s := New(&fakeAnchors{processes: []herdrsock.Process{{PID: pid, Argv0: "claude", Name: "claude"}}})
	lastBody := make(chan string, 1)
	s.LastText = func(_ context.Context, _ agentwire.Attribution, _ string, body string) *agentwire.LastText {
		lastBody <- body
		return &agentwire.LastText{Key: "claude/s", Event: "1:0"}
	}
	peer := &peerConn{UnixConn: server}
	s.conns[1] = peer
	events := make(chan agentwire.Event, 8)
	go s.peer(t.Context(), peer, 1, pid, -1, &attribution{client: s.client}, func(v any) error {
		if event, ok := v.(agentwire.Event); ok {
			events <- event
		}
		return nil
	})
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	call := func(id uint64, op string, params, reply any) agentwire.Event {
		t.Helper()
		raw, _ := json.Marshal(params)
		if err := enc.Encode(agentwire.Request{ID: id, Op: op, Params: raw}); err != nil {
			t.Fatal(err)
		}
		var event agentwire.Event
		select {
		case event = <-events:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s was not relayed", op)
		}
		if event.ID != id || event.Op != op {
			t.Fatalf("relayed %+v", event)
		}
		ok, _ := json.Marshal(reply)
		if err := s.Reply(t.Context(), agentwire.Relay{Conn: 1, Frame: agentwire.Frame{ID: id, OK: ok}}); err != nil {
			t.Fatal(err)
		}
		var frame agentwire.Frame
		if err := dec.Decode(&frame); err != nil || frame.ID != id {
			t.Fatal(frame, err)
		}
		return event
	}
	if hello := call(1, "hello", agentwire.Hello{Version: 1, Client: "hook"}, agentwire.Identity{Chat: "on"}); hello.Who.Term != "t" {
		t.Fatalf("attribution %+v", hello.Who)
	}

	send := agentwire.Send{To: "owner", Body: "key " + token, Question: &agentwire.ChatQuestion{
		Question: "Use " + token + "?",
		Options:  []agentwire.ChatOption{{Label: token, Hint: "hint " + token}, {Label: "no"}},
	}}
	for i, op := range []string{"send", "ask"} {
		event := call(uint64(2+i), op, send, struct{}{})
		var got agentwire.Send
		if err := json.Unmarshal(event.Params, &got); err != nil || !reflect.DeepEqual(got, send) {
			t.Fatalf("%s: %+v %v", op, got, err)
		}
	}

	stop := agentwire.Hook{Event: "Stop", Input: agentwire.HookInput{SessionID: "s", LastAssistantMessage: "done " + token}}
	event := call(4, "hook", stop, struct{}{})
	var got agentwire.Hook
	if err := json.Unmarshal(event.Params, &got); err != nil || got.Input.LastAssistantMessage != stop.Input.LastAssistantMessage || got.LastText == nil {
		t.Fatalf("stop: %+v %v", got, err)
	}
	if body := <-lastBody; body != stop.Input.LastAssistantMessage {
		t.Fatalf("last text lookup used %q", body)
	}
}

// The coordinator, not the hook, says whether the dialog was open before a decision.
func TestDecisionAckReportsTheCoordinatorsScreenCheck(t *testing.T) {
	for _, shown := range []bool{true, false} {
		pid := claudeProcess(t)
		server, client := socketPair(t)
		s := New(&fakeAnchors{processes: []herdrsock.Process{{PID: pid, Argv0: "claude", Name: "claude"}}})
		peer := &peerConn{UnixConn: server, checkDecision: func(context.Context) (bool, error) { return shown, nil }}
		s.conns[1] = peer
		events := make(chan agentwire.Event, 8)
		go s.peer(t.Context(), peer, 1, pid, -1, &attribution{client: s.client}, func(v any) error {
			if event, ok := v.(agentwire.Event); ok {
				events <- event
			}
			return nil
		})
		enc, dec := json.NewEncoder(client), json.NewDecoder(client)
		var frame agentwire.Frame
		if err := enc.Encode(agentwire.Request{ID: 1, Op: "hello", Params: []byte(`{"v":1,"client":"hook"}`)}); err != nil {
			t.Fatal(err)
		}
		<-events
		if err := s.Reply(t.Context(), agentwire.Relay{Conn: 1, Frame: agentwire.Frame{ID: 1, OK: []byte("{}")}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Reply(t.Context(), agentwire.Relay{Conn: 1, Frame: agentwire.Frame{Push: "decide"}}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := dec.Decode(&frame); err != nil {
				t.Fatal(err)
			}
		}
		claim, _ := json.Marshal(agentwire.AskAck{Shown: !shown})
		if err := enc.Encode(agentwire.Request{ID: 2, Op: "ask.ack", Params: claim}); err != nil {
			t.Fatal(err)
		}
		var ack agentwire.AskAck
		if event := <-events; event.Op != "ask.ack" || json.Unmarshal(event.Params, &ack) != nil || ack.Shown != shown {
			t.Fatalf("relayed %+v, want shown=%v", event, shown)
		}
	}
}
