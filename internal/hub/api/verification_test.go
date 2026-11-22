package api

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/proto"
	"github.com/coder/websocket"
	"strings"
	"testing"
	"time"
)

func TestWebsocketVerificationAndResendGate(t *testing.T) {
	f := newAPI(t)
	f.fake.Handler = func(context.Context, string, any, any) error { return errors.New("lost") }
	c := connect(t, f, websocket.CompressionContextTakeover)
	send(t, c, map[string]any{"t": "resume", "id": "resume", "agents": map[string]any{}, "sends": map[string]any{}})
	until(t, c, "agents.snapshot")
	send(t, c, map[string]any{"t": "send", "id": "original", "rid": "wire-original", "m": "local", "term": "t1", "kind": "text", "aim": map[string]any{"conv": "claude/session", "dialog": nil, "lastPrompt": nil}, "payload": map[string]any{"text": "private content"}})
	for {
		s := until(t, c, "send.state")
		if get[string](s, "state") == "done" {
			if get[string](s, "verification") != "pending" {
				t.Fatal(s)
			}
			break
		}
	}
	f.s.Queue.VerifyWait = func(context.Context, time.Duration) error { return nil }
	f.fake.Handler = func(context.Context, string, any, any) error { return &proto.Error{Code: "in_progress"} }
	if e := f.s.Queue.Reconcile(context.Background(), "local"); e != nil {
		t.Fatal(e)
	}
	send(t, c, map[string]any{"t": "send", "id": "bypass", "rid": "wire-duplicate", "m": "local", "term": "t1", "kind": "text", "resendOf": "wire-original", "aim": map[string]any{"conv": "claude/session", "dialog": nil, "lastPrompt": nil}, "payload": map[string]any{"text": "private content"}})
	err := until(t, c, "err")
	if get[string](err, "code") != "verification_required" {
		t.Fatal(err)
	}
	f.fake.Handler = func(_ context.Context, _ string, _ any, out any) error {
		return hubtest.Put(out, coordapi.VerifyResult{Found: true, PromptID: "4:0"})
	}
	send(t, c, map[string]any{"t": "send.verify", "id": "check", "rid": "wire-original"})
	for {
		s := until(t, c, "send.state")
		if get[string](s, "outcome") == "delivered" {
			if get[string](s, "rid") != "wire-original" {
				t.Fatal(s)
			}
			break
		}
	}
	if f.fake.Count("input.send") != 1 {
		t.Fatal("wire request duplicated input")
	}
}

func TestVerificationGateSurvivesOutboundDetailBudget(t *testing.T) {
	o := &outbound{wake: make(chan struct{}, 1)}
	o.push(map[string]any{"t": "send.state", "rid": "original", "m": strings.Repeat("m", 200), "term": strings.Repeat("t", 200), "kind": "text", "version": 1, "state": "done", "outcome": "unknown", "verification": "exhausted", "detail": map[string]string{"key": strings.Repeat("x", 500)}}, 0)
	item, ok := o.pop()
	if !ok {
		t.Fatal("state dropped")
	}
	var m map[string]json.RawMessage
	json.Unmarshal(item.data, &m)
	if get[string](m, "verification") != "exhausted" || len(item.data) > 300 {
		t.Fatal(string(item.data))
	}
}
