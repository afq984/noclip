package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/hub/webpush"
)

// boxRig is a hub with one paired phone and one box, whose pushes are counted.
type boxRig struct {
	*testing.T
	db     *store.Store
	st     *state.Registry
	n      *Manager
	sender *webpush.Sender
	pushed atomic.Int32
	now    time.Time
}

func newBoxRig(t *testing.T) *boxRig {
	t.Helper()
	r := &boxRig{T: t, db: hubtest.Store(t), now: time.Now()}
	auth := hubtest.Auth(t, r.db)
	device, _ := hubtest.Pair(t, auth, "Phone")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { r.pushed.Add(1); w.WriteHeader(201) }))
	t.Cleanup(server.Close)
	r.sender = &webpush.Sender{Key: auth.Secrets.VAPID, Subject: "mailto:op@example.com", Client: server.Client()}
	r.restart()
	pub, _ := ecdh.P256().GenerateKey(rand.Reader)
	key := make([]byte, 16)
	rand.Read(key)
	if err := r.n.Subscribe(context.Background(), device.ID, server.URL+"/push", base64.RawURLEncoding.EncodeToString(pub.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(key), ""); err != nil {
		t.Fatal(err)
	}
	return r
}

// restart is the hub starting again: only the store stays.
func (r *boxRig) restart() {
	r.st = state.New(r.db)
	r.st.Box(hub.Box{Box: "b-1", Label: "web", Harnesses: []string{}, Phase: "running"})
	r.n = New(r.db, r.st, r.sender)
}

// after lists the box's agents, ticks d later, and says how many pushes that sent.
func (r *boxRig) after(d time.Duration, agents ...hub.Agent) int {
	r.Helper()
	before := r.pushed.Load()
	r.st.BoxAgents("b-1", agents)
	r.now = r.now.Add(d)
	if err := r.n.Tick(context.Background(), r.now); err != nil {
		r.Fatal(err)
	}
	return int(r.pushed.Load() - before)
}

func boxAgent(term, status string, questions ...string) hub.Agent {
	a := hub.Agent{M: "box:b-1", Term: term, Box: &hub.BoxRef{Box: "b-1", Agent: term}, Status: status,
		HarnessName: "Claude Code", Cwd: "~/src/site", Driver: &hub.Driver{State: "live"}}
	for _, id := range questions {
		a.Questions = append(a.Questions, hub.BoxQuestion{ID: id, Parts: []hub.QuestionPart{{Question: "Which one, " + id + "?"}}})
	}
	return a
}

func TestBoxAgentNeedsYou(t *testing.T) {
	r := newBoxRig(t)
	one := boxAgent("a-1", "blocked", "q1")
	if n := r.after(0, one); n != 0 {
		t.Fatal("pushed before the delay:", n)
	}
	if n := r.after(20*time.Second, one); n != 1 {
		t.Fatal("blocked for 20 s:", n)
	}
	// Another question in the same blocked period, then the first is answered.
	if n := r.after(time.Minute, boxAgent("a-1", "blocked", "q1", "q2")) + r.after(time.Minute, boxAgent("a-1", "blocked", "q2")); n != 0 {
		t.Fatal("pushed again in one blocked period:", n)
	}
	r.restart()
	if n := r.after(time.Minute, boxAgent("a-1", "blocked", "q2")); n != 0 {
		t.Fatal("a restart pushed again:", n)
	}
	if n := r.after(15*time.Minute, boxAgent("a-1", "blocked", "q2")); n != 1 {
		t.Fatal("reminder:", n)
	}
	// Answered, and something else asked, while the hub was off.
	r.restart()
	next := boxAgent("a-1", "blocked", "q9")
	if n := r.after(0, next) + r.after(20*time.Second, next); n != 1 {
		t.Fatal("a new question after a restart:", n)
	}
	// The period ends with the question; an agent that can't be told keeps it.
	unknown := boxAgent("a-1", "unknown")
	if n := r.after(time.Second, unknown) + r.after(20*time.Second, next); n != 0 {
		t.Fatal("pushed again after the status couldn't be told:", n)
	}
	r.after(time.Second, boxAgent("a-1", "working"))
	again := boxAgent("a-1", "blocked", "q10")
	if n := r.after(0, again) + r.after(20*time.Second, again); n != 1 {
		t.Fatal("a new blocked period:", n)
	}
}

// A question nobody was told of is pushed after a restart, one that had already
// waited its delay at once.
func TestBoxQuestionNeverPushedSurvivesRestart(t *testing.T) {
	r := newBoxRig(t)
	one := boxAgent("a-1", "blocked", "q1")
	r.after(0, one)
	r.restart()
	if n := r.after(time.Minute, one); n != 1 {
		t.Fatal(n)
	}
}

func TestBoxAgentStartedByAnAgentOrUnseenIsSilent(t *testing.T) {
	r := newBoxRig(t)
	child := boxAgent("a-2", "blocked", "q1")
	child.StartedBy = "a-1"
	gone := boxAgent("a-3", "blocked", "q1")
	gone.Stale = true
	if n := r.after(0, child, gone) + r.after(time.Hour, child, gone); n != 0 {
		t.Fatal("pushed:", n)
	}
	mine := boxAgent("a-4", "blocked", "q1")
	if badge, _ := attentionSummary([]hub.Agent{child, mine}); badge != 1 {
		t.Fatal("badge", badge)
	}
}

func TestBoxPayload(t *testing.T) {
	r := newBoxRig(t)
	a := boxAgent("a-1", "blocked", "q1")
	a.Name = "site"
	for _, show := range []bool{false, true} {
		p := r.n.payload(a, "needs_you", show, 1, nil, time.Now())
		title, body := "site needs you", "web · Claude Code"
		if show {
			title, body = "site has a question", "Which one, q1? · web"
		}
		if p["title"] != title || p["body"] != body || p["url"] != "/a/box:b-1/a-1" || p["tag"] != "agent:box:b-1:a-1" || p["ask"] != nil {
			t.Fatalf("show %v: %v", show, p)
		}
	}
}
