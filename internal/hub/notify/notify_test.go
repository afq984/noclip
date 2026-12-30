package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/webpush"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnoozePrivacyAndSubscriptionExpiry(t *testing.T) {
	ctx := context.Background()
	s := hubtest.Store(t)
	auth := hubtest.Auth(t, s)
	device, _ := hubtest.Pair(t, auth, "Phone")
	st := state.New(s)
	var status atomic.Int32
	status.Store(410)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(int(status.Load())) }))
	defer srv.Close()
	n := New(s, st, &webpush.Sender{Key: auth.Secrets.VAPID, Subject: "mailto:op@example.com", Client: srv.Client()})
	n.NeedsDelay = 0
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	p := base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	a := base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	if e := n.Subscribe(ctx, device.ID, srv.URL+"/one", p, a, ""); e != nil {
		t.Fatal(e)
	}
	if e := n.Subscribe(ctx, device.ID, srv.URL+"/two", p, a, srv.URL+"/one"); e != nil {
		t.Fatal(e)
	}
	var count int
	s.DB.QueryRow("SELECT COUNT(*) FROM push_subscriptions").Scan(&count)
	if count != 1 {
		t.Fatal("replacement kept old subscription")
	}
	until := time.Now().Add(time.Hour).UnixMilli()
	patch := map[string]json.RawMessage{"snoozeUntil": json.RawMessage(fmt.Sprint(until)), "showText": json.RawMessage("false")}
	if _, e := n.SetRules(ctx, device.ID, patch); e != nil {
		t.Fatal(e)
	}
	agent := boxAgent("a-1", "blocked", "private")
	st.Box(hub.Box{Box: "b-1", Phase: "running"})
	st.BoxAgents("b-1", []hub.Agent{agent})
	if e := n.Tick(ctx, time.Now()); e != nil {
		t.Fatal(e)
	}
	s.DB.QueryRow("SELECT snoozed_n FROM notify_rules").Scan(&count)
	if count != 1 {
		t.Fatal("snooze counter", count)
	}
	payload := n.payload(agent, "needs_you", false, 1, nil, time.Now())
	if strings.Contains(fmt.Sprint(payload), "private") {
		t.Fatal("private text leaked")
	}
	if e := n.Tick(ctx, time.Now().Add(2*time.Hour)); e != nil {
		t.Fatal(e)
	}
	s.DB.QueryRow("SELECT COUNT(*) FROM push_subscriptions").Scan(&count)
	if count != 0 {
		t.Fatal("410 subscription retained")
	}
	s.DB.QueryRow("SELECT snoozed_n FROM notify_rules").Scan(&count)
	if count != 0 {
		t.Fatal("snooze summary did not reset")
	}
}

func TestPresenceSuppressesPushUntilLeaving(t *testing.T) {
	r := newBoxRig(t)
	a := boxAgent("a-1", "blocked", "q")
	r.n.Presence("socket", Presence{M: a.M, Term: a.Term, Visible: true, Active: true})
	r.n.NeedsDelay = 0
	if got := r.after(0, a); got != 0 {
		t.Fatal(got)
	}
	r.n.Drop("socket")
	if got := r.after(time.Second, a); got != 1 {
		t.Fatal(got)
	}
}
