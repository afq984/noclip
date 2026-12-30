package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/coder/websocket"
)

type phone struct {
	c        *websocket.Conn
	messages chan map[string]json.RawMessage
	errors   chan error
	agents   map[string]hub.Agent
	last     map[string]map[string]json.RawMessage
	id       int
}

func value[T any](m map[string]json.RawMessage, key string) T {
	var v T
	json.Unmarshal(m[key], &v)
	return v
}
func (p *phone) send(t *testing.T, m map[string]any) {
	t.Helper()
	p.id++
	if _, ok := m["id"]; !ok && m["t"] != "auth" {
		m["id"] = strconv.Itoa(p.id)
	}
	b, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if e := p.c.Write(ctx, websocket.MessageText, b); e != nil {
		t.Fatal(e)
	}
}
func (p *phone) until(t *testing.T, predicate func() bool) {
	t.Helper()
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	for {
		if predicate() {
			return
		}
		select {
		case <-timer.C:
			t.Fatalf("phone timed out; agents=%+v last=%v", p.agents, p.last)
		case e := <-p.errors:
			t.Fatal(e)
		case m := <-p.messages:
			typ := value[string](m, "t")
			p.last[typ] = m
			switch typ {
			case "agents.snapshot", "agents.delta":
				field := "agents"
				if typ == "agents.delta" {
					field = "upsert"
					for _, item := range value[[]struct{ M, Term string }](m, "remove") {
						delete(p.agents, item.M+"/"+item.Term)
					}
				} else {
					clear(p.agents)
				}
				for _, a := range value[[]hub.Agent](m, field) {
					p.agents[a.M+"/"+a.Term] = a
				}
			case "err":
				t.Fatalf("hub error %s", mustJSON(m))
			}
		}
	}
}
func connectPhone(t *testing.T, base, origin, code string, client *http.Client, headers http.Header) *phone {
	return connectPhoneObserved(t, base, origin, code, client, headers, nil)
}

func connectPhoneObserved(t *testing.T, base, origin, code string, client *http.Client, headers http.Header, observe func([]byte)) *phone {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	body := strings.NewReader(mustJSON(map[string]string{"code": code, "name": "E2E phone", "publicKey": base64.RawURLEncoding.EncodeToString(spki)}))
	req, _ := http.NewRequest("POST", base+"/v1/pair", body)
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	resp, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	var paired map[string]string
	if e = json.NewDecoder(resp.Body).Decode(&paired); e != nil || resp.StatusCode != 200 {
		t.Fatal(resp.Status, paired, e)
	}
	c, _, e := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(base, "http")+"/v1/ws", &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{"hub.v1"}, CompressionMode: websocket.CompressionContextTakeover, HTTPHeader: req.Header})
	if e != nil {
		t.Fatal(e)
	}
	c.SetReadLimit(64 << 10)
	t.Cleanup(func() { c.CloseNow() })
	p := &phone{c: c, messages: make(chan map[string]json.RawMessage, 512), errors: make(chan error, 1), agents: map[string]hub.Agent{}, last: map[string]map[string]json.RawMessage{}}
	go func() {
		for {
			_, b, e := c.Read(context.Background())
			if e != nil {
				p.errors <- e
				return
			}
			if observe != nil {
				observe(b)
			}
			var m map[string]json.RawMessage
			if e = json.Unmarshal(b, &m); e != nil {
				p.errors <- e
				return
			}
			p.messages <- m
		}
	}()
	p.until(t, func() bool { return p.last["hello"] != nil })
	hello := p.last["hello"]
	h := sha256.Sum256(auth.Message(paired["hubId"], origin, value[string](hello, "nonce"), paired["deviceId"]))
	r, s, _ := ecdsa.Sign(rand.Reader, key, h[:])
	sig := base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
	p.send(t, map[string]any{"t": "auth", "proto": 4, "device": paired["deviceId"], "sig": sig})
	p.until(t, func() bool { return p.last["welcome"] != nil })
	p.send(t, map[string]any{"t": "resume", "agents": map[string]any{}, "boxSends": map[string]any{"since": 0}})
	return p
}
