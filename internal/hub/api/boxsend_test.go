package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/coder/websocket"
)

func boxRID(n int) string { return fmt.Sprintf("b%064x", n) }

// answer sends one request and returns what answers it.
func answer(t *testing.T, c *websocket.Conn, q map[string]any) string {
	t.Helper()
	send(t, c, q)
	r := read(t, c)
	for get[string](r, "re") != q["id"] {
		r = read(t, c)
	}
	delete(r, "re")
	delete(r, "msg")
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func boxMessage(id string, n int, change map[string]any) map[string]any {
	q := map[string]any{"t": "box.send", "id": id, "rid": boxRID(n), "box": "b-1", "agent": "a-1", "kind": "text",
		"aim": map[string]any{"run": "j-1"}, "clientAt": 1, "heldMs": 7, "payload": map[string]any{"text": "hi"}}
	maps.Copy(q, change)
	return q
}

// box.send reaches the hub as it was posted, and a passing refusal says that the
// same message can be posted again.
func TestBoxSendAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var asked []boxes.Send
	var fails error
	f.s.Boxes = &Boxes{Send: func(_ context.Context, q boxes.Send, text, perAgent int) (boxes.SendState, error) {
		if text != 16<<10 || perAgent != 8 {
			t.Error("limits", text, perAgent)
		}
		asked = append(asked, q)
		return boxes.SendState{RID: q.RID, Kind: "text", Version: 3, At: 4, State: "queued", PromptUID: "u:0"}, fails
	}}
	c, _ := connectWelcome(t, f)
	n := 0
	fresh := func() { // the rate counts from here
		f.s.rateMu.Lock()
		defer f.s.rateMu.Unlock()
		clear(f.s.rates)
	}
	ask := func(change map[string]any) string {
		t.Helper()
		n++
		return answer(t, c, boxMessage(fmt.Sprint(n), 1, change))
	}
	if got := ask(nil); got != `{"at":4,"kind":"text","promptUid":"u:0","rid":"`+boxRID(1)+`","state":"queued","t":"box.send.state","version":3}` {
		t.Fatal(got)
	}
	want := boxes.Send{Device: f.device.ID, RID: boxRID(1), Box: "b-1", Agent: "a-1", Kind: "text", Run: "j-1", Text: "hi", HeldMS: 7}
	if raw(asked[0]) == nil || string(raw(asked[0])) != string(raw(want)) {
		t.Fatalf("asked %+v", asked[0])
	}
	// A terminal's address, whatever it names, comes before any lookup.
	for _, bad := range []map[string]any{{"m": "box:b-1"}, {"m": "local"}, {"m": nil}, {"term": "a-1"}, {"heldMs": "7"}, {"heldMs": 1.5}} {
		if got := ask(bad); got != `{"code":"bad_request","t":"err"}` || len(asked) != 1 {
			t.Fatal(bad, got, len(asked))
		}
	}
	fresh()
	for _, e := range []struct {
		err  error
		want string
	}{
		{errors.New("sql: database is locked"), `{"code":"internal","t":"err"}`},
		{boxes.ErrNotOpen, `{"code":"box_unavailable","retry":true,"t":"err"}`},
	} {
		fails = e.err
		if got := ask(nil); got != e.want {
			t.Fatal(e.err, got)
		}
	}
	if got := ask(map[string]any{"box": "b-9"}); got != `{"code":"not_found","t":"err"}` {
		t.Fatal("a box that isn't there:", got)
	}
	fails = nil
	fresh()
	for range 10 {
		ask(nil)
	}
	if got := ask(nil); got != `{"code":"rate_limited","retry":true,"t":"err"}` {
		t.Fatal("an eleventh within a second:", got)
	}
}

func TestBoxSendCancel(t *testing.T) {
	f := newAPI(t)
	var asked []string
	var fails error
	f.s.Boxes = &Boxes{Cancel: func(_ context.Context, device, rid string) (boxes.SendState, error) {
		asked = append(asked, device+" "+rid)
		return boxes.SendState{RID: rid, Kind: "text", Version: 3, At: 4, State: "done", Outcome: "cancelled", PromptUID: "u:0"}, fails
	}}
	c, _ := connectWelcome(t, f)
	for i, e := range []struct {
		err  error
		want string
	}{
		{nil, `{"at":4,"kind":"text","outcome":"cancelled","promptUid":"u:0","rid":"` + boxRID(1) + `","state":"done","t":"box.send.state","version":3}`},
		{boxes.ErrNoSend, `{"code":"not_found","t":"err"}`},
		{boxes.ErrTooLate, `{"code":"too_late","t":"err"}`},
		{errors.New("sql: database is locked"), `{"code":"internal","t":"err"}`},
	} {
		fails = e.err
		if got := answer(t, c, map[string]any{"t": "send.cancel", "id": fmt.Sprint(i), "rid": boxRID(1)}); got != e.want {
			t.Error(e.err, got)
		}
	}
	if want := f.device.ID + " " + boxRID(1); len(asked) != 4 || asked[0] != want {
		t.Errorf("%q, want %q", asked, want)
	}
	if got := answer(t, c, map[string]any{"t": "send.cancel", "id": "t", "rid": "r-000001"}); got != `{"code":"not_found","t":"err"}` || len(asked) != 4 {
		t.Error(got)
	}
}

// An Interrupt or an answer can wait for a moment. The connection goes on meanwhile.
func TestBoxSendAtOnce(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	asked, wait := make(chan boxes.Send, 1), make(chan bool)
	f.s.Boxes = &Boxes{Send: func(_ context.Context, q boxes.Send, _, _ int) (boxes.SendState, error) {
		if q.Kind != "text" {
			asked <- q
			<-wait
		}
		return boxes.SendState{RID: q.RID, Kind: q.Kind, Version: 1, At: 1, State: "sending"}, nil
	}}
	c, _ := connectWelcome(t, f)
	press := map[string]any{"kind": "interrupt", "aim": map[string]any{"run": "j-1", "turn": "t-1"}, "payload": map[string]any{"key": "Escape"}}
	for _, key := range []any{"ctrl+c", nil} {
		bad := maps.Clone(press)
		bad["payload"] = map[string]any{"key": key}
		if got := answer(t, c, boxMessage("1", 1, bad)); got != `{"code":"bad_request","t":"err"}` {
			t.Fatal(key, got)
		}
	}
	aim := map[string]any{"run": "j-1", "question": "q-1"}
	answers := []any{map[string]any{"q": 0, "picks": []int{1, 2}}, map[string]any{"q": 1, "picks": []int{}, "text": "own"}}
	for i, c2 := range []struct {
		send map[string]any
		want boxes.Send
	}{
		{press, boxes.Send{Kind: "interrupt", Turn: "t-1"}},
		{map[string]any{"kind": "ask", "aim": aim, "payload": map[string]any{"answers": answers}}, boxes.Send{Kind: "ask", Question: "q-1",
			Answers: []agentwire.Answer{{Q: 0, Picks: []int{1, 2}}, {Q: 1, Picks: []int{}, Text: "own"}}}},
		{map[string]any{"kind": "ask", "aim": aim, "payload": map[string]any{"text": "own"}}, boxes.Send{Kind: "ask", Question: "q-1", Text: "own"}},
		{map[string]any{"kind": "ask", "aim": aim, "payload": map[string]any{"approve": true}}, boxes.Send{Kind: "ask", Question: "q-1", Approve: true}},
	} {
		n, id := 2*i+2, fmt.Sprint(2*i+2)
		send(t, c, boxMessage(id, n, c2.send))
		c2.want.Device, c2.want.RID, c2.want.Box, c2.want.Agent, c2.want.Run, c2.want.HeldMS = f.device.ID, boxRID(n), "b-1", "a-1", "j-1", 7
		if got := <-asked; string(raw(got)) != string(raw(c2.want)) {
			t.Fatalf("asked %+v", got)
		}
		if got := answer(t, c, boxMessage(fmt.Sprint(n+1), n+1, nil)); !strings.Contains(got, boxRID(n+1)) {
			t.Fatal(got)
		}
		wait <- true
		if r := read(t, c); get[string](r, "re") != id || get[string](r, "state") != "sending" {
			t.Fatal(r)
		}
	}
	// What isn't an answer isn't one of nothing.
	if got := answer(t, c, boxMessage("10", 10, map[string]any{"kind": "ask", "aim": aim, "payload": map[string]any{"key": "Escape"}})); got != `{"code":"bad_request","t":"err"}` {
		t.Fatal(got)
	}
}

// Boxes that are turned off lose no message: the app keeps it and posts it
// again, under the same rid, once they are on.
func TestBoxSendWhileOff(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "stopped", Harnesses: []string{"claude"}})
	saved := map[string]bool{}
	on := &Boxes{Send: func(_ context.Context, q boxes.Send, _, _ int) (boxes.SendState, error) {
		saved[q.RID] = true
		return boxes.SendState{RID: q.RID, Kind: "text", Version: 1, At: 1, State: "queued"}, nil
	}}
	off := *on
	off.Off = "boxes can reach /usr/bin/true"
	f.s.Boxes = &off
	c, _ := connectWelcome(t, f)
	if got := answer(t, c, boxMessage("1", 1, nil)); got != `{"code":"box_unavailable","retry":true,"t":"err"}` || len(saved) != 0 {
		t.Fatal(got, saved)
	}
	if got := answer(t, c, map[string]any{"t": "send.query", "id": "2", "rids": []string{boxRID(1)}}); !strings.Contains(got, `"state":"none","t":"box.send.state","version":0`) {
		t.Fatal(got)
	}
	f = restarted(t, f)
	f.s.Boxes = on
	c, _ = connectWelcome(t, f)
	if got := answer(t, c, boxMessage("1", 1, nil)); !strings.Contains(got, `"state":"queued"`) || !saved[boxRID(1)] {
		t.Fatal(got, saved)
	}
}

// boxMessages writes the records of messages to one agent, as the hub would.
type boxMessages struct {
	t *testing.T
	f *apiFixture
}

func newBoxMessages(t *testing.T, f *apiFixture) boxMessages {
	t.Helper()
	if err := f.s.Store.InstallBoxes(); err != nil {
		t.Fatal(err)
	}
	m := boxMessages{t, f}
	m.exec("PRAGMA foreign_keys=OFF; PRAGMA ignore_check_constraints=ON")
	m.exec("INSERT INTO box_drivers(box,agent,job,harness,name,disposition) VALUES('b-1','a-1','j-1','claude','','live')")
	return m
}

func (m boxMessages) exec(query string, args ...any) {
	m.t.Helper()
	if _, err := m.f.s.Store.DB.Exec(query, args...); err != nil {
		m.t.Fatal(err)
	}
}

// written is message n, taken by the agent's process.
func (m boxMessages) written(n int, version int64, at time.Time) {
	m.t.Helper()
	m.exec(`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha,line_id,line_version,line_bytes)
		VALUES('b-1',?,?,'send/'||?,'j-1','message','dispatched',zeroblob(32),'line-'||?,'v',1)`, n, m.f.device.ID, boxRID(n), n)
	m.exec("INSERT INTO box_inputs VALUES('b-1','i',1,?,?,'send/'||?,'written')", n, m.f.device.ID, boxRID(n))
	m.exec(`INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,accepted_at,at,version)
		VALUES(?,?,zeroblob(32),'b-1','a-1','message',?,1,?,?)`, m.f.device.ID, boxRID(n), n, at.UnixMilli(), version)
}

// says is what the agent said of message n, and its new version.
func (m boxMessages) says(n int, state string, version int64, at time.Time) {
	m.t.Helper()
	m.exec(`INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,version,payload,decision,matched_hub_id)
		VALUES('b-1','i',1,'stdout',?,0,'receipt',1,?,'applied',?)`, version, []byte(`{"state":"`+state+`"}`), n)
	m.exec("UPDATE box_sends SET version=?,at=? WHERE hub_id=?", version, at.UnixMilli(), n)
}

type pushed struct {
	RID, State, Outcome, Re string
	Version                 int64
	Receipt                 []string
}

func nextState(t *testing.T, c *websocket.Conn) pushed {
	t.Helper()
	var p pushed
	if err := json.Unmarshal(raw(until(t, c, "box.send.state")), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// A message that was delivered can still fail. The app is told of each change,
// under a higher version, though the first one was already the end.
func TestBoxSendPushes(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	m := newBoxMessages(t, f)
	long := time.Now().Add(-time.Hour)
	m.written(1, 1, long)
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "resume", "id": "r", "boxSends": map[string]any{"since": 0}})
	expect := func(want string) {
		t.Helper()
		p := nextState(t, c)
		if got := strings.TrimSpace(fmt.Sprint(p.RID[64:], " ", p.Version, " ", p.State, " ", p.Outcome)); got != want || p.Re != "" {
			t.Fatalf("pushed %q, want %q", got, want)
		}
	}
	expect("1 1 sending")
	m.says(1, "queued", 2, time.Now())
	expect("1 2 done delivered")
	m.says(1, "refused", 3, time.Now())
	expect("1 3 done failed")

	// A later resume doesn't send them again. A new connection gets what it asks
	// for, and nothing if it doesn't ask.
	send(t, c, map[string]any{"t": "resume", "id": "r2", "boxSends": map[string]any{"since": 0}})
	m.written(2, 4, long)
	expect("2 4 sending")
	quiet, _ := connectWelcome(t, f)
	send(t, quiet, map[string]any{"t": "resume", "id": "r"})
	c, _ = connectWelcome(t, f)
	send(t, c, map[string]any{"t": "resume", "id": "r", "boxSends": map[string]any{"since": 3}})
	expect("2 4 sending")
	send(t, quiet, map[string]any{"t": "ping"})
	for {
		r := read(t, quiet)
		if get[string](r, "t") == "box.send.state" {
			t.Fatal("told without having asked:", r)
		}
		if get[string](r, "t") == "pong" {
			break
		}
	}
	for i, since := range []any{-1, 1.5, float64(1 << 53), "3", nil} {
		id := fmt.Sprint("bad", i)
		if got := answer(t, c, map[string]any{"t": "resume", "id": id, "boxSends": map[string]any{"since": since}}); got != `{"code":"bad_request","t":"err"}` {
			t.Fatal(since, got)
		}
	}
}

// That an agent began to work on a message comes a little later than the event
// that shows it, and nothing overtakes it.
func TestBoxSendStartedWaits(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	m := newBoxMessages(t, f)
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "resume", "id": "r", "boxSends": map[string]any{"since": 0}})
	begun := time.Now()
	m.written(1, 1, begun)
	m.says(1, "started", 2, begun)
	m.written(2, 3, begun)
	for i, want := range []int64{2, 3} {
		if p := nextState(t, c); p.Version != want {
			t.Fatalf("push %d is %+v", i, p)
		}
	}
	if took := time.Since(begun); took < startedAfter {
		t.Fatal("told after", took)
	}
	// The hub's clock was set back since.
	m.says(1, "refused", 4, begun.Add(time.Hour))
	if p := nextState(t, c); p.Version != 4 || len(p.Receipt) != 2 {
		t.Fatalf("after the clock was set back: %+v", p)
	}
}

// send.query returns a state for every requested message.
func TestBoxSendQuery(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	newBoxMessages(t, f).written(1, 5, time.UnixMilli(9))
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "send.query", "id": "q", "rids": []string{boxRID(1), boxRID(2)}})
	var got []string
	for len(got) < 2 {
		if r := read(t, c); get[string](r, "re") == "q" {
			got = append(got, fmt.Sprint(get[string](r, "t"), " ", get[string](r, "state"), " ", get[int](r, "version")))
		}
	}
	if want := []string{"box.send.state sending 5", "box.send.state none 0"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := answer(t, c, map[string]any{"t": "send.cancel", "id": "c", "rid": boxRID(1)}); got != `{"code":"not_found","t":"err"}` {
		t.Fatal(got)
	}
}

// The longest state there is fits the budget (api.md §2.9).
func TestBoxSendStateSize(t *testing.T) {
	uid := "0123456789abcdef:0"
	for _, s := range []boxes.SendState{
		{Kind: "interrupt", Outcome: "unconfirmed", Reason: "agent_suspended", PromptUID: uid,
			Receipt: []string{"acknowledged", "started", "refused", "cancelled", "discarded"}},
		{Kind: "interrupt", Outcome: "failed", Reason: "turn_changed", Receipt: []string{"acknowledged"}, Hit: slices.Repeat([]string{uid}, boxes.MaxHit)},
		{Kind: "ask", Outcome: "refused", Reason: "question_answered", By: strings.Repeat(`"`, boxes.MaxBy/2-1)},
	} {
		s.RID, s.Version, s.At, s.State = boxRID(1), maxVersion, 9999999999999, "done"
		b, err := json.Marshal(struct {
			boxSendState
			Re string `json:"re"`
		}{sendState(s), strings.Repeat("9", 16)})
		if err != nil || len(b) > 400 {
			t.Fatal(len(b), err)
		}
		t.Log(len(b), "bytes")
	}
}

// ask.fetch with a box has the whole of an agent's question, made safe to show and
// cut to fit a frame.
func TestBoxQuestion(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	m := newBoxMessages(t, f)
	m.exec("UPDATE box_drivers SET turn='t'")
	m.exec(`INSERT INTO box_starts(box,job,agent,instance,process,start_id,kind,source,request_key,harness,revision,outcome)
		VALUES('b-1','j-1','a-1','i',1,1,'agent','','','claude',1,'started')`)
	ask := func(end int, tool, input string) {
		m.exec(`INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,question,version,payload,decision)
			VALUES('b-1','i',1,'stdout',?,0,'question','t','q'||?,1,?,'applied')`, end, end, []byte(`{"tool_name":"`+tool+`","input":`+input+`}`))
	}
	ask(5, "AskUserQuestion", `{"questions":[{"question":"Which\u0007?","options":[{"label":"One","description":"1","preview":"a\u202eb"}]}]}`)
	ask(6, "ExitPlanMode", `{"plan":"`+strings.Repeat("do it \\n", 20000)+`"}`)
	c, _ := connectWelcome(t, f)
	c.SetReadLimit(1 << 20)
	fetch := func(id string, change map[string]any) string {
		t.Helper()
		q := map[string]any{"t": "ask.fetch", "id": id, "box": "b-1", "agent": "a-1", "dialog": "q-j-1-5"}
		maps.Copy(q, change)
		return answer(t, c, q)
	}
	want := `{"dialog":"q-j-1-5","input":{},"inputSha":"","questions":[{"multiSelect":false,` +
		`"options":[{"description":"1","label":"One","preview":"a\\u202eb"}],"question":"Which␇?"}],"t":"ask.detail"}`
	if got := fetch("1", nil); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	got := fetch("2", map[string]any{"dialog": "q-j-1-6"})
	if len(got) > 64<<10 || !strings.Contains(got, `"question":"do it \ndo it`) || !strings.Contains(got, `"truncated":{"bytes":`) {
		t.Fatalf("%d bytes: %.300s", len(got), got)
	}
	for i, bad := range []map[string]any{{"dialog": "q-j-1-7"}, {"dialog": nil}, {"agent": "a-2"}, {"box": "b-2"}, {"box": nil}, {"box": 1}, {"box": "b-1", "m": "local"}} {
		if got := fetch(fmt.Sprint(i+3), bad); got != `{"code":"not_found","t":"err"}` {
			t.Fatal(bad, got)
		}
	}
}

// Block the copy, not the WebSocket. The stand-in checks the deadline it
// received and counts saves independently of which connection posted the RID.
func TestBoxSendCopy(t *testing.T) {
	for _, how := range []string{"interrupt", "ping", "reconnect", "shutdown"} {
		t.Run(how, func(t *testing.T) {
			f := newAPI(t)
			f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
			started := make(chan context.Context, 2)
			finish := make(chan struct{})
			release := sync.OnceFunc(func() { close(finish) })
			defer release()
			var copies, saved atomic.Int32
			f.s.Boxes = &Boxes{Send: func(ctx context.Context, q boxes.Send, _, _ int) (boxes.SendState, error) {
				if q.Kind == "text" {
					copies.Add(1)
					started <- ctx
					select {
					case <-ctx.Done():
						return boxes.SendState{}, ctx.Err()
					case <-finish:
					}
					saved.Add(1)
				}
				return boxes.SendState{RID: q.RID, Kind: q.Kind, State: "queued", Version: 1, At: 1}, nil
			}}
			c, _ := connectWelcome(t, f)
			file := map[string]any{"payload": map[string]any{"blocks": []any{map[string]any{"blob": "blb_zzzzzzzzzzzzzzzz"}}}}
			send(t, c, boxMessage("copy", 1, file))
			var ctx context.Context
			select {
			case ctx = <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("copy never began")
			}
			switch how {
			case "interrupt":
				send(t, c, boxMessage("stop", 2, map[string]any{"box": "b-2", "kind": "interrupt", "aim": map[string]any{"run": "j-2", "turn": "t-2"}, "payload": map[string]any{"key": "Escape"}}))
				if r := readWithin(t, c, time.Second); get[string](r, "re") != "stop" {
					t.Fatal("interrupt waited", r)
				}
			case "ping":
				f.s.connMu.Lock()
				var server *websocket.Conn
				for conn := range f.s.conns {
					server = conn
				}
				f.s.connMu.Unlock()
				if server == nil {
					t.Fatal("missing server socket")
				}
				pong := make(chan error, 1)
				go func() {
					deadline, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
					defer cancel()
					pong <- server.Ping(deadline)
				}()
				// Reading handles control frames. The copy outlasts the ping window.
				timer := time.AfterFunc(750*time.Millisecond, release)
				defer timer.Stop()
				if got := read(t, c); get[string](got, "re") != "copy" {
					t.Fatal(got)
				}
				if err := <-pong; err != nil {
					t.Fatal("pong didn't reach the hub during the copy", err)
				}
			case "shutdown":
				c.CloseNow()
				f.s.Close()
				if ctx.Err() == nil || saved.Load() != 0 {
					t.Fatal("copy survived shutdown")
				}
				return
			case "reconnect":
				c.CloseNow()
				c, _ = connectWelcome(t, f)
				if got := answer(t, c, boxMessage("again", 1, file)); got != `{"code":"outcome_unknown","retry":true,"t":"err"}` {
					t.Fatal(got)
				}
				if ctx.Err() != nil {
					t.Fatal("disconnect cancelled the copy")
				}
			}
			release()
			if how == "interrupt" {
				if r := read(t, c); get[string](r, "re") != "copy" {
					t.Fatal(r)
				}
			}
			if end, ok := ctx.Deadline(); !ok || time.Until(end) >= 35*time.Second {
				t.Fatal("unbounded copy")
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("copy not retired")
			}
			if copies.Load() != 1 || saved.Load() != 1 {
				t.Fatal(copies.Load(), saved.Load())
			}
		})
	}
}

// A box.send that asks for a resume hands the hub agent.resume, and its refusal
// is answered as agent.resume answers, to be posted again only where that helps.
func TestBoxSendResumes(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var fails error
	var accepted bool
	f.s.Boxes = &Boxes{
		Resume: func(context.Context, boxes.AgentResume) (string, error) { return "", nil },
		Send: func(_ context.Context, q boxes.Send, _, _ int) (boxes.SendState, error) {
			accepted = q.Resume != nil && q.AcceptIncompleteScan
			return boxes.SendState{RID: q.RID, Run: "j-2", Kind: "text", State: "queued"}, fails
		},
	}
	c, welcome := connectWelcome(t, f)
	if !strings.Contains(string(welcome["boxes"]), `"sendResumes":true`) {
		t.Fatal(string(welcome["boxes"]))
	}
	n := 0
	ask := func(change map[string]any) string {
		t.Helper()
		n++
		q := boxMessage(fmt.Sprint(n), n, change)
		q["resume"], q["acceptIncompleteScan"] = true, true
		return answer(t, c, q)
	}
	if got := ask(nil); !accepted || !strings.Contains(got, `"run":"j-2"`) {
		t.Fatal(got, accepted)
	}
	for _, e := range []struct {
		err  error
		want string
	}{
		{boxes.Refusal("session_held"), `{"code":"session_held","t":"err"}`},
		{boxes.AgentState("run_changed"), `{"code":"agent_state","detail":{"reason":"run_changed"},"t":"err"}`},
		{boxes.ErrUnknown, `{"code":"outcome_unknown","retry":true,"t":"err"}`},
		// The box is running and takes no work: it's recovering.
		{boxes.ErrNotOpen, `{"code":"box_unavailable","detail":{"reason":"recovering"},"retry":true,"t":"err"}`},
		{boxes.LoggedOut{Box: "work", Harness: "codex"}, `{"code":"box_unavailable","detail":{"reason":"recovering"},"t":"err"}`},
		{boxes.NeedsRestart{Box: "work", Harness: "codex"}, `{"code":"box_unavailable","detail":{"reason":"recovering"},"t":"err"}`},
	} {
		fails = boxes.ResumeRefused{Err: e.err}
		if got := ask(nil); got != e.want {
			t.Error(got, "not", e.want)
		}
	}
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "stopped", Harnesses: []string{"claude"}})
	fails = boxes.ResumeRefused{Err: boxes.ErrNotOpen}
	if got := ask(nil); got != `{"code":"box_unavailable","detail":{"reason":"stopped"},"t":"err"}` {
		t.Error("a stopped box:", got)
	}
}

// What only the user can change about a box is said in the hub's words.
func TestHostSays(t *testing.T) {
	for want, err := range map[string]error{
		"Restart box work to use Codex.":                       boxes.NeedsRestart{Box: "work", Harness: "codex"},
		"box work has no Codex login. Copy it in the box's ⋯.": boxes.LoggedOut{Box: "work", Harness: "codex"},
		"other words": boxes.ErrNotOpen,
	} {
		if got := hostSays(fmt.Errorf("start: %w", err), "other words"); got != want {
			t.Errorf("%v: %q", err, got)
		}
	}
}

// A resume pushes just the latest hundred. The app asks for the outstanding
// messages before that window by their original request IDs.
func TestBoxSendQueryBeforeResumeWindow(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	m := newBoxMessages(t, f)
	for i := 1; i <= 102; i++ {
		m.written(i, int64(i), time.UnixMilli(1))
	}
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "resume", "id": "resume", "boxSends": map[string]any{"since": 0}})
	for i := 3; i <= 102; i++ {
		if got := nextState(t, c); got.RID != boxRID(i) || got.Version != int64(i) || got.Re != "" {
			t.Fatalf("push %d: %+v", i, got)
		}
	}
	send(t, c, map[string]any{"t": "send.query", "id": "query", "rids": []string{boxRID(1), boxRID(2)}})
	for i := 1; i <= 2; i++ {
		if got := nextState(t, c); got.RID != boxRID(i) || got.Version != int64(i) || got.Re != "query" || got.State != "sending" {
			t.Fatalf("reply %d: %+v", i, got)
		}
	}
}
