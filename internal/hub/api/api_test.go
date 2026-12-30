package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/approvals"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/notify"
	"github.com/afq984/noclip/internal/hub/sendq"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/webpush"
	"github.com/coder/websocket"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

type apiFixture struct {
	s      *Server
	http   *httptest.Server
	device auth.Device
	key    *ecdsa.PrivateKey
	fake   *hubtest.Fake
}

func newAPI(t *testing.T) *apiFixture {
	t.Helper()
	db := hubtest.Store(t)
	a := hubtest.Auth(t, db)
	device, key := hubtest.Pair(t, a, "Phone")
	st := state.New(db)
	fake := &hubtest.Fake{Up: true}
	q := sendq.New(db, st, fake)
	t.Cleanup(q.Close)
	n := notify.New(db, st, &webpush.Sender{Key: a.Secrets.VAPID, Subject: "mailto:op@example.com"})
	s := &Server{Auth: a, Store: db, State: st, Queue: q, Limits: hub.DefaultSendLimits(), Notify: n, Coords: fake, PublicURL: "https://hub.test"}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	st.Snapshot(context.Background(), "local", []hub.Agent{{M: "local", Term: "t1", Kind: "claude", Status: "idle",
		Conv: &hub.Conv{Key: "claude/session"}, Process: coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40}}})
	return &apiFixture{s, server, device, key, fake}
}
func read(t *testing.T, c *websocket.Conn) map[string]json.RawMessage {
	t.Helper()
	return readWithin(t, c, 4*time.Second)
}
func readWithin(t *testing.T, c *websocket.Conn, limit time.Duration) map[string]json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	_, b, e := c.Read(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var m map[string]json.RawMessage
	if e = json.Unmarshal(b, &m); e != nil {
		t.Fatal(e)
	}
	return m
}
func send(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := c.Write(ctx, websocket.MessageText, b); e != nil {
		t.Fatal(e)
	}
}
func connect(t *testing.T, f *apiFixture, compression websocket.CompressionMode) *websocket.Conn {
	t.Helper()
	c := dialFixture(t, f, compression)
	authenticateFixture(t, f, c)
	welcome := read(t, c)
	if get[string](welcome, "t") != "welcome" {
		t.Fatal(welcome)
	}
	if got := get[map[string]json.RawMessage](welcome, "settings")["delays"]; got == nil {
		t.Fatalf("missing notification delays: %s", welcome["settings"])
	}
	return c
}

func dialFixture(t *testing.T, f *apiFixture, compression websocket.CompressionMode) *websocket.Conn {
	t.Helper()
	c, _, e := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/v1/ws", &websocket.DialOptions{Subprotocols: []string{"hub.v1"}, CompressionMode: compression, HTTPHeader: http.Header{"Origin": []string{"https://hub.test"}}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func authenticateFixture(t *testing.T, f *apiFixture, c *websocket.Conn) {
	t.Helper()
	hello := read(t, c)
	if get[int](hello, "proto") != 3 {
		t.Fatalf("hub protocol: %s", hello["proto"])
	}
	sig := signFixtureHello(t, f, hello)
	send(t, c, map[string]any{"t": "auth", "proto": 3, "device": f.device.ID, "sig": sig})
}

func signFixtureHello(t *testing.T, f *apiFixture, hello map[string]json.RawMessage) string {
	t.Helper()
	nonce := get[string](hello, "nonce")
	h := sha256.Sum256(auth.Message(f.s.Auth.Info().HubID, "https://hub.test", nonce, f.device.ID))
	r, s, e := ecdsa.Sign(rand.Reader, f.key, h[:])
	if e != nil {
		t.Fatal(e)
	}
	return base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
}

func TestOldPhoneProtocolClosesForShellUpdate(t *testing.T) {
	f := newAPI(t)
	c := dialFixture(t, f, websocket.CompressionDisabled)
	sig := signFixtureHello(t, f, read(t, c))
	send(t, c, map[string]any{"t": "auth", "proto": 2, "device": f.device.ID, "sig": sig})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, msg, err := c.Read(ctx)
	if websocket.CloseStatus(err) != 4426 {
		t.Fatalf("old client got %s, %v; want close 4426", msg, err)
	}
}

// An app from before Codex speaks the same protocol, but must update before it sends anything.
func TestEarlierAppClosesForShellUpdate(t *testing.T) {
	f := newAPI(t)
	for shell, updates := range map[string]bool{"lit": true, "lit-2": false, "": false} {
		c := dialFixture(t, f, websocket.CompressionDisabled)
		sig := signFixtureHello(t, f, read(t, c))
		send(t, c, map[string]any{"t": "auth", "proto": 3, "device": f.device.ID, "sig": sig, "shell": shell})
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		_, msg, err := c.Read(ctx)
		cancel()
		if closed := websocket.CloseStatus(err) == 4426; closed != updates || !updates && err != nil {
			t.Fatalf("app %q got %s, %v", shell, msg, err)
		}
	}
}

func until(t *testing.T, c *websocket.Conn, typ string) map[string]json.RawMessage {
	t.Helper()
	for i := 0; i < 100; i++ {
		v := read(t, c)
		if get[string](v, "t") == typ {
			return v
		}
	}
	t.Fatal("missing " + typ)
	return nil
}

func TestHistoryCursorPagesLegacyIDsAtTheSameTimestamp(t *testing.T) {
	f := newAPI(t)
	if _, err := f.s.Store.DB.ExecContext(t.Context(), `DELETE FROM sightings;
		INSERT INTO sightings (machine,conv_key,kind,terminal,first_seen_at,last_seen_at) VALUES
		('A-1','claude/a','claude','term_1',1,20),
		('A-1:legacy','claude/a:more','claude','term_1',1,20),
		('A-1:legacy','claude/b','claude','term_1',1,20),
		('B.2','claude/a','claude','term_1',1,20),
		('A-1:legacy','claude/older','claude','term_1',1,10)`); err != nil {
		t.Fatal(err)
	}
	c := connect(t, f, websocket.CompressionDisabled)
	for _, m := range []string{"", "A-1:legacy"} {
		want := [][2]string{{"A-1", "claude/a"}, {"A-1:legacy", "claude/a:more"}, {"A-1:legacy", "claude/b"}, {"B.2", "claude/a"}, {"A-1:legacy", "claude/older"}}
		if m != "" {
			want = [][2]string{{m, "claude/a:more"}, {m, "claude/b"}, {m, "claude/older"}}
		}
		before := ""
		for i, pair := range want {
			id := fmt.Sprintf("all-%d", i)
			if m != "" {
				id = fmt.Sprintf("machine-%d", i)
			}
			send(t, c, map[string]any{"t": "history.query", "id": id, "limit": 1, "m": m, "before": before})
			reply := until(t, c, "history.page")
			rows := get[[]map[string]json.RawMessage](reply, "rows")
			if get[string](reply, "re") != id || len(rows) != 1 || get[string](rows[0], "m") != pair[0] || get[string](rows[0], "key") != pair[1] {
				t.Fatalf("page %d for %q: got %s, want %v", i, m, reply["rows"], pair)
			}
			before = get[string](reply, "next")
			if (before != "") != (i < len(want)-1) {
				t.Fatalf("page %d for %q: unexpected cursor %q", i, m, before)
			}
		}
	}
	for i, invalid := range []any{"20:A-1:legacy:claude/a:more", `{"m":"local","key":"claude/a"}`, 20} {
		id := fmt.Sprintf("bad-%d", i)
		send(t, c, map[string]any{"t": "history.query", "id": id, "before": invalid})
		reply := until(t, c, "err")
		if get[string](reply, "re") != id || get[string](reply, "code") != "bad_request" {
			t.Fatalf("bad cursor %#v: %v", invalid, reply)
		}
	}
}

func TestHistoryCursorSeeksRecencyIndexes(t *testing.T) {
	db := hubtest.Store(t).DB
	for _, tc := range []struct{ machine, seek string }{
		{"", "SEARCH sightings USING INDEX sightings_recent (last_seen_at<?)"},
		{"local", "SEARCH sightings USING INDEX sightings_machine_recent (machine=? AND last_seen_at<?)"},
	} {
		t.Run(tc.machine, func(t *testing.T) {
			before, err := json.Marshal(`{"at":20,"m":"local","key":"claude/a"}`)
			if err != nil {
				t.Fatal(err)
			}
			req := map[string]json.RawMessage{"before": before}
			if tc.machine != "" {
				req["m"], err = json.Marshal(tc.machine)
				if err != nil {
					t.Fatal(err)
				}
			}
			query, args, _, err := historyQuery(req)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan []string
			for rows.Next() {
				var id, parent, node int
				var detail string
				if err := rows.Scan(&id, &parent, &node, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(plan) != 1 || plan[0] != tc.seek {
				t.Fatalf("history cursor query plan: %v, want %q", plan, tc.seek)
			}
		})
	}
}

type approvalProbe struct{ called atomic.Bool }

func (*approvalProbe) Release(string) error { return nil }

func (p *approvalProbe) Set(context.Context, hub.AgentRef, string, *bool) error {
	p.called.Store(true)
	return nil
}

func (p *approvalProbe) SetDefault(context.Context, string, bool) error {
	p.called.Store(true)
	return nil
}

func TestAgyApprovalHoldUnavailable(t *testing.T) {
	f := newAPI(t)
	probe := &approvalProbe{}
	f.s.Approvals = probe
	if err := f.s.State.Snapshot(t.Context(), "local", []hub.Agent{{Term: "t2", Kind: "agy", Status: "idle", AgyMode: "plain"}}); err != nil {
		t.Fatal(err)
	}
	c := connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "approvals.set", "id": "hold", "m": "local", "term": "t2", "hold": true})
	reply := until(t, c, "err")
	if get[string](reply, "re") != "hold" || get[string](reply, "code") != "approvals_unavailable" ||
		get[map[string]string](reply, "detail")["reason"] != "agy_approvals" || probe.called.Load() {
		t.Fatalf("unexpected hold result: %v, backend called=%t", reply, probe.called.Load())
	}
	send(t, c, map[string]any{"t": "approvals.default.set", "id": "default", "kind": "agy", "hold": true})
	if reply := until(t, c, "err"); get[string](reply, "re") != "default" ||
		get[string](reply, "code") != "approvals_unavailable" || probe.called.Load() {
		t.Fatalf("unsupported default reached the service: %v", reply)
	}
}

func TestApprovalDefaultsWire(t *testing.T) {
	f := newAPI(t)
	f.s.Approvals = approvals.New(f.s.Store, f.s.State, 10*time.Minute)
	c := connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "resume", "id": "resume"})
	snapshot := until(t, c, "agents.snapshot")
	defaults := get[[]hub.ApprovalDefault](snapshot, "approvalDefaults")
	if len(defaults) != 2 || defaults[0].Kind != "claude" || defaults[1].Kind != "codex" ||
		!defaults[0].Hold || defaults[1].Hold {
		t.Fatalf("unexpected settings catalog: %+v", defaults)
	}
	send(t, c, map[string]any{"t": "approvals.default.set", "id": "set", "kind": "claude", "hold": false})
	ack, updated := false, false
	for !ack || !updated {
		reply := read(t, c)
		switch get[string](reply, "t") {
		case "ok":
			ack = get[string](reply, "re") == "set"
		case "agents.delta":
			next := get[[]hub.ApprovalDefault](reply, "approvalDefaults")
			updated = updated || len(next) == 2 && !next[0].Hold && !next[1].Hold
		case "err":
			t.Fatalf("setting harness default: %v", reply)
		}
	}
	c2 := connect(t, f, websocket.CompressionDisabled)
	send(t, c2, map[string]any{"t": "resume", "id": "resume"})
	snapshot = until(t, c2, "agents.snapshot")
	next := get[[]hub.ApprovalDefault](snapshot, "approvalDefaults")
	agents := get[[]hub.Agent](snapshot, "agents")
	if len(next) != 2 || next[0].Hold || len(agents) != 1 || agents[0].Approvals.Hold || agents[0].Approvals.Overridden {
		t.Fatalf("reconnecting device did not see the default: %+v %+v", next, agents)
	}
	for _, tc := range []struct {
		id   string
		hold any
		want hub.ApprovalSettings
	}{
		{"on", true, hub.ApprovalSettings{Hold: true, Overridden: true}},
		{"clear", nil, hub.ApprovalSettings{}},
	} {
		send(t, c, map[string]any{"t": "approvals.set", "id": tc.id, "m": "local", "term": "t1", "hold": tc.hold})
		updated := false
		for {
			reply := read(t, c2)
			for _, agent := range get[[]hub.Agent](reply, "upsert") {
				if agent.Term == "t1" && agent.Approvals == tc.want {
					updated = true
				}
			}
			if updated {
				break
			}
		}
		if reply := until(t, c, "ok"); get[string](reply, "re") != tc.id {
			t.Fatalf("unexpected override reply: %v", reply)
		}
	}
	for _, req := range []map[string]any{
		{"id": "missing-kind", "hold": true},
		{"id": "missing-hold", "kind": "claude"},
		{"id": "null-hold", "kind": "claude", "hold": nil},
		{"id": "string-hold", "kind": "claude", "hold": "true"},
	} {
		req["t"] = "approvals.default.set"
		send(t, c, req)
		if reply := until(t, c, "err"); get[string](reply, "re") != req["id"] || get[string](reply, "code") != "bad_request" {
			t.Fatalf("unexpected malformed default reply: %v", reply)
		}
	}
}

func TestHostOriginAndHTTPHeaders(t *testing.T) {
	f := newAPI(t)
	for _, tc := range []struct {
		host, origin, path, method string
		status                     int
	}{{"evil.test", "", "/v1/meta", "GET", 421}, {"127.0.0.1", "https://evil.test", "/v1/ws", "GET", 403}, {"127.0.0.1", "", "/v1/pair", "POST", 403}, {"hub.test", "https://hub.test", "/v1/pair", "POST", 415}, {"hub.test", "", "/v1/meta", "GET", 200}} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = tc.host
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%+v: %d", tc, w.Code)
		}
		if w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("security headers missing")
		}
	}
}

func TestTailscaleLoginGate(t *testing.T) {
	f := newAPI(t)
	f.s.Assets = fstest.MapFS{"app.js": &fstest.MapFile{Data: []byte("// asset")}}
	f.s.TailscaleLogins = []string{"other@example.com", "Owner@example.com", "s@example.com"}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	for _, tc := range []struct {
		path, login string
		status      int
	}{
		{"/app.js", "", 403}, {"/v1/meta", "", 403}, {"/v1/pair", "", 403}, {"/v1/ws", "", 403},
		{"/app.js", "wrong@example.com", 403},
		{"/app.js", "owner@EXAMPLE.COM", 200},
		{"/v1/meta", "OWNER@example.com", 200},
		{"/app.js", "other@example.com", 200},
		{"/app.js", " Owner@example.com", 403},
		{"/app.js", "Owner@example.com ", 403},
		{"/app.js", "ſ@example.com", 403},
	} {
		t.Run(tc.path+tc.login, func(t *testing.T) {
			logs.Reset()
			r := httptest.NewRequest("GET", tc.path, nil)
			r.Host = "localhost"
			r.Header.Set("Tailscale-User-Login", tc.login)
			r.Header.Set("X-Forwarded-For", "192.0.2.2")
			r.Header.Set("Origin", f.s.PublicURL)
			if tc.path == "/v1/ws" {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
			}
			w := httptest.NewRecorder()
			f.s.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
			if tc.status == 403 {
				if w.Body.String() != "This hub only accepts its owner's Tailscale account.\n" {
					t.Fatal(w.Body.String())
				}
				presented := tc.login
				if presented == "" {
					presented = "none"
				}
				if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), fmt.Sprintf("login=%q", presented)) || !strings.Contains(logs.String(), `X-Forwarded-For="192.0.2.2"`) {
					t.Fatal("unexpected refusal log:", logs.String())
				}
			}
		})
	}
	f.s.TailscaleLogins = nil
	for _, login := range []string{"", "wrong@example.com"} {
		r := httptest.NewRequest("GET", "/v1/meta", nil)
		r.Host = "localhost"
		r.Header.Set("Tailscale-User-Login", login)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal("disabled login gate changed behavior", w.Code)
		}
	}
}
func TestAuthenticationTimeoutIsRetryable(t *testing.T) {
	f := newAPI(t)
	f.s.authTimeout = 30 * time.Millisecond
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/v1/ws", &websocket.DialOptions{
		Subprotocols: []string{"hub.v1"}, HTTPHeader: http.Header{"Origin": []string{"https://hub.test"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if get[string](read(t, c), "t") != "hello" {
		t.Fatal("missing hello")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != 4400 || !strings.Contains(err.Error(), "auth timeout") {
		t.Fatalf("expected retryable auth timeout, got %v", err)
	}
	var revoked any
	if err := f.s.Store.DB.QueryRow("SELECT revoked_at FROM devices WHERE id=?", f.device.ID).Scan(&revoked); err != nil || revoked != nil {
		t.Fatalf("timeout changed credential: %v %v", revoked, err)
	}
}

func TestFreshAppDeepLinksAndMissingAssets(t *testing.T) {
	f := newAPI(t)
	f.s.Assets = fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>Shell</title>")}}
	for _, tc := range []struct {
		method, path, accept string
		status               int
	}{
		{"GET", "/a/local/t7?s=claude%2Fx&d=dlg_1", "text/html", 200},
		{"GET", "/pair", "text/html,application/xhtml+xml;q=0.9", 200},
		{"GET", "/pair", "text/html;q=0,application/json", 404},
		{"GET", "/pair", "application/json", 404},
		{"GET", "/assets/missing", "text/html", 404},
		{"GET", "/assets/missing.js", "text/html", 404},
		{"GET", "/missing.js", "text/html", 404},
		{"GET", "/sw.js", "text/html", 404},
		{"GET", "/v1/missing", "text/html", 404},
		{"HEAD", "/pair", "text/html", 404},
	} {
		t.Run(tc.method+tc.path+tc.accept, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Host = "hub.test"
			r.Header.Set("Accept", tc.accept)
			w := httptest.NewRecorder()
			f.s.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.status == 200 && (w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "Shell") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html")) {
				t.Fatal("missing uncached shell", w.Header())
			}
		})
	}
}

func TestWebsocketResumeSendSettingsAndRevocation(t *testing.T) {
	for _, compression := range []websocket.CompressionMode{websocket.CompressionDisabled, websocket.CompressionContextTakeover} {
		t.Run(fmt.Sprint(compression), func(t *testing.T) {
			f := newAPI(t)
			c := connect(t, f, compression)
			send(t, c, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{}, "sends": map[string]any{"since": 0}})
			snapshot := until(t, c, "agents.snapshot")
			epoch := get[string](snapshot, "epoch")
			v := get[int64](snapshot, "v")
			a, _, _ := f.s.State.Get("local", "t1")
			a.Status = "working"
			f.s.State.Observe(context.Background(), a)
			delta := until(t, c, "agents.delta")
			if get[int64](delta, "v") != v+1 || get[string](delta, "epoch") != epoch {
				t.Fatal("nonsequential agent delta")
			}
			send(t, c, map[string]any{"t": "send", "id": "2", "rid": "api-send1", "m": "local", "term": "t1", "kind": "text", "aim": map[string]any{"conv": "claude/session", "lastPrompt": nil, "dialog": nil}, "payload": map[string]any{"text": "private text"}})
			accepted := until(t, c, "send.state")
			if get[string](accepted, "rid") != "api-send1" {
				t.Fatal(accepted)
			}
			send(t, c, map[string]any{"t": "send.cancel", "id": "3", "rid": "api-send1"})
			for {
				state := until(t, c, "send.state")
				if get[string](state, "outcome") == "cancelled" {
					break
				}
			}
			send(t, c, map[string]any{"t": "rules.set", "id": "4", "rules": map[string]any{"showText": false}})
			rules := until(t, c, "rules")
			if get[map[string]bool](rules, "rules")["showText"] {
				t.Fatal("rules did not save")
			}
			send(t, c, map[string]any{"t": "devices.list", "id": "5"})
			until(t, c, "devices")
			send(t, c, map[string]any{"t": "history.query", "id": "6"})
			history := until(t, c, "history.page")
			if len(get[[]any](history, "rows")) != 1 {
				t.Fatal("missing sighting")
			}
			send(t, c, map[string]any{"t": "ping", "id": "7"})
			until(t, c, "pong")
			send(t, c, map[string]any{"t": "unrecognized", "id": "8"})
			err := until(t, c, "err")
			if get[string](err, "code") != "bad_request" {
				t.Fatal(err)
			}
			if e := f.s.Auth.Revoke(context.Background(), f.device.ID); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			for {
				_, _, e := c.Read(ctx)
				if e != nil {
					if websocket.CloseStatus(e) != 4403 {
						t.Fatal(e)
					}
					break
				}
			}
		})
	}
}
func TestConversationForwardingAndScreenDiff(t *testing.T) {
	f := newAPI(t)
	f.fake.Handler = func(_ context.Context, m string, p, out any) error {
		switch m {
		case "transcript.open":
			return hubtest.Put(out, map[string]any{"stream": map[string]string{"key": "claude/session"}})
		case "transcript.read":
			return hubtest.Put(out, map[string]any{"events": []any{}, "cursor": "cursor", "more": false})
		case "transcript.fetch":
			return hubtest.Put(out, map[string]any{"text": "fixture content"})
		default:
			return hubtest.Put(out, coordapi.SendResult{Outcome: "delivered"})
		}
	}
	screen := hubtest.NewStream()
	conv := hubtest.NewStream()
	var mu sync.Mutex
	watched := []string{}
	f.fake.WatchHandler = func(_ context.Context, m string, _ any) (hub.Stream, error) {
		mu.Lock()
		watched = append(watched, m)
		mu.Unlock()
		if m == "screen.watch" {
			return screen, nil
		}
		return conv, nil
	}
	c := connect(t, f, websocket.CompressionContextTakeover)
	send(t, c, map[string]any{"t": "conv.open", "id": "1", "m": "local", "key": "claude/session"})
	until(t, c, "conv.page")
	conv.Push(map[string]any{"events": []any{map[string]string{"text": "fixture event"}}, "cursor": "next"})
	until(t, c, "conv.events")
	conv.Push(map[string]string{"type": "moved", "key": "claude/new"})
	moved := until(t, c, "conv.moved")
	if get[string](moved, "to") != "claude/new" || get[string](moved, "key") != "claude/session" {
		t.Fatal("lost move destination")
	}
	send(t, c, map[string]any{"t": "conv.fetch", "id": "2", "m": "local", "key": "claude/session", "handle": "x"})
	until(t, c, "conv.text")
	send(t, c, map[string]any{"t": "screen.view", "m": "local", "term": "t1", "on": true, "rate": "normal"})
	frame := hub.Frame{Hash: "h1", Stable: "s1", At: time.Now().UnixMilli(), Styles: json.RawMessage(`[{}]`), Lines: []json.RawMessage{json.RawMessage(`[["row 1",0]]`), json.RawMessage(`[["row 2",0]]`)}, RowHashes: []string{"1", "2"}}
	screen.Push(frame)
	full := until(t, c, "screen.frame")
	if _, ok := full["rowHashes"]; ok {
		t.Fatal("private coordinator analysis leaked")
	}
	base := get[int64](full, "rev")
	time.Sleep(1050 * time.Millisecond)
	frame.Hash = "h2"
	frame.Lines[1] = json.RawMessage(`[["changed",0]]`)
	frame.RowHashes = []string{"1", "3"}
	screen.Push(frame)
	diff := until(t, c, "screen.diff")
	if get[int64](diff, "base") != base || len(get[[]any](diff, "set")) != 1 {
		t.Fatal("bad per-viewer diff", diff)
	}
	send(t, c, map[string]any{"t": "conv.close", "m": "local", "key": "claude/session"})
	select {
	case <-conv.Done:
	case <-time.After(time.Second):
		t.Fatal("watch did not cancel")
	}
}

// With no link to herdr, this computer's conversations are read by the hub, and
// one that is open goes on when the link drops.
func TestConversationWithoutTheLink(t *testing.T) {
	f := newAPI(t)
	linked, files := hubtest.NewStream(), hubtest.NewStream()
	f.fake.Handler = func(_ context.Context, m string, _, out any) error {
		if m == "transcript.open" {
			return hubtest.Put(out, map[string]any{"stream": map[string]string{"key": "claude/session"}})
		}
		return hubtest.Put(out, map[string]any{"events": []any{}, "cursor": "a", "more": false})
	}
	f.fake.WatchHandler = func(context.Context, string, any) (hub.Stream, error) { return linked, nil }
	local := &hubtest.Fake{Handler: f.fake.Handler}
	at := make(chan any, 1)
	local.WatchHandler = func(_ context.Context, _ string, p any) (hub.Stream, error) {
		at <- p.(map[string]any)["cursor"]
		return files, nil
	}
	f.s.Local = local
	c := connect(t, f, websocket.CompressionContextTakeover)
	send(t, c, map[string]any{"t": "conv.open", "id": "1", "m": "local", "key": "claude/session"})
	until(t, c, "conv.page")
	linked.Push(map[string]any{"events": []any{}, "cursor": "b"})
	until(t, c, "conv.events")
	linked.Close()
	select {
	case got := <-at:
		if string(got.(json.RawMessage)) != `"b"` {
			t.Fatalf("went on from %s", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("not taken over")
	}
	files.Push(map[string]any{"events": []any{map[string]string{"text": "more"}}, "cursor": "c"})
	until(t, c, "conv.events")
	// And a new one is read without the link.
	f.fake.Up = false
	send(t, c, map[string]any{"t": "conv.open", "id": "2", "m": "local", "key": "claude/session"})
	until(t, c, "conv.page")
	send(t, c, map[string]any{"t": "conv.open", "id": "3", "m": "remote", "key": "claude/session"})
	if got := until(t, c, "err"); get[string](got, "code") != "machine_unreachable" {
		t.Fatal(got)
	}
}
func TestPriorityAndCoalescingBudgets(t *testing.T) {
	o := &outbound{wake: make(chan struct{}, 1)}
	o.push(map[string]string{"t": "agents.delta"}, 1)
	o.push(map[string]string{"t": "pong"}, 0)
	if x, _ := o.pop(); !strings.Contains(string(x.data), "pong") {
		t.Fatal("priority inversion")
	}
	o.add(item{screen: &screenItem{}, key: "agent", size: 20})
	o.add(item{screen: &screenItem{}, key: "agent", size: 30})
	if o.bytes != len(o.items[0].data)+30 {
		t.Fatal("coalescing accounting")
	}
	n := 0
	for _, x := range o.items {
		if x.screen != nil {
			n++
		}
	}
	if n != 1 {
		t.Fatal("screen queue did not coalesce")
	}
}

func TestScreenDeliversLastChangeAfterViewerInterval(t *testing.T) {
	s := &Server{}
	o := &outbound{wake: make(chan struct{}, 1)}
	x := &connection{out: o}
	frame := hub.Frame{Hash: "changed", Styles: json.RawMessage(`[{}]`)}
	v := &screenViewer{x: x, rate: time.Second, last: time.Now(), lastHash: "old"}
	w := &screenWatch{m: "local", t: "t1", last: &frame, viewers: map[string]*screenViewer{"viewer": v}}
	s.flushScreen(w)
	if len(o.items) != 0 {
		t.Fatal("screen sent before rate interval")
	}
	v.last = time.Now().Add(-2 * time.Second)
	s.flushScreen(w)
	if len(o.items) != 1 {
		t.Fatal("last screen change lost without another coordinator event")
	}
	s.flushScreen(w)
	if len(o.items) != 1 {
		t.Fatal("unchanged screen resent")
	}
	o.dropScreen("local\x00t1")
	if len(o.items) != 0 {
		t.Fatal("hidden screen remained queued")
	}
}

func TestAgentManageRequestPublishesProtocolMark(t *testing.T) {
	f := newAPI(t)
	manager := hub.AgentRef{M: "local", Term: "owner"}
	if err := f.s.State.Observe(t.Context(), hub.Agent{M: manager.M, Term: manager.Term, Status: "idle"}); err != nil {
		t.Fatal(err)
	}
	c := connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "resume", "id": "resume"})
	for get[string](read(t, c), "t") != "agents.snapshot" {
	}
	send(t, c, map[string]any{"t": "agent.manage", "id": "no-manager", "m": "local", "term": "t1", "managed": true})
	if msg := read(t, c); get[string](msg, "code") != "manager_required" {
		t.Fatalf("missing manager: %s", msg)
	}
	send(t, c, map[string]any{"t": "agent.manage", "id": "unmark-with-manager", "m": "local", "term": "t1", "managed": false, "by": manager})
	if msg := read(t, c); get[string](msg, "code") != "bad_request" {
		t.Fatalf("unmark with manager: %s", msg)
	}
	for i, managed := range []bool{true, false} {
		id := fmt.Sprint("manage", i)
		request := map[string]any{"t": "agent.manage", "id": id, "m": "local", "term": "t1", "managed": managed}
		if managed {
			request["by"] = manager
		}
		send(t, c, request)
		ack, delta := false, false
		for !ack || !delta {
			msg := read(t, c)
			if get[string](msg, "t") == "err" {
				t.Fatal(msg)
			}
			if get[string](msg, "re") == id {
				ack = true
			}
			if get[string](msg, "t") == "agents.delta" {
				agents := get[[]hub.Agent](msg, "upsert")
				if len(agents) > 0 && agents[0].Term == "t1" {
					if (agents[0].Managed != nil) != managed || managed && (agents[0].Managed.By == nil || *agents[0].Managed.By != manager) {
						t.Fatal(string(msg["upsert"]))
					}
					delta = true
				}
			}
		}
		var n int
		if err := f.s.Store.DB.QueryRow("SELECT COUNT(*) FROM managed_agents").Scan(&n); err != nil || (n == 1) != managed {
			t.Fatal(n, err)
		}
	}
	for _, value := range []any{nil, "true", 1} {
		send(t, c, map[string]any{"t": "agent.manage", "m": "local", "term": "t1", "managed": value})
		if msg := read(t, c); get[string](msg, "code") != "bad_request" {
			t.Fatal(msg)
		}
	}
}
