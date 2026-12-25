package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/coder/websocket"
)

const owedDeltas, owedRows = 200, 600

// owe leaves an app at v with deltas, chat messages and sends to catch up on.
func owe(t *testing.T, f *apiFixture) (v int) {
	t.Helper()
	c, err := channel.New(t.Context(), f.s.Store, channel.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Chat = channel.NewService(c, f.s.State.All, false)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const rows = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) `
	exec(`INSERT INTO threads(id,created_by,created_at,owner_of,owner_boot,owner_pid,owner_start)
		VALUES('chat','agent:local/t1',1,'agent:local/t1','boot',30,40)`)
	exec(rows+`INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,version)
		SELECT printf('msg_%016d',i),'chat',i,'agent:local/t1','Builder',x'','said',x'',4,i,9999999999999,i FROM n`, owedRows)
	exec(`INSERT INTO deliveries(msg,recipient,state,read_at) SELECT id,'owner','read',1 FROM messages`)
	exec(`UPDATE meta SET v=? WHERE k='chat_version'`, owedRows)
	exec(rows+`INSERT INTO sends(device_id,rid,req_sha,machine,terminal,kind,aim,state,outcome,client_at,accepted_at,version)
		SELECT ?,printf('send-%08d',i),x'','local','t1','text','{}','done','delivered',1,1,i FROM n`, owedRows, f.device.ID)
	exec(`UPDATE meta SET v=? WHERE k='send_version'`, owedRows)

	// A list bigger than the deltas that will be owed, or the hub sends it again instead.
	f.s.State.Box(hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "running"})
	for n := range 10 { // each delta within what one carries
		agents := []hub.Agent{}
		for i := range 30 * (n + 1) {
			agents = append(agents, boxAgent("b-1", i, true))
		}
		f.s.State.BoxAgents("b-1", agents)
	}
	v = int(f.s.State.Catchup("", 0)[0].(state.Snapshot).V)
	for i := range owedDeltas {
		change(t, f, []string{"working", "idle"}[i%2])
	}
	return v
}

func change(t *testing.T, f *apiFixture, status string) {
	t.Helper()
	if err := f.s.State.Observe(context.Background(), hub.Agent{M: "local", Term: "t1", Kind: "claude", Status: status,
		Conv: &hub.Conv{Key: "claude/session"}, Process: coordapi.AgentProcess{Boot: "boot", PID: 30, Start: 40}}); err != nil {
		t.Fatal(err)
	}
}

// catchingUp is what the web app holds as it catches up: its three cursors.
type catchingUp struct {
	v, sends, chat int
	messages, rows map[string]int // how often each arrived
	resynced       bool           // the user asked for the list and the sends afresh
}

func (a *catchingUp) resume(t *testing.T, f *apiFixture, c *websocket.Conn, id int) {
	t.Helper()
	send(t, c, map[string]any{"t": "resume", "id": fmt.Sprint("r", id), "agents": map[string]any{"epoch": f.s.State.Epoch, "v": a.v},
		"sends": map[string]any{"since": a.sends}, "chat": map[string]any{"since": a.chat}})
}

// read takes one message. It asks for more as the app does, with the last
// cursor it was given (web/client/session.ts, web/lit/chat-model.ts), and fails
// on a delta that isn't the next one.
func (a *catchingUp) read(t *testing.T, f *apiFixture, c *websocket.Conn, id *int) string {
	t.Helper()
	m := read(t, c)
	typ := get[string](m, "t")
	switch typ {
	case "agents.delta":
		if got := get[int](m, "v"); got != a.v+1 {
			t.Fatalf("delta v went from %d to %d", a.v, got)
		}
		a.v++
	case "agents.snapshot":
		if !a.resynced || get[int](m, "v") < a.v {
			t.Fatal("a snapshot nobody asked for, or an old one", a.v, get[int](m, "v"))
		}
		a.v = get[int](m, "v")
	case "send.state":
		a.rows[get[string](m, "rid")]++
		a.sends = max(a.sends, get[int](m, "version"))
	case "chat.msg":
		a.chat = max(a.chat, get[int](m, "version"))
		a.messages[get[struct{ Msg string }](m, "msg").Msg]++
	case "chat.ready":
		a.chat = get[int](m, "since")
	case "chat.more", "sends.more":
		if typ == "chat.more" {
			a.chat = get[int](m, "since")
		} else {
			a.sends = get[int](m, "since")
		}
		*id++
		a.resume(t, f, c, *id)
	}
	return typ
}

// A later resume overtakes what is already queued, with cursors from before it.
// The hub must not send any of it again or skip any of it, and a connection that
// drops part way gets the rest.
func TestCatchUpSendsEachOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		when func(typ string, got *catchingUp, from int) bool
		do   string
	}{
		{name: "one connection"},
		{"dropped at chat.more", func(typ string, _ *catchingUp, _ int) bool { return typ == "chat.more" }, "drop"},
		{"dropped at sends.more", func(typ string, _ *catchingUp, _ int) bool { return typ == "sends.more" }, "drop"},
		{"dropped among the deltas", func(_ string, got *catchingUp, from int) bool { return got.v == from+owedDeltas/2 }, "drop"},
		// Resync is a resume that names nothing. The app's next one names where it
		// had got to, which the hub is past.
		{"Resync while it arrives", func(typ string, _ *catchingUp, _ int) bool { return typ == "chat.ready" }, "resync"},
		// The reply to a new message has a higher version than the sends still to
		// come, and the app's cursor takes it.
		{"a newer send in hand", func(typ string, _ *catchingUp, _ int) bool { return typ == "chat.ready" }, "newer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPI(t)
			from, id, done := owe(t, f), 0, false
			got := &catchingUp{v: from, messages: map[string]int{}, rows: map[string]int{}}
			dial := func() *websocket.Conn {
				c := connect(t, f, websocket.CompressionDisabled)
				c.SetReadLimit(128 << 10) // a page of the list
				got.resume(t, f, c, id)
				return c
			}
			c := dial()
			for got.v < from+owedDeltas || len(got.messages) < owedRows || len(got.rows) < owedRows {
				typ := got.read(t, f, c, &id)
				if done || tc.when == nil || !tc.when(typ, got, from) {
					continue
				}
				done = true
				switch tc.do {
				case "drop":
					c.CloseNow()
					id++
					c = dial()
				case "resync":
					got.resynced = true
					send(t, c, map[string]any{"t": "resume", "id": "resync"})
				case "newer":
					got.sends = owedRows
				}
			}
			// Nothing is left but what happens next.
			change(t, f, "working")
			for got.v < from+owedDeltas+1 {
				got.read(t, f, c, &id)
			}
			var messages, rows int
			for _, n := range got.messages {
				messages += n
			}
			for _, n := range got.rows {
				rows += n
			}
			// Resync asks for the sends again, so some come twice.
			if messages != owedRows || rows != owedRows && !got.resynced {
				t.Fatalf("%d chat messages arrived %d times, %d sends %d times", len(got.messages), messages, len(got.rows), rows)
			}
		})
	}
}

// Only an older cursor is ignored. An app that wants it all again leaves the
// cursor out, as Resync does, and another epoch is another sequence.
func TestLaterResumeStillAnswers(t *testing.T) {
	f := newAPI(t)
	if _, err := f.s.Store.DB.Exec(`INSERT INTO sends(device_id,rid,req_sha,machine,terminal,kind,aim,state,outcome,client_at,accepted_at,version)
		VALUES(?,'send-00000001',x'','local','t1','text','{}','done','delivered',1,1,1)`, f.device.ID); err != nil {
		t.Fatal(err)
	}
	// The send's state may arrive before, between or after the agent messages.
	answered := func(c *websocket.Conn, n int) (agents []map[string]json.RawMessage) {
		t.Helper()
		sent := 0
		for range n + 1 {
			if m := read(t, c); get[string](m, "rid") == "send-00000001" {
				sent++
			} else {
				agents = append(agents, m)
			}
		}
		if sent != 1 || len(agents) != n {
			t.Fatal(sent, agents)
		}
		return agents
	}
	c := connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "resume", "id": "1"})
	first := get[int](answered(c, 1)[0], "v")
	change(t, f, "working")
	if got := get[int](read(t, c), "v"); got != first+1 {
		t.Fatal(got)
	}
	for id, agents := range map[string]any{
		"2": nil, // the app lost its cache, or wants the list afresh
		"3": map[string]any{"epoch": "e_before_a_restart", "v": 1},
	} {
		send(t, c, map[string]any{"t": "resume", "id": id, "agents": agents})
		if m := answered(c, 1)[0]; get[string](m, "t") != "agents.snapshot" || get[int](m, "v") != first+1 {
			t.Fatal(id, m)
		}
	}
	for i, v := range []int{first, 0, first + 1} {
		send(t, c, map[string]any{"t": "resume", "id": fmt.Sprint("back", i), "agents": map[string]any{"epoch": f.s.State.Epoch, "v": v},
			"sends": map[string]any{"since": i % 2}})
	}
	send(t, c, map[string]any{"t": "ping", "id": "ping"})
	if m := read(t, c); get[string](m, "t") != "pong" {
		t.Fatal(m)
	}
	change(t, f, "idle")
	if m := read(t, c); get[string](m, "t") != "agents.delta" || get[int](m, "v") != first+2 {
		t.Fatal(m)
	}
	// A new connection is sent everything after the cursor it names.
	c = connect(t, f, websocket.CompressionDisabled)
	send(t, c, map[string]any{"t": "resume", "id": "1", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": first}})
	for i, m := range answered(c, 2) {
		if get[string](m, "t") != "agents.delta" || get[int](m, "v") != first+1+i {
			t.Fatal(first+1+i, m)
		}
	}
}
