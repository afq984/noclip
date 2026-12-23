// Package api serves the device-authenticated HTTP and WebSocket protocol.
package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/notify"
	"github.com/afq984/noclip/internal/hub/sendq"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/coder/websocket"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Server struct {
	Approvals   ApprovalService
	frameRevs   map[string]int64
	frameHashes map[string]string
	connMu      sync.Mutex
	conns       map[*websocket.Conn]context.CancelFunc
	connWG      sync.WaitGroup
	closed      bool
	rateMu      sync.Mutex
	rates       map[string]*deviceRate
	Auth        *auth.Auth
	Store       *store.Store
	State       *state.Registry
	Queue       *sendq.Queue
	Notify      *notify.Manager
	Chat        *channel.Service
	Coords      hub.Coordinators
	// Local reads this computer's conversations while "local" isn't linked. Nil
	// for a hub that doesn't.
	Local           hub.Coordinator
	PublicURL       string
	TailscaleLogins []string
	Dev             bool
	Assets          fs.FS
	Boxes           *Boxes
	authTimeout     time.Duration // zero uses the protocol's ten-second authentication window
	screensMu       sync.Mutex
	screens         map[string]*screenWatch
}

//go:embed csp.txt
var cspFile string

var csp = strings.TrimSpace(cspFile)

func loopback(host string) bool {
	h := host
	if strings.Contains(host, ":") {
		if parsed, _, e := net.SplitHostPort(host); e == nil {
			h = parsed
		}
	}
	h = strings.Trim(h, "[]")
	return h == "localhost" || net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback()
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	isBlob := strings.HasPrefix(r.URL.Path, "/v1/blob/")
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		w.Header().Set("Cache-Control", "no-store")
	}
	if len(s.TailscaleLogins) > 0 {
		login := r.Header.Get("Tailscale-User-Login")
		allowed := false
		for _, expected := range s.TailscaleLogins {
			if login != "" && equalASCIIFold(login, expected) {
				allowed = true
				break
			}
		}
		if !allowed {
			if login == "" {
				login = "none"
			}
			log.Printf("Tailscale login refused: login=%q X-Forwarded-For=%q", login, r.Header.Get("X-Forwarded-For"))
			if isBlob {
				writeJSON(w, 403, map[string]string{"code": "forbidden"})
			} else {
				http.Error(w, "This hub only accepts its owner's Tailscale account.", http.StatusForbidden)
			}
			return
		}
	}
	public, e := url.Parse(s.PublicURL)
	if e != nil || public.Host == "" {
		http.Error(w, "invalid public URL", 500)
		return
	}
	if !strings.EqualFold(r.Host, public.Host) && !loopback(r.Host) {
		http.Error(w, "unexpected Host", 421)
		return
	}
	if r.URL.Path == "/v1/ws" || r.URL.Path == "/v1/pair" || isBlob && (r.Method != http.MethodGet || r.Header.Get("Origin") != "") {
		origin := r.Header.Get("Origin")
		u, e := url.Parse(origin)
		if e != nil || origin == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (origin != public.Scheme+"://"+public.Host && !(s.Dev && (u.Scheme == "http" || u.Scheme == "https") && loopback(u.Host))) {
			if isBlob {
				writeJSON(w, 403, map[string]string{"code": "forbidden"})
			} else {
				http.Error(w, "unexpected Origin", 403)
			}
			return
		}
	}
	if isBlob {
		s.serveBlob(w, r)
		return
	}
	if r.URL.Path == "/v1/file" {
		s.serveLinkedFile(w, r)
		return
	}
	switch r.URL.Path {
	case "/v1/meta":
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		writeJSON(w, 200, map[string]any{"hubId": s.Auth.Info().HubID, "version": 1, "shell": "hub-v1", "vapidKey": s.Auth.Info().VAPID.Pub})
	case "/v1/pair":
		s.pair(w, r)
	case "/v1/ws":
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		s.socket(w, r)
	default:
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			http.NotFound(w, r)
			return
		}
		if s.Assets != nil {
			s.assets(w, r)
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<!doctype html><meta charset=utf-8><title>noclip</title><p>The hub API is running. Install the PWA assets with --assets.</p>")
	}
}
func equalASCIIFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if typ != "application/json" {
		writeJSON(w, 415, map[string]string{"code": "bad_request"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req struct{ Code, Name, PublicKey string }
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil {
		writeJSON(w, 400, map[string]string{"code": "bad_request"})
		return
	}
	var tail any
	if dec.Decode(&tail) != io.EOF {
		writeJSON(w, 400, map[string]string{"code": "bad_request"})
		return
	}
	d, e := s.Auth.Pair(r.Context(), req.Code, req.Name, req.PublicKey, r.UserAgent())
	if e != nil {
		status := 400
		switch e.Error() {
		case "wrong_code":
			status = 401
		case "expired":
			status = 410
		case "exhausted", "rate_limited":
			status = 429
		}
		var ae auth.Error
		if !errors.As(e, &ae) {
			status = 500
		}
		writeJSON(w, status, map[string]string{"code": publicError(e)})
		return
	}
	writeJSON(w, 200, map[string]string{"deviceId": d.ID, "hubId": s.Auth.Info().HubID, "vapidKey": s.Auth.Info().VAPID.Pub})
}

type connection struct {
	sendPaused   bool
	chatPaused   bool
	chatVersion  int64
	blobExpires  int64
	s            *Server
	c            *websocket.Conn
	out          *outbound
	ctx          context.Context
	cancel       context.CancelFunc
	device       string
	id           string
	mu           sync.Mutex
	resumed      bool
	epoch        string
	av, sv       int64
	boxSends     *int64           // the last box message pushed; nil until the app asks
	unsent       []state.Snapshot // pages of the list not yet queued; no delta goes before them
	watches      map[string]context.CancelFunc
	boxConvs     map[string]*boxConversation // by the same keys, under mu
	order        []string
	screenStops  map[string]func()
	ids          map[string]bool
	sends, convs []time.Time
}

func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(","+strings.ReplaceAll(r.Header.Get("Sec-WebSocket-Protocol"), " ", "")+",", ",hub.v1,") {
		http.Error(w, "hub.v1 subprotocol required", 400)
		return
	}
	c, e := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"hub.v1"}, InsecureSkipVerify: true, CompressionMode: websocket.CompressionContextTakeover, CompressionThreshold: 128})
	if e != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	s.connMu.Lock()
	if s.closed {
		s.connMu.Unlock()
		cancel()
		return
	}
	if s.conns == nil {
		s.conns = map[*websocket.Conn]context.CancelFunc{}
	}
	s.conns[c] = cancel
	s.connWG.Add(1)
	s.connMu.Unlock()
	defer func() { cancel(); s.connMu.Lock(); delete(s.conns, c); s.connMu.Unlock(); s.connWG.Done() }()
	nonce := randomNonce()
	if e = writeWS(ctx, c, map[string]any{"t": "hello", "proto": 3, "hubId": s.Auth.Info().HubID, "nonce": nonce, "now": time.Now().UnixMilli()}); e != nil {
		return
	}
	authTimeout := s.authTimeout
	if authTimeout == 0 {
		authTimeout = 10 * time.Second
	}
	// Read context deadlines destroy the connection before a close frame can be
	// sent. Close explicitly so slow valid clients see a retryable 4400.
	timer := time.AfterFunc(authTimeout, func() { c.Close(4400, "auth timeout") })
	_, b, e := c.Read(ctx)
	if !timer.Stop() {
		return
	}
	if e != nil {
		return
	}
	var a struct {
		T      string `json:"t"`
		Proto  int    `json:"proto"`
		Device string `json:"device"`
		Sig    string `json:"sig"`
	}
	if json.Unmarshal(b, &a) != nil || a.T != "auth" {
		c.Close(websocket.StatusCode(4401), "authentication required")
		return
	}
	if a.Proto != 3 {
		c.Close(websocket.StatusCode(4426), "protocol version")
		return
	}
	d, unregister, e := s.Auth.Register(ctx, a.Device, r.Header.Get("Origin"), nonce, a.Sig, func() { go c.Close(websocket.StatusCode(4403), "device revoked") })
	if e != nil {
		code := 4401
		if e.Error() == "revoked" {
			code = 4403
		}
		c.Close(websocket.StatusCode(code), "authentication refused")
		return
	}
	defer unregister()
	x := &connection{s: s, c: c, out: newOutbound(c), ctx: ctx, cancel: cancel, device: d.ID, blobExpires: time.Now().Add(24 * time.Hour).Unix(), id: hub.ID("conn_", 10), watches: map[string]context.CancelFunc{}, screenStops: map[string]func(){}, ids: map[string]bool{}}
	defer func() {
		s.Notify.Drop(x.id)
		x.mu.Lock()
		for _, cancel := range x.watches {
			cancel()
		}
		for _, stop := range x.screenStops {
			stop()
		}
		x.mu.Unlock()
	}()
	limits := map[string]any{"textBytes": s.Queue.Limits.TextBytes, "queuePerAgent": s.Queue.Limits.PerAgent}
	if s.Chat != nil {
		limits["attach"] = s.Chat.Chat().AttachmentLimits()
	}
	welcome := map[string]any{"t": "welcome", "device": map[string]string{"id": d.ID, "name": d.Name}, "epoch": s.State.Epoch, "now": time.Now().UnixMilli(), "vapidKey": s.Auth.Info().VAPID.Pub, "limits": limits, "settings": map[string]any{"delays": map[string]int{"needsYouS": int(s.Notify.NeedsDelay / time.Second)}}}
	if s.Boxes != nil {
		s.welcomeBoxes(ctx, d.ID, welcome)
	}
	if e = writeWS(ctx, c, welcome); e != nil {
		return
	}
	go func() {
		if x.out.run(ctx) != nil {
			cancel()
			c.CloseNow()
		}
	}()
	go x.publisher()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				deadline, stop := context.WithTimeout(ctx, 10*time.Second)
				err := c.Ping(deadline)
				stop()
				if err != nil {
					cancel()
					c.CloseNow()
					return
				}
			}
		}
	}()
	for {
		deadline, stop := context.WithTimeout(ctx, 60*time.Second)
		_, b, e := c.Read(deadline)
		stop()
		if e != nil {
			return
		}
		var req map[string]json.RawMessage
		if json.Unmarshal(b, &req) != nil {
			c.Close(websocket.StatusCode(4400), "invalid JSON")
			return
		}
		x.handle(req)
	}
}
func writeWS(ctx context.Context, c *websocket.Conn, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	d, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	return c.Write(d, websocket.MessageText, b)
}
func get[T any](r map[string]json.RawMessage, k string) T {
	var v T
	json.Unmarshal(r[k], &v)
	return v
}
func (x *connection) reply(id string, v any, priority int) {
	b, _ := json.Marshal(v)
	var m map[string]any
	json.Unmarshal(b, &m)
	if id != "" {
		m["re"] = id
	}
	x.out.push(m, priority)
}
func (x *connection) err(id, code string) {
	x.reply(id, map[string]string{"t": "err", "code": code, "msg": code}, 0)
}
func publicError(e error) string {
	if e == nil {
		return ""
	}
	for _, s := range []string{"bad_request", "bad_code", "expired", "exhausted", "wrong_code", "rate_limited", "rid_conflict", "too_late", "not_found", "too_large", "machine_unreachable", "verification_pending", "verification_required", "approvals_unavailable", "manager_required", "other_machine", "self", "unknown_manager", "cycle"} {
		if e.Error() == s {
			return s
		}
	}
	return "internal"
}
func (x *connection) handle(req map[string]json.RawMessage) {
	t, id := get[string](req, "t"), get[string](req, "id")
	if raw, ok := req["id"]; ok {
		var checked string
		if json.Unmarshal(raw, &checked) != nil || checked == "" {
			x.err("", "bad_request")
			return
		}
	}
	needsID := t != "ping" && t != "presence" && t != "screen.view" && t != "conv.close" && t != "chat.seen"
	if needsID && id == "" {
		x.err("", "bad_request")
		return
	}
	if len(id) > 16 || id != "" && x.ids[id] {
		x.err(id, "bad_request")
		return
	}
	if id != "" {
		if len(x.ids) >= 65536 {
			x.c.Close(4408, "request id budget exceeded")
			return
		}
		x.ids[id] = true
	}
	// A box's address never reaches a handler written for terminals.
	if t != "presence" && t != "box.send" && !strings.HasPrefix(t, "conv.") && namesBox(req) {
		if id != "" {
			x.err(id, "not_supported")
		}
		return
	}
	m, term := get[string](req, "m"), get[string](req, "term")
	if x.chatRequest(t, id, m, term, req) {
		return
	}
	switch t {
	case "file.open":
		x.openLinkedFile(id, req)
	case "file.ticket":
		x.linkedFileTicket(id, req)
	case "ping":
		x.s.Notify.Ping(x.id)
		x.reply(id, map[string]any{"t": "pong", "now": time.Now().UnixMilli()}, 0)
	case "presence":
		var p notify.Presence
		b, _ := json.Marshal(req)
		json.Unmarshal(b, &p)
		x.s.Notify.Presence(x.id, p)
	case "resume":
		boxSends, ok := boxSince(req)
		if !ok {
			x.err(id, "bad_request")
			return
		}
		x.mu.Lock()
		ar := get[struct {
			Epoch string `json:"epoch"`
			V     int64  `json:"v"`
		}](req, "agents")
		sr := get[struct {
			Since int64 `json:"since"`
		}](req, "sends")
		// What was sent arrives unless the socket closes, and a later resume can
		// overtake what is still queued: it moves no cursor back. Its sends
		// cursor isn't taken at all, as a reply can put the app's ahead of pages
		// still to come. Leaving agents or sends out asks for all of it again.
		// A list only part queued is dropped, and where the app says it is counts again.
		if len(x.unsent) > 0 {
			x.unsent, x.epoch = nil, ""
		}
		if ar.Epoch != x.epoch || ar.V > x.av {
			x.epoch, x.av = ar.Epoch, ar.V
		}
		if _, named := req["sends"]; !named || !x.resumed {
			x.sv = sr.Since
		}
		if x.boxSends == nil { // a later resume moves this one no more than the others
			x.boxSends = boxSends
		}
		x.sendPaused = false
		x.resumeChat(req)
		x.resumed = true
		x.catchup(x.s.State.Resume)
		x.mu.Unlock()
		if p, ok := req["presence"]; ok {
			var presence notify.Presence
			json.Unmarshal(p, &presence)
			x.s.Notify.Presence(x.id, presence)
		}
	case "agent.manage":
		var managed *bool
		raw, ok := req["managed"]
		if !ok || json.Unmarshal(raw, &managed) != nil || managed == nil || m == "" || term == "" {
			x.err(id, "bad_request")
			return
		}
		var by *hub.AgentRef
		if raw, ok := req["by"]; ok && (!*managed || json.Unmarshal(raw, &by) != nil) {
			x.err(id, "bad_request")
			return
		}
		if err := x.s.State.Manage(x.ctx, hub.AgentRef{M: m, Term: term}, *managed, by); err != nil {
			x.err(id, publicError(err))
			return
		}
		x.reply(id, map[string]any{"t": "ok"}, 0)
	case "ask.fetch", "ask.release", "approvals.set", "approvals.default.set":
		x.asks(id, t, m, term, req)
	case "box.create", "box.start", "box.stop", "box.delete", "agent.start", "agent.stop", "agent.resume", "agent.discard":
		x.boxRequest(id, t, req)
	case "box.send":
		x.boxSend(id, req)
	case "send":
		// A box is prompted with box.send. A send naming one is never typed into a terminal.
		_, box := req["box"]
		if _, agent := req["agent"]; box || agent {
			x.err(id, "bad_request")
			return
		}
		if !x.limit(false) {
			x.err(id, "rate_limited")
			return
		}
		var r sendq.Request
		b, _ := json.Marshal(req)
		if json.Unmarshal(b, &r) != nil {
			x.err(id, "bad_request")
			return
		}
		s, e := x.s.Queue.Submit(x.ctx, x.device, r)
		if e != nil {
			x.err(id, publicError(e))
			return
		}
		x.reply(id, s, 0)
	case "send.verify":
		if !x.limit(false) {
			x.err(id, "rate_limited")
			return
		}
		s, e := x.s.Queue.Verify(x.ctx, x.device, get[string](req, "rid"))
		if e != nil {
			x.err(id, publicError(e))
			return
		}
		x.reply(id, s, 0)
	case "send.cancel":
		s, e := x.s.Queue.Cancel(x.ctx, x.device, get[string](req, "rid"))
		if e != nil {
			x.err(id, publicError(e))
			return
		}
		x.reply(id, s, 0)
	case "send.query":
		rids := get[[]string](req, "rids")
		if len(rids) > 50 {
			x.err(id, "bad_request")
			return
		}
		for _, rid := range rids {
			if boxes.IsSendRID(rid) {
				if e := x.queryBoxSend(id, rid); e != nil {
					x.err(id, "internal")
					return
				}
				continue
			}
			s, e := x.s.Queue.Query(x.ctx, x.device, rid)
			if e != nil {
				x.err(id, "internal")
				return
			}
			x.reply(id, s, 0)
		}
	case "devices.list":
		devices, e := x.s.Auth.Devices(x.ctx, x.device)
		if e != nil {
			x.err(id, "internal")
			return
		}
		x.reply(id, map[string]any{"t": "devices", "devices": devices}, 0)
	case "devices.revoke":
		device := get[string](req, "device")
		if device == x.device {
			if x.out.replySync(x.ctx, map[string]string{"t": "ok", "re": id}) != nil {
				return
			}
		}
		if e := x.s.Auth.Revoke(x.ctx, device); e != nil {
			x.err(id, publicError(e))
			return
		}
		if device != x.device {
			x.reply(id, map[string]string{"t": "ok"}, 0)
		}
	case "rules.get", "rules.set":
		r, e := x.s.Notify.Rules(x.ctx, x.device)
		if t == "rules.set" {
			r, e = x.s.Notify.SetRules(x.ctx, x.device, get[map[string]json.RawMessage](req, "rules"))
		}
		if e != nil {
			x.err(id, publicError(e))
			return
		}
		x.reply(id, map[string]any{"t": "rules", "rules": r}, 0)
	case "push.subscribe":
		keys := get[map[string]string](req, "keys")
		e := x.s.Notify.Subscribe(x.ctx, x.device, get[string](req, "endpoint"), keys["p256dh"], keys["auth"], get[string](req, "replaces"))
		if e != nil {
			x.err(id, publicError(e))
			return
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
	case "push.unsubscribe":
		if e := x.s.Notify.Unsubscribe(x.ctx, x.device, get[string](req, "endpoint")); e != nil {
			x.err(id, "internal")
			return
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
	case "push.test":
		go func() {
			if e := x.s.Notify.Test(x.ctx, x.device); e != nil {
				x.err(id, publicError(e))
			} else {
				x.reply(id, map[string]string{"t": "ok"}, 0)
			}
		}()
	case "screen.view":
		x.screenView(m, term, get[bool](req, "on"), get[string](req, "rate"))
	case "screen.refresh":
		c, up := x.s.Coords.Get(m)
		if !up {
			x.err(id, "machine_unreachable")
			return
		}
		var rawFrame coordapi.CFrame
		if e := x.call(c, "screen.read", coordapi.ScreenReadParams{Terminal: term}, &rawFrame); e != nil {
			x.err(id, "coordinator")
			return
		}
		f := hub.FrameFromCoordinator(rawFrame)
		f.Rev = x.s.stampFrame(m, term, f.Hash)
		x.out.screen(m, term, f, true, id)
	case "history.query":
		x.history(req, id)
	case "history.summaries":
		x.summaries(req, id)
	case "conv.open", "conv.more", "conv.before", "conv.fetch", "conv.close":
		if !x.limit(true) {
			x.err(id, "rate_limited")
			return
		}
		x.conversation(t, id, m, req)
	default:
		x.err(id, "bad_request")
	}
}

type deviceRate struct{ sends, convs []time.Time }

func (x *connection) limit(conv bool) bool {
	s := x.s
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.rates == nil {
		s.rates = map[string]*deviceRate{}
	}
	r := s.rates[x.device]
	if r == nil {
		r = &deviceRate{}
		s.rates[x.device] = r
	}
	p := &r.sends
	if conv {
		p = &r.convs
	}
	now := time.Now()
	recent := []time.Time{}
	lastSec := 0
	for _, t := range *p {
		if now.Sub(t) < 10*time.Second {
			recent = append(recent, t)
		}
		if now.Sub(t) < time.Second {
			lastSec++
		}
	}
	maxSec := 10
	if conv {
		maxSec = 20
	}
	if lastSec >= maxSec || !conv && len(recent) >= 30 {
		*p = recent
		return false
	}
	*p = append(recent, now)
	return true
}
func (x *connection) publisher() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-x.ctx.Done():
			return
		case <-ticker.C:
			x.mu.Lock()
			if x.resumed {
				x.catchup(x.s.State.Catchup)
			}
			x.mu.Unlock()
		}
	}
}

// Subscribe-before-read is provided by the publisher's serialized cursor: any
// state committed during catch-up is included by this read or the next read.
func (x *connection) catchup(agents func(epoch string, v int64) []any) {
	x.catchupChat()
	if len(x.unsent) == 0 {
		for _, v := range agents(x.epoch, x.av) {
			x.pushState(v)
		}
	}
	x.sendPages()
	x.catchupBoxSends()
	if x.sendPaused {
		return
	}
	rows, more, e := x.s.Queue.Since(x.ctx, x.device, x.sv)
	if e != nil {
		return
	}
	for _, s := range rows {
		x.out.push(s, 0)
		x.sv = s.Version
	}
	if more {
		x.sendPaused = true
		x.out.push(map[string]any{"t": "sends.more", "since": x.sv}, 0)
	}
}

type historyCursor struct {
	At      *int64 `json:"at"`
	Machine string `json:"m"`
	Key     string `json:"key"`
}

func historyQuery(req map[string]json.RawMessage) (string, []any, int, error) {
	limit := get[int](req, "limit")
	if limit <= 0 {
		limit = 50
	}
	limit = min(50, limit)
	query := `SELECT machine,conv_key,kind,terminal,COALESCE(title,''),COALESCE(label,''),COALESCE(cwd,''),first_seen_at,last_seen_at,ended_at FROM sightings WHERE 1=1`
	args := []any{}
	for wire, col := range map[string]string{"m": "machine", "kind": "kind"} {
		if v := get[string](req, wire); v != "" {
			query += " AND " + col + "=?"
			args = append(args, v)
		}
	}
	if raw, ok := req["live"]; ok {
		var live bool
		if json.Unmarshal(raw, &live) != nil {
			return "", nil, 0, errBadHistoryQuery
		}
		if live {
			query += " AND ended_at IS NULL"
		} else {
			query += " AND ended_at IS NOT NULL"
		}
	}
	if q := get[string](req, "q"); q != "" {
		query += " AND (title LIKE ? OR label LIKE ? OR cwd LIKE ? OR conv_key LIKE ?)"
		for i := 0; i < 4; i++ {
			args = append(args, "%"+q+"%")
		}
	}
	if raw, ok := req["before"]; ok {
		var before *string
		if json.Unmarshal(raw, &before) != nil || before == nil {
			return "", nil, 0, errBadHistoryQuery
		}
		if *before != "" {
			var cursor historyCursor
			if json.Unmarshal([]byte(*before), &cursor) != nil || cursor.At == nil || cursor.Machine == "" || cursor.Key == "" {
				return "", nil, 0, errBadHistoryQuery
			}
			// Keep the outer timestamp bound so SQLite seeks to the cursor.
			query += " AND last_seen_at<=? AND (last_seen_at<? OR (last_seen_at=? AND (machine,conv_key)>(?,?)))"
			args = append(args, *cursor.At, *cursor.At, *cursor.At, cursor.Machine, cursor.Key)
		}
	}
	query += " ORDER BY last_seen_at DESC,machine,conv_key LIMIT ?"
	args = append(args, limit+1)
	return query, args, limit, nil
}

var errBadHistoryQuery = errors.New("bad history query")

func (x *connection) history(req map[string]json.RawMessage, id string) {
	query, args, limit, err := historyQuery(req)
	if err != nil {
		x.err(id, "bad_request")
		return
	}
	rows, e := x.s.Store.DB.QueryContext(x.ctx, query, args...)
	if e != nil {
		x.err(id, "internal")
		return
	}
	defer rows.Close()
	out := []any{}
	var cursor historyCursor
	more := false
	for rows.Next() {
		var m, k, kind, term, title, label, cwd string
		var first, last int64
		var ended *int64
		if rows.Scan(&m, &k, &kind, &term, &title, &label, &cwd, &first, &last, &ended) != nil {
			x.err(id, "internal")
			return
		}
		if len(out) == limit {
			more = true
			break
		}
		cursor = historyCursor{At: &last, Machine: m, Key: k}
		out = append(out, map[string]any{"m": m, "key": k, "kind": kind, "term": term, "title": title, "label": label, "cwd": cwd, "firstSeenAt": first, "lastSeenAt": last, "endedAt": ended, "live": ended == nil})
	}
	if rows.Err() != nil {
		x.err(id, "internal")
		return
	}
	next := ""
	if more {
		encoded, _ := json.Marshal(cursor)
		next = string(encoded)
	}
	x.reply(id, map[string]any{"t": "history.page", "rows": out, "next": next}, 2)
}
func (x *connection) summaries(req map[string]json.RawMessage, id string) {
	items := get[[]struct {
		M   string `json:"m"`
		Key string `json:"key"`
	}](req, "items")
	if len(items) > 32 {
		x.err(id, "bad_request")
		return
	}
	out := []any{}
	for _, item := range items {
		c, up := x.s.transcripts(item.M)
		if !up {
			out = append(out, map[string]string{"m": item.M, "key": item.Key, "state": "unreachable"})
			continue
		}
		var reply coordapi.SummariesResult
		if e := x.call(c, "transcript.summaries", coordapi.SummariesParams{Keys: []string{item.Key}}, &reply); e != nil {
			out = append(out, map[string]string{"m": item.M, "key": item.Key, "state": "missing"})
			continue
		}
		for _, v := range reply.Items {
			out = append(out, struct {
				M string `json:"m"`
				coordapi.Summary
			}{item.M, v})
		}
	}
	x.reply(id, map[string]any{"t": "history.summaries", "items": out}, 2)
}

func (x *connection) call(c hub.Coordinator, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(x.ctx, 10*time.Second)
	defer cancel()
	return c.Call(ctx, method, params, out)
}
