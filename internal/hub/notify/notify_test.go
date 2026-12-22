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
	"sync/atomic"
	"testing"
	"time"
)

func TestBlockedPeriodDedupPresenceAndRestart(t *testing.T) {
	ctx := context.Background()
	s := hubtest.Store(t)
	auth := hubtest.Auth(t, s)
	device, _ := hubtest.Pair(t, auth, "Phone")
	st := state.New(s)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(201) }))
	defer server.Close()
	sender := &webpush.Sender{Key: auth.Secrets.VAPID, Subject: "mailto:operator@example.com", Client: server.Client()}
	n := New(s, st, sender)
	n.NeedsDelay = 0
	pub, _ := ecdh.P256().GenerateKey(rand.Reader)
	authKey := make([]byte, 16)
	rand.Read(authKey)
	if e := n.Subscribe(ctx, device.ID, server.URL+"/push", base64.RawURLEncoding.EncodeToString(pub.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(authKey), ""); e != nil {
		t.Fatal(e)
	}
	a := hub.Agent{M: "local", Term: "t1", Name: "Agent", Status: "blocked", StateSeq: 7, Conv: &hub.Conv{Key: "claude/session"}, Ask: &hub.Dialog{Hash: "hash", Kind: "question"}}
	st.Snapshot(ctx, "local", []hub.Agent{a})
	n.Presence("socket", Presence{M: "local", Term: "t1", Visible: true, Active: true})
	now := time.Now()
	if e := n.Tick(ctx, now); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 0 {
		t.Fatal("presence did not suppress push")
	}
	n.Drop("socket")
	if e := n.Tick(ctx, now.Add(time.Second)); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 1 {
		t.Fatal("leaving presence failed to push")
	}
	a.Ask.Hash = "next question"
	st.Observe(ctx, a)
	if e := n.Tick(ctx, now.Add(2*time.Second)); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 1 {
		t.Fatal("second dialog pushed in same blocked period")
	}
	n = New(s, st, sender)
	n.NeedsDelay = 0
	if e := n.Tick(ctx, now.Add(3*time.Second)); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 1 {
		t.Fatal("restart repeated push")
	}
	a.Status = "working"
	a.Ask = nil
	st.Observe(ctx, a)
	a.Status = "blocked"
	a.StateSeq++
	st.Observe(ctx, a)
	n.Tick(ctx, now.Add(4*time.Second))
	if calls.Load() != 2 {
		t.Fatal("new blocked period did not push")
	}
}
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
	agent := hub.Agent{M: "local", Term: "t1", Label: "Agent", Status: "blocked", StateSeq: 5, Ask: &hub.Dialog{Hash: "hash", Subject: "private screen text"}}
	st.Snapshot(ctx, "local", []hub.Agent{agent})
	if e := n.Tick(ctx, time.Now()); e != nil {
		t.Fatal(e)
	}
	s.DB.QueryRow("SELECT snoozed_n FROM notify_rules").Scan(&count)
	if count != 1 {
		t.Fatal("snooze counter", count)
	}
	payload := n.payload(agent, "needs_you", false, 1, nil, time.Now())
	if _, ok := payload["ask"]; ok {
		t.Fatal("showText=false leaked ask")
	}
	if payload["body"] == "private screen text" {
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

func TestManagedAgentsExcludedFromPushesSummariesAndBadge(t *testing.T) {
	ctx := context.Background()
	db := hubtest.Store(t)
	auth := hubtest.Auth(t, db)
	device, _ := hubtest.Pair(t, auth, "Phone")
	st := state.New(db)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(201) }))
	defer server.Close()
	n := New(db, st, &webpush.Sender{Key: auth.Secrets.VAPID, Subject: "mailto:op@example.com", Client: server.Client()})
	n.NeedsDelay = 0
	n.FinishedDelay = 0
	pub, _ := ecdh.P256().GenerateKey(rand.Reader)
	key := make([]byte, 16)
	rand.Read(key)
	if err := n.Subscribe(ctx, device.ID, server.URL+"/push", base64.RawURLEncoding.EncodeToString(pub.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(key), ""); err != nil {
		t.Fatal(err)
	}
	st.Machine(hub.Machine{M: "local", State: "up"})
	owner := hub.AgentRef{M: "local", Term: "owner"}
	other := hub.AgentRef{M: "local", Term: "other"}
	if err := st.Snapshot(ctx, "local", []hub.Agent{{Term: owner.Term, Status: "idle"}, {Term: other.Term, Status: "idle"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		term := fmt.Sprint("worker", i)
		by := &other
		if i == 0 {
			by = &owner
		}
		if err := st.Manage(ctx, hub.AgentRef{M: "local", Term: term}, true, by); err != nil {
			t.Fatal(err)
		}
		if err := st.Observe(ctx, hub.Agent{M: "local", Term: term, Status: "blocked", StateSeq: 1}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for _, at := range []time.Time{now, now.Add(11 * time.Second)} {
		if err := n.Tick(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 || len(n.bursts) != 0 {
		t.Fatal("managed agents notified", calls.Load(), n.bursts)
	}
	if badge, _ := attentionSummary(st.All()); badge != 0 {
		t.Fatalf("managed agents added %d to the badge", badge)
	}
	var count int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM notifications").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err := db.DB.Exec("UPDATE notify_rules SET snooze_until=? WHERE device_id=?", now.Add(time.Minute).UnixMilli(), device.ID); err != nil {
		t.Fatal(err)
	}

	if err := st.Observe(ctx, hub.Agent{M: "local", Term: "mine", Status: "blocked", StateSeq: 1}); err != nil {
		t.Fatal(err)
	}
	if err := n.Tick(ctx, now.Add(12*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.QueryRow("SELECT snoozed_n FROM notify_rules WHERE device_id=?", device.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("managed agent entered snooze summary", count, err)
	}
	// A fresh normal push and the pending snooze summary both have badge one.
	if _, err := db.DB.Exec("UPDATE notify_rules SET snooze_until=NULL WHERE device_id=?", device.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.Observe(ctx, hub.Agent{M: "local", Term: "mine", Status: "blocked", StateSeq: 2}); err != nil {
		t.Fatal(err)
	}
	if err := n.Tick(ctx, now.Add(13*time.Second)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("expected only mine summary and push", calls.Load())
	}
	if err := st.Gone(ctx, "local", "mine"); err != nil {
		t.Fatal(err)
	}
	if err := st.Gone(ctx, owner.M, owner.Term); err != nil {
		t.Fatal(err)
	}
	for _, sec := range []time.Duration{14, 74} {
		if err := n.Tick(ctx, now.Add(sec*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if badge, _ := attentionSummary(st.All()); badge != 1 {
		t.Fatalf("worker with an away manager should count toward the badge: %d", badge)
	}
	if err := db.DB.QueryRow("SELECT pushed FROM notifications WHERE terminal='worker0' AND kind='needs_you'").Scan(&count); err != nil || count != 1 || calls.Load() != 3 {
		t.Fatalf("worker with an away manager should push once: %d, calls=%d, err=%v", count, calls.Load(), err)
	}
}

// A boxed agent is pushed about in no way, though it reads as blocked for ever or
// as long finished. A terminal agent beside it still is.
func TestBoxAgentsAreNotPushed(t *testing.T) {
	ctx := context.Background()
	db := hubtest.Store(t)
	auth := hubtest.Auth(t, db)
	device, _ := hubtest.Pair(t, auth, "Phone")
	st := state.New(db)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(201) }))
	defer server.Close()
	n := New(db, st, &webpush.Sender{Key: auth.Secrets.VAPID, Subject: "mailto:op@example.com", Client: server.Client()})
	n.NeedsDelay, n.ReminderDelay, n.FinishedDelay = 0, 0, 0
	pub, _ := ecdh.P256().GenerateKey(rand.Reader)
	key := make([]byte, 16)
	rand.Read(key)
	if err := n.Subscribe(ctx, device.ID, server.URL+"/push", base64.RawURLEncoding.EncodeToString(pub.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(key), ""); err != nil {
		t.Fatal(err)
	}
	st.Box(hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running"})
	boxed := func(term, status string) hub.Agent {
		return hub.Agent{M: "box:b-1", Term: term, Box: &hub.BoxRef{Box: "b-1", Agent: term}, Status: status,
			TurnStartedAt: 1, SettledAt: 100000}
	}
	st.BoxAgents("b-1", []hub.Agent{boxed("a-1", "blocked"), boxed("a-2", "idle")})
	st.Machine(hub.Machine{M: "local", State: "up"})
	if err := st.Snapshot(ctx, "local", []hub.Agent{{Term: "t", Status: "blocked", StateSeq: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := n.Tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var boxes, others int
	if err := db.DB.QueryRow("SELECT count(*) FILTER (WHERE machine LIKE 'box:%'), count(*) FILTER (WHERE machine='local') FROM notifications").Scan(&boxes, &others); err != nil || boxes != 0 || others == 0 {
		t.Fatal("boxed", boxes, "terminal", others, err)
	}
}
