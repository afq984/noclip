package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/uploads"
)

func TestClaudeIdleWake(t *testing.T) {
	c, now, _, _, _ := fixture(t)
	start := *now
	var elapsed atomic.Int64
	c.now = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	agent := hub.Agent{M: "local", Term: "builder", Kind: "claude", Conv: &hub.Conv{Key: "claude/session"}}
	who := agentwire.Attribution{Term: agent.Term, Kind: agent.Kind, AgentPID: 2, AgentStart: 3}
	newService := func() *Service { return NewService(c, func() []hub.Agent { return []hub.Agent{agent} }, false) }
	s := newService()
	check := func(agent hub.Agent, want bool) {
		t.Helper()
		view, _, _, _, err := s.AgentChat(t.Context(), agent)
		if err != nil || view.IdleWake != want {
			t.Fatalf("idleWake=%t, want %t, err=%v", view.IdleWake, want, err)
		}
	}
	principal := Principal(ref(agent))
	type waiter struct {
		cancel context.CancelFunc
		done   chan struct{}
		err    error
	}
	connect := func() *waiter {
		t.Helper()
		s.mu.Lock()
		var previous chan struct{}
		if session := s.sessions[principal]; session != nil {
			previous = session.waiter
		}
		s.mu.Unlock()
		ctx, cancel := context.WithCancel(t.Context())
		w := &waiter{cancel: cancel, done: make(chan struct{})}
		t.Cleanup(func() {
			cancel()
			<-w.done
		})
		go func() {
			defer close(w.done)
			w.err = s.wake(ctx, agent, who, agentwire.Wake{SessionID: "session", SessionStart: true})
		}()
		for limit := time.Now().Add(3 * time.Second); time.Now().Before(limit); time.Sleep(time.Millisecond) {
			s.mu.Lock()
			session := s.sessions[principal]
			connected := session != nil && session.waiter != nil && session.waiter != previous
			s.mu.Unlock()
			if connected {
				return w
			}
			select {
			case <-w.done:
				t.Fatalf("wake ended before registering: %v", w.err)
			default:
			}
		}
		t.Fatal("wake did not register")
		return nil
	}

	check(agent, false)
	first := connect()
	check(agent, true)
	elapsed.Add(int64(12 * time.Second))
	check(agent, true)
	second := connect()
	<-first.done
	var pushedResult *pushed
	if !errors.As(first.err, &pushedResult) || pushedResult.frame.Push != "superseded" {
		t.Fatalf("superseded wake: %v", first.err)
	}
	check(agent, true)
	second.cancel()
	<-second.done
	check(agent, true)
	elapsed.Add(int64(9 * time.Second))
	check(agent, true)
	elapsed.Add(int64(time.Second))
	check(agent, false)

	// A new service retains only the existing session binding.
	s = newService()
	check(agent, true)
	different := agent
	different.Conv = &hub.Conv{Key: "claude/other"}
	check(different, false)
	elapsed.Add(int64(9 * time.Second))
	check(agent, true)
	elapsed.Add(int64(time.Second))
	check(agent, false)
	s = newService()
	elapsed.Add(int64(5 * time.Second))
	third := connect()
	elapsed.Add(int64(5 * time.Second))
	check(agent, true)
	third.cancel()
	<-third.done
}

func TestOwnerChatOnRemoteMachine(t *testing.T) {
	c, _, local, remote, _ := fixture(t)
	ctx := t.Context()
	remote.M = "remote"
	agents := []hub.Agent{local, remote}
	s := NewService(c, func() []hub.Agent { return agents }, false)
	process := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(remote), process, "session"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChat(ctx, remote, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	sent, err := c.send(ctx, remote, agents, Send{CID: hub.ID("", 16), To: Owner, Body: "to the owner"}, nil, nil, process)
	if err != nil || !sent.Owner || sent.To != Owner {
		t.Fatalf("remote agent send to owner: %+v, %v", sent, err)
	}
	reply, err := s.SendOwner(ctx, remote, "dev_test", Send{CID: hub.ID("", 16), ReplyTo: sent.Msg, Body: "from the owner"})
	if err != nil || reply.Thread != sent.Thread {
		t.Fatalf("owner reply to remote agent: %+v, %v", reply, err)
	}
	out, err := c.Pull(ctx, ref(remote), Filter{Budget: InboxBudget, Process: &process})
	if err != nil || len(out.Msgs) != 1 || out.Msgs[0].From != Owner || out.Msgs[0].Body != "from the owner" {
		t.Fatalf("remote inbox: %+v, %v", out, err)
	}
}

func TestOwnerSlotRequiresAValidPrimaryTranscript(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	agent := hub.Agent{Kind: "claude", Conv: &hub.Conv{Key: "claude/old"}}
	for _, tc := range []struct {
		key, event string
		want       bool
	}{
		{"claude/" + id, "10:0", true},
		{"codex/" + id, "10:0", false},
		{"claude/" + id + "/a111111", "10:0", false},
		{"claude/" + id, "bad-position", false},
		{"claude/not-a-session", "10:0", false},
	} {
		if got := validOwnerSlot(agent, &agentwire.LastText{Key: tc.key, Event: tc.event}); got != tc.want {
			t.Errorf("slot %q %q accepted=%t, want %t", tc.key, tc.event, got, tc.want)
		}
	}
}

func TestExplicitOwnerSendSlot(t *testing.T) {
	c, now, _, agent, agents := fixture(t)
	ctx := t.Context()
	const key = "claude/00000000-0000-0000-0000-000000000000"
	agent.Conv = &hub.Conv{Key: "claude/10000000-0000-0000-0000-000000000000"}
	agent.Process = coordapi.AgentProcess{Boot: "boot", PID: 2, Start: 3}
	process := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(agent), process, strings.TrimPrefix(key, "claude/")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	s := NewService(c, func() []hub.Agent { return agents }, false)
	if err := s.SetChat(ctx, agent, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	req := Send{CID: hub.ID("", 16), To: Owner, Body: "fixture"}
	first := agentwire.LastText{Key: key, Event: "123:0"}
	sent, err := c.send(ctx, agent, agents, req, nil, &first, process)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := c.send(ctx, agent, agents, req, nil, &agentwire.LastText{Key: key, Event: "999:0"}, process)
	if err != nil || !duplicate.Dup || duplicate.Msg != sent.Msg {
		t.Fatalf("duplicate: %+v, %v", duplicate, err)
	}
	rows, _, _, err := c.WindowHistory(ctx, ref(agent), HistoryWindow{Conversation: key, Start: 100, End: 124}, "", 0, nil)
	if err != nil || len(rows) != 1 || rows[0].Slot == nil || *rows[0].Slot != first {
		t.Fatalf("slot window: %+v, %v", rows, err)
	}
	agent.Conv.Key = key
	legacy, err := c.send(ctx, agent, agents, Send{CID: hub.ID("", 16), To: Owner, Body: "legacy"}, nil, nil, process)
	if err != nil {
		t.Fatal(err)
	}
	since := now.UnixMilli()
	rows, _, _, err = c.WindowHistory(ctx, ref(agent), HistoryWindow{Conversation: key, Since: &since, Start: 124, End: 200}, "", 0, nil)
	if err != nil || len(rows) != 2 || rows[0].Msg != legacy.Msg || rows[0].Slot != nil {
		t.Fatalf("unplaced history: %+v, %v", rows, err)
	}
}

func TestOwnerRetentionAndRebinding(t *testing.T) {
	c, now, planner, builder, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, func() []hub.Agent { return agents }, false)
	p := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(builder), p, "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChat(ctx, builder, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	data := []byte("indefinite attachment")
	upload, err := c.BeginBlob(ctx, "dev_test", agentwire.BlobPut{Name: "data.log", Bytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	file, err := c.FinishBlob(ctx, upload, data)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := s.SendOwner(ctx, builder, "dev_test", Send{CID: hub.ID("", 16), Body: "indefinite message", Attachments: []string{file.Blob}})
	if err != nil {
		t.Fatal(err)
	}
	view, _, _, _, err := s.AgentChat(ctx, builder)
	if err != nil || view.Unread != 1 {
		t.Fatalf("unread before pull: %d, %v", view.Unread, err)
	}

	ordinary, err := c.Send(ctx, planner, agents, Send{CID: hub.ID("", 16), To: "builder", Body: "ephemeral message"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Pull(ctx, ref(builder), Filter{Budget: InboxBudget, Process: &p})
	if err != nil || len(out.Msgs) != 2 {
		t.Fatalf("pull: %d messages, %v", len(out.Msgs), err)
	}
	if n, err := c.Ack(ctx, builder, out.Claim); err != nil || n != 2 {
		t.Fatalf("ack: %d messages, %v", n, err)
	}
	view, _, _, _, err = s.AgentChat(ctx, builder)
	if err != nil || view.Unread != 0 {
		t.Fatalf("read message must leave the unread count: %d, %v", view.Unread, err)
	}

	var wiped bool
	if err := c.store.DB.QueryRowContext(ctx, `SELECT body IS NULL FROM messages WHERE id=?`, ordinary.Msg).Scan(&wiped); err != nil || !wiped {
		t.Fatalf("agent thread retention: wiped=%t, %v", wiped, err)
	}
	outbound, err := c.send(ctx, builder, agents, Send{CID: hub.ID("", 16), To: Owner, Body: "retained unread"}, nil, nil, p)
	if err != nil {
		t.Fatal(err)
	}

	*now = now.Add(100 * day)
	if err := c.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Retain(ctx); err != nil {
		t.Fatal(err)
	}
	owner, err := c.Message(ctx, sent.Msg)
	if err != nil || owner.Body == nil || *owner.Body != "indefinite message" || len(owner.Attachments) != 1 ||
		owner.Delivery.State != "read" {
		t.Fatalf("owner retention: %+v, %v", owner.Delivery, err)
	}
	unseen, err := c.Message(ctx, outbound.Msg)
	if err != nil || unseen.Delivery.State != "queued" {
		t.Fatalf("owner unread expired: %+v, %v", unseen.Delivery, err)
	}
	if file, err := c.OpenBlob(file.Blob); err != nil {
		t.Fatal(err)
	} else {
		file.Close()
	}
	queued, err := s.SendOwner(ctx, builder, "dev_test", Send{CID: hub.ID("", 16), Body: "old process"})
	if err != nil {
		t.Fatal(err)
	}
	replacement := ownerProcess{boot: p.boot, pid: p.pid, start: p.start + 1}
	if err := c.bind(ctx, ref(builder), replacement, "second"); err != nil {
		t.Fatal(err)
	}
	failed, err := c.Message(ctx, queued.Msg)
	if err != nil || failed.Delivery.State != "failed" || failed.Delivery.Reason != "agent_restarted" || failed.Body == nil {
		t.Fatalf("rebound process delivery: %+v, %v", failed.Delivery, err)
	}
	_, err = c.send(ctx, builder, agents, Send{CID: hub.ID("", 16), To: Owner, Thread: sent.Thread, Body: "old thread"}, nil, nil, replacement)
	checkCode(t, err, "chat_off")

	deleted, err := c.Delete(ctx, sent.Msg, "")
	if err != nil || len(deleted) != 1 {
		t.Fatalf("delete count: %d, %v", len(deleted), err)
	}
	tomb, err := c.Message(ctx, sent.Msg)
	if err != nil || !tomb.Deleted || tomb.Body != nil || len(tomb.Attachments) != 0 {
		t.Fatal("deleted message was not a tombstone")
	}
	blob, err := c.Blob(ctx, file.Blob)
	if err != nil || blob.State != "deleted" {
		t.Fatalf("blob deletion state: %s, %v", blob.State, err)
	}
}

func TestChatHistoryKeepsUnplacedMessages(t *testing.T) {
	for _, state := range []string{"expired", "read", "auto-reply"} {
		t.Run(state, func(t *testing.T) {
			c, now, _, a, agents := fixture(t)
			ctx := t.Context()
			p := ownerProcess{boot: "boot", pid: 2, start: 3}
			if err := c.bind(ctx, ref(a), p, "session"); err != nil {
				t.Fatal(err)
			}
			const device = "dev_test"
			if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
				VALUES(?,'Test',x'01',x'02',1,1)`, device); err != nil {
				t.Fatal(err)
			}
			s := NewService(c, func() []hub.Agent { return agents }, false)
			if err := s.SetChat(ctx, a, device, true); err != nil {
				t.Fatal(err)
			}
			sent, err := s.SendOwner(ctx, a, device, Send{CID: hub.ID("", 16), Body: "Owner message"})
			if err != nil {
				t.Fatal(err)
			}
			if state == "expired" {
				*now = now.Add(day + time.Second)
				if err := c.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				out, err := c.Pull(ctx, ref(a), Filter{Budget: InboxBudget})
				if err != nil || len(out.Msgs) != 1 {
					t.Fatalf("pull: %+v, %v", out, err)
				}
				if n, err := c.Ack(ctx, a, out.Claim); err != nil || n != 1 {
					t.Fatalf("ack: %d, %v", n, err)
				}
				if state == "auto-reply" {
					*now = now.Add(time.Millisecond)
					if saved, err := c.autoReplyOwner(ctx, a, p, Label(a), sent.CreatedAt, "Automatic reply", nil); err != nil || !saved {
						t.Fatalf("auto-reply saved=%t: %v", saved, err)
					}
				}
				*now = now.Add(11 * time.Minute)
			}
			rows, more, err := c.History(ctx, ref(a), "", "", 1)
			if err != nil || len(rows) != 1 || more != (state == "auto-reply") {
				t.Fatalf("history: %+v more=%t err=%v", rows, more, err)
			}
			if state == "auto-reply" {
				reply := rows[0]
				if reply.Dir != "in" || !reply.AutoReply || reply.ReplyTo != sent.Msg ||
					reply.Slot != nil || reply.Body == nil || *reply.Body != "Automatic reply" {
					t.Fatalf("auto-reply: %+v", reply)
				}
				rows, more, err = c.History(ctx, ref(a), "", reply.Msg, 1)
				if err != nil || more || len(rows) != 1 {
					t.Fatalf("older history: %+v more=%t err=%v", rows, more, err)
				}
			}
			want := "read"
			if state == "expired" {
				want = state
			}
			row := rows[0]
			if row.Msg != sent.Msg || row.Dir != "out" || row.Slot != nil || row.Body == nil ||
				*row.Body != "Owner message" || row.Delivery.State != want || row.Delivery.Cancellable {
				t.Fatalf("owner history: %+v", row)
			}
		})
	}
}

func TestOwnerMessageConversationUsesRecordedReadSlot(t *testing.T) {
	c, now, _, a, agents := fixture(t)
	ctx := t.Context()
	const old = "claude/00000000-0000-0000-0000-000000000001"
	const current = "claude/00000000-0000-0000-0000-000000000002"
	a.Conv = &hub.Conv{Key: old}
	process := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(a), process, strings.TrimPrefix(old, "claude/")); err != nil {
		t.Fatal(err)
	}
	const device = "dev_test"
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES(?,'Test',x'01',x'02',1,1)`, device); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO chat_observed_conversations VALUES(?,?,?,?,?)`,
		Principal(ref(a)), process.boot, process.pid, process.start, old); err != nil {
		t.Fatal(err)
	}
	s := NewService(c, func() []hub.Agent { return agents }, false)
	if err := s.SetChat(ctx, a, device, true); err != nil {
		t.Fatal(err)
	}
	send := func(body string) Message {
		t.Helper()
		row, err := s.SendOwner(ctx, a, device, Send{CID: hub.ID("", 16), Body: body})
		if err != nil || row.Conversation != old {
			t.Fatalf("stored conversation: %+v, %v", row, err)
		}
		return row
	}
	cancelled, read := send("Cancel this"), send("Read this later")
	if _, err := c.Cancel(ctx, cancelled.Msg); err != nil {
		t.Fatal(err)
	}
	pulled, err := c.Pull(ctx, ref(a), Filter{Budget: InboxBudget})
	if err != nil || len(pulled.Msgs) != 1 || pulled.Msgs[0].Msg != read.Msg {
		t.Fatalf("pull: %+v, %v", pulled, err)
	}
	slot := &agentwire.LastText{Key: current, Event: "42:0"}
	other := process
	other.start++
	if n, err := c.ack(ctx, a, other, pulled.Claim, slot); err != nil || n != 0 {
		t.Fatalf("read from the wrong process: %d, %v", n, err)
	}
	if n, err := c.ack(ctx, a, process, pulled.Claim, slot); err != nil || n != 1 {
		t.Fatalf("read: %d, %v", n, err)
	}
	rows, more, err := c.HistoryTail(ctx, ref(a), old, "", 0)
	if err != nil || more || len(rows) != 1 || rows[0].Msg != cancelled.Msg {
		t.Fatalf("old tail: %+v, more=%t, %v", rows, more, err)
	}
	rows, more, err = c.History(ctx, ref(a), current, "", 0)
	if err != nil || more || len(rows) != 1 || rows[0].Msg != read.Msg || rows[0].Conversation != current {
		t.Fatalf("new history: %+v, more=%t, %v", rows, more, err)
	}

	unslotted := send("Read without a slot")
	a.Conv = &hub.Conv{Key: current}
	a.Process = coordapi.AgentProcess{Boot: process.boot, PID: process.pid, Start: process.start}
	pulled, err = c.Pull(ctx, ref(a), Filter{Budget: InboxBudget})
	if err != nil || len(pulled.Msgs) != 1 || pulled.Msgs[0].Msg != unslotted.Msg {
		t.Fatalf("unslotted pull: %+v, %v", pulled, err)
	}
	if n, err := c.ack(ctx, a, process, pulled.Claim, nil); err != nil || n != 1 {
		t.Fatalf("unslotted read: %d, %v", n, err)
	}
	row, err := c.Message(ctx, unslotted.Msg)
	if err != nil || row.Slot != nil || row.ReadConv != current || row.Conversation != current {
		t.Fatalf("unslotted evidence: %+v, %v", row, err)
	}

	a.Conv = &hub.Conv{Key: old}
	*now = now.Add(time.Millisecond)
	replySlot := &agentwire.LastText{Key: current, Event: "43:0"}
	if saved, err := c.autoReplyOwner(ctx, a, process, Label(a), unslotted.CreatedAt, "Reply after clear", replySlot); err != nil || !saved {
		t.Fatalf("automatic reply saved=%t, %v", saved, err)
	}
	rows, more, err = c.History(ctx, ref(a), current, "", 0)
	if err != nil || more || len(rows) != 3 || !rows[0].AutoReply || rows[0].Slot == nil ||
		*rows[0].Slot != *replySlot || rows[0].ReplyTo != unslotted.Msg {
		t.Fatalf("automatic reply in new conversation: %+v, more=%t, %v", rows, more, err)
	}
}

func TestOwnerReplyWaitsForContinuedStopAndNewPromptClearsRead(t *testing.T) {
	c, now, _, a, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, func() []hub.Agent { return agents }, false)
	who := agentwire.Attribution{Term: a.Term, AgentPID: 5, AgentStart: 10}
	ctx = context.WithValue(ctx, routeKey{}, agentRoute{bootID: "boot", launcher: "noclip"})
	id := agentwire.Identity{Who: agentwire.Who{Kind: a.Kind, Label: Label(a)}}
	hook := func(event, text string, continued bool) hookReply {
		t.Helper()
		reply, err := s.hook(ctx, a, who, id, agentwire.Hook{
			Event: event, Input: agentwire.HookInput{SessionID: "session", LastAssistantMessage: text, StopHookActive: continued},
		})
		if err != nil {
			t.Fatal(err)
		}
		reply.finish(ctx, true)
		return reply
	}
	hook("SessionStart", "", false)
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChat(ctx, a, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	send := func(body string) Message {
		t.Helper()
		msg, err := s.SendOwner(ctx, a, "dev_test", Send{CID: hub.ID("", 16), Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	read := func() {
		t.Helper()
		out, err := c.Pull(ctx, ref(a), Filter{Budget: InboxBudget})
		if err != nil || len(out.Msgs) != 1 {
			t.Fatal("fixture read", err)
		}
		if _, err := c.Ack(ctx, a, out.Claim); err != nil {
			t.Fatal(err)
		}
	}
	auto := func() []Message {
		t.Helper()
		rows, err := c.list(ctx, " AND m.auto_reply=1 ORDER BY m.rowid")
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	send("First owner message")
	read()
	*now = now.Add(time.Millisecond)
	last := send("Owner message delivered by the first Stop")
	if got := hook("Stop", "The intermediate text", false); got.Stdout == "" {
		t.Fatal("first Stop did not ring the queued message")
	}
	if len(auto()) != 0 {
		t.Fatal("Stop that rings should leave the reply open")
	}
	read()
	if got := hook("Stop", "The continued final answer", true); got.Stdout != "" {
		t.Fatal("continued Stop rang an already read message")
	}
	replies := auto()
	if len(replies) != 1 || replies[0].ReplyTo != last.Msg || *replies[0].Body != "The continued final answer" {
		t.Fatal("continued Stop did not tag the newest read")
	}

	*now = now.Add(time.Millisecond)
	send("Owner message read in a turn without Stop")
	read()
	*now = now.Add(time.Millisecond)
	hook("UserPromptSubmit", "", false)
	hook("Stop", "Unrelated text from a different turn", false)
	if len(auto()) != 1 {
		t.Fatal("a new user prompt did not clear reads from the interrupted turn")
	}
}

func TestFinishBlobChecksAgentText(t *testing.T) {
	c, _, _, builder, _ := fixture(t)
	raw := []byte("supplied text with sk-" + strings.Repeat("a", 40))
	begin := func(name string, size int64, data []byte) uploads.Upload {
		// An agent may hold two pending uploads; a failed finish leaves its row behind.
		_, _ = c.store.DB.ExecContext(t.Context(), `DELETE FROM blobs WHERE state='pending'`)
		u, err := c.BeginBlob(t.Context(), Principal(ref(builder)), agentwire.BlobPut{
			Name: name, Bytes: size, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	_, err := c.FinishBlob(t.Context(), begin("fixture.log", int64(len(raw))+1, raw), raw)
	checkCode(t, err, "bad_attachment")
	_, err = c.FinishBlob(t.Context(), begin("fixture.log", int64(len(raw)), []byte("other")), raw)
	checkCode(t, err, "bad_attachment")
	binary := []byte("binary\x00data")
	_, err = c.FinishBlob(t.Context(), begin("fixture.bin", int64(len(binary)), binary), binary)
	checkCode(t, err, "bad_type")
	file, err := c.FinishBlob(t.Context(), begin("fixture.log", int64(len(raw)), raw), raw)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := c.OpenBlob(file.Blob)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	if got, _ := io.ReadAll(stored); !bytes.Equal(got, raw) {
		t.Fatalf("stored text changed: %q", got)
	}
}

func TestDeleteCancelsClaimBeforeDoorbell(t *testing.T) {
	c, now, _, builder, agents := fixture(t)
	ctx := t.Context()
	s := NewService(c, func() []hub.Agent { return agents }, false)
	process := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(builder), process, "session"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChat(ctx, builder, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	sent, err := s.SendOwner(ctx, builder, "dev_test", Send{CID: hub.ID("", 16), Body: "Remove during pull"})
	if err != nil {
		t.Fatal(err)
	}
	pull, err := c.Pull(ctx, ref(builder), Filter{Budget: InboxBudget, Process: &process})
	if err != nil || pull.Claim == "" || len(pull.Msgs) != 1 || pull.Msgs[0].Msg != sent.Msg {
		t.Fatalf("did not claim the message: %v", err)
	}
	if _, err := c.Delete(ctx, sent.Msg, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Ack(ctx, builder, pull.Claim); err != nil || n != 0 {
		t.Fatalf("deleted delivery acknowledged: %d, %v", n, err)
	}
	*now = now.Add(time.Minute)
	if err := c.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := c.Message(ctx, sent.Msg)
	if err != nil || !row.Deleted || row.Delivery.State != "cancelled" {
		t.Fatalf("deleted delivery after lease expiry: %v, %v", row.Delivery.State, err)
	}
	// A tombstone from an earlier build may already have been put back in the queue.
	for _, state := range []string{"cancelled", "queued"} {
		if _, err := c.store.DB.ExecContext(ctx, "UPDATE deliveries SET state=? WHERE msg=?", state, sent.Msg); err != nil {
			t.Fatal(err)
		}
		for _, queuedOnly := range []bool{false, true} {
			bell, ids, err := s.doorbell(ctx, builder, nil, queuedOnly)
			if err != nil || bell != "" || len(ids) != 0 {
				t.Fatalf("tombstone rang in %s: got %d IDs, %v", state, len(ids), err)
			}
		}
	}
}

func TestChatWireEscapesBodiesAndReceipts(t *testing.T) {
	body := "message\u202e"
	msg := Message{
		Body: &body,
		Question: &agentwire.ChatQuestion{
			Options: []agentwire.ChatOption{{Label: "choice\u2066"}},
			Answer: &agentwire.ChatAnswer{
				Labels: []string{"choice\u2066"},
				By:     agentwire.Answerer{Name: "phone\u200f"},
			},
		},
	}
	msg.escapeDisplay()
	if *msg.Body != `message\u202e` || msg.Question.Options[0].Label != `choice\u2066` ||
		msg.Question.Answer.Labels[0] != `choice\u2066` || msg.Question.Answer.By.Name != `phone\u200f` {
		t.Fatalf("unsafe chat display: %+v", msg.Question.Answer)
	}
}

func TestSocketUploadDoesNotWaitForServiceLock(t *testing.T) {
	c, _, _, builder, agents := fixture(t)
	ctx := context.WithValue(t.Context(), uploadsKey{}, make(map[string]*socketUpload))
	s := NewService(c, func() []hub.Agent { return agents }, false)
	process := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(builder), process, "session"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChat(ctx, builder, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	data := []byte("upload fixture")
	put, _ := json.Marshal(agentwire.BlobPut{Name: "fixture.log", Bytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))})
	start, err := s.socketBlob(ctx, builder, process, agentwire.Event{Op: "blob.put", Params: put})
	if err != nil {
		t.Fatal(err)
	}
	group := start.(agentwire.BlobReady)
	part, _ := json.Marshal(agentwire.BlobData{Blob: group.Blob, Data: data})
	s.mu.Lock()
	defer s.mu.Unlock()
	finished := make(chan error, 1)
	go func() {
		_, err := s.socketBlob(ctx, builder, process, agentwire.Event{Op: "blob.data", Params: part})
		finished <- err
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("upload completion waited for the service lock")
	}
}

// Text arrives in chunks and is stored as sent. Wrong offsets, sizes and
// digests fail, as does an attachment that is neither text nor a supported image.
func TestSocketUploadChecksChunkedText(t *testing.T) {
	c, _, _, builder, agents := fixture(t)
	ctx := context.WithValue(t.Context(), uploadsKey{}, make(map[string]*socketUpload))
	s := NewService(c, func() []hub.Agent { return agents }, false)
	process := ownerProcess{boot: "boot", pid: 2, start: 3}
	if err := c.bind(ctx, ref(builder), process, "session"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.DB.ExecContext(ctx, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('dev_test','Test',x'01',x'02',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChat(ctx, builder, "dev_test", true); err != nil {
		t.Fatal(err)
	}
	text := []byte(strings.Repeat("token sk-"+strings.Repeat("a", 40)+"\n", 2*agentwire.BlobChunk/50))
	put := func(name string, size int64, digest []byte) string {
		// An agent may hold two pending uploads; a refused chunk leaves its row behind.
		_, _ = c.store.DB.ExecContext(ctx, `DELETE FROM blobs WHERE state='pending'`)
		params, _ := json.Marshal(agentwire.BlobPut{Name: name, Bytes: size, SHA256: fmt.Sprintf("%x", sha256.Sum256(digest))})
		start, err := s.socketBlob(ctx, builder, process, agentwire.Event{Op: "blob.put", Params: params})
		if err != nil {
			t.Fatal(err)
		}
		return start.(agentwire.BlobReady).Blob
	}
	data := func(id string, off int64, chunk []byte) (any, error) {
		params, _ := json.Marshal(agentwire.BlobData{Blob: id, Off: off, Data: chunk})
		return s.socketBlob(ctx, builder, process, agentwire.Event{Op: "blob.data", Params: params})
	}
	send := func(id string, body []byte) (any, error) {
		var out any
		var err error
		for off := 0; off < len(body); off += agentwire.BlobChunk {
			out, err = data(id, int64(off), body[off:min(off+agentwire.BlobChunk, len(body))])
			if err != nil {
				return nil, err
			}
		}
		return out, nil
	}

	out, err := send(put("fixture.log", int64(len(text)), text), text)
	if err != nil {
		t.Fatal(err)
	}
	file := out.(agentwire.File)
	stored, err := c.OpenBlob(file.Blob)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	if got, _ := io.ReadAll(stored); !bytes.Equal(got, text) {
		t.Fatal("stored text differs from the upload")
	}

	id := put("fixture.log", int64(len(text)), text)
	if _, err := data(id, 1, text[:10]); err == nil {
		t.Fatal("chunk at the wrong offset was accepted")
	}
	_, err = send(put("fixture.log", int64(len(text)), []byte("other")), text)
	checkCode(t, err, "bad_attachment")
	_, err = send(put("fixture.log", int64(len(text))-1, text), text)
	checkCode(t, err, "bad_attachment")
	binary := []byte("binary\x00data")
	_, err = send(put("fixture.bin", int64(len(binary)), binary), binary)
	checkCode(t, err, "bad_attachment")
}

func TestAgyChatUnavailable(t *testing.T) {
	c, _, _, recipient, agents := fixture(t)
	recipient.Kind = "agy"
	agents[1] = recipient
	s := NewService(c, func() []hub.Agent { return agents }, false)
	ctx := t.Context()
	for _, mode := range []string{"plain", "sandbox"} {
		recipient.AgyMode = mode
		view, unread, question, _, err := s.AgentChat(ctx, recipient)
		if err != nil || view.State != "unavailable" || view.Reason != "agy_chat" || view.IdleWake || unread != 0 || question != nil {
			t.Fatal(view, unread, question, err)
		}
		var unavailable Unavailable
		if err := s.SetChat(ctx, recipient, "dev_test", true); !errors.As(err, &unavailable) || unavailable.Reason != "agy_chat" {
			t.Fatal(err)
		}
		_, err = s.SendOwner(ctx, recipient, "dev_test", Send{CID: hub.ID("", 16), Body: "owner message"})
		if !errors.As(err, &unavailable) || unavailable.Reason != "agy_chat" {
			t.Fatal(err)
		}
	}
}
