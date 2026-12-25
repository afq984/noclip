package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/coder/websocket"
)

type chatDeleteCoordinators map[string]hub.Coordinator

func (c chatDeleteCoordinators) Get(machine string) (hub.Coordinator, bool) {
	coord, ok := c[machine]
	return coord, ok
}

func TestChatDeleteRoutesToMachineWithSlash(t *testing.T) {
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	const machine, term, msg = "site/host", "t1", "msg_aaaaaaaaaaaaaaaa"
	principal := channel.Principal(hub.AgentRef{M: machine, Term: term})
	if _, err := f.s.Store.DB.ExecContext(ctx, `INSERT INTO threads(id,created_by,created_at,owner_of,owner_boot,owner_pid,owner_start)
		VALUES('chat',?,1,?,'boot',2,3)`, principal, principal); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Store.DB.ExecContext(ctx, `INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
		VALUES(?,'chat',1,?,'Builder',x'','fixture',x'',7,1,10)`, msg, principal); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Store.DB.ExecContext(ctx, `INSERT INTO deliveries(msg,recipient,state) VALUES(?,'owner','read')`, msg); err != nil {
		t.Fatal(err)
	}
	type deletion struct {
		method string
		params map[string]string
	}
	calls := make(chan deletion, 1)
	f.fake.Handler = func(_ context.Context, method string, params, _ any) error {
		m, _ := params.(map[string]string)
		calls <- deletion{method, m}
		return nil
	}
	f.s.Coords = chatDeleteCoordinators{machine: f.fake}
	ws := connect(t, f, websocket.CompressionDisabled)
	send(t, ws, map[string]string{"t": "chat.delete", "id": "delete", "msg": msg})
	if reply := read(t, ws); get[string](reply, "t") != "ok" || get[int](reply, "deleted") != 1 {
		t.Fatalf("delete reply: %s", reply)
	}
	select {
	case call := <-calls:
		if call.method != "files.delete" || call.params["term"] != term || call.params["msg"] != msg {
			t.Fatalf("coordinator delete: %+v", call)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("delete did not reach the machine's coordinator")
	}
}

func TestChatHistoryAcrossProcesses(t *testing.T) {
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	var coordinatorCalls atomic.Int64
	unexpected := func(method string) error {
		coordinatorCalls.Add(1)
		return fmt.Errorf("history accessed the coordinator through %s", method)
	}
	f.fake.Handler = func(_ context.Context, method string, _, _ any) error { return unexpected(method) }
	f.fake.WatchHandler = func(_ context.Context, method string, _ any) (hub.Stream, error) {
		return nil, unexpected(method)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const principal = "agent:local/t1"
	for _, process := range []string{"old", "new"} {
		exec(`INSERT INTO threads(id,created_by,created_at,owner_of,owner_boot,owner_pid,owner_start)
			VALUES(?,?,1,?,?,2,3)`, process, principal, principal, process)
	}
	for i, conv := range []string{"claude/old", "", "claude/new", "claude/new"} {
		id := fmt.Sprintf("msg_%016d", i)
		thread, sender, recipient, senderConv, readConv := "old", principal, "owner", conv, ""
		if i >= 2 {
			thread = "new"
		}
		if i == 2 {
			sender, recipient, senderConv, readConv = "owner", principal, "", conv
		}
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
			VALUES(?,?,?,?,?,'Builder',x'','fixture',x'',7,?,10)`, id, thread, i%2+1, sender, senderConv, i/2+1)
		exec(`INSERT INTO deliveries(msg,recipient,state,read_conv) VALUES(?,?,'read',?)`, id, recipient, readConv)
	}
	ws := connect(t, f, websocket.CompressionDisabled)
	var requestID int
	page := func(before string, wantMore bool, want ...int) []channel.Message {
		t.Helper()
		requestID++
		request := map[string]any{"t": "chat.history", "id": fmt.Sprintf("history-%d", requestID), "m": "local", "term": "t1", "limit": 2}
		if before != "" {
			request["before"] = before
		}
		send(t, ws, request)
		reply := read(t, ws)
		if get[string](reply, "t") != "chat.page" {
			t.Fatalf("history request failed: %s", reply)
		}
		rows := get[[]channel.Message](reply, "msgs")
		if len(rows) != len(want) || get[bool](reply, "more") != wantMore {
			t.Fatalf("history page: %s", reply)
		}
		for i, id := range want {
			if rows[i].Msg != fmt.Sprintf("msg_%016d", id) || rows[i].Version == 0 {
				t.Fatalf("history row %d: %+v", i, rows[i])
			}
		}
		return rows
	}
	latest := page("", true, 3, 2)
	if latest[0].SenderConv != "claude/new" || latest[1].ReadConv != "claude/new" {
		t.Fatalf("new conversation association: %+v", latest)
	}
	older := page(latest[1].Msg, false, 1, 0)
	if older[0].SenderConv != "" || older[1].SenderConv != "claude/old" {
		t.Fatalf("old conversation association: %+v", older)
	}
	page(older[1].Msg, false)
	if n := coordinatorCalls.Load(); n != 0 {
		t.Fatalf("serving history made %d coordinator calls", n)
	}
}

type wakeCoordinator struct {
	events  *hubtest.Stream
	replies chan agentwire.Relay
}

func (c wakeCoordinator) AgentSocketEvents(context.Context) (hub.Stream, error) {
	return c.events, nil
}

func (c wakeCoordinator) WriteAgentFrame(ctx context.Context, frame agentwire.Relay) error {
	select {
	case c.replies <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRefreshChatDoesNotWriteForIdleWake(t *testing.T) {
	f := newAPI(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	s := channel.NewService(c, f.s.State.All, false)
	f.s.Chat = s
	coord := wakeCoordinator{hubtest.NewStream(), make(chan agentwire.Relay, 1)}
	done := make(chan error, 1)
	go func() {
		done <- s.Serve(ctx, "local", coord, coordapi.Hello{AgentSock: 2, Launcher: "/fixture/noclip", AgentBoot: "fixture"})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	who := agentwire.Attribution{Term: "t1", Kind: "claude", Direct: true, AgentPID: 2, AgentStart: 3}
	call := func(op string, id uint64, data any) {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		coord.events.Push(agentwire.Event{Type: "call", Conn: 1, Who: who,
			Request: agentwire.Request{ID: id, Op: op, Params: raw}})
	}
	call("hello", 1, agentwire.Hello{Client: "wake", Version: 2})
	select {
	case frame := <-coord.replies:
		if frame.Err != nil || len(frame.OK) == 0 {
			t.Fatalf("wake hello: %+v", frame)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wake hello timed out")
	}
	call("doorbell.wait", 2, agentwire.Wake{SessionID: "session", SessionStart: true})
	for limit := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		f.s.RefreshChat(ctx)
		if a := f.s.State.All()[0]; a.Chat != nil && a.Chat.IdleWake {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("wake did not register")
		}
	}

	var sequence int
	var name, path string
	if err := f.s.Store.DB.QueryRowContext(ctx, "PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	conn, err := reader.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	version := func() int {
		t.Helper()
		var v int
		if err := conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	initial := version()
	ticks := time.NewTicker(500 * time.Millisecond)
	defer ticks.Stop()
	for range 20 {
		<-ticks.C
		f.s.RefreshChat(ctx)
		if a := f.s.State.All()[0]; a.Chat == nil || !a.Chat.IdleWake {
			t.Fatalf("idle waiter stopped being wakeable: %+v", a.Chat)
		}
		if current := version(); current != initial {
			t.Fatalf("idle refresh changed SQLite data_version from %d to %d", initial, current)
		}
	}
}

func TestBlobCapabilityOriginReplayAndRevocation(t *testing.T) {
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	f.s.TailscaleLogins = []string{"owner@example.invalid"}
	connectRequest := func(method, path, origin, login string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://hub.test"+path, bytes.NewReader(data))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if login != "" {
			r.Header.Set("Tailscale-User-Login", login)
		}
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	const owner = "owner@example.invalid"
	contents := []byte("fixture attachment")
	u, err := c.BeginBlob(ctx, f.device.ID, agentwire.BlobPut{Name: "résumé + invoice\u202egnp.sh", Bytes: int64(len(contents)), SHA256: fmt.Sprintf("%x", sha256.Sum256(contents))}, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	x := &connection{s: f.s, device: f.device.ID}
	path := x.uploadURL(u)
	for _, tc := range []struct {
		test, origin, login string
		status              int
	}{
		{"foreign origin", "https://elsewhere.test", owner, http.StatusForbidden},
		{"missing origin", "", owner, http.StatusForbidden},
		{"foreign login", "https://hub.test", "another@example.invalid", http.StatusForbidden},
		{"ready", "https://hub.test", owner, http.StatusCreated},
		{"replayed", "https://hub.test", owner, http.StatusConflict},
	} {
		t.Run(tc.test, func(t *testing.T) {
			if r := connectRequest(http.MethodPut, path, tc.origin, tc.login, contents); r.Code != tc.status {
				t.Fatalf("upload status=%d want %d", r.Code, tc.status)
			}
		})
	}
	url := x.attachments([]agentwire.File{{Blob: u.File.Blob, Media: "text/plain"}})[0].URL
	// The same device is told the same URL again, so that its browser's copy serves:
	// it runs out at a whole 12 hours, not a day after it was made.
	exp, err := strconv.ParseInt(strings.Split(url, ".")[1], 10, 64)
	if err != nil || exp%(12*60*60) != 0 {
		t.Fatal("the URL's expiry moves with the clock", url, err)
	}
	states, err := x.blobStates(ctx, c, []string{u.File.Blob, "blb_aaaaaaaaaaaaaaaa"})
	if err != nil || states[0].State != "ready" || states[0].URL != url || states[0].Bytes != int64(len(contents)) ||
		states[1] != (blobState{Blob: "blb_aaaaaaaaaaaaaaaa", State: "gone"}) {
		t.Fatalf("%+v %v, want %s", states, err, url)
	}
	get := func() *httptest.ResponseRecorder { return connectRequest(http.MethodGet, url, "", owner, nil) }
	r := get()
	if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), contents) {
		t.Fatalf("download status=%d", r.Code)
	}
	headers := r.Result().Header
	if headers.Get("Content-Security-Policy") != "default-src 'none'; img-src 'self'; sandbox" ||
		headers.Get("X-Content-Type-Options") != "nosniff" ||
		headers.Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		headers.Get("Referrer-Policy") != "no-referrer" ||
		headers.Get("Cache-Control") != "private, max-age=31536000, immutable" ||
		!strings.Contains(headers.Get("Content-Disposition"), "filename*=UTF-8''r%C3%A9sum%C3%A9%20%2B%20invoice%5Cu202egnp.sh") {
		t.Fatal("download headers do not match attachment policy")
	}
	if got := connectRequest(http.MethodGet, url, "https://other.test", owner, nil); got.Code != 403 {
		t.Fatal("foreign Origin loaded the blob")
	}
	if err := f.s.Auth.Revoke(ctx, f.device.ID); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.Code != 403 {
		t.Fatal("revoked token downloaded the blob")
	}
}

func TestChatHistoryWireTruncationAdvancesCursor(t *testing.T) {
	t.Run("from start", func(t *testing.T) { testChatHistoryWireFrames(t, true) })
	t.Run("undated window", func(t *testing.T) { testChatHistoryWireFrames(t, false) })
}

func testChatHistoryWireFrames(t *testing.T, fromStart bool) {
	t.Helper()
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO threads(id,created_by,created_at,owner_of,owner_boot,owner_pid,owner_start)
		VALUES('history','agent:local/t1',1,'agent:local/t1','boot',2,3)`)
	const count = 7
	body := strings.Repeat("a", 15<<10)
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("msg_%016d", i)
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,chat_conv)
		VALUES(?,'history',?,'agent:local/t1','Builder',x'',?,x'',?,1,10,'claude/session')`, id, i, body, len(body))
		exec(`INSERT INTO deliveries(msg,recipient,state) VALUES(?,'owner','read')`, id)
	}
	ws := connect(t, f, websocket.CompressionDisabled)
	ws.SetReadLimit(64 << 10)
	before := ""
	next := count
	for page := 1; ; page++ {
		send(t, ws, map[string]any{"t": "chat.history", "id": fmt.Sprint(page), "m": "local", "term": "t1",
			"window": map[string]any{"conv": "claude/session", "fromStart": fromStart}, "before": before, "limit": 50 - (count - next)})
		reply := read(t, ws)
		rows := get[[]channel.Message](reply, "msgs")
		if len(rows) == 0 || len(rows) > 3 || get[bool](reply, "bounded") != (next == len(rows)) ||
			get[bool](reply, "more") != (next > len(rows)) {
			t.Fatalf("page %d: %d rows, more=%v bounded=%v", page, len(rows), reply["more"], reply["bounded"])
		}
		for _, row := range rows {
			if row.Seq != int64(next) || row.Body == nil || *row.Body != body {
				t.Fatalf("page %d returned sequence %d, want %d", page, row.Seq, next)
			}
			next--
			before = row.Msg
		}
		if next == 0 {
			break
		}
	}
}

func TestChatHistoryTailResumesAcrossWireFrames(t *testing.T) {
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO threads(id,created_by,created_at,owner_of) VALUES('tail','owner',1,'agent:local/t1')`)
	body := strings.Repeat("a", 16<<10)
	for i := 1; i <= 8; i++ {
		key := "claude/session"
		if i%2 == 0 {
			key = "claude/other"
		}
		id := fmt.Sprintf("msg_%016d", i)
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,chat_conv)
			VALUES(?,'tail',?,'owner','Owner',x'',?,x'',?,1,10,?)`, id, i, body, len(body), key)
		exec(`INSERT INTO deliveries(msg,recipient,state) VALUES(?,'agent:local/t1','expired')`, id)
	}
	ws := connect(t, f, websocket.CompressionDisabled)
	ws.SetReadLimit(64 << 10)
	before := ""
	want := [][]int64{{7, 5, 3}, {1}}
	for i, seqs := range want {
		send(t, ws, map[string]any{"t": "chat.history", "id": fmt.Sprint(i + 1), "m": "local", "term": "t1",
			"tail": true, "conv": "claude/session", "before": before})
		reply := until(t, ws, "chat.page")
		rows := get[[]channel.Message](reply, "msgs")
		if len(rows) != len(seqs) || get[bool](reply, "more") != (i+1 < len(want)) {
			t.Fatalf("tail frame %d has %d rows and more=%s", i+1, len(rows), reply["more"])
		}
		for j, row := range rows {
			if row.Seq != seqs[j] || row.Conversation != "claude/session" {
				t.Fatalf("tail frame %d row %d: seq=%d conversation=%q", i+1, j+1, row.Seq, row.Conversation)
			}
			before = row.Msg
		}
	}
}

func TestChatHistoryYieldsToLiveTranscript(t *testing.T) {
	f := newAPI(t)
	c, err := channel.New(t.Context(), f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	x := &connection{s: f.s, ctx: t.Context(), out: newOutbound(nil)}
	x.chatRequest("chat.history", "history", "local", "t1", nil)
	x.out.push(map[string]string{"t": "conv.events"}, 2)
	for _, want := range []string{"conv.events", "chat.page"} {
		next, ok := x.out.pop()
		var envelope map[string]json.RawMessage
		if !ok || json.Unmarshal(next.data, &envelope) != nil || get[string](envelope, "t") != want {
			t.Fatalf("wanted %s, got %s", want, next.data)
		}
	}
}

func TestTranscriptReplyCarriesTheCoordinatorStartTime(t *testing.T) {
	x := &connection{s: &Server{}, out: newOutbound(nil)}
	page := map[string]json.RawMessage{"chatTimes": json.RawMessage(`[1000,2000]`)}
	if !x.convReply("first", "local", "codex/session", "conv.page", page) {
		t.Fatal("page rejected")
	}
	if _, ok := page["chatTimes"]; ok || get[int64](page, "startTime") != 1000 {
		t.Fatalf("page time: %+v", page)
	}
}

func peerChatFixture(t *testing.T) (*apiFixture, func(string, ...any)) {
	t.Helper()
	f := newAPI(t)
	ctx := t.Context()
	c, err := channel.New(ctx, f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	if err := f.s.State.Snapshot(ctx, "local", []hub.Agent{
		{M: "local", Term: "t1", Label: "Builder", Kind: "claude", Status: "idle", Conv: &hub.Conv{Key: "claude/session"}},
		{M: "local", Term: "t2", Label: "Reviewer", Kind: "claude", Status: "idle", Conv: &hub.Conv{Key: "claude/review"}},
	}); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO threads(id,created_by,created_at) VALUES('peer','agent:local/t1',1)`)
	return f, exec
}

func peerChatEvents(ids []string) map[string]json.RawMessage {
	references := make([]map[string]string, 0, len(ids))
	for _, msg := range ids {
		references = append(references, map[string]string{"msg": msg, "by": "agent"})
	}
	events, _ := json.Marshal([]any{map[string]any{"id": "100:0", "kind": "result",
		"channel": map[string]any{"msgs": references}}})
	return map[string]json.RawMessage{"events": events}
}

func popPeerChatFrame(t *testing.T, x *connection, want string) map[string]json.RawMessage {
	t.Helper()
	next, ok := x.out.pop()
	var frame map[string]json.RawMessage
	if !ok || json.Unmarshal(next.data, &frame) != nil || get[string](frame, "t") != want {
		t.Fatalf("wanted %s, got %s", want, next.data)
	}
	if len(next.data) > 64<<10 {
		t.Fatalf("%s is %d bytes", want, len(next.data))
	}
	return frame
}

func TestPeerChatPageFactsAndScope(t *testing.T) {
	f, exec := peerChatFixture(t)
	const builder, reviewer = "agent:local/t1", "agent:local/t2"
	type fixture struct {
		id, sender, recipient, state string
		reply                        any
		awaits, auto                 bool
	}
	var ids []string
	for i, row := range []fixture{
		{"queued", builder, reviewer, "queued", nil, false, false},
		{"claimed", builder, reviewer, "claimed", nil, true, false},
		{"read", builder, reviewer, "read", nil, true, false},
		{"expired", builder, reviewer, "expired", nil, true, false},
		{"failed", reviewer, builder, "failed", nil, false, false},
		{"answered", builder, reviewer, "read", nil, true, false},
		{"auto", reviewer, builder, "read", "answered", false, true},
		{"explicit", builder, reviewer, "read", nil, true, false},
		{"reply", reviewer, builder, "queued", "explicit", false, false},
		{"unrelated", reviewer, "agent:local/t3", "read", nil, false, false},
		{"cross-out", builder, "agent:local/other/t3", "read", nil, false, false},
		{"cross-in", "agent:nearby/t1", builder, "read", nil, false, false},
		{"owner", builder, "owner", "read", nil, false, false},
		{"deleted", builder, reviewer, "read", nil, false, false},
	} {
		thread := row.id
		if row.reply != nil {
			thread = row.reply.(string)
		} else {
			exec(`INSERT INTO threads(id,created_by,created_at) VALUES(?,?,1)`, thread, row.sender)
		}
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,
			reply_to,awaits_reply,auto_reply) VALUES(?,?,?,?,'Frozen sender',x'','private body',x'',12,1,10,?,?,?)`,
			row.id, thread, i+1, row.sender, row.reply, row.awaits, row.auto)
		exec(`INSERT INTO deliveries(msg,recipient,state,reason,claim,lease_until,expires_at)
			VALUES(?,?,?,CASE WHEN ?='failed' THEN 'agent_gone' END,
			CASE WHEN ?='claimed' THEN 'lease' END,CASE WHEN ?='claimed' THEN 10 END,4102444800000)`,
			row.id, row.recipient, row.state, row.state, row.state, row.state)
		ids = append(ids, row.id)
	}
	exec(`UPDATE messages SET sender_conv='claude/session' WHERE sender='agent:local/t1'`)
	exec(`UPDATE deliveries SET read_conv='claude/session' WHERE recipient='agent:local/t1'`)
	exec(`UPDATE messages SET deleted_at=2 WHERE id='deleted'`)
	ids = append(ids, "missing")
	x := &connection{s: f.s, ctx: t.Context(), out: newOutbound(nil)}
	for _, frameType := range []string{"conv.page", "conv.events"} {
		page := peerChatEvents(ids)
		page["peerChat"] = json.RawMessage(`{"missing":{"state":"read"}}`)
		if !x.convReply("", "local", "claude/session", frameType, page) {
			t.Fatal("transcript rejected")
		}
		frame := popPeerChatFrame(t, x, frameType)
		facts := get[map[string]channel.PeerMessage](frame, "peerChat")
		if want := map[string]string{
			"queued": "queued", "claimed": "claimed", "read": "read", "expired": "expired", "failed": "failed",
			"answered": "read", "auto": "read", "explicit": "read", "reply": "queued",
		}; len(facts) != len(want) {
			t.Fatalf("scoped facts: %+v", facts)
		} else {
			for msg, state := range want {
				if facts[msg].State != state {
					t.Errorf("%s state: %+v", msg, facts[msg])
				}
			}
		}
		if queued, claimed, read := facts["queued"], facts["claimed"], facts["read"]; queued.AwaitsReply ||
			!claimed.AwaitsReply || !read.AwaitsReply || read.Answered {
			t.Fatalf("waiting flags: %+v %+v %+v", queued, claimed, read)
		}
		if answered, explicit := facts["answered"], facts["explicit"]; !answered.Answered || !answered.AnswerAutoReply ||
			!explicit.Answered || explicit.AnswerAutoReply {
			t.Fatalf("answers: %+v %+v", answered, explicit)
		}
		if reply := facts["auto"]; !reply.AutoReply || reply.Answered ||
			reply.Dir != "in" || reply.From != "Frozen sender" || reply.To != "Builder" {
			t.Fatalf("incoming auto-reply: %+v", reply)
		}
		if sent := facts["read"]; sent.Dir != "out" || sent.From != "Frozen sender" || sent.To != "Reviewer" ||
			facts["failed"].Reason != "agent_gone" || bytes.Contains(frame["peerChat"], []byte("private body")) {
			t.Fatalf("outgoing facts: %s", frame["peerChat"])
		}
	}
	if err := f.s.State.Snapshot(t.Context(), "local", nil); err != nil {
		t.Fatal(err)
	}
	page := peerChatEvents([]string{"read", "unrelated"})
	if !x.convReply("archive", "local", "claude/session", "conv.page", page) {
		t.Fatal("archived transcript rejected")
	}
	facts := get[map[string]channel.PeerMessage](popPeerChatFrame(t, x, "conv.page"), "peerChat")
	if len(facts) != 1 || facts["read"].Dir != "out" || facts["read"].To != "t2" {
		t.Fatalf("archived facts: %+v", facts)
	}
}

func TestPeerChatPageBudgetAndOverflow(t *testing.T) {
	f, exec := peerChatFixture(t)
	var ids []string
	for i := 1; i <= 125; i++ {
		msg := fmt.Sprintf("msg_%016d", i)
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
			VALUES(?,'peer',?,'agent:local/t1','claude/session','Builder',x'','',x'',0,1,10)`, msg, i)
		exec(`INSERT INTO deliveries(msg,recipient,state) VALUES(?,'agent:local/t2','read')`, msg)
		ids = append(ids, msg)
	}
	x := &connection{s: f.s, ctx: t.Context(), out: newOutbound(nil)}
	for _, nearLimit := range []bool{false, true} {
		page := peerChatEvents(ids)
		page["cursor"] = json.RawMessage(`"cursor:page"`)
		if nearLimit {
			page["padding"], _ = json.Marshal(strings.Repeat("x", (64<<10)-len(page["events"])-1024))
		}
		if !x.convReply("page", "local", "claude/session", "conv.page", page) {
			t.Fatal("transcript rejected")
		}
		var batches [][]string
		for {
			next, ok := x.out.pop()
			var ref map[string]json.RawMessage
			if !ok || json.Unmarshal(next.data, &ref) != nil || len(next.data) > 64<<10 {
				t.Fatalf("invalid page or refs frame: %s", next.data)
			}
			if get[string](ref, "t") == "conv.page" {
				frame := ref
				inline := get[map[string]channel.PeerMessage](frame, "peerChat")
				if len(batches) == 0 || len(inline) == 0 || len(frame["peerChat"])+len(`,"peerChat":`) > pageChatBudget {
					t.Fatalf("nearLimit=%v: inline %d facts in %d bytes, %d batches before the page", nearLimit, len(inline), len(frame["peerChat"]), len(batches))
				}
				if get[string](frame, "cursor") != "cursor:page" {
					t.Fatalf("unexpected transcript cursor: %s", frame["cursor"])
				}
				if _, ok := x.out.pop(); ok {
					t.Fatal("unexpected frame after the transcript page")
				}
				page = frame
				break
			}
			batch := get[[]string](ref, "msgs")
			if get[string](ref, "t") != "chat.peerRefs" || len(batch) == 0 || len(batch) > pageChatRefBatch ||
				get[string](ref, "forCursor") != "cursor:page" || get[string](ref, "forRequest") != "page" {
				t.Fatalf("overflow frame: %+v", ref)
			}
			batches = append(batches, batch)
		}
		seen := get[map[string]channel.PeerMessage](page, "peerChat")
		for _, batch := range batches {
			msgs, _ := json.Marshal(batch)
			query := map[string]json.RawMessage{"msgs": msgs, "peer": json.RawMessage(`{"m":"local","key":"claude/session"}`)}
			x.chatRequest("chat.get", "get", "", "", query)
			hydrated := get[map[string]channel.PeerMessage](popPeerChatFrame(t, x, "chat.page"), "peerChat")
			if len(hydrated) != len(batch) {
				t.Fatalf("hydrated %d of %d", len(hydrated), len(batch))
			}
			for _, msg := range batch {
				if fact := hydrated[msg]; fact.State != "read" || seen[msg].State != "" {
					t.Fatalf("unexpected overflow fact for %s: %+v", msg, fact)
				}
				seen[msg] = hydrated[msg]
			}
			for _, scope := range []string{`{"m":"local","key":"claude/missing"}`, `{"m":"remote","key":"claude/session"}`} {
				query["peer"] = json.RawMessage(scope)
				x.chatRequest("chat.get", "get", "", "", query)
				if facts := get[map[string]channel.PeerMessage](popPeerChatFrame(t, x, "chat.page"), "peerChat"); len(facts) != 0 {
					t.Fatalf("overflow facts escaped scope %s: %+v", scope, facts)
				}
			}
		}
		if len(seen) != len(ids) {
			t.Fatalf("recovered %d of %d facts", len(seen), len(ids))
		}
	}
}

func TestPeerChatUsesRecordedConversations(t *testing.T) {
	f, exec := peerChatFixture(t)
	for i, row := range []struct{ id, sender, sent, recipient, read string }{
		{"sent", "t1", "claude/old", "t2", "claude/review"},
		{"received", "t2", "claude/review", "t1", "claude/old"},
		{"unbound", "t2", "claude/review", "t1", ""},
		{"unrelated", "t1", "claude/session", "t2", "claude/review"},
		{"resumed", "t2", "claude/old", "t1", "claude/session"},
	} {
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
			VALUES(?,'peer',?,'agent:local/'||?,?,'Sender',x'','',x'',0,1,10)`, row.id, i+1, row.sender, row.sent)
		exec(`INSERT INTO deliveries(msg,recipient,state,read_conv) VALUES(?,'agent:local/'||?,'read',NULLIF(?,''))`, row.id, row.recipient, row.read)
	}
	exec(`INSERT INTO sightings(machine,conv_key,kind,terminal,first_seen_at,last_seen_at)
		VALUES('local','claude/old','claude','t2',1,2)`)
	x := &connection{s: f.s, ctx: t.Context(), out: newOutbound(nil)}
	page := peerChatEvents([]string{"sent", "received", "unbound", "unrelated", "resumed"})
	if !x.convReply("old", "local", "claude/old", "conv.page", page) {
		t.Fatal("resumed transcript rejected")
	}
	facts := get[map[string]channel.PeerMessage](popPeerChatFrame(t, x, "conv.page"), "peerChat")
	if len(facts) != 3 || facts["sent"].Dir != "out" || facts["received"].Dir != "in" || facts["resumed"].Dir != "out" {
		t.Fatalf("resumed facts: %+v", facts)
	}
}

func TestPeerChatThreadAnswerAndUnsweptExpiry(t *testing.T) {
	f, exec := peerChatFixture(t)
	for i, row := range []struct{ id, from, to, state string }{
		{"thread-question", "t1", "t2", "read"},
		{"thread-answer", "t2", "t1", "read"},
		{"stale-queue", "t1", "t2", "queued"},
		{"stale-claim", "t1", "t2", "claimed"},
	} {
		exec(`INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
			VALUES(?,'peer',?,'agent:local/'||?,'claude/session','Sender',x'','',x'',0,1,10)`, row.id, i+1, row.from)
		exec(`INSERT INTO deliveries(msg,recipient,state,expires_at,claim,lease_until)
			VALUES(?,'agent:local/'||?,?,10,CASE WHEN ?='claimed' THEN 'lease' END,CASE WHEN ?='claimed' THEN 10 END)`,
			row.id, row.to, row.state, row.state, row.state)
	}
	x := &connection{s: f.s, ctx: t.Context(), out: newOutbound(nil)}
	page := peerChatEvents([]string{"thread-question", "thread-answer", "stale-queue", "stale-claim"})
	if !x.convReply("page", "local", "claude/session", "conv.page", page) {
		t.Fatal("transcript rejected")
	}
	facts := get[map[string]channel.PeerMessage](popPeerChatFrame(t, x, "conv.page"), "peerChat")
	if !facts["thread-question"].Answered {
		t.Errorf("thread question: %+v", facts["thread-question"])
	}
	if facts["stale-queue"].State != "expired" || facts["stale-claim"].State != "expired" {
		t.Errorf("unswept delivery: %+v %+v", facts["stale-queue"], facts["stale-claim"])
	}
}

// An open page asks what became of its files, and gets new addresses for them.
func TestBlobQuery(t *testing.T) {
	f := newAPI(t)
	c, err := channel.New(t.Context(), f.s.Store, channel.DefaultLimits())
	check(t, err)
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	ws, _ := connectWelcome(t, f)
	send(t, ws, map[string]any{"t": "blob.query", "id": "q", "blobs": []string{"blb_aaaaaaaaaaaaaaaa"}})
	if got := string(raw(read(t, ws))); !strings.Contains(got, `"t":"blob.states"`) || !strings.Contains(got, `"state":"gone"`) {
		t.Fatal(got)
	}
	send(t, ws, map[string]any{"t": "blob.query", "id": "r", "blobs": make([]string, blobsAsked+1)})
	if got := string(raw(read(t, ws))); !strings.Contains(got, `"code":"bad_request"`) {
		t.Fatal(got)
	}
}
