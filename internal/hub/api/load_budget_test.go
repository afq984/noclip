package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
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
	"github.com/afq984/noclip/internal/hub/channel"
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

func enableBudgetChat(t *testing.T, f *apiFixture) {
	t.Helper()
	c, err := channel.New(t.Context(), f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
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

func budgetExec(t testing.TB, ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func budgetAgents(t *testing.T, f *apiFixture) []hub.Agent {
	t.Helper()
	ctx := t.Context()
	f.s.State.Epoch = "e_a5ktpm4s6jsxgtyawzbyosd3ci"
	machines := []hub.Machine{
		{M: "local", Label: "Laptop", State: "up", Since: budgetFixtureAt},
		{M: "build", Label: "Build host", State: "up", Since: budgetFixtureAt},
		{M: "review", Label: "Review host", State: "up", Since: budgetFixtureAt},
	}
	work := []struct{ label, title, project, line string }{
		{"API reviewer", "Check pagination after cursor expiry", "garden/api", "Examining cursor validation and the retry path"},
		{"Build engineer", "Reduce cache misses in the release job", "orchard/build", "Comparing action inputs from two nightly builds"},
		{"UI maintainer", "Keep keyboard focus when filtering result rows", "canvas/web", "Checking focus restoration after the list rerenders"},
		{"Test investigator", "Reproduce the flaky database test", "harbor/store", "Running the rollback case with foreign keys enabled"},
		{"Docs editor", "Explain the new log retention defaults", "field/docs", "Reviewing examples for hosted and local installs"},
	}
	var all []hub.Agent
	for j, machine := range machines {
		f.s.State.Machine(machine)
		var group []hub.Agent
		for i := j; i < 50; i += len(machines) {
			item := work[i%len(work)]
			kind, mode := "claude", ""
			if i%3 == 1 {
				kind, mode = "codex", "embedded"
			}
			key := kind + "/" + budgetSessionID(i)
			if i == 0 {
				key = budgetConvKey
			}
			a := hub.Agent{
				M: machine.M, Term: fmt.Sprintf("t%d", i+1), Kind: kind, CodexMode: mode,
				Label: fmt.Sprintf("%s %02d", item.label, i+1), Title: item.title,
				Cwd: "/work/" + item.project, Status: []string{"working", "idle", "done"}[i%3],
				StateSeq: int64(20 + i), CompletionSeq: int64(8 + i), Transcript: true,
				Conv:  &hub.Conv{Key: key, Liveness: "live"},
				Line2: json.RawMessage(fmt.Sprintf(`{"src":"step","text":%q}`, item.line)),
			}
			if i%7 == 0 {
				a.Status = "blocked"
				a.Ask = &hub.Dialog{
					Kind: "permission", Title: "Allow Bash", Subject: "go test ./" + item.project + "/...",
					Hash: budgetIdentifier("", i+50), Exact: budgetIdentifier("", i+100), Parsed: true,
					Options: []hub.Option{{N: "1", Label: "Yes, run the tests", Role: "approve_once", Def: true}, {N: "2", Label: "No, cancel", Role: "reject"}},
				}
				if i%14 == 7 {
					a.Ask.Kind, a.Ask.Title, a.Ask.Subject = "question", "Select a verification path", ""
					a.Ask.Question = "Which platform should the regression test cover first?"
					a.Ask.Options = []hub.Option{
						{N: "1", Label: "Linux and macOS", Hint: "Exercise both filesystem event APIs", Role: "choose"},
						{N: "2", Label: "Linux only", Hint: "Keep the initial reproducer focused", Role: "choose"},
					}
				}
				budgetExec(t, ctx, f.s.Store.DB,
					`INSERT INTO asks(id,machine,terminal,conv_key,block_seq,dialog_hash,kind,opened_at) VALUES(?,?,?,?,?,?,?,?)`,
					budgetIdentifier("dlg_", i), a.M, a.Term, key, a.StateSeq, a.Ask.Hash, a.Ask.Kind, budgetFixtureAt)
			}
			group = append(group, a)
			all = append(all, a)
		}
		if err := f.s.State.Snapshot(ctx, machine.M, group); err != nil {
			t.Fatal(err)
		}
	}
	for i, a := range all {
		view := hub.ChatView{State: "off"}
		if i%4 == 0 {
			view = hub.ChatView{State: "on", Since: budgetFixtureAt, IdleWake: a.Kind == "claude", Unread: 2}
		}
		f.s.State.SetChat(a.M, a.Term, view, view.Unread, nil, "I left the test results in the PR notes.")
	}
	return all
}

// Measured 5,557 wire bytes on 2026-11-28 for welcome and an agent snapshot of 50 agents on three machines.
const agentListWireCap = 6_668

func TestAgentListLoadBudget(t *testing.T) {
	f := newAPI(t)
	enableBudgetChat(t, f)
	budgetAgents(t, f)
	ws := openBudgetSocket(t, f)
	ws.receiveUntil(t, "welcome")
	send(t, ws.Conn, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{}, "sends": map[string]any{"since": 0}})
	snapshot := ws.receiveUntil(t, "agents.snapshot")
	agents, machines := get[[]hub.Agent](snapshot, "agents"), get[[]hub.Machine](snapshot, "machines")
	if len(agents) != 50 || len(machines) != 3 {
		t.Fatalf("got %d agents and %d machines", len(agents), len(machines))
	}
	asks, chatOn, ordinaryBytes := 0, 0, 0
	for _, a := range agents {
		if a.Ask != nil {
			asks++
		} else if raw, err := json.Marshal(a); err == nil {
			ordinaryBytes += len(raw)
		}
		if a.Chat != nil && a.Chat.State == "on" {
			chatOn++
		}
	}
	if asks != 8 || chatOn != 13 {
		t.Fatalf("fixture sent %d asks and %d agents with chat on", asks, chatOn)
	}
	t.Logf("ordinary agents averaged %d JSON bytes each", ordinaryBytes/(len(agents)-asks))
	ws.check(t, 1, agentListWireCap)
}

func seedBudgetChat(t *testing.T, f *apiFixture, count int, slots []string) {
	t.Helper()
	ctx := t.Context()
	const principal = "agent:local/t1"
	const thread = "thr_gy2crn732mewbvqh"
	bodies := []string{
		"I checked the repro on the latest branch. The failure only happens after the worker is restarted while the page is still open.",
		"Could you add a test with both the warm and cold cache paths? Please keep the fixture close to the existing pagination tests.",
		"The release job finished. Type checking and the focused tests passed, and the full integration suite is still running.",
		"Please review the attached output. The retry first updates the local cursor, then reads again from the last confirmed offset.",
		"That addresses the regression. Leave the old configuration path working for people who have not migrated their checkout.",
		"I can reproduce it on Linux with default settings. There is a second failure in the older transcript that I will report separately.",
		"The next patch leaves the schema alone and adds a single regression test. I will record the measurements once the gate has finished.",
	}
	if err := f.s.Store.Tx(ctx, func(db *sql.Conn) error {
		budgetExec(t, ctx, db, `INSERT INTO threads(id,created_by,created_at,last_seq,owner_of,owner_boot,owner_pid,owner_start)
			VALUES(?,?,?,?,?,'fixture-boot',2,3)`, thread, "owner", budgetFixtureAt, count, principal)
		for i := range count {
			id := budgetIdentifier("msg_", i)
			sender, recipient, label := "owner", principal, "Owner"
			if i%2 == 1 {
				sender, recipient, label = principal, "owner", "API reviewer"
			}
			body := fmt.Sprintf("%s Reference %s-%03d.", bodies[i%len(bodies)], []string{"WEB", "API", "BUILD", "DOCS"}[i%4], 51+i)
			at := int64(budgetFixtureAt + i*19000)
			var slotKey, slotEvent any
			if i < len(slots) {
				slotKey, slotEvent = budgetConvKey, slots[i]
			}
			hash := sha256.Sum256([]byte(body))
			budgetExec(t, ctx, db, `INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,slot_key,slot_event,chat_conv)
				VALUES(?,?,?,?,?,?,x'',?,?,?,?,?,?,?,?)`, id, thread, i+1, sender, budgetConvKey, label, body, hash[:], len(body), at, at+86400000, slotKey, slotEvent, budgetConvKey)
			budgetExec(t, ctx, db, `INSERT INTO deliveries(msg,recipient,state,read_at,read_conv) VALUES(?,?,'read',?,?)`, id, recipient, at+2000, budgetConvKey)
			if i%5 == 0 {
				blob := budgetIdentifier("blob_", i)
				budgetExec(t, ctx, db, `INSERT INTO blobs(id,state,uploader,name,media,kind,bytes,sha256,created_at,attached)
					VALUES(?,'ready',?,?,'text/plain','text',?,x'',?,1)`, blob, f.device.ID, fmt.Sprintf("test-summary-%03d.log", i+1), 3100+i, at)
				budgetExec(t, ctx, db, `INSERT INTO message_blobs(msg,ord,blob) VALUES(?,1,?)`, id, blob)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Measured 6,789 wire bytes on 2026-11-28 for a LongTurn page and hydration of 50 chats.
const openAgentWireCap = 8_146

func TestOpenAgentLoadBudget(t *testing.T) {
	f := newAPI(t)
	enableBudgetChat(t, f)
	a := hub.Agent{M: "local", Term: "t1", Kind: "claude", Label: "API reviewer", Status: "idle", Conv: &hub.Conv{Key: budgetConvKey}}
	if err := f.s.State.Snapshot(t.Context(), "local", []hub.Agent{a}); err != nil {
		t.Fatal(err)
	}
	f.s.State.SetChat("local", "t1", hub.ChatView{State: "on", Since: budgetFixtureAt}, 0, nil, "")
	data := bytes.NewBuffer(testtranscript.LongTurn("claude"))
	var slots []string
	for i := range 50 {
		slots = append(slots, fmt.Sprintf("%d:0", data.Len()))
		fmt.Fprintf(data, `{"type":"assistant","timestamp":"2026-11-28T09:30:%02dZ","message":{"content":[{"type":"text","text":"Checked the retry case and recorded result %02d for review."}]}}`+"\n", i, i+1)
	}
	peerIDs := []string{budgetIdentifier("msg_", 100), budgetIdentifier("msg_", 101), budgetIdentifier("msg_", 102)}
	for i, msg := range peerIDs {
		fmt.Fprintf(data, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"peer-%d","name":"Bash","input":{"command":"noclip msg send --to reviewer 'Check the release'"} }]}}`+"\n", i)
		fmt.Fprintf(data, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"peer-%d","content":"sent %s in thread thr_gy2crn732mewbvqh"}]}}`+"\n", i, msg)
	}
	if err := f.s.Store.Tx(t.Context(), func(db *sql.Conn) error {
		for i, msg := range peerIDs {
			budgetExec(t, t.Context(), db, `INSERT INTO threads(id,created_by,created_at) VALUES(?,'agent:local/t1',?)`, msg, budgetFixtureAt)
			key := budgetConvKey
			if i == 2 {
				key = "claude/other"
			}
			budgetExec(t, t.Context(), db, `INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
				VALUES(?,?,1,'agent:local/t1',?,'API reviewer',x'','Check the release',x'',17,?,?)`, msg, msg, key, budgetFixtureAt, budgetFixtureAt+86400000)
			budgetExec(t, t.Context(), db, `INSERT INTO deliveries(msg,recipient,state) VALUES(?,'agent:local/t2','read')`, msg)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	seedBudgetChat(t, f, len(slots), slots)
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
			if req.Budget.EnvelopeBytes < pageChatBudget {
				return fmt.Errorf("missing peer fact reservation: %+v", req.Budget)
			}
			page, err := svc.Tail(req.Budget)
			if err != nil {
				return err
			}
			return hubtest.Put(out, page)
		default:
			return fmt.Errorf("unexpected coordinator request %q", method)
		}
	}
	stream := hubtest.NewStream()
	f.fake.WatchHandler = func(_ context.Context, _ string, params any) (hub.Stream, error) {
		budget, _ := params.(map[string]any)["budget"].(map[string]int)
		if budget["envelopeBytes"] < pageChatBudget {
			return nil, fmt.Errorf("missing peer fact reservation in watch budget: %+v", budget)
		}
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
	checkPeerFacts := func(frame map[string]json.RawMessage) {
		t.Helper()
		facts := get[map[string]channel.PeerMessage](frame, "peerChat")
		if len(facts) != 2 || facts[peerIDs[0]].State != "read" || facts[peerIDs[1]].State != "read" {
			t.Fatalf("peer facts: %+v", facts)
		}
	}
	checkPeerFacts(page)
	send(t, ws.Conn, map[string]any{"t": "chat.history", "id": "2", "m": "local", "term": "t1", "tail": true, "conv": budgetConvKey})
	tail := ws.receiveUntil(t, "chat.page")
	if len(get[[]chatMessage](tail, "msgs")) != 0 || get[bool](tail, "more") {
		t.Fatal("read-only fixture unexpectedly returned pending chat")
	}
	tailBytes := ws.raw[len(ws.raw)-1]
	window := channel.HistoryWindow{Conversation: budgetConvKey, Start: startPos.Off, End: cursor.Off, Since: get[*int64](page, "startTime")}
	send(t, ws.Conn, map[string]any{"t": "chat.history", "id": "3", "m": "local", "term": "t1", "window": window, "skipTails": []string{budgetConvKey}})
	history := ws.receiveUntil(t, "chat.page")
	if rows := get[[]chatMessage](history, "msgs"); len(rows) != len(slots) || get[bool](history, "more") {
		t.Fatalf("loaded a %d-row chat window, want %d rows", len(rows), len(slots))
	}
	t.Logf("first transcript page %d JSON bytes, chat tail %d JSON bytes, chat window %d JSON bytes", firstPageBytes, tailBytes, ws.raw[len(ws.raw)-1])
	ws.check(t, start, openAgentWireCap)

	var events []json.RawMessage
	for _, event := range get[[]json.RawMessage](page, "events") {
		if bytes.Contains(event, []byte(`"channel":{"msgs":`)) {
			events = append(events, event)
		}
	}
	if len(events) != len(peerIDs) {
		t.Fatalf("expected %d transcript results, got %d", len(peerIDs), len(events))
	}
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
	checkPeerFacts(live)
}

// Measured 3,717 wire bytes on 2026-11-28 for the first page of 500 chats with attachments.
const chatHistoryWireCap = 4_460

func TestChatHistoryLoadBudget(t *testing.T) {
	f := newAPI(t)
	enableBudgetChat(t, f)
	seedBudgetChat(t, f, 500, nil)
	ws := openBudgetSocket(t, f)
	ws.receiveUntil(t, "welcome")
	start := len(ws.raw)
	send(t, ws.Conn, map[string]any{"t": "chat.history", "id": "1", "m": "local", "term": "t1"})
	page := ws.receiveUntil(t, "chat.page")
	rows := get[[]chatMessage](page, "msgs")
	attachments := 0
	for _, row := range rows {
		attachments += len(row.Attachments)
	}
	if len(rows) != 50 || attachments != 10 || !get[bool](page, "more") || rows[0].Msg != budgetIdentifier("msg_", 499) {
		t.Fatalf("expected first page of 50 messages and 10 attachments, got %d and %d", len(rows), attachments)
	}
	ws.check(t, start, chatHistoryWireCap)
}

// Measured 17,391 wire bytes on 2026-11-28 for 50 agent changes and 200 finished sends during an hour away.
const reconnectWireCap = 20_869

func TestReconnectLoadBudget(t *testing.T) {
	f := newAPI(t)
	enableBudgetChat(t, f)
	agents := budgetAgents(t, f)
	cache := f.s.State.Catchup("", 0)[0].(state.Snapshot)
	for i, a := range agents {
		f.s.State.SetQueued(a.M, a.Term, 1+i%4)
	}
	const since = 720
	ctx := t.Context()
	if err := f.s.Store.Tx(ctx, func(db *sql.Conn) error {
		for i := 0; i <= 200; i++ {
			a := agents[i%len(agents)]
			at := int64(budgetFixtureAt + (i-1)*18000)
			budgetExec(t, ctx, db, `INSERT INTO sends(device_id,rid,req_sha,machine,terminal,conv_key,kind,aim,state,outcome,prompt_id,client_at,accepted_at,started_at,finished_at,version)
				VALUES(?,?,x'',?,?,?,'text','{}','done','delivered',?,?,?,?,?,?)`,
				f.device.ID, budgetIdentifier("req_", i), a.M, a.Term, a.Conv.Key, fmt.Sprintf("%d:0", 145500+i*421), at, at, at+100, at+1000, since+i)
		}
		budgetExec(t, ctx, db, `UPDATE meta SET v=? WHERE k='send_version'`, since+200)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ws := openBudgetSocket(t, f)
	ws.receiveUntil(t, "welcome")
	start := len(ws.raw)
	send(t, ws.Conn, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{"epoch": cache.Epoch, "v": cache.V}, "sends": map[string]int{"since": since}, "chat": map[string]int{"since": 0}})
	deltas, sends := 0, 0
	for deltas < 50 || sends < 200 {
		msg := ws.receive(t)
		switch get[string](msg, "t") {
		case "agents.delta":
			deltas++
			if get[int64](msg, "v") != cache.V+int64(deltas) || get[string](msg, "epoch") != cache.Epoch || len(get[[]hub.Agent](msg, "upsert")) != 1 {
				t.Fatalf("unexpected agent delta %v", msg)
			}
		case "send.state":
			sends++
			if get[int64](msg, "version") != int64(since+sends) || get[string](msg, "state") != "done" {
				t.Fatalf("unexpected replayed send %v", msg)
			}
		case "agents.snapshot", "sends.more":
			t.Fatalf("fixture should fit in journal and first send batch: %s", msg["t"])
		}
		if len(ws.raw)-start > 512 {
			t.Fatal("resume did not reach the expected cursors")
		}
	}
	ws.check(t, start, reconnectWireCap)
}
