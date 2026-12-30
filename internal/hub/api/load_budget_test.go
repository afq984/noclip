package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/testtranscript"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/coder/websocket"
)

const (
	budgetFixtureAt = 1795852800000
	budgetConvKey   = "claude/1c499ed3-0627-47a7-93b3-322a87ac7730"
)

type budgetSocket struct {
	*websocket.Conn
	wire bytes.Buffer
	raw  []int
}

type recordedReadConn struct {
	net.Conn
	record *bytes.Buffer
}

func (c recordedReadConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.record.Write(p[:n])
	return n, err
}

func openBudgetSocket(t *testing.T, f *apiFixture) *budgetSocket {
	t.Helper()
	s := &budgetSocket{raw: []int{0}} // authenticateFixture reads hello outside all load budgets.
	dialer := &net.Dialer{}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return recordedReadConn{c, &s.wire}, nil
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	c, response, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/v1/ws",
		&websocket.DialOptions{
			HTTPClient:      &http.Client{Transport: transport},
			Subprotocols:    []string{"hub.v1"},
			CompressionMode: websocket.CompressionContextTakeover,
			HTTPHeader:      http.Header{"Origin": []string{"https://hub.test"}},
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	if !strings.Contains(response.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		t.Fatal("hub did not negotiate permessage-deflate")
	}
	s.Conn = c
	c.SetReadLimit(128 << 10)
	authenticateFixture(t, f, c)
	return s
}

func (s *budgetSocket) receive(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	kind, b, err := s.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var msg map[string]json.RawMessage
	if kind != websocket.MessageText || json.Unmarshal(b, &msg) != nil || get[string](msg, "t") == "err" {
		t.Fatalf("unexpected message: %.500s", b)
	}
	s.raw = append(s.raw, len(b))
	return msg
}

func (s *budgetSocket) receiveUntil(t *testing.T, kind string) map[string]json.RawMessage {
	t.Helper()
	for range 512 {
		if msg := s.receive(t); get[string](msg, "t") == kind {
			return msg
		}
	}
	t.Fatalf("missing %s", kind)
	return nil
}

// Count the server's actual data frames, including WebSocket headers and
// continuation frames. The HTTP upgrade and control frames carry no load data.
func (s *budgetSocket) check(t *testing.T, start, capBytes int) {
	t.Helper()
	_, wire, ok := bytes.Cut(s.wire.Bytes(), []byte("\r\n\r\n"))
	if !ok {
		t.Fatal("missing WebSocket upgrade")
	}
	msgIndex, jsonBytes, wireBytes := 0, 0, 0
	compressed := false
	for msgIndex < len(s.raw) {
		if len(wire) < 2 || wire[1]&0x80 != 0 {
			t.Fatal("expected an unmasked server frame")
		}
		header, length := 2, uint64(wire[1]&0x7f)
		switch length {
		case 126:
			header = 4
			if len(wire) >= header {
				length = uint64(binary.BigEndian.Uint16(wire[2:header]))
			}
		case 127:
			header = 10
			if len(wire) >= header {
				length = binary.BigEndian.Uint64(wire[2:header])
			}
		}
		if len(wire) < header || length > uint64(len(wire)-header) {
			t.Fatal("incomplete server frame")
		}
		frameBytes := header + int(length)
		if wire[0]&0x08 == 0 { // Text or continuation frame.
			if msgIndex >= start {
				wireBytes += frameBytes
				compressed = compressed || wire[0]&0x40 != 0
			}
			if wire[0]&0x80 != 0 {
				if msgIndex >= start {
					jsonBytes += s.raw[msgIndex]
				}
				msgIndex++
			}
		}
		wire = wire[frameBytes:]
	}
	if !compressed {
		t.Fatal("load sent no compressed frame")
	}
	t.Logf("%d messages, %d JSON bytes, %d WebSocket wire bytes (cap %d)", len(s.raw)-start, jsonBytes, wireBytes, capBytes)
	if wireBytes > capBytes {
		t.Fatalf("load sent %d WebSocket wire bytes, cap %d", wireBytes, capBytes)
	}
}

func budgetIdentifier(prefix string, i int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", prefix, i)))
	return prefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(h[:10]))
}

func budgetSessionID(i int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("session-%d", i)))
	id := hex.EncodeToString(h[:16])
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

func budgetAgents(t *testing.T, f *apiFixture) [][]hub.Agent {
	t.Helper()
	f.s.State.Epoch = "e_a5ktpm4s6jsxgtyawzbyosd3ci"
	groups := make([][]hub.Agent, 3)
	work := []struct{ label, title, project, line string }{
		{"API reviewer", "Check pagination after cursor expiry", "garden/api", "Examining cursor validation and the retry path"},
		{"Build engineer", "Reduce cache misses in the release job", "orchard/build", "Comparing action inputs from two nightly builds"},
		{"UI maintainer", "Keep keyboard focus when filtering result rows", "canvas/web", "Checking focus restoration after the list rerenders"},
		{"Test investigator", "Reproduce the flaky database test", "harbor/store", "Running the rollback case with foreign keys enabled"},
		{"Docs editor", "Explain the new log retention defaults", "field/docs", "Reviewing examples for hosted and local installs"},
	}

	for j, box := range []string{"b-1", "b-2", "b-3"} {
		f.s.State.Box(hub.Box{Box: box, Label: box, Phase: "running", Harnesses: []string{"claude", "codex"}})
		for i := j; i < 50; i += len(groups) {
			item := work[i%len(work)]
			kind := "claude"
			if i%3 == 1 {
				kind = "codex"
			}
			id := budgetIdentifier("a-", i)
			a := hub.Agent{M: "box:" + box, Term: id, Kind: kind, Name: fmt.Sprintf("%s %02d", item.label, i+1), Cwd: "/work/" + item.project,
				SessionID: budgetSessionID(i), Status: []string{"working", "idle", "done"}[i%3], Box: &hub.BoxRef{Box: box, Agent: id},
				Driver: &hub.Driver{State: "live", Run: budgetIdentifier("j-", i)}}
			if i%7 == 0 {
				a.Status = "blocked"
				a.Questions = []hub.BoxQuestion{{ID: budgetIdentifier("q-", i), Kind: "ask", Since: budgetFixtureAt, Parts: []hub.QuestionPart{{Header: item.title, Question: item.line, Options: []hub.QuestionChoice{{Label: "Linux and macOS", Description: "Exercise both filesystem event APIs"}, {Label: "Linux only", Description: "Keep the initial reproducer focused"}}}}}}
			}
			groups[j] = append(groups[j], a)
		}
		f.s.State.BoxAgents(box, groups[j])
	}
	return groups
}

const agentListWireCap = 6_668

func TestAgentListLoadBudget(t *testing.T) {
	f := emptyAPI(t)
	budgetAgents(t, f)
	ws := openBudgetSocket(t, f)
	ws.receiveUntil(t, "welcome")
	send(t, ws.Conn, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{}})
	snapshot := ws.receiveUntil(t, "agents.snapshot")
	agents, boxes := get[[]hub.Agent](snapshot, "agents"), get[[]hub.Box](snapshot, "boxes")
	if len(agents) != 50 || len(boxes) != 3 {
		t.Fatalf("got %d agents and %d boxes", len(agents), len(boxes))
	}
	asks, ordinaryBytes := 0, 0
	for _, a := range agents {
		if len(a.Questions) > 0 {
			asks++
		} else if raw, err := json.Marshal(a); err == nil {
			ordinaryBytes += len(raw)
		}

	}
	if asks != 8 {
		t.Fatalf("fixture sent %d asks", asks)
	}
	t.Logf("ordinary agents averaged %d JSON bytes each", ordinaryBytes/(len(agents)-asks))
	ws.check(t, 1, agentListWireCap)
}

const openAgentWireCap = 8_146

func TestOpenAgentLoadBudget(t *testing.T) {
	f := emptyAPI(t)
	data := bytes.NewBuffer(testtranscript.LongTurn("claude"))
	for i := range 50 {
		fmt.Fprintf(data, `{"type":"assistant","timestamp":"2026-11-28T09:30:%02dZ","message":{"content":[{"type":"text","text":"Checked the retry case and recorded result %02d for review."}]}}`+"\n", i, i+1)
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	svc := conv.Service{Path: path, Key: budgetConvKey, Parser: claude.Parse, PV: claude.Version}
	f.fake.Handler = func(_ context.Context, method string, params, out any) error {
		switch method {
		case "transcript.open":
			info, err := svc.Header()
			if err != nil {
				return err
			}
			return hubtest.Put(out, map[string]any{"stream": info})
		case "transcript.read":
			raw, err := json.Marshal(params)
			if err != nil {
				return err
			}
			var req struct {
				Mode   string
				Budget conv.Budget
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				return err
			}
			if req.Mode != "tail" {
				return fmt.Errorf("unexpected transcript mode %q", req.Mode)
			}
			page, err := svc.Tail(req.Budget)
			if err != nil {
				return err
			}
			return hubtest.Put(out, page)
		default:
			return fmt.Errorf("unexpected transcript request %q", method)
		}
	}
	stream := hubtest.NewStream()
	f.fake.WatchHandler = func(_ context.Context, _ string, params any) (hub.Stream, error) {
		return stream, nil
	}
	ws := openBudgetSocket(t, f)
	ws.receiveUntil(t, "welcome")
	start := len(ws.raw)
	send(t, ws.Conn, map[string]any{"t": "conv.open", "id": "1", "m": "local", "key": budgetConvKey})
	page := ws.receiveUntil(t, "conv.page")
	firstPageBytes := ws.raw[len(ws.raw)-1]
	startPos := get[transcript.Pos](page, "start")
	cursor := get[transcript.Cursor](page, "cursor")
	if len(get[[]json.RawMessage](page, "events")) == 0 || get[bool](page, "fromStart") || cursor.Off <= startPos.Off {
		t.Fatal("expected a partial conversation page")
	}

	t.Logf("first transcript page %d JSON bytes", firstPageBytes)
	ws.check(t, start, openAgentWireCap)
	events := get[[]json.RawMessage](page, "events")
	if len(events) < 3 {
		t.Fatal("expected a burst of events")
	}
	events = events[len(events)-3:]
	// Start the burst immediately after a watch flush.
	stream.Push(map[string]any{"cursor": cursor, "start": startPos, "events": []json.RawMessage{}})
	ws.receiveUntil(t, "conv.events")
	for _, event := range events {
		cursor.Off++
		stream.Push(map[string]any{"cursor": cursor, "start": startPos, "events": []json.RawMessage{event}})
	}
	live := ws.receiveUntil(t, "conv.events")
	if len(get[[]json.RawMessage](live, "events")) != len(events) || ws.raw[len(ws.raw)-1] > 64<<10 {
		t.Fatal("expected one bounded coalesced transcript update")
	}
}

const reconnectWireCap = 20_869

func TestReconnectLoadBudget(t *testing.T) {
	f := emptyAPI(t)

	f.s.Boxes = &Boxes{}
	m := newBoxMessages(t, f)
	groups := budgetAgents(t, f)
	cache := f.s.State.Catchup("", 0)[0].(state.Snapshot)
	for _, group := range groups {
		for i := range group {
			group[i].Name += " updated"
			f.s.State.BoxAgents(group[i].Box.Box, group)
		}
	}
	const since = 720
	for i := 1; i <= 100; i++ {
		m.written(i, int64(since+i), time.UnixMilli(budgetFixtureAt))
	}
	ws := openBudgetSocket(t, f)
	ws.receiveUntil(t, "welcome")
	start := len(ws.raw)
	send(t, ws.Conn, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{"epoch": cache.Epoch, "v": cache.V}, "boxSends": map[string]int{"since": since}})
	deltas, sends := 0, 0
	for deltas < 50 || sends < 100 {
		msg := ws.receive(t)
		switch get[string](msg, "t") {
		case "agents.delta":
			deltas++
			if get[int64](msg, "v") != cache.V+int64(deltas) || get[string](msg, "epoch") != cache.Epoch || len(get[[]hub.Agent](msg, "upsert")) != 1 {
				t.Fatalf("unexpected agent delta %v", msg)
			}
		case "box.send.state":
			sends++
			if get[int64](msg, "version") != int64(since+sends) || get[string](msg, "state") != "sending" {
				t.Fatalf("unexpected replayed send %v", msg)
			}
		case "agents.snapshot":
			t.Fatalf("fixture should fit in journal and first send batch: %s", msg["t"])
		}
		if len(ws.raw)-start > 512 {
			t.Fatal("resume did not reach the expected cursors")
		}
	}
	ws.check(t, start, reconnectWireCap)
}
