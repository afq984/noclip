package transport_test

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/testbin"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transport"
	"os"
	"testing"
	"time"
)

func TestV2SelectionAndGracefulChannelCancellation(t *testing.T) {
	coord := testbin.RequireBinary(t, "NOCLIP_COORD_BIN")
	m := testherdr.New(t)
	m.Replay(t, "answer\r\n──────────\r\n❯ \r\n──────────\r\nfooter\r\n")
	m.Report(t, "claude", "idle")
	prefix := append([]string{"/usr/bin/env", "-i"}, m.Env...)
	prefix = append(prefix, "/bin/sh", "-c")
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := transport.Config{Prefix: prefix, Binaries: map[string]string{"linux/amd64": coord, "linux/arm64": "/not-the-selected-architecture"}, Args: []string{"--herdr-session", "v2"}}
	c, boot, e := transport.Connect(lifetime, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if !boot.Uploaded || boot.Platform != "Linux x86_64" {
		t.Fatal(boot)
	}
	var hello coordapi.Hello
	for _, offered := range [][]int{{1}, {2}, {1, 2}} {
		if e = c.Call(context.Background(), "hello", map[string]any{"protocols": offered}, &hello); e == nil {
			t.Fatal("negotiation without protocol 3 accepted:", offered)
		}
	}
	second, boot, e := transport.Connect(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if boot.Uploaded {
		t.Fatal("architecture-selected cache was not reused")
	}
	second.Close()
	var frame coordapi.CFrame
	if e = c.Call(context.Background(), "screen.read", coordapi.ScreenReadParams{Terminal: m.Terminal}, &frame); e != nil {
		t.Fatal(e)
	}
	result := make(chan struct {
		r coordapi.SendResult
		e error
	}, 1)
	go func() {
		var r coordapi.SendResult
		e := c.Call(context.Background(), "input.send", coordapi.SendParams{Terminal: m.Terminal, SendID: "graceful", Agent: "claude", Op: "keys", Stable: frame.Stable, Keys: []string{"1"}}, &r)
		result <- struct {
			r coordapi.SendResult
			e error
		}{r, e}
	}()
	testherdr.Wait(t, func() bool { b, _ := os.ReadFile(m.Input); return string(b) == "1" })
	start := time.Now()
	cancel()
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	reply := <-result
	if reply.e != nil || reply.r.Outcome != "delivered" {
		b, _ := json.Marshal(reply.r)
		t.Fatalf("typed input interrupted: %s %v", b, reply.e)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("Close returned before post-key verification")
	}
}
