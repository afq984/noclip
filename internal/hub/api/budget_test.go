package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/testtranscript"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/coder/websocket"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLongConversationFrames(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "synthetic.jsonl")
			if e := os.WriteFile(path, testtranscript.LongTurn(agent), 0600); e != nil {
				t.Fatal(e)
			}
			svc := conv.Service{Path: path, Key: agent + "/00000000-0000-0000-0000-000000000000", Parser: claude.Parse, PV: claude.Version}
			if agent == "codex" {
				svc.Parser = codex.Parse
				svc.PV = codex.Version
			}
			svc.AgentMap = func() map[string]conv.AgentInfo {
				agents := map[string]conv.AgentInfo{}
				for i := 0; i < 3000; i++ {
					agents[fmt.Sprintf("call-%03d", i)] = conv.AgentInfo{AgentID: fmt.Sprintf("a%06x", i), Desc: strings.Repeat("synthetic subagent <>&", 100)}
				}
				return agents
			}
			// Build catch-up pages before dialing so fixture generation cannot
			// keep the client from reading WebSocket pings.
			header, err := svc.Header()
			if err != nil {
				t.Fatal(err)
			}
			cursor := transcript.Cursor{KeyH: transcript.KeyHash(svc.Key), PV: header.PV}
			var pages []conv.Reply
			for {
				page, err := svc.Since(cursor, conv.Budget{})
				if err != nil {
					t.Fatal(err)
				}
				pages = append(pages, page)
				cursor = page.Cursor
				if !page.More {
					break
				}
			}
			f := newAPI(t)
			enableBudgetChat(t, f)
			f.fake.Handler = func(_ context.Context, method string, params, out any) error {
				if method == "transcript.open" {
					return hubtest.Put(out, map[string]any{"stream": map[string]string{"key": svc.Key}})
				}
				raw, _ := json.Marshal(params)
				var p struct {
					Mode                         string
					Before                       transcript.Pos
					Cursor                       transcript.Cursor
					Budget                       conv.Budget
					Handle                       string
					Offset, Limit, EnvelopeBytes int
				}
				if e := json.Unmarshal(raw, &p); e != nil {
					return e
				}
				var v any
				var e error
				switch method {
				case "transcript.read":
					switch p.Mode {
					case "tail":
						v, e = svc.Tail(p.Budget)
					case "before":
						v, e = svc.Before(p.Before, p.Budget)
					case "since":
						v, e = svc.Since(p.Cursor, p.Budget)
					}
				case "transcript.fetch":
					v, e = svc.Fetch(p.Handle, p.Offset, p.Limit, p.EnvelopeBytes)
				}
				if e != nil {
					return e
				}
				return hubtest.Put(out, v)
			}
			stream := hubtest.NewStream()
			f.fake.WatchHandler = func(context.Context, string, any) (hub.Stream, error) { return stream, nil }
			c := connect(t, f, websocket.CompressionDisabled)
			c.SetReadLimit(64 << 10)
			send(t, c, map[string]any{"t": "conv.open", "id": "open", "m": "local", "key": svc.Key})
			var end string
			// Reading a page of this conversation alone takes seconds under the race
			// detector on a busy machine: it is all made anew for each call.
			const slow = 30 * time.Second
			for n := 0; ; n++ {
				if n > 1000 {
					t.Fatal("paging stuck")
				}
				page := readWithin(t, c, slow)
				if get[string](page, "t") != "conv.page" {
					t.Fatalf("unexpected reply: %s", page["t"])
				}
				raw, _ := json.Marshal(page)
				if len(raw) > 64<<10 {
					t.Fatalf("frame %d", len(raw))
				}
				if n == 0 {
					end = get[string](page, "cursor")
					if get[bool](page, "fromStart") {
						t.Fatal("expected partial turn")
					}
				}
				if get[bool](page, "fromStart") {
					break
				}
				send(t, c, map[string]any{"t": "conv.before", "id": fmt.Sprint(n), "m": "local", "key": svc.Key, "before": get[string](page, "start")})
			}
			// Coalescing must also count the hub envelope and union scoped metadata.
			for _, page := range pages {
				stream.Push(page)
			}
			for {
				page := readWithin(t, c, slow)
				if get[string](page, "t") != "conv.events" {
					t.Fatalf("watch failed: %s", page["t"])
				}
				raw, _ := json.Marshal(page)
				if len(raw) > 64<<10 {
					t.Fatal("watch overflow")
				}
				if get[string](page, "cursor") == end {
					break
				}
			}
		})
	}
}

func TestConversationEnvelopeAccounting(t *testing.T) {
	for _, typ := range []string{"conv.page", "conv.events", "conv.text"} {
		id, m, key := "0123456789abcdef", strings.Repeat("<>&", 100), "claude/00000000-0000-0000-0000-000000000000"
		page := map[string]any{"events": []any{}, "agents": map[string]any{"call": map[string]string{"agentId": "a123456"}}}
		before, _ := json.Marshal(page)
		page["t"], page["re"], page["m"], page["key"] = typ, id, m, key
		after, _ := json.Marshal(page)
		if len(after)-len(before) != convEnvelopeBytes(id, m, key, typ) {
			t.Fatal("envelope size mismatch")
		}
		if convEnvelopeBytes(id, "local", key, typ) > 1024 {
			t.Fatal("default margin insufficient")
		}
	}
}
