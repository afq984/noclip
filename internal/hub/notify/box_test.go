package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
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
	turns  boxes.Turns // what the records say of the agent's turns
	cuts   []cutAt     // and of boxes that stopped by themselves
}

func newBoxRig(t *testing.T) *boxRig {
	t.Helper()
	r := &boxRig{T: t, db: hubtest.Store(t), now: time.Now(), turns: boxes.Turns{Last: "done"}}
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
	// A turn of the user's is in the first reading of new turns after it.
	r.n.Turns = func(_ context.Context, _, _ string, n int64) (boxes.Turns, error) {
		t := r.turns
		if n > 0 {
			r.turns.User = false
		}
		return t, nil
	}
	r.n.Cuts = func(_ context.Context, from, to int64) (out []boxes.Cut, _ error) {
		for _, c := range r.cuts {
			if c.at >= from && c.at <= to {
				out = append(out, c.Cut)
			}
		}
		return out, nil
	}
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
	// A question that ended its turn has no ID. The answer to it can end with another.
	for turn := int64(1); turn < 3; turn++ {
		asked := boxAgent("a-1", "blocked")
		asked.CompletionSeq = turn
		if n := r.after(0, asked) + r.after(20*time.Second, asked) + r.after(time.Minute, asked); n != 1 {
			t.Fatal("a turn that ended with a question:", n)
		}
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
	// The badge is the app's "Needs you": it counts the started one too.
	mine := boxAgent("a-4", "blocked", "q1")
	lost := boxAgent("a-5", "idle")
	lost.Outcome = "unknown"
	stopped := boxAgent("a-7", "unknown")
	stopped.Outcome, stopped.Driver = "unknown", &hub.Driver{State: "stopped", Run: "run", UserStopped: true}
	behind := boxAgent("a-8", "idle")
	behind.Elsewhere = &hub.BoxElsewhere{State: "written"}
	open := boxAgent("a-9", "idle")
	open.Elsewhere = &hub.BoxElsewhere{State: "open"}
	// Stopped mid-turn, resumed, and lost before it was ready.
	gone10 := boxAgent("a-10", "unknown")
	gone10.Outcome, gone10.Driver = "unknown", &hub.Driver{State: "initializing", Run: "next", Reason: "unfollowed", UserStopped: true}
	if badge := r.n.attentionBadge([]hub.Agent{child, mine, lost, stopped, behind, open, gone10, boxAgent("a-6", "idle")}); badge != 5 {
		t.Fatal("badge", badge)
	}
}

// Agents with nothing to close stay out of the short list of those to close.
func TestResolvedHasOnlyAgentsThatWerePushed(t *testing.T) {
	r := newBoxRig(t)
	var agents []hub.Agent
	for i := range 25 {
		a := boxAgent(fmt.Sprint("a-", i), "unknown")
		a.Driver = &hub.Driver{State: "stopped"}
		agents = append(agents, a)
	}
	answered := hub.Agent{M: "local", Term: "t1", Status: "working"}
	older := hub.Agent{M: "local", Term: "t0", Status: "idle"}
	asking := hub.Agent{M: "local", Term: "t2", Status: "blocked"}
	agents = append(agents, older, answered, asking)
	for i, a := range []hub.Agent{older, answered, asking} {
		if _, err := r.db.DB.Exec("INSERT INTO notifications(machine,terminal,episode,kind,decided_at,result) VALUES(?,?,'b1','needs_you',?,'sent')", a.M, a.Term, i); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.n.resolved(context.Background(), agents)
	if err != nil || !slices.Equal(got, []string{"agent:local:t1", "agent:local:t0"}) {
		t.Fatal(got, err)
	}
}

func TestBoxAgentNames(t *testing.T) {
	for _, c := range []struct{ name, cwd, want string }{
		{"site", "~/src/web", "site"}, {"", "~/src/web", "web"}, {"", "~", "Claude Code"}, {"", "", "Claude Code"},
	} {
		if got := named(hub.Agent{Name: c.name, Cwd: c.cwd, HarnessName: "Claude Code"}).Name; got != c.want {
			t.Errorf("%q in %q is %q, want %q", c.name, c.cwd, got, c.want)
		}
	}
}

// One agent whose records can't be read silences no other.
func TestOneAgentsErrorDoesNotEndTheRound(t *testing.T) {
	r := newBoxRig(t)
	r.n.Turns = func(_ context.Context, _, job string, _ int64) (boxes.Turns, error) {
		if job == "damaged" {
			return boxes.Turns{}, errors.New("damaged")
		}
		return boxes.Turns{}, nil
	}
	bad := boxAgent("a-1", "idle")
	bad.Driver.Run = "damaged"
	r.after(0, bad, boxAgent("a-2", "idle"))
	bad.CompletionSeq = 1
	asks := boxAgent("a-2", "blocked", "q1")
	if n := r.after(0, bad, asks) + r.after(20*time.Second, bad, asks); n != 1 {
		t.Fatal(n)
	}
}

func TestBoxPayloadOfAnError(t *testing.T) {
	r := newBoxRig(t)
	a := done("a-1", 1)
	a.Name = "site"
	for _, c := range []struct {
		a     hub.Agent
		title string
	}{{a, "site hit an error"}, {gone(a), "site stopped with an error"}} {
		if p := r.n.payload(c.a, "error", false, 0, nil, time.Now()); p["title"] != c.title {
			t.Error(p["title"], "want", c.title)
		}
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
	a.Questions[0].Kind = "plan"
	for text, body := range map[string]string{"\n## Do it.\n\n- One": "Do it. · web", "": "web · Claude Code"} {
		a.Questions[0].Parts[0].Question = text
		if p := r.n.payload(a, "needs_you", true, 1, nil, time.Now()); p["title"] != "site has a plan" || p["body"] != body {
			t.Fatal(p)
		}
		if p := r.n.payload(a, "needs_you", false, 1, nil, time.Now()); p["title"] != "site needs you" || p["body"] != "web · Claude Code" {
			t.Fatal(p)
		}
	}
}

// working and done are a box agent in its n-th turn, and after it.
func working(term string, n int) hub.Agent {
	a := boxAgent(term, "working")
	a.Turn, a.CompletionSeq = fmt.Sprint("t", n), int64(n-1)
	return a
}

func done(term string, n int) hub.Agent {
	a := boxAgent(term, "idle")
	a.CompletionSeq = int64(n)
	return a
}

// turn runs a-1's n-th turn for d, one of the user's if said, then lets 20 s pass.
func (r *boxRig) turn(n int, d time.Duration, user bool, others ...hub.Agent) int {
	r.Helper()
	sent := r.after(time.Second, append([]hub.Agent{working("a-1", n)}, others...)...)
	if user {
		r.turns.User = true
	}
	end := append([]hub.Agent{done("a-1", n)}, others...)
	return sent + r.after(d, end...) + r.after(20*time.Second, end...)
}

func TestBoxFinished(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	if n := r.turn(1, time.Second, true); n != 0 {
		t.Fatal("a turn under a minute:", n)
	}
	if n := r.turn(2, time.Minute, true); n != 1 {
		t.Fatal("a turn over a minute:", n)
	}
	r.restart()
	if n := r.after(time.Hour, done("a-1", 2)); n != 0 {
		t.Fatal("pushed again:", n)
	}
	busy := done("a-1", 3)
	busy.Background = &hub.BoxBackground{Agents: 1}
	r.after(time.Second, working("a-1", 3))
	r.turns.User = true
	if n := r.after(time.Minute, busy) + r.after(time.Hour, busy); n != 0 {
		t.Fatal("pushed while a subagent ran:", n)
	}
	rest := done("a-1", 3)
	rest.Background = &hub.BoxBackground{Commands: 1}
	if n := r.after(time.Second, rest) + r.after(20*time.Second, rest); n != 1 {
		t.Fatal("with only a command left:", n)
	}
	if p := r.n.payload(rest, "finished", false, 0, nil, time.Now()); p["body"] != "1 command still running · web" || p["type"] != "finished" {
		t.Fatal(p)
	}
}

// asks is a box agent whose n-th turn ended with a question.
func asks(term string, n int) hub.Agent {
	a := boxAgent(term, "blocked")
	a.CompletionSeq = int64(n)
	return a
}

// A turn that ends with a question has one push, for the question.
func TestBoxTurnEndedWithAQuestion(t *testing.T) {
	for _, answered := range []time.Duration{10 * time.Second, time.Minute} { // before its push and after
		r := newBoxRig(t)
		r.after(0, done("a-1", 0))
		r.after(time.Second, working("a-1", 1))
		r.turns = boxes.Turns{Last: "asked", User: true}
		n, want := r.after(2*time.Minute, asks("a-1", 1))+r.after(answered, asks("a-1", 1)), 0
		if answered > r.n.NeedsDelay {
			want = 1
		}
		if n != want {
			t.Fatal("asked:", n)
		}
		n = r.after(time.Second, working("a-1", 2)) + r.after(30*time.Second, working("a-1", 2))
		r.turns = boxes.Turns{Last: "done", User: true}
		if n += r.after(time.Second, done("a-1", 2)) + r.after(20*time.Second, done("a-1", 2)); n != 0 {
			t.Fatal("answered, and done in under a minute:", n)
		}
		if n := r.turn(3, time.Minute, true); n != 1 {
			t.Fatal("the next turn:", n)
		}
	}

	// No look saw it wait for the answer.
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.after(time.Second, working("a-1", 1))
	r.turns = boxes.Turns{Last: "asked", User: true}
	if n := r.after(2*time.Minute, working("a-1", 2)) + r.after(30*time.Second, working("a-1", 2)); n != 0 {
		t.Fatal("answered between two looks:", n)
	}
}

// What was due before a turn that ends with a question stays due if others started that turn.
func TestBoxQuestionAfterATurn(t *testing.T) {
	for _, last := range []string{"done", "failed"} {
		for _, user := range []bool{false, true} {
			r := newBoxRig(t)
			r.after(0, done("a-1", 0))
			r.after(time.Second, working("a-1", 1))
			r.turns = boxes.Turns{Last: last, User: true}
			r.after(2*time.Minute, done("a-1", 1))
			r.after(time.Second, working("a-1", 2))
			r.turns = boxes.Turns{Last: "asked", User: user}
			n, want := r.after(time.Second, asks("a-1", 2))+r.after(30*time.Second, asks("a-1", 2)), 2
			if user {
				want = 1
			}
			if n != want {
				t.Errorf("%s, then asked by the user's %v: %d", last, user, n)
			}
		}
	}

	// One that waited for the agents below it goes with the question.
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.after(time.Second, working("a-1", 1))
	r.after(2*time.Minute, done("a-1", 1), child("working"))
	r.after(time.Second, working("a-1", 2))
	r.turns = boxes.Turns{Last: "asked"}
	if n := r.after(time.Second, asks("a-1", 2)) + r.after(30*time.Second, asks("a-1", 2)); n != 1 {
		t.Error("asked after one that waited:", n)
	}
	r.after(time.Second, working("a-1", 3))
	r.turns = boxes.Turns{Last: "done", User: true}
	if n := r.after(time.Second, done("a-1", 3)) + r.after(30*time.Second, done("a-1", 3)); n != 0 {
		t.Error("the answer's short turn:", n)
	}
}

func TestBoxInterruptedAndFailedTurns(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.turns.Last = "interrupted"
	if n := r.turn(1, time.Hour, true); n != 0 {
		t.Fatal("interrupted:", n)
	}
	r.turns.Last = "failed"
	if n := r.turn(2, time.Second, true); n != 1 {
		t.Fatal("failed:", n)
	}
	gone := done("a-1", 2)
	gone.Status, gone.Driver = "unknown", &hub.Driver{State: "stopped", Run: "run"}
	// A run that ends inside a turn: by a Stop, with its box, and by itself.
	for i, c := range []struct {
		stopped, withBox bool
		phase            string
		want             int
	}{{true, false, "running", 0}, {false, false, "stopping", 0}, {false, true, "running", 0}, {false, false, "running", 1}} {
		r.st.Box(hub.Box{Box: "b-1", Label: "web", Harnesses: []string{}, Phase: "running"})
		r.after(time.Second, working("a-1", 3))
		r.turns.Stopped, r.turns.EndedWithBox = c.stopped, c.withBox
		r.st.Box(hub.Box{Box: "b-1", Label: "web", Harnesses: []string{}, Phase: c.phase})
		if n := r.after(time.Second, gone) + r.after(20*time.Second, gone); n != c.want {
			t.Fatal(i, "a run that ended in a turn:", n)
		}
	}
}

func TestBoxFinishedAfterRestart(t *testing.T) {
	r := newBoxRig(t)
	var all []hub.Agent
	for i := range 50 {
		all = append(all, done(fmt.Sprint("a-", i), 3+i))
	}
	if n := r.after(0, all...) + r.after(time.Hour, all...); n != 0 {
		t.Fatal("old turns, met for the first time:", n)
	}
	r.restart()
	if n := r.after(time.Hour, all...) + r.after(time.Hour, all...); n != 0 {
		t.Fatal("old turns after a restart:", n)
	}
	// One went on while the hub was off, for several turns.
	r.restart()
	r.turns.User = true
	all[7].CompletionSeq += 3
	if n := r.after(time.Second, all...) + r.after(20*time.Second, all...) + r.after(time.Hour, all...); n != 1 {
		t.Fatal("finished while the hub was off:", n)
	}
}

func TestBoxCoordinatorIsPushedOnce(t *testing.T) {
	r := newBoxRig(t)
	child := func(term, status, starter string) hub.Agent {
		a := boxAgent(term, status)
		a.StartedBy = starter
		return a
	}
	// a-3 was started by an agent that a-1 started.
	busy := []hub.Agent{child("a-2", "idle", "a-1"), child("a-3", "working", "a-2")}
	r.after(0, append([]hub.Agent{done("a-1", 0)}, busy...)...)
	// The user's turn is pushed while they work.
	if n := r.turn(1, time.Minute, true, busy...); n != 1 {
		t.Fatal("the user's turn:", n)
	}
	sent := 0
	for n := 2; n < 12; n++ {
		sent += r.turn(n, time.Minute, false, busy...)
	}
	if sent != 0 {
		t.Fatal("pushed while its agents worked:", sent)
	}
	idle := []hub.Agent{child("a-2", "idle", "a-1"), child("a-3", "idle", "a-2"), done("a-1", 11)}
	if n := r.after(time.Second, idle...) + r.after(20*time.Second, idle...) + r.after(time.Hour, idle...); n != 1 {
		t.Fatal("once its agents are done:", n)
	}
}

// An unfinished turn doesn't wait for the user while its box can't Resume, as in the app.
func TestBadgeAndUnfinishedTurns(t *testing.T) {
	r := newBoxRig(t)
	lost := boxAgent("a-1", "unknown")
	lost.Outcome = "unknown"
	for _, c := range []struct {
		phase, router, reason string
		want                  int
	}{
		{"running", "", "", 1}, {"stopping", "", "", 0}, {"stopped", "", "", 0}, {"starting", "", "", 0},
		{"stopped", "", "exited", 1}, {"stopped", "", "pending_install", 1}, {"starting", "", "start_unconfirmed", 0},
		{"running", "recovering", "", 1}, {"stopped", "", "from_a_newer_hub", 0},
	} {
		r.st.Box(hub.Box{Box: "b-1", Harnesses: []string{}, Phase: c.phase, Router: c.router, Reason: c.reason})
		if got := r.n.attentionBadge([]hub.Agent{lost}); got != c.want {
			t.Error(c, got)
		}
	}
}

func TestFinishedNotificationsStay(t *testing.T) {
	r := newBoxRig(t)
	both := func(one, two hub.Agent) []hub.Agent { return []hub.Agent{one, two} }
	r.after(0, both(done("a-1", 0), done("a-2", 0))...)
	for _, term := range []string{"a-1", "a-2"} {
		first, second := done("a-1", 0), done("a-2", 0)
		if term == "a-1" {
			first = working(term, 1)
		} else {
			first, second = done("a-1", 1), working(term, 1)
		}
		r.after(time.Second, both(first, second)...)
		first, second = done("a-1", 1), done("a-2", 0)
		if term == "a-2" {
			second = done("a-2", 1)
		}
		r.turns.User = true
		if n := r.after(time.Minute, both(first, second)...) + r.after(20*time.Second, both(first, second)...); n != 1 {
			t.Fatal(term, n)
		}
	}
	got, err := r.n.resolved(context.Background(), both(done("a-1", 1), done("a-2", 1)))
	if err != nil || len(got) != 0 {
		t.Fatal("closes", got, err)
	}
}

type cutAt struct {
	boxes.Cut
	at int64
}

// A box that stopped by itself is one push, after the delay, however long the
// record stays.
func TestBoxStoppedByItself(t *testing.T) {
	r := newBoxRig(t)
	r.cuts = []cutAt{{boxes.Cut{Box: "b-1", Instance: "i1", Working: 3}, r.now.UnixMilli()}}
	if n := r.after(0); n != 0 {
		t.Fatal("before the delay:", n)
	}
	if n := r.after(20 * time.Second); n != 1 {
		t.Fatal(n)
	}
	r.restart()
	r.n.Cuts = func(context.Context, int64, int64) ([]boxes.Cut, error) { return []boxes.Cut{r.cuts[0].Cut}, nil }
	if n := r.after(time.Minute) + r.after(time.Hour); n != 0 {
		t.Fatal("pushed again:", n)
	}
	a := hub.Agent{M: "box:host", Name: "Host", Title: "3 agents were working"}
	p := r.n.payload(a, "stopped", true, 0, nil, time.Now())
	if p["title"] != "Host stopped" || p["body"] != "3 agents were working" || p["url"] != "/" || p["type"] != "error" || p["agent"] != nil {
		t.Fatal(p)
	}
}

// A hub that was down for long says nothing of what stopped then.
func TestBoxStoppedLongAgo(t *testing.T) {
	r := newBoxRig(t)
	r.cuts = []cutAt{{boxes.Cut{Box: "b-1", Instance: "i1", Working: 1}, r.now.Add(-2 * time.Hour).UnixMilli()}}
	if n := r.after(time.Minute); n != 0 {
		t.Fatal(n)
	}
}

func (r *boxRig) box(phase string) {
	r.st.Box(hub.Box{Box: "b-1", Label: "web", Harnesses: []string{}, Phase: phase})
}

func gone(a hub.Agent) hub.Agent {
	a.Status, a.Turn, a.Background, a.Driver = "unknown", "", nil, &hub.Driver{State: "stopped", Run: "run"}
	return a
}

func child(status string) hub.Agent {
	a := boxAgent("a-2", status)
	a.StartedBy = "a-1"
	return a
}

// A turn that no look saw open is at most as long as the time since the last.
func TestBoxTurnBetweenTwoLooks(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.after(10*time.Minute, done("a-1", 0))
	r.turns.User = true
	if n := r.after(time.Second, done("a-1", 1)) + r.after(20*time.Second, done("a-1", 1)); n != 0 {
		t.Fatal(n)
	}
}

// Nor for the first turn of an agent that was first met a moment before.
func TestBoxShortFirstTurn(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.turns.User = true
	if n := r.after(time.Second, done("a-1", 1)) + r.after(20*time.Second, done("a-1", 1)); n != 0 {
		t.Fatal(n)
	}
}

// What was still held back doesn't finish when the user stops the agent, or the
// box stops. An agent that was already at rest when its box crashed did.
func TestBoxNoFinishedAfterAStop(t *testing.T) {
	for name, c := range map[string]struct {
		held, stopped, withBox bool
		phase                  string
		want                   int
	}{
		"held, Stop":        {true, true, false, "running", 0},
		"held, box stops":   {true, false, false, "stopping", 0},
		"held, box stopped": {true, false, true, "running", 0},
		"at rest, Stop":     {false, true, false, "running", 0},
		"at rest, crash":    {false, false, true, "stopped", 1},
	} {
		r := newBoxRig(t)
		rest := done("a-1", 1)
		if c.held {
			rest.Background = &hub.BoxBackground{Agents: 1}
		}
		r.after(0, done("a-1", 0))
		r.after(time.Second, working("a-1", 1))
		r.turns.User = true
		r.after(2*time.Minute, rest)
		r.turns.Stopped, r.turns.EndedWithBox = c.stopped, c.withBox
		r.box(c.phase)
		if n := r.after(5*time.Second, gone(rest)) + r.after(20*time.Second, gone(rest)); n != c.want {
			t.Error(name, n)
		}
	}
}

// While an agent is stopping, what its background work was is no longer told, and
// a Stop that takes long mustn't read as the work being done.
func TestBoxNoFinishedWhileStopping(t *testing.T) {
	r := newBoxRig(t)
	rest := done("a-1", 1)
	rest.Background = &hub.BoxBackground{Agents: 1}
	r.after(0, done("a-1", 0))
	r.after(time.Second, working("a-1", 1))
	r.turns.User = true
	r.after(2*time.Minute, rest)
	r.turns.Stopped = true
	stopping := done("a-1", 1)
	stopping.Status, stopping.Driver = "unknown", &hub.Driver{State: "stopping", Run: "run"}
	n := r.after(time.Second, stopping) + r.after(20*time.Second, stopping)
	if n += r.after(time.Second, gone(rest)) + r.after(20*time.Second, gone(rest)); n != 0 {
		t.Fatal("pushed", n)
	}
}

// Agents that keep writing don't hold back the end of the user's turn, another
// message of the user's does.
func TestBoxUsersTurnIsNotHeldByOthers(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0), child("working"))
	r.after(time.Second, working("a-1", 1), child("working"))
	r.turns.User = true
	n := r.after(2*time.Minute, done("a-1", 1), child("working"))
	for i := 2; i < 6; i++ {
		n += r.after(5*time.Second, working("a-1", i), child("working"))
		n += r.after(5*time.Second, done("a-1", i), child("working"))
	}
	if n != 1 {
		t.Fatal(n)
	}

	r = newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.after(time.Second, working("a-1", 1))
	r.turns.User = true
	r.after(2*time.Minute, working("a-1", 2))
	r.turns.OpenUser = true
	if n := r.after(20*time.Second, working("a-1", 2)) + r.after(time.Hour, working("a-1", 2)); n != 0 {
		t.Fatal("pushed in the user's next turn:", n)
	}
	r.turns.OpenUser, r.turns.User = false, true
	if n := r.after(time.Second, done("a-1", 2)) + r.after(20*time.Second, done("a-1", 2)) + r.after(time.Hour, done("a-1", 2)); n != 1 {
		t.Fatal(n)
	}
}

// The user's turn that failed is pushed as that, though another's ended well since.
func TestBoxUsersErrorIsNotReplaced(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	r.after(time.Second, working("a-1", 1))
	r.turns = boxes.Turns{Last: "failed", User: true}
	r.after(2*time.Minute, done("a-1", 1))
	r.turns = boxes.Turns{Last: "done", Succeeded: true}
	r.after(10*time.Second, done("a-1", 2))
	if n := r.after(10*time.Second, done("a-1", 2)); n != 1 {
		t.Fatal(n)
	}
	var kind string
	if err := r.db.DB.QueryRow("SELECT kind FROM notifications").Scan(&kind); err != nil || kind != "error" {
		t.Fatal(kind, err)
	}
}

// Turns that fail one after another are one push, until one succeeds or the user
// writes.
func TestBoxFailingTurnsArePushedOnce(t *testing.T) {
	r := newBoxRig(t)
	r.after(0, done("a-1", 0))
	n := 0
	turn := func(last string, succeeded, user bool) (sent int) {
		n++
		r.turns = boxes.Turns{Last: last}
		r.after(time.Second, working("a-1", n))
		r.turns.Succeeded, r.turns.User = succeeded, user
		return r.after(3*time.Second, done("a-1", n)) + r.after(20*time.Second, done("a-1", n))
	}
	sent := 0
	for range 10 {
		sent += turn("failed", false, false)
	}
	if sent != 1 {
		t.Fatal(sent)
	}
	if got := turn("failed", false, true); got != 1 {
		t.Fatal("the user's:", got)
	}
	turn("done", true, false)
	if got := turn("failed", false, false); got != 1 {
		t.Fatal("after a success:", got)
	}
}

// Three together need the user only if all of them ask.
func TestBoxSummaryOfNews(t *testing.T) {
	for _, c := range []struct {
		kind string
		want bool
	}{{"needs_you", false}, {"finished", true}} {
		r := newBoxRig(t)
		a := boxAgent("a-1", "idle")
		for i := range 3 {
			a.Term = fmt.Sprint("a-", i)
			if err := r.n.decide(context.Background(), r.now, a, "e", c.kind, 0, func() ([]string, error) { return nil, nil }); err != nil {
				t.Fatal(err)
			}
		}
		for _, b := range r.n.bursts {
			if b.news != c.want {
				t.Error(c.kind, b.news)
			}
		}
		if len(r.n.bursts) != 1 {
			t.Fatal(len(r.n.bursts))
		}
	}
}
