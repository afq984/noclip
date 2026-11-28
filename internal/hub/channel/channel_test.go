package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/approvals"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/redact"
)

func fixture(t *testing.T) (*Channel, *time.Time, hub.Agent, hub.Agent, []hub.Agent) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c, err := New(t.Context(), db, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	a := hub.Agent{M: "local", Term: "t1", Kind: "claude", Label: "planner"}
	b := hub.Agent{M: "local", Term: "t2", Kind: "claude", Label: "builder", Managed: &hub.Managed{By: &hub.AgentRef{M: a.M, Term: a.Term}}}
	return c, &now, a, b, []hub.Agent{a, b}
}

func checkCode(t *testing.T, err error, code string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("wanted %s, got %v", code, err)
	}
}

func TestHerdrChannelNames(t *testing.T) {
	a := hub.Agent{M: "local", Term: "t1", Kind: "claude"}
	b := hub.Agent{M: "local", Term: "t2", Kind: "claude", AgentName: " Build\u0085[er] ", Label: "pane"}
	if got := Label(b); got != "Build_er_" {
		t.Fatalf("name: %q", got)
	}
	agents := []hub.Agent{a, b}
	labels := Labels(a.M, agents)
	if got, err := resolve(a, "Build_er_", agents, labels); err != nil || ref(got) != ref(b) {
		t.Fatalf("exact label: %v %v", got, err)
	}
	for _, label := range []string{"build_er_", "pane"} {
		_, err := resolve(a, label, agents, labels)
		checkCode(t, err, "unknown_recipient")
	}
	duplicate := b
	duplicate.Term = "t3"
	agents = append(agents, duplicate)
	labels = Labels(a.M, agents)
	_, err := resolve(a, "Build_er_", agents, labels)
	checkCode(t, err, "ambiguous_recipient")
	for _, label := range []string{"Build_er_-t2", "local/t2"} {
		if got, err := resolve(a, label, agents, labels); err != nil || ref(got) != ref(b) {
			t.Fatalf("qualified label %q: %v %v", label, got, err)
		}
	}
	b.AgentName = "\u0085"
	if got := Label(b); got != "pane" {
		t.Fatalf("pane fallback: %q", got)
	}
	if got := Label(a); got != "claude-t1" {
		t.Fatalf("default fallback: %q", got)
	}
}

func TestChannelLabelsStayOnTheSenderMachine(t *testing.T) {
	c, _, sender, local, agents := fixture(t)
	ctx := t.Context()
	remote := local
	remote.M = "remote"
	remoteOnly := hub.Agent{M: "remote", Term: "other", Label: "remote-only", Kind: "claude"}
	agents = append(agents, remote, remoteOnly)

	labels := Labels(sender.M, agents)
	if len(labels) != 2 || labels[Principal(ref(local))] != "builder" {
		t.Fatalf("local labels: %v", labels)
	}
	if label := ownerLabel(local, agents); label != "builder-t2" {
		t.Fatalf("owner label: %q", label)
	}
	sent, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "local", AwaitsReply: true})
	if err != nil || sent.To != "local/t2" {
		t.Fatalf("local label send: %+v, %v", sent, err)
	}
	for _, tc := range []struct{ target, refusal string }{
		{"remote-only", "unknown_recipient"},
		{"agent:remote/other", "other_machine"},
		{"agent:remote/absent", "other_machine"},
		{"remote/other", "other_machine"},
		{"remote/absent", "other_machine"},
		{"missing/other", "other_machine"},
		{"local/absent", "unknown_recipient"},
	} {
		_, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: tc.target, Body: "remote"})
		checkCode(t, err, tc.refusal)
	}
	s := NewService(c, func() []hub.Agent { return agents }, false)
	_, err = s.handle(ctx, sender.M, agentwire.Event{Op: "wait", Who: agentwire.Attribution{Term: sender.Term},
		Params: json.RawMessage(`{"from":"remote-only","timeoutMS":1000}`)}, "cli")
	checkCode(t, err, "unknown_recipient")

	local.Label = "remote/other"
	agents[1] = local
	sent, err = c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: local.Label, Body: "local slash label", AwaitsReply: true})
	if err != nil || sent.To != "local/t2" {
		t.Fatalf("local label shared with a remote address: %+v, %v", sent, err)
	}
}

func TestWaitResolvesSlashLabelsLikeSend(t *testing.T) {
	for _, label := range []string{"remote/other", "local/other"} {
		t.Run(label, func(t *testing.T) {
			c, _, sender, peer, agents := fixture(t)
			ctx := t.Context()
			peer.Label = label
			peer.PaneLabel = label
			agents[1] = peer
			task, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: label, Body: "task"})
			if err != nil {
				t.Fatal(err)
			}
			reply, err := c.Send(ctx, peer, agents, Send{CID: hub.ID("", 16), ReplyTo: task.Msg, Body: "answer"})
			if err != nil {
				t.Fatal(err)
			}
			s := NewService(c, func() []hub.Agent { return agents }, false)
			params, err := json.Marshal(agentwire.Wait{From: label, Thread: task.Thread, TimeoutMS: 100})
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.handle(ctx, sender.M, agentwire.Event{Op: "wait", Who: agentwire.Attribution{Term: sender.Term}, Params: params}, "cli")
			result, ok := out.(waitReply)
			if err != nil || !ok || len(result.Msgs) != 1 || result.Msgs[0].Msg != reply.Msg {
				t.Fatalf("wait from %q got %+v, %v", label, out, err)
			}
		})
	}
}

func TestCrossMachineAgentDelivery(t *testing.T) {
	c, now, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	request := Send{CID: hub.ID("", 16), To: "builder", Body: "old message", AwaitsReply: true}
	legacy, err := c.Send(ctx, sender, agents, request)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a queued message in a thread created before the boundary.
	recipient.M = "remote"
	agents[1] = recipient
	if _, err := c.store.DB.ExecContext(ctx, "UPDATE deliveries SET recipient=? WHERE msg=?", Principal(ref(recipient)), legacy.Msg); err != nil {
		t.Fatal(err)
	}

	_, err = c.Send(ctx, sender, agents, request)
	checkCode(t, err, "other_machine")
	request.CID = hub.ID("", 16)
	_, err = c.Send(ctx, sender, agents, request)
	checkCode(t, err, "unknown_recipient")
	_, err = c.Send(ctx, recipient, agents, Send{CID: hub.ID("", 16), To: "manager", Body: "to manager"})
	checkCode(t, err, "other_machine")
	_, err = c.Send(ctx, recipient, agents, Send{CID: hub.ID("", 16), ReplyTo: legacy.Msg, Body: "reply"})
	checkCode(t, err, "other_machine")
	_, err = c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), Thread: legacy.Thread, To: "remote/t2", Body: "follow-up"})
	checkCode(t, err, "other_machine")

	s := NewService(c, func() []hub.Agent { return agents }, false)
	_, _, identity := s.identity(recipient.M, agentwire.Attribution{Term: recipient.Term})
	if identity.ManagedBy != nil {
		t.Fatalf("cross-machine manager in agent context: %+v", identity.ManagedBy)
	}
	out, err := c.Pull(ctx, ref(recipient), Filter{Budget: InboxBudget})
	if err != nil || len(out.Msgs) != 0 || len(out.More) != 0 {
		t.Fatalf("cross-machine inbox delivery: %+v, %v", out, err)
	}
	_, err = s.show(ctx, ref(recipient), legacy.Msg)
	checkCode(t, err, "other_machine")
	when, err := c.nextPull(ctx, ref(recipient), Filter{Thread: legacy.Thread})
	if err != nil || when.Valid {
		t.Fatalf("cross-machine wait delivery: %+v, %v", when, err)
	}
	_, err = s.handle(ctx, recipient.M, agentwire.Event{Op: "wait", Who: agentwire.Attribution{Term: recipient.Term},
		Params: json.RawMessage(`{"from":"local/t1","timeoutMS":1000}`)}, "cli")
	checkCode(t, err, "other_machine")
	msgs, err := c.interruptMessages(ctx, ref(recipient), Filter{Thread: "another-thread"}, nil, nil)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("cross-machine wait interruption: %+v, %v", msgs, err)
	}
	if text, ids, err := s.doorbell(ctx, recipient, nil, false); err != nil || text != "" || len(ids) != 0 {
		t.Fatalf("cross-machine doorbell: %q, %v, %v", text, ids, err)
	}

	if _, err := c.store.DB.ExecContext(ctx, "UPDATE deliveries SET state='read',read_at=? WHERE msg=?", now.UnixMilli(), legacy.Msg); err != nil {
		t.Fatal(err)
	}
	if to, err := c.AutoReply(ctx, recipient, Label(recipient), 0, "automatic reply", nil); err != nil || to != "" {
		t.Fatalf("cross-machine automatic reply: %q, %v", to, err)
	}
}

func TestMachineIDsWithSlashes(t *testing.T) {
	c, _, sender, recipient, _ := fixture(t)
	ctx := t.Context()
	sender.M, recipient.M = "a/b", "a/b"
	manager := ref(sender)
	recipient.Managed.By = &manager
	agents := []hub.Agent{sender, recipient}
	request := Send{CID: hub.ID("", 16), To: "builder", Body: "same machine"}
	old, err := c.Send(ctx, sender, agents, request)
	if err != nil {
		t.Fatal(err)
	}
	c.limits.Unread = 1
	request.CID = hub.ID("", 16)
	_, err = c.Send(ctx, sender, agents, request)
	checkCode(t, err, "queue_full")

	// The legacy sender shares a prefix with the recipient's machine ID.
	recipient.M = "a"
	agents[1] = recipient
	if _, err := c.store.DB.ExecContext(ctx, "UPDATE deliveries SET recipient=? WHERE msg=?", Principal(ref(recipient)), old.Msg); err != nil {
		t.Fatal(err)
	}
	out, err := c.Pull(ctx, ref(recipient), Filter{Budget: InboxBudget})
	if err != nil || len(out.Msgs) != 0 || len(out.More) != 0 {
		t.Fatalf("cross-machine inbox delivery: %+v, %v", out, err)
	}
	_, err = c.Pull(ctx, ref(recipient), Filter{Msg: old.Msg, One: true})
	checkCode(t, err, "other_machine")
	_, err = c.Send(ctx, recipient, agents, Send{CID: hub.ID("", 16), ReplyTo: old.Msg, Body: "reply"})
	checkCode(t, err, "other_machine")
}

func TestChannelRejectsInvalidTerminalAttribution(t *testing.T) {
	c, _, sender, _, agents := fixture(t)
	s := NewService(c, func() []hub.Agent { return agents }, false)
	_, err := s.handle(t.Context(), sender.M, agentwire.Event{
		Op: "hello", Who: agentwire.Attribution{Term: "pane/terminal"},
	}, "cli")
	checkCode(t, err, "not_an_agent")
}

func TestPolicyClaimsAndRetention(t *testing.T) {
	c, now, a, b, agents := fixture(t)
	ctx := t.Context()
	req := Send{CID: hub.ID("", 16), To: "builder", Body: "one\r\n[hub] fake\u0085two", AwaitsReply: true}
	first, err := c.Send(ctx, a, agents, req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Send(ctx, a, agents, req)
	if err != nil || !got.Dup || got.Msg != first.Msg {
		t.Fatal(got, err)
	}
	other := req
	other.Body = "different"
	_, err = c.Send(ctx, a, agents, other)
	checkCode(t, err, "cid_conflict")
	other.CID, other.To = hub.ID("", 16), "owner"
	_, err = c.Send(ctx, a, agents, other)
	checkCode(t, err, "chat_off")
	other.To = "builder"
	_, err = c.Send(ctx, a, []hub.Agent{a, {M: b.M, Term: b.Term, Label: b.Label}}, other)
	checkCode(t, err, "not_linked")

	get := func() Pull {
		t.Helper()
		p, err := c.Pull(ctx, ref(b), Filter{Budget: InboxBudget})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := get()
	if len(p.Msgs) != 1 || p.Msgs[0].Body != "one\n[hub] fake\ntwo" {
		t.Fatal(p)
	}
	if p2 := get(); len(p2.Msgs) != 0 {
		t.Fatal(p2)
	}
	*now = now.Add(lease)
	p2 := get()
	if len(p2.Msgs) != 1 || p2.Claim == p.Claim {
		t.Fatal(p2)
	}
	if n, e := c.Ack(ctx, b, p.Claim); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	if n, e := c.Ack(ctx, b, p2.Claim); n != 1 || e != nil {
		t.Fatal(n, e)
	}
	_, err = c.Pull(ctx, ref(b), Filter{Msg: first.Msg, One: true})
	checkCode(t, err, "wiped")
	var body *string
	var attempts int
	if err := c.store.DB.QueryRow(`SELECT body,attempts FROM messages JOIN deliveries ON id=msg WHERE id=?`, first.Msg).Scan(&body, &attempts); err != nil || body != nil || attempts != 1 {
		t.Fatal(body, attempts, err)
	}

	*now = now.Add(time.Millisecond)
	if _, err = c.AutoReply(ctx, b, Label(b), 0, "result", nil); err != nil {
		t.Fatal(err)
	}
	reply, err := c.Pull(ctx, ref(a), Filter{Thread: first.Thread, One: true})
	if err != nil || len(reply.Msgs) != 1 || !reply.Msgs[0].AutoReply || reply.Msgs[0].ReplyTo != first.Msg {
		t.Fatal(reply, err)
	}
	*now = now.Add(day)
	if err = c.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err = c.Retain(ctx); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(90 * day)
	if err = c.Retain(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = c.store.DB.QueryRow(`SELECT count(*) FROM threads`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestPullOrdering(t *testing.T) {
	c, now, a, b, agents := fixture(t)
	c.limits.PerMinute = 64
	var want []string
	var thread string
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 50 {
		*now = now.Add(time.Duration(rng.IntN(5)-2) * time.Millisecond)
		s, err := c.Send(t.Context(), a, agents, Send{CID: hub.ID("", 16), To: "builder", Thread: thread, Body: "order"})
		if err != nil || s.Seq != int64(i+1) {
			t.Fatal(s, err)
		}
		thread = s.Thread
		want = append(want, fmt.Sprintf("%020d %s", now.UnixMilli(), s.Msg))
	}
	slices.Sort(want)
	p, err := c.Pull(context.Background(), ref(b), Filter{Budget: InboxBudget})
	if err != nil || len(p.Msgs) != len(want) {
		t.Fatal(len(p.Msgs), err)
	}
	for i, m := range p.Msgs {
		if !strings.HasSuffix(want[i], m.Msg) {
			t.Fatalf("message %d: %s, want %s", i, m.Msg, want[i])
		}
	}
}

func TestAutoReplyRespectsQueueCapacity(t *testing.T) {
	c, _, planner, builder, agents := fixture(t)
	c.limits.Unread = 1
	ctx := t.Context()
	task, err := c.Send(ctx, planner, agents, Send{CID: hub.ID("", 16), To: "builder", AwaitsReply: true, Body: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Send(ctx, builder, agents, Send{CID: hub.ID("", 16), To: "planner", Body: "other thread"}); err != nil {
		t.Fatal(err)
	}
	pull, err := c.Pull(ctx, ref(builder), Filter{One: true})
	if err != nil || len(pull.Msgs) != 1 || pull.Msgs[0].Msg != task.Msg {
		t.Fatal(pull, err)
	}
	if n, err := c.Ack(ctx, builder, pull.Claim); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err = c.AutoReply(ctx, builder, Label(builder), 0, "automatic", nil); err != nil {
		t.Fatal(err)
	}
	var replies int
	if err = c.store.DB.QueryRow(`SELECT count(*) FROM messages WHERE reply_to=?`, task.Msg).Scan(&replies); err != nil || replies != 0 {
		t.Fatal(replies, err)
	}
}

func TestWaitReplyTakesPriorityOverDoorbells(t *testing.T) {
	c, _, planner, builder, agents := fixture(t)
	ctx := t.Context()
	task, err := c.Send(ctx, planner, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "task"})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := c.Send(ctx, builder, agents, Send{CID: hub.ID("", 16), ReplyTo: task.Msg, Body: "result"})
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(c, nil, false)
	p := Principal(ref(planner))
	bound := &session{id: "planner", pid: 1, start: 1}
	filter := Filter{Thread: task.Thread, From: Principal(ref(builder)), One: true}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &activeWait{ctx: waitCtx, filter: filter, session: bound, pid: bound.pid, start: bound.start}
	service.waits[p] = map[*activeWait]struct{}{w: {}}
	service.mu.Lock()
	defer service.mu.Unlock()
	check := func(binding *session, wake, wantRing bool) {
		t.Helper()
		text, ids, err := service.doorbell(ctx, planner, binding, wake)
		if err != nil || (text != "") != wantRing || (len(ids) > 0) != wantRing {
			t.Fatalf("doorbell %q %v %v", text, ids, err)
		}
	}
	for _, wake := range []bool{true, false} {
		check(bound, wake, false)
		check(&session{id: "new", pid: 1, start: 1}, wake, true)
	}
	w.filter.Thread = "different"
	check(bound, true, true)
	w.filter = filter
	cancel()
	check(bound, true, true)

	planner.Conv = &hub.Conv{Key: "claude/planner"}
	out, err := c.pullWait(ctx, planner, filter)
	if err != nil || out.Claim != "" || len(out.Msgs) != 1 || out.Msgs[0].Msg != reply.Msg || out.Msgs[0].Body != "result" {
		t.Fatalf("reply pull: %+v %v", out, err)
	}
	var state, readConv string
	var wiped bool
	if err := c.store.DB.QueryRowContext(ctx, `SELECT state,read_conv,body IS NULL FROM deliveries JOIN messages ON msg=id
		WHERE msg=? AND recipient=?`, reply.Msg, p).Scan(&state, &readConv, &wiped); err != nil || state != "read" || readConv != planner.Conv.Key || !wiped {
		t.Fatalf("reply delivery: %s %s wiped=%t %v", state, readConv, wiped, err)
	}
	check(bound, true, false)
	check(bound, false, false)
}

func TestWaitersWithLargeArchive(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	c.now = time.Now
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	for _, q := range []string{
		`INSERT INTO threads(id,created_by,created_at) VALUES('archive','agent:local/t1',?)`,
		`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100000)
		INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body_sha,body_bytes,created_at,expires_at,wiped_at)
		SELECT 'archive_'||i,'archive',i,'agent:local/t1','planner',x'',x'',0,?,0,? FROM n`,
		`INSERT INTO deliveries(msg,recipient,state) SELECT id,'agent:local/t2','expired' FROM messages WHERE thread='archive'`,
	} {
		n := strings.Count(q, "?")
		args := make([]any, n)
		for i := range args {
			args[i] = old
		}
		if _, err := c.store.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(c, nil, false)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	for i := range 30 {
		agent := hub.Agent{M: "local", Term: fmt.Sprintf("wait%d", i/4)}
		workers.Go(func() { _, _ = service.wait(ctx, agent, agentwire.Attribution{}, agentwire.Wait{TimeoutMS: 30000}) })
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		service.mu.Lock()
		count := 0
		for _, n := range service.waits {
			count += len(n)
		}
		service.mu.Unlock()
		if count == 30 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("waiters did not register")
		}
		time.Sleep(time.Millisecond)
	}
	_, err := service.wait(ctx, hub.Agent{M: "local", Term: "wait0"}, agentwire.Attribution{}, agentwire.Wait{TimeoutMS: 1})
	checkCode(t, err, "wait_limit")
	time.Sleep(1100 * time.Millisecond)
	start := time.Now()
	if _, err = c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "fresh"}); err != nil {
		t.Fatal(err)
	}
	sendTime := time.Since(start)
	start = time.Now()
	pull, err := c.Pull(ctx, ref(recipient), Filter{One: true})
	pullTime := time.Since(start)
	if err != nil || len(pull.Msgs) != 1 || pull.Msgs[0].Body != "fresh" {
		t.Fatal(pull, err)
	}
	if sendTime > 500*time.Millisecond || pullTime > 500*time.Millisecond {
		t.Fatal(sendTime, pullTime)
	}
	t.Logf("100k historical rows and 30 waiters: send %s, pull %s", sendTime, pullTime)
}

func TestExpandedRedactionUsesOriginalBodySize(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	body := strings.Repeat("z", 15000) + " sk-" + strings.Repeat("a", 800)
	redacted := redact.Text(body)
	size := len(body)
	if len(redacted) <= MaxBody {
		t.Fatal("fixture did not expand")
	}
	req := Send{CID: hub.ID("", 16), To: "builder", Body: redacted}
	msg, err := c.send(t.Context(), sender, agents, req, nil, &size, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Pull(t.Context(), ref(recipient), Filter{One: true})
	if err != nil || len(out.Msgs) != 1 || out.Msgs[0].Msg != msg.Msg || out.Msgs[0].Body != redacted {
		t.Fatal(err)
	}
}

func TestShowWaitsForExistingClaim(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	s := NewService(c, nil, false)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	msg, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "show me"})
	if err != nil {
		t.Fatal(err)
	}
	pull, err := c.Pull(ctx, ref(recipient), Filter{One: true})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.show(ctx, ref(recipient), msg.Msg); done <- err }()
	select {
	case err := <-done:
		t.Fatal("show did not wait", err)
	case <-time.After(30 * time.Millisecond):
	}
	if _, err = c.Ack(ctx, recipient, pull.Claim); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.changedLocked()
	s.mu.Unlock()
	checkCode(t, <-done, "wiped")
}

func TestAutoReplySkipsGoneSender(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "task", AwaitsReply: true}); err != nil {
		t.Fatal(err)
	}
	pull, err := c.Pull(ctx, ref(recipient), Filter{One: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Ack(ctx, recipient, pull.Claim); err != nil {
		t.Fatal(err)
	}
	if err = c.Gone(ctx, ref(sender)); err != nil {
		t.Fatal(err)
	}
	to, err := c.AutoReply(ctx, recipient, recipient.Label, 0, "answer", func(string) bool { return false })
	if err != nil || to != "" {
		t.Fatal(to, err)
	}
	var count int
	if err = c.store.DB.QueryRow("SELECT count(*) FROM messages").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestWakeRingRecordedOnlyAfterPush(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, func() []hub.Agent { return agents }, false)
	who := agentwire.Attribution{Term: recipient.Term, AgentPID: 123, AgentStart: 100, Direct: true}
	if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "task"}); err != nil {
		t.Fatal(err)
	}
	params := agentwire.Wake{SessionID: "fixture-session", SessionStart: true}
	var ring *pushed
	for i := range 2 {
		err := s.wake(ctx, recipient, who, params)
		if !errors.As(err, &ring) || ring.frame.Push != "ring" || ring.done == nil {
			t.Fatal(err)
		}
		if s.sessions[Principal(ref(recipient))].ring.last != "" {
			t.Fatal("recorded before successful push")
		}
		ring.done(ctx, i == 1)
	}
	if s.sessions[Principal(ref(recipient))].ring.last == "" {
		t.Fatal("successful push not recorded")
	}

	restarted := NewService(c, func() []hub.Agent { return agents }, false)
	restarted.mu.Lock()
	bound, err := restarted.sessionLocked(ctx, recipient, who, params.SessionID, false, false)
	restarted.mu.Unlock()
	if err != nil || bound == nil {
		t.Fatal("idle session did not rebind", err)
	}
}

func TestSweepUsesBoundedIndexedBatches(t *testing.T) {
	c, now, _, _, _ := fixture(t)
	for sql, index := range map[string]string{
		expireDeliveries: "deliveries_pending_expiry",
		releaseClaims:    "deliveries_claim_expiry",
	} {
		rows, err := c.store.DB.Query("EXPLAIN QUERY PLAN "+sql, now.UnixMilli(), sweepBatch)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(detail + "\n")
		}
		err = rows.Err()
		rows.Close()
		if err != nil || !strings.Contains(plan.String(), index) {
			t.Fatal(index, plan.String(), err)
		}
	}
	// Put one additional delivery beyond the first batch so it must wait for
	// another sweep, while historical expired rows never enter either scan.
	if _, err := c.store.DB.Exec(`INSERT INTO threads(id,created_by,created_at) VALUES('pending','agent:local/t1',0);
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<=128)
		INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
		SELECT 'pending_'||i,'pending',i,'agent:local/t1','planner',x'','test',x'',4,0,0 FROM n;
		INSERT INTO deliveries(msg,recipient,state,expires_at) SELECT id,'agent:local/t2','queued',0 FROM messages`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1, 0} {
		if err := c.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := c.store.DB.QueryRow("SELECT count(*) FROM messages WHERE body IS NOT NULL").Scan(&left); err != nil || left != want {
			t.Fatal(left, want, err)
		}
	}
}

func TestDeliveryPointsShareRingState(t *testing.T) {
	c, now, sender, recipient, agents := fixture(t)
	s := NewService(c, func() []hub.Agent { return agents }, false)
	ctx := context.WithValue(t.Context(), routeKey{}, agentRoute{launcher: "/agent-bin/noclip"})
	who := agentwire.Attribution{Term: recipient.Term, AgentPID: 123, AgentStart: 10}
	hook := func(event string, active bool) string {
		t.Helper()
		result, err := s.hook(ctx, recipient, who, agentwire.Identity{}, agentwire.Hook{
			Event: event, Input: agentwire.HookInput{SessionID: "session", StopHookActive: active},
		})
		if err != nil {
			t.Fatal(err)
		}
		result.finish(ctx, true)
		return result.Stdout
	}
	send := func() Sent {
		t.Helper()
		sent, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "task"})
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	if start := hook("SessionStart", false); !strings.Contains(start, "/agent-bin/noclip msg inbox") {
		t.Fatal(start)
	}
	random := rand.New(rand.NewPCG(7, 8))
	for range 15 {
		send()
		events := []string{"PostToolUse", "UserPromptSubmit", "Stop", "Rewake"}
		random.Shuffle(len(events), func(i, j int) { events[i], events[j] = events[j], events[i] })
		for i, ev := range events {
			out := ""
			if ev == "Rewake" {
				bound := s.sessions[Principal(ref(recipient))]
				text, ids, err := s.ringCandidate(ctx, recipient, bound, ev, false)
				if err != nil {
					t.Fatal(err)
				}
				if text != "" {
					if err := s.recordRing(ctx, recipient, bound, ev, ids, bound.turn); err != nil {
						t.Fatal(err)
					}
				}
				out = text
			} else {
				out = hook(ev, false)
			}
			if (out != "") != (i == 0) || out != "" && !strings.Contains(out, "/agent-bin/noclip msg inbox") {
				t.Fatalf("%v: step %d output %q", events, i, out)
			}
		}
	}
	for i := range 4 {
		send()
		if hook("Stop", i != 0) == "" {
			t.Fatalf("Stop %d did not ring", i+1)
		}
	}
	send()
	if hook("Stop", true) != "" {
		t.Fatal("Stop exceeded its cap")
	}
	bound := s.sessions[Principal(ref(recipient))]
	if bound.ring.capUntil != now.Add(time.Minute) || hook("PostToolUse", false) != "" || hook("UserPromptSubmit", false) != "" {
		t.Fatal("hook ignored the cap")
	}
	if text, _, err := s.ringCandidate(ctx, recipient, bound, "Rewake", false); text != "" || err != nil {
		t.Fatal(text, err)
	}
	*now = now.Add(time.Minute)
	if hook("UserPromptSubmit", false) == "" || hook("Stop", false) != "" {
		t.Fatal("failed to ring a changed set once after the cap")
	}
}

func TestFilteredWaitInterruptOnceAndPreferReply(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, nil, false)
	who := agentwire.Attribution{Term: sender.Term, AgentPID: 10, AgentStart: 1}
	send := func(from hub.Agent, req Send) Sent {
		t.Helper()
		req.CID = hub.ID("", 16)
		sent, err := c.Send(ctx, from, agents, req)
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	task := send(sender, Send{To: "builder", Body: "task"})
	note := send(recipient, Send{To: "planner", Body: "other message"})
	reply := send(recipient, Send{ReplyTo: task.Msg, Body: "awaited reply"})
	params := agentwire.Wait{Thread: task.Thread, From: Principal(ref(recipient)), TimeoutMS: 100}
	out, err := s.wait(ctx, sender, who, params)
	if err != nil || len(out.Msgs) != 1 || out.Msgs[0].Msg != reply.Msg || out.Interrupted != nil {
		t.Fatal(out, err)
	}
	for _, delivered := range []bool{false, false, true} {
		out, err = s.wait(ctx, sender, who, params)
		if err != nil || out.Interrupted == nil || len(out.Interrupted.Msgs) != 1 || out.Interrupted.Msgs[0].Msg != note.Msg ||
			out.Interrupted.Msgs[0].Bytes != len("other message") || out.Claim != "" {
			t.Fatal(out, err)
		}
		link, cancel := context.WithCancel(ctx)
		out.finish(link, delivered)
		cancel()
	}
	params.TimeoutMS = 10
	_, err = s.wait(ctx, sender, who, params)
	checkCode(t, err, "timeout")
	out, err = s.wait(ctx, sender, who, agentwire.Wait{TimeoutMS: 100})
	if err != nil || len(out.Msgs) != 1 || out.Msgs[0].Msg != note.Msg || out.Interrupted != nil {
		t.Fatal(out, err)
	}
}

func TestDroppedHookReplyLeavesRingAvailable(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, func() []hub.Agent { return agents }, false)
	who := agentwire.Attribution{Term: recipient.Term, AgentPID: 123, AgentStart: 10}
	hook := func(event string) hookReply {
		t.Helper()
		out, err := s.hook(ctx, recipient, who, agentwire.Identity{}, agentwire.Hook{
			Event: event, Input: agentwire.HookInput{SessionID: "session"},
		})
		if err != nil || out.Stdout == "" {
			t.Fatal(out, err)
		}
		return out
	}
	hook("SessionStart").finish(ctx, true)
	if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "task"}); err != nil {
		t.Fatal(err)
	}
	hook("PostToolUse").finish(ctx, false)
	link, cancel := context.WithCancel(ctx)
	cancel()
	hook("PostToolUse").finish(link, true)
	if last := s.sessions[Principal(ref(recipient))].ring.last; last != "" {
		t.Fatal(last)
	}
	hook("Stop").finish(ctx, true)
	if last := s.sessions[Principal(ref(recipient))].ring.last; last == "" {
		t.Fatal("successful Stop ring was not recorded")
	}
}

func TestRingAgainAfterFreshStopOrCompaction(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, func() []hub.Agent { return agents }, false)
	who := agentwire.Attribution{Term: recipient.Term, AgentPID: 123, AgentStart: 10}
	hook := func(event, source string, active, ring bool) {
		t.Helper()
		out, err := s.hook(ctx, recipient, who, agentwire.Identity{}, agentwire.Hook{
			Event: event, Input: agentwire.HookInput{SessionID: "session", Source: source, StopHookActive: active},
		})
		if err != nil || strings.Contains(out.Stdout, "1 new message from") != ring {
			t.Fatalf("%s: %s, %v", event, out.Stdout, err)
		}
		out.finish(ctx, true)
	}
	hook("SessionStart", "startup", false, false)
	if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "task"}); err != nil {
		t.Fatal(err)
	}
	hook("PostToolUse", "", false, true)
	hook("Stop", "", false, false)
	hook("UserPromptSubmit", "", false, false)
	hook("Stop", "", false, true)
	hook("Stop", "", true, false)
	hook("SessionStart", "resume", false, false)
	hook("SessionStart", "compact", false, true)
	hook("Stop", "", false, false)
}

func TestReservedLabelsFallThrough(t *testing.T) {
	for _, name := range []string{"the OWNER (paired device)", "agent impostor", "You", "NoClip", "hub"} {
		agent := hub.Agent{Kind: "claude", Term: "t1", AgentName: name, Label: "Builder"}
		if label := Label(agent); label != "Builder" {
			t.Fatal(name, label)
		}
		agent.Label = "owner"
		if label := Label(agent); label != "claude-t1" {
			t.Fatal(name, label)
		}
	}
	if got := agentwire.SenderHeader("old; (label)", "agent:local/t1"); got != "from agent old_ _label_ (local/t1)" {
		t.Fatal(got)
	}
	if got := agentwire.SenderHeader("the owner (paired device)", "agent:local/t1"); got != "from agent unlabelled (local/t1)" {
		t.Fatal(got)
	}
}

func TestCodexNeedsObservedEmbeddedModeToReceive(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	agents[1].Kind = "codex"
	req := Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}
	for mode, code := range map[string]string{"": "codex_mode_unknown", "unknown": "codex_mode_unknown", "daemon": "codex_daemon"} {
		agents[1].CodexMode = mode
		_, err := c.Send(t.Context(), sender, agents, req)
		checkCode(t, err, code)
	}
	agents[1].CodexMode = "embedded"
	if _, err := c.Send(t.Context(), sender, agents, req); err != nil {
		t.Fatal(err)
	}
}

func TestAgyNeedsDeterminedPlainMode(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	agents[1].Kind = "agy"
	s := NewService(c, func() []hub.Agent { return agents }, false)
	hello := agentwire.Event{Op: "hello", Who: agentwire.Attribution{Kind: "agy", Term: recipient.Term, Direct: true}}
	req := Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}
	for _, tc := range []struct{ mode, code string }{{"", "agy_mode_unknown"}, {"sandbox", "sandbox_blocked"}} {
		agents[1].AgyMode = tc.mode
		_, err := c.Send(ctx, sender, agents, req)
		checkCode(t, err, tc.code)
		hello.Who.AgyMode = tc.mode
		_, err = s.handle(ctx, recipient.M, hello, "hook")
		checkCode(t, err, tc.code)
	}
	agents[1].AgyMode = "plain"
	if _, err := s.handle(ctx, recipient.M, agentwire.Event{Op: "hello", Who: agentwire.Attribution{Kind: "agy", Term: recipient.Term, Direct: true}}, "hook"); err == nil {
		t.Fatal("a plain snapshot must not override unknown process attribution")
	} else {
		checkCode(t, err, "agy_mode_unknown")
	}
	hello.Who.AgyMode = "plain"
	if _, err := s.handle(ctx, recipient.M, hello, "hook"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(ctx, sender, agents, req); err != nil {
		t.Fatal(err)
	}
}

func TestStopAutoReplySkipsUnknownAgy(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	ctx := t.Context()
	sender.Kind, sender.AgyMode = "agy", "plain"
	if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task", AwaitsReply: true}); err != nil {
		t.Fatal(err)
	}
	pull, err := c.Pull(ctx, ref(recipient), Filter{One: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Ack(ctx, recipient, pull.Claim); err != nil {
		t.Fatal(err)
	}
	sender.AgyMode = ""
	agents[0] = sender
	s := NewService(c, func() []hub.Agent { return agents }, false)
	who := agentwire.Attribution{Term: recipient.Term, AgentPID: 123, AgentStart: 10}
	hook := agentwire.Hook{Event: "SessionStart", Input: agentwire.HookInput{SessionID: "session"}}
	if _, err = s.hook(ctx, recipient, who, agentwire.Identity{}, hook); err != nil {
		t.Fatal(err)
	}
	hook.Event = "Stop"
	hook.Input.LastAssistantMessage = "answer"
	if _, err = s.hook(ctx, recipient, who, agentwire.Identity{}, hook); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = c.store.DB.QueryRow("SELECT count(*) FROM messages").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestHeadlessHookObservesDespitePersistedHold(t *testing.T) {
	c, _, a, _, agents := fixture(t)
	if _, err := c.store.DB.Exec("INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES(?,?,X'00',X'00',1,1)", "device", "Phone"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.Exec(`INSERT INTO approval_holds(machine,terminal,boot_id,agent_pid,agent_start,device_id,since)
		VALUES(?,?,?,?,?,?,?)`, a.M, a.Term, "boot", 2, 3, "device", 1); err != nil {
		t.Fatal(err)
	}
	s := NewService(c, func() []hub.Agent { return agents }, false)
	for _, kind := range []string{"bash", "question"} {
		t.Run(kind, func(t *testing.T) {
			body, _ := json.Marshal(agentwire.AskOpen{SessionID: "s", Tool: agentwire.Tool{Kind: kind}})
			event := agentwire.Event{Op: "ask.open", Who: agentwire.Attribution{Term: a.Term, Kind: a.Kind, Direct: true, AgentPID: 2, AgentStart: 3}, Params: body}
			got, err := s.handle(t.Context(), a.M, event, "hook")
			if err != nil || got != (agentwire.AskMode{Mode: "observe"}) {
				t.Fatalf("headless response: %+v %v", got, err)
			}
		})
	}
}

type testAgentEvents chan json.RawMessage

func (e testAgentEvents) Recv(ctx context.Context) (json.RawMessage, error) {
	select {
	case event := <-e:
		return event, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (testAgentEvents) Close() {}

type testAgentSocket struct {
	events testAgentEvents
	frames chan agentwire.Relay
}

func (s testAgentSocket) AgentSocketEvents(context.Context) (hub.Stream, error) {
	return s.events, nil
}

func (s testAgentSocket) WriteAgentFrame(ctx context.Context, frame agentwire.Relay) error {
	select {
	case s.frames <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestLegacyClaudeHookUsesApprovalDefault(t *testing.T) {
	c, _, a, _, _ := fixture(t)
	a.Process = coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40}
	a.Conv = &hub.Conv{Key: "claude/session", Liveness: "live"}
	r := state.New(c.store)
	r.Machine(hub.Machine{M: a.M, State: "up"})
	if err := r.Snapshot(t.Context(), a.M, []hub.Agent{a}); err != nil {
		t.Fatal(err)
	}
	s := NewService(c, r.All, false)
	s.bootID = a.Process.Boot
	// The terminal survived a link loss, so its earlier session can still be
	// cached even though the watcher now identifies the replacement process.
	s.sessions[Principal(ref(a))] = &session{id: "old", boot: s.bootID, pid: 20, start: 30}
	if _, err := c.store.DB.Exec(`INSERT INTO channel_sessions VALUES(?,?,?,?,?)`,
		Principal(ref(a)), s.bootID, 20, 30, "old"); err != nil {
		t.Fatal(err)
	}
	s.Approvals = approvals.New(c.store, r, time.Minute)
	if err := s.Approvals.SetDefault(t.Context(), "claude", true); err != nil {
		t.Fatal(err)
	}
	socket := testAgentSocket{events: make(testAgentEvents, 1), frames: make(chan agentwire.Relay, 2)}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, a.M, socket, coordapi.Hello{AgentSock: 1}) }()
	defer func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Serve stopped with %v", err)
		}
	}()
	call := func(id uint64, op string, params any) agentwire.Relay {
		t.Helper()
		body, _ := json.Marshal(params)
		wire, _ := json.Marshal(agentwire.Event{Type: "call", Conn: 1,
			Who:     agentwire.Attribution{Term: a.Term, Direct: true, AgentPID: a.Process.PID, AgentStart: a.Process.Start},
			Request: agentwire.Request{ID: id, Op: op, Params: body}})
		socket.events <- wire
		select {
		case reply := <-socket.frames:
			if reply.Frame.ID != id || reply.Frame.Err != nil {
				t.Fatalf("%s failed: %+v", op, reply)
			}
			return reply
		case <-ctx.Done():
			t.Fatalf("no reply to %s", op)
			return agentwire.Relay{}
		}
	}
	call(1, "hello", agentwire.Hello{Version: 1, Client: "hook"})
	reply := call(2, "ask.open", agentwire.AskOpen{SessionID: "session", InputSHA: strings.Repeat("a", 64),
		Tool: agentwire.Tool{Name: "Bash", Kind: "bash"}})
	var mode agentwire.AskMode
	if err := json.Unmarshal(reply.Frame.OK, &mode); err != nil || !reply.Hold || mode.Mode != "hold" {
		t.Fatalf("legacy Claude attribution did not use its harness default: %+v %v", mode, err)
	}
}

func TestAgyDeliveryPoints(t *testing.T) {
	for _, first := range []string{"SessionStart", "PreInvocation"} {
		t.Run(first, func(t *testing.T) {
			c, _, sender, recipient, agents := fixture(t)
			recipient.Kind, recipient.AgyMode = "agy", "plain"
			agents[1] = recipient
			ctx := context.WithValue(t.Context(), routeKey{}, agentRoute{launcher: "/agent-bin/noclip"})
			s := NewService(c, func() []hub.Agent { return agents }, false)
			who := agentwire.Attribution{Kind: "agy", Term: recipient.Term, AgentPID: 123, AgentStart: 10}
			id := agentwire.Identity{Who: agentwire.Who{Kind: "agy"}}
			type step struct {
				event               string
				num                 int
				send, compact, ring bool
				turn                uint64
			}
			steps := []step{
				{"SessionStart", 0, true, false, true, 0},
				{"PreInvocation", 0, false, false, false, 1},
				{"Stop", 0, false, false, false, 1},
				{"PreInvocation", 1, true, false, true, 1},
				{"Stop", 0, false, false, false, 1},
				{"PreInvocation", 0, false, false, false, 2},
				{"Stop", 0, false, false, true, 2},
				{"Stop", 1, false, false, false, 2},
				{"PreInvocation", 0, false, true, false, 3},
				{"Stop", 0, false, false, false, 3},
				{"PreInvocation", 0, false, false, true, 4},
			}
			if first == "PreInvocation" {
				steps[0] = step{"PreInvocation", 0, true, false, true, 1}
				steps[1] = step{"SessionStart", 0, false, false, false, 1}
			}
			for i, tc := range steps {
				if tc.send {
					if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}); err != nil {
						t.Fatal(err)
					}
				}
				in := agentwire.AgyHookInput{ConversationID: "session", Compact: tc.compact}
				switch tc.event {
				case "PreInvocation":
					in.InvocationNum = &tc.num
				case "Stop":
					in.ExecutionNum = &tc.num
				}
				out, err := s.hook(ctx, recipient, who, id, agentwire.Hook{Event: tc.event, Input: agentwire.HookInput{AgyHookInput: in}})
				rang := strings.Contains(out.Stdout, "new message from") || strings.Contains(out.Stdout, "new messages from")
				if err != nil || rang != tc.ring {
					t.Fatalf("step %d %s: %s, %v", i, tc.event, out.Stdout, err)
				}
				if tc.event == "SessionStart" || tc.ring && tc.event == "PreInvocation" {
					if !strings.Contains(out.Stdout, `"injectSteps":[{"systemMessage":{"systemMessage":`) {
						t.Fatalf("step %d invalid context output: %q", i, out.Stdout)
					}
				}
				if tc.event == "Stop" && tc.ring && !strings.Contains(out.Stdout, `"decision":"continue"`) {
					t.Fatalf("step %d invalid stop output: %q", i, out.Stdout)
				}
				out.finish(ctx, true)
				bound := s.sessions[Principal(ref(recipient))]
				if bound.turn != tc.turn || tc.compact && (out.Stdout != "" || bound.ring.last != "") {
					t.Fatalf("step %d: turn=%d, last ring=%q", i, bound.turn, bound.ring.last)
				}
			}
			_, err := s.hook(ctx, recipient, who, id, agentwire.Hook{Event: "Rewake"})
			checkCode(t, err, "bad_request")
		})
	}
}

func TestAgyStopCapUsesExecutionNumber(t *testing.T) {
	c, now, sender, recipient, agents := fixture(t)
	recipient.Kind, recipient.AgyMode = "agy", "plain"
	agents[1] = recipient
	s := NewService(c, func() []hub.Agent { return agents }, false)
	ctx := t.Context()
	who := agentwire.Attribution{Kind: "agy", Term: recipient.Term, AgentPID: 123, AgentStart: 10}
	hook := func(event string, n int) string {
		t.Helper()
		in := agentwire.AgyHookInput{ConversationID: "session"}
		if event == "Stop" {
			in.ExecutionNum = &n
		} else {
			in.InvocationNum = &n
		}
		out, err := s.hook(ctx, recipient, who, agentwire.Identity{}, agentwire.Hook{
			Event: event, Input: agentwire.HookInput{AgyHookInput: in},
		})
		if err != nil {
			t.Fatal(err)
		}
		out.finish(ctx, true)
		return out.Stdout
	}
	send := func() {
		t.Helper()
		if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}); err != nil {
			t.Fatal(err)
		}
	}
	hook("PreInvocation", 0)
	bound := s.sessions[Principal(ref(recipient))]
	bound.ring.stopCount = 3
	for i := 0; i <= 4; i++ {
		send()
		if text := hook("Stop", i); (text != "") != (i < 4) || bound.ring.stopCount != min(i+1, 4) {
			t.Fatalf("execution=%d count=%d text=%q", i, bound.ring.stopCount, text)
		}
	}
	if bound.turn != 1 || !bound.ring.capUntil.Equal(now.Add(time.Minute)) {
		t.Fatal(bound.turn, bound.ring.capUntil)
	}
	if text := hook("PreInvocation", 0); text != "" || bound.turn != 2 || bound.ring.stopCount != 4 {
		t.Fatal(text, bound.turn, bound.ring.stopCount)
	}
	*now = now.Add(time.Minute)
	if text := hook("Stop", 0); text == "" || bound.turn != 2 || bound.ring.stopCount != 1 {
		t.Fatal(text, bound.turn, bound.ring.stopCount)
	}
}

func TestAgyCompactionStopBackstopWithMissingPreInvocation(t *testing.T) {
	for _, compactPre := range []bool{false, true} {
		name := "compaction PreInvocation timed out"
		if compactPre {
			name = "next turn PreInvocation timed out"
		}
		t.Run(name, func(t *testing.T) {
			c, _, sender, recipient, agents := fixture(t)
			recipient.Kind, recipient.AgyMode = "agy", "plain"
			agents[1] = recipient
			s := NewService(c, func() []hub.Agent { return agents }, false)
			ctx := t.Context()
			who := agentwire.Attribution{Kind: "agy", Term: recipient.Term, AgentPID: 123, AgentStart: 10}
			if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}); err != nil {
				t.Fatal(err)
			}
			zero := 0
			in := agentwire.AgyHookInput{ConversationID: "session"}
			hook := func(event string) string {
				t.Helper()
				out, err := s.hook(ctx, recipient, who, agentwire.Identity{}, agentwire.Hook{Event: event, Input: agentwire.HookInput{AgyHookInput: in}})
				if err != nil {
					t.Fatal(err)
				}
				out.finish(ctx, true)
				return out.Stdout
			}
			hook("SessionStart")
			if compactPre {
				in.InvocationNum, in.Compact = &zero, true
				if got := hook("PreInvocation"); got != "" {
					t.Fatal(got)
				}
			}
			in.InvocationNum, in.Compact = nil, false
			in.ExecutionNum, in.TerminationReason = &zero, "TERMINAL_CUSTOM_HOOK"
			if got := hook("Stop"); got != "" {
				t.Fatalf("compaction Stop rang: %s", got)
			}
			bound := s.sessions[Principal(ref(recipient))]
			if bound.agyCompacting || bound.ring.last != "" {
				t.Fatalf("compaction state survived Stop: %+v", bound)
			}
			in.TerminationReason = "NO_TOOL_CALL"
			if got := hook("Stop"); !strings.Contains(got, `"decision":"continue"`) {
				t.Fatalf("next Stop lost the backstop: %s", got)
			}
		})
	}
}

func TestAgyStopBindsUnboundProcess(t *testing.T) {
	c, _, sender, recipient, agents := fixture(t)
	recipient.Kind, recipient.AgyMode = "agy", "plain"
	agents[1] = recipient
	snapshot := func() []hub.Agent { return agents }
	ctx := context.WithValue(t.Context(), routeKey{}, agentRoute{bootID: "boot"})
	who := agentwire.Attribution{Kind: "agy", Term: recipient.Term, AgentPID: 123, AgentStart: 10}
	if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}); err != nil {
		t.Fatal(err)
	}
	stop := func(s *Service, session string) (hookReply, error) {
		zero := 0
		return s.hook(ctx, recipient, who, agentwire.Identity{}, agentwire.Hook{
			Event: "Stop", Input: agentwire.HookInput{AgyHookInput: agentwire.AgyHookInput{ConversationID: session, ExecutionNum: &zero}},
		})
	}
	s := NewService(c, snapshot, false)
	out, err := stop(s, "resumed")
	if err != nil || !strings.Contains(out.Stdout, `"decision":"continue"`) {
		t.Fatal(out.Stdout, err)
	}
	out.finish(ctx, true)
	_, err = stop(s, "other")
	checkCode(t, err, "session_mismatch")
	_, err = stop(NewService(c, snapshot, false), "other")
	checkCode(t, err, "session_mismatch")
}

func TestAgyRebindsNewConversationAtFirstHook(t *testing.T) {
	for _, event := range []string{"SessionStart", "PreInvocation"} {
		t.Run(event, func(t *testing.T) {
			c, _, sender, recipient, agents := fixture(t)
			recipient.Kind, recipient.AgyMode = "agy", "plain"
			agents[1] = recipient
			ctx := context.WithValue(t.Context(), routeKey{}, agentRoute{bootID: "boot", launcher: "/agent-bin/noclip"})
			s := NewService(c, func() []hub.Agent { return agents }, false)
			who := agentwire.Attribution{Kind: "agy", Term: recipient.Term, AgentPID: 123, AgentStart: 10}
			identity := agentwire.Identity{Who: agentwire.Who{Kind: "agy"}}
			zero, one := 0, 1
			call := func(event, session string, invocation *int) (hookReply, error) {
				return s.hook(ctx, recipient, who, identity, agentwire.Hook{
					Event: event, Input: agentwire.HookInput{AgyHookInput: agentwire.AgyHookInput{
						ConversationID: session, InvocationNum: invocation, ExecutionNum: &zero,
					}},
				})
			}
			if _, err := c.Send(ctx, sender, agents, Send{CID: hub.ID("", 16), To: recipient.Label, Body: "task"}); err != nil {
				t.Fatal(err)
			}
			first, err := call("SessionStart", "first", nil)
			if err != nil || !strings.Contains(first.Stdout, "Use noclip msg reply to answer a message sent with --wait") ||
				!strings.Contains(first.Stdout, "new message from") {
				t.Fatal(first.Stdout, err)
			}
			first.finish(ctx, true)
			_, err = call("PreInvocation", "second", &one)
			checkCode(t, err, "session_mismatch")
			_, err = call("Stop", "second", nil)
			checkCode(t, err, "session_mismatch")
			next, err := call(event, "second", &zero)
			if err != nil || !strings.Contains(next.Stdout, "new message from") {
				t.Fatal(next.Stdout, err)
			}
			next.finish(ctx, true)
			var saved string
			if err = c.store.DB.QueryRow(`SELECT session FROM channel_sessions WHERE principal=?`, Principal(ref(recipient))).Scan(&saved); err != nil || saved != "second" {
				t.Fatal(saved, err)
			}
		})
	}
}

func TestWindowHistoryPacesUndatedAndScopedPages(t *testing.T) {
	c, _, _, a, _ := fixture(t)
	ctx := t.Context()
	peer := Principal(ref(a))
	put := func(id, conv, sender, state string, at int64) {
		t.Helper()
		if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO messages
			(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,chat_conv)
			VALUES(?,'fixture',?,?,?,x'','',x'',0,?,100,?)`, id, at, sender, "Fixture", at, conv); err != nil {
			t.Fatal(err)
		}
		if _, err := c.store.DB.ExecContext(ctx, "INSERT INTO deliveries(msg,recipient,state) VALUES(?, ?, ?)", id, peer, state); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.store.DB.ExecContext(ctx, "INSERT INTO threads(id,created_by,created_at,owner_of) VALUES('fixture',?,1,?)", peer, peer); err != nil {
		t.Fatal(err)
	}
	const key = "claude/current"
	put("old", key, peer, "read", 5)
	put("unread", key, Owner, "queued", 8)
	put("latest", key, peer, "read", 15)
	put("foreign", "claude/other", peer, "read", 18)

	check := func(w HistoryWindow, before string, skip []string, want string, wantMore bool) {
		t.Helper()
		rows, more, bounded, err := c.WindowHistory(ctx, ref(a), w, before, 1, skip)
		if err != nil || len(rows) != 1 || rows[0].Msg != want || more != wantMore || !bounded {
			t.Fatalf("window %+v before %q skip %v: rows=%+v more=%t bounded=%t %v", w, before, skip, rows, more, bounded, err)
		}
	}
	check(HistoryWindow{Conversation: key}, "", []string{key}, "latest", true)
	check(HistoryWindow{Conversation: key}, "latest", []string{key}, "old", false)
	check(HistoryWindow{Conversation: key}, "latest", nil, "unread", true)
	since := int64(10)
	check(HistoryWindow{Conversation: key, Since: &since}, "", []string{key}, "latest", true)
	check(HistoryWindow{Conversation: key, FromStart: true}, "latest", []string{key}, "old", false)
}
