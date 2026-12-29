package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/coder/websocket"
)

func TestNewBoxHarnesses(t *testing.T) {
	known := []boxes.Harness{
		{Kind: "both", Places: []string{"host", "box"}},
		{Kind: "codex", Name: "Codex", Places: []string{"host"}},
		{Kind: "off", Name: "Off"},
	}
	if err := checkNewBoxHarnesses(known, []string{"both"}); err != nil {
		t.Fatal(err)
	}
	for _, h := range known[1:] {
		err := checkNewBoxHarnesses(known, []string{"both", h.Kind})
		if err == nil || !strings.Contains(err.Error(), h.Name) {
			t.Errorf("want refusal naming %s, got %v", h.Name, err)
		}
	}
}

func TestBoxChangesReachTheApp(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	f.s.State.Box(hub.Box{Box: "b-2", Label: "two", Harnesses: []string{}, Phase: "stopped"})
	c, welcome := connectWelcome(t, f)
	if got := get[map[string]json.RawMessage](welcome, "boxes"); string(got["sendVersion"]) != "0" || got["off"] != nil {
		t.Fatalf("welcome.boxes: %s", welcome["boxes"])
	}
	send(t, c, map[string]any{"t": "resume", "id": "r"})
	first := get[int](read(t, c), "v")
	box := hub.Box{Box: "b-1", Label: "one", Harnesses: []string{"claude"}, Phase: "creating"}
	change := func(b hub.Box) {
		t.Helper()
		f.s.State.Box(b)
		d := read(t, c)
		want, _ := json.Marshal([]hub.Box{b})
		first++
		if get[string](d, "t") != "agents.delta" || get[int](d, "v") != first || string(d["boxUpsert"]) != string(want) ||
			string(d["upsert"]) != "[]" || string(d["remove"]) != "[]" {
			t.Fatalf("delta: %s", d)
		}
	}
	change(box)
	f.s.State.Box(box) // unchanged: no delta, and v doesn't move
	box.Phase = "stopped"
	change(box)
	// A new connection gets both, in ID order.
	c, _ = connectWelcome(t, f)
	send(t, c, map[string]any{"t": "resume", "id": "r"})
	if got := get[[]hub.Box](read(t, c), "boxes"); len(got) != 2 || got[0].Box != "b-1" || got[1].Box != "b-2" {
		t.Fatal(got)
	}
}

func TestBoxRequestsAreNotServedYet(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	c, _ := connectWelcome(t, f)
	for i, q := range []string{"box.delete", "agent.discard"} {
		id := fmt.Sprint(i)
		send(t, c, map[string]any{"t": q, "id": id})
		if r := read(t, c); get[string](r, "re") != id || get[string](r, "code") != "not_supported" {
			t.Fatal(q, r)
		}
	}
}

// agent.start gets the app's choices to the manager, and says what came of it.
func TestAgentStart(t *testing.T) {
	f := newAPI(t)
	var asked []boxes.AgentStart
	var answer error
	f.s.Boxes = &Boxes{Start: func(_ context.Context, q boxes.AgentStart) (boxes.StartedAgent, error) {
		asked = append(asked, q)
		return boxes.StartedAgent{Agent: "a-1", Run: "j-1"}, answer
	}}
	f.s.State.Box(hub.Box{Box: "b-1", Harnesses: []string{"claude"}, Phase: "running"})
	c, _ := connectWelcome(t, f)
	n, said := 0, ""
	ask := func(change map[string]any) string {
		t.Helper()
		n++
		q := map[string]any{"t": "agent.start", "id": fmt.Sprint(n), "key": "k", "box": "b-1", "harness": "claude"}
		maps.Copy(q, change)
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		if said = get[string](r, "msg"); said != "" {
			delete(r, "msg")
		}
		return string(raw(r))
	}
	if got := ask(map[string]any{"folder": "/", "mode": "bypassPermissions", "model": "big", "effort": "high", "name": "Fix the build"}); got != `{"agent":"a-1","box":"b-1","run":"j-1","t":"ok"}` {
		t.Fatal(got)
	}
	if q := asked[0]; q.Key != "k" || q.Box != "b-1" || q.Harness != "claude" || q.Folder != "/" || q.Mode != "bypassPermissions" || q.Model != "big" || q.Effort != "high" || q.Name != "Fix the build" || q.Device == "" {
		t.Fatal(q)
	}
	rid := "b" + strings.Repeat("0", 64)
	message := func(rid, text any) map[string]any {
		return map[string]any{"message": map[string]any{"rid": rid, "text": text}}
	}
	if got := ask(message(rid, "fix\n\tit")); got != `{"agent":"a-1","box":"b-1","run":"j-1","t":"ok"}` {
		t.Fatal(got)
	}
	if got := asked[1].Message; got != (boxes.StartMessage{RID: rid, Text: "fix\n\tit"}) {
		t.Fatal(got)
	}
	// Files go on as posted, to the manager, which knows whose box takes them.
	files := map[string]any{"message": map[string]any{"rid": rid, "text": "", "blocks": []any{map[string]any{"blob": "blb_aaaaaaaaaaaaaaaa"}}}}
	if got := ask(files); got != `{"agent":"a-1","box":"b-1","run":"j-1","t":"ok"}` {
		t.Fatal(got)
	}
	if got := asked[2].Message; got != (boxes.StartMessage{RID: rid, Blocks: `[{"blob":"blb_aaaaaaaaaaaaaaaa"}]`}) {
		t.Fatal(got)
	}
	// The longest bind mount can be started in.
	longest := "/host/" + strings.Repeat("d", boxes.MaxBindPath-1)
	if got := ask(map[string]any{"folder": longest}); got != `{"agent":"a-1","box":"b-1","run":"j-1","t":"ok"}` || asked[3].Folder != longest {
		t.Fatal(got)
	}
	for want, forms := range map[string][]map[string]any{
		"bad_request": {{"folder": longest + "d"}, {"folder": longest[len("/host"):] + "d"}, message("b1", "a"), message(rid, ""), message(rid, "a\x1b"), message(rid, 5), message(rid, strings.Repeat("a", 16<<10+1)),
			{"message": "a"}, {"message": nil}, {"message": map[string]any{"rid": rid, "text": "a", "comments": []any{}}},
			{"message": map[string]any{"rid": rid, "text": "a", "blocks": []any{}}}, {"message": map[string]any{}}, {"key": ""}, {"key": "a b"}, {"harness": ""}, {"folder": ""}, {"folder": "a/"}, {"folder": "a/../b"}, {"folder": "./a"},
			{"folder": "a\nb"}, {"folder": strings.Repeat("<", 43)}, {"folder": 5}, {"model": ""}, {"model": "-x"}, {"model": strings.Repeat("m", 129)}, {"effort": ""}, {"effort": "-x"},
			{"name": ""}, {"name": "a\nb"}, {"name": strings.Repeat("n", 65)}, {"name": 5}},
		"not_supported": {{"mode": ""}},
	} {
		for _, form := range forms {
			if got := ask(form); got != `{"code":"`+want+`","t":"err"}` {
				t.Fatal(form, got)
			}
		}
	}
	if len(asked) != 4 {
		t.Fatal("a refused form reached the manager", asked)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{boxes.ErrKeyReused, `{"code":"rid_conflict","t":"err"}`},
		{boxes.ErrFolder, `{"code":"bad_request","detail":{"reason":"folder"},"t":"err"}`},
		{&boxes.FolderError{Why: "box_home", Folder: "~/s/web", From: "~/web", Box: "b-1", BoxFolder: "~/src/web"},
			`{"code":"bad_request","detail":{"box":"b-1","boxFolder":"~/src/web","folder":"~/s/web","from":"~/web","reason":"folder","why":"box_home"},"t":"err"}`},
		{&boxes.FolderError{Why: "missing", Folder: "~/gone"}, `{"code":"bad_request","detail":{"folder":"~/gone","reason":"folder","why":"missing"},"t":"err"}`},
		{boxes.ErrNotOffered, `{"code":"not_supported","t":"err"}`},
		// As the manager returns it: what refused the message's files comes first.
		{fmt.Errorf("%w: %w", boxes.ErrNotOpen, boxes.Refusal("file_gone")), `{"code":"file_gone","t":"err"}`},
		{BoxesOff("the hub listens on TCP"), `{"code":"box_unavailable","detail":{"reason":"failed"},"t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.ErrUnknown), `{"code":"outcome_unknown","t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.ErrNotOpen), `{"code":"box_unavailable","detail":{"reason":"recovering"},"t":"err"}`},
	} {
		answer = c.err
		if got := ask(nil); got != c.want {
			t.Fatal(c.err, got)
		}
	}
	// The app sends the user to the hub's log where a refused folder has no reason.
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	answer = fmt.Errorf("%w: /host/w/away leads to /", boxes.ErrFolder)
	ask(nil)
	f.s.resumed(boxes.AgentResume{Box: "b-1", Agent: "a-1"}, "", answer)
	if got := logs.String(); strings.Count(got, "box b-1: ") != 2 || strings.Count(got, "/host/w/away leads to /\n") != 2 {
		t.Fatal(got)
	}
	// What the hub's host refused is said.
	for _, why := range []error{boxes.Moved{Folder: "runtime folder", Was: "/a", Now: "/b", Host: true}, NotSetUp("no user manager")} {
		answer = fmt.Errorf("%w: %w", boxes.ErrNotOpen, why)
		if got := ask(nil); got != `{"code":"box_unavailable","detail":{"reason":"recovering"},"t":"err"}` || said != why.Error() {
			t.Fatal(got, said)
		}
		if got := f.s.resumed(boxes.AgentResume{Box: "b-1", Agent: "a-1"}, "", answer); got["msg"] != why.Error() || got["code"] != "box_unavailable" {
			t.Fatal(got)
		}
	}
	// Boxes that can't be set up say why.
	answer = fmt.Errorf("%w: %w", boxes.ErrUnknown, NotSetUp("the runtime folder is in use"))
	if got := ask(nil); got != `{"code":"outcome_unknown","t":"err"}` || said != "the runtime folder is in use" {
		t.Fatal(got, said)
	}
}

// agent.start with a History key goes on with that conversation: the hub finds
// its folder, and takes it from no one else.
func TestAgentStartTakesOver(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	onDisk(t, home, 1, 10)
	f.s.Files = history.New(home)
	var asked []boxes.AgentStart
	var answer error
	f.s.Boxes = &Boxes{Start: func(_ context.Context, q boxes.AgentStart) (boxes.StartedAgent, error) {
		asked = append(asked, q)
		return boxes.StartedAgent{Agent: "a-1", Run: "j-1"}, answer
	}}
	for _, id := range []string{"host", "b-1"} {
		f.s.State.Box(hub.Box{Box: id, Harnesses: []string{"claude"}, Phase: "running"})
	}
	c, _ := connectWelcome(t, f)
	n := 0
	ask := func(change map[string]any) string {
		t.Helper()
		n++
		q := map[string]any{"t": "agent.start", "id": fmt.Sprint(n), "key": "k", "box": "host", "harness": "claude",
			"session": "claude/" + sessionID(1)}
		maps.Copy(q, change)
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		return string(raw(r))
	}
	if got := ask(map[string]any{"acceptIncompleteScan": true}); got != `{"agent":"a-1","box":"host","run":"j-1","t":"ok"}` {
		t.Fatal(got)
	}
	q := asked[0]
	if q.Session != sessionID(1) || !q.AcceptIncompleteScan || q.Folder != "" {
		t.Fatal(q)
	}
	if folder, title, ok := q.Conversation(); !ok || folder != home+"/web" || title != "Task 1" {
		t.Fatal(folder, title, ok)
	}
	for want, forms := range map[string][]map[string]any{
		"bad_request": {{"session": sessionID(1)}, {"session": ""}, {"session": "claude/../x"}, {"folder": "/"},
			{"message": map[string]any{"rid": "b" + strings.Repeat("0", 64), "text": "a"}}},
		"not_supported": {{"box": "b-1"}, {"session": "codex/" + sessionID(1)}, {"harness": "codex"}},
	} {
		for _, form := range forms {
			if got := ask(form); got != `{"code":"`+want+`","t":"err"}` {
				t.Fatal(form, got)
			}
		}
	}
	if len(asked) != 1 {
		t.Fatal("a refused form reached the manager", asked)
	}
	ask(map[string]any{"session": "claude/" + sessionID(2)})
	if _, _, ok := asked[1].Conversation(); ok {
		t.Fatal("a conversation that isn't there")
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{boxes.Taken{Box: "host", Agent: "a-7"}, `{"code":"session_taken","detail":{"agent":"a-7","box":"host"},"t":"err"}`},
		{boxes.Refusal("session_held"), `{"code":"session_held","t":"err"}`},
		{boxes.Refusal("scan_incomplete"), `{"code":"scan_incomplete","t":"err"}`},
		{boxes.AgentState("session_move"), `{"code":"agent_state","detail":{"reason":"session_move"},"t":"err"}`},
		{boxes.ErrNoConversation, `{"code":"not_found","t":"err"}`},
	} {
		answer = c.err
		if got := ask(nil); got != c.want {
			t.Fatal(c.err, got)
		}
	}
}

// The status in box_unavailable is the one the app shows for the box.
func TestBoxState(t *testing.T) {
	for want, b := range map[string]hub.Box{
		"preparing": {Phase: "creating"}, "incomplete": {Phase: "creating", Reason: "incomplete"}, "stopped": {Phase: "stopped"},
		"pending": {Phase: "stopped", Reason: "pending_install"}, "failed": {Phase: "stopped", Reason: "closed"},
		"starting": {Phase: "starting", Reason: "start_unconfirmed"}, "recovering": {Phase: "running", Router: "recovering"},
		"restart": {Phase: "running", Router: "restart"}, "stopping": {Phase: "stopping", Reason: "stop_unconfirmed"},
		"running": {Phase: "running", Reason: "check_failed"},
	} {
		if got := boxState(b); got != want {
			t.Error(b, got, want)
		}
	}
}

// A send naming a box or an agent reaches neither a terminal nor the send log,
// Without either member it is accepted.
func TestSendNamingABoxIsNeverTyped(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	c, _ := connectWelcome(t, f)
	message := func(id string) map[string]any {
		return map[string]any{"t": "send", "id": id, "rid": "rid-0000" + id, "m": "local", "term": "t1", "kind": "text",
			"aim": map[string]any{"conv": "claude/session", "lastPrompt": nil, "dialog": nil}, "payload": map[string]any{"text": "hi"}}
	}
	send(t, c, message("c"))
	if r := until(t, c, "send.state"); get[string](r, "re") != "c" {
		t.Fatal("the message without a box:", r)
	}
	for i, member := range []string{"box", "agent"} {
		for j, value := range []any{"b-1", "", nil, map[string]string{"box": "b-1"}} {
			id := fmt.Sprint(i, j)
			q := message(id)
			q[member] = value
			send(t, c, q)
			r := read(t, c)
			for get[string](r, "re") != id { // the accepted send's own progress
				r = read(t, c)
			}
			if get[string](r, "code") != "bad_request" {
				t.Fatal(member, value, r)
			}
		}
	}
	var saved int
	if err := f.s.Store.DB.QueryRow("SELECT count(*) FROM sends").Scan(&saved); err != nil || saved != 1 {
		t.Fatal("only the one without a box is saved:", saved, err)
	}
}

func TestWelcomeSendVersion(t *testing.T) {
	f := newAPI(t)
	f.s.Boxes = &Boxes{}
	if err := f.s.Store.InstallBoxes(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Store.DB.Exec(`INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,reason,accepted_at,at,version)
		VALUES(?,?,zeroblob(32),'b-1','a','prompt','no',1,1,5)`, f.device.ID, "b"+strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	_, welcome := connectWelcome(t, f)
	if got := get[map[string]json.RawMessage](welcome, "boxes"); string(got["sendVersion"]) != "5" {
		t.Fatalf("welcome.boxes: %s", welcome["boxes"])
	}
}

// An app keeps its terminals when the box messages can't be read.
func TestUnreadableBoxMessages(t *testing.T) {
	for _, tc := range []struct{ off, says string }{
		{"", "the hub can't read its box messages; its log says why"},
		{"startup's reason", "startup's reason"},
	} {
		f := newAPI(t)
		f.s.Boxes = &Boxes{Off: tc.off}
		if err := f.s.Store.InstallBoxes(); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Store.DB.Exec("DROP TABLE box_sends"); err != nil {
			t.Fatal(err)
		}
		c, welcome := connectWelcome(t, f)
		got := get[map[string]json.RawMessage](welcome, "boxes")
		if get[string](got, "off") != tc.says || string(got["sendVersion"]) != "0" {
			t.Fatalf("welcome.boxes: %s", welcome["boxes"])
		}
		send(t, c, map[string]any{"t": "resume", "id": "r"})
		if agents := get[[]hub.Agent](read(t, c), "agents"); len(agents) != 1 {
			t.Fatal(agents)
		}
	}
}

// The welcome stays within maxWelcome however long the reason is. The reason is cut
// after a whole path when one fits, and says there is more.
func TestLongOffReasonIsCut(t *testing.T) {
	paths := func(dir string, n int) string {
		var all []string
		for i := range n {
			all = append(all, fmt.Sprintf("/home/%s/%03d", dir, i))
		}
		return "boxes can reach " + strings.Join(all, ", ")
	}
	for name, why := range map[string]string{
		"short":           "boxes can reach /usr/bin/true",
		"many paths":      paths("me", 200),
		"not ASCII":       paths("ユーザー/設定-é", 200),
		"escaped":         paths("<a&b>\u2028\x01\"", 200),
		"one long path":   "boxes can reach /" + strings.Repeat("長", 2000),
		"long and broken": "boxes can reach /" + strings.Repeat("\xff<", 2000) + "\nthe hub listens on TCP",
	} {
		t.Run(name, func(t *testing.T) {
			f := newAPI(t)
			f.s.Boxes = &Boxes{Off: why}
			c := dialFixture(t, f, websocket.CompressionDisabled)
			sig := signFixtureHello(t, f, read(t, c))
			send(t, c, map[string]any{"t": "auth", "proto": 3, "device": f.device.ID, "sig": sig})
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			_, data, err := c.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var welcome struct{ Boxes struct{ Off string } }
			if err := json.Unmarshal(data, &welcome); err != nil {
				t.Fatal(err)
			}
			off := welcome.Boxes.Off
			t.Logf("%d bytes: %s", len(data), off)
			if len(data) > maxWelcome || !utf8.ValidString(off) {
				t.Fatalf("welcome of %d bytes: %q", len(data), off)
			}
			if name == "short" {
				if off != why {
					t.Fatal(off)
				}
				return
			}
			// No more was cut than the limit needs, give or take one path or escaped rune.
			if len(data) < maxWelcome-64 || !strings.HasSuffix(off, " and more") {
				t.Fatalf("welcome of %d bytes: %q", len(data), off)
			}
			if kept, whole := strings.CutSuffix(off, ", and more"); whole && !strings.HasPrefix(why, kept+", ") {
				t.Fatalf("not cut after a whole path: %q", off)
			} else if !whole && name != "one long path" && name != "long and broken" {
				t.Fatalf("cut inside a path: %q", off)
			}
		})
	}
}

func TestUnknownProtocolCloses(t *testing.T) {
	f := newAPI(t)
	c := dialFixture(t, f, websocket.CompressionDisabled)
	sig := signFixtureHello(t, f, read(t, c))
	send(t, c, map[string]any{"t": "auth", "proto": 4, "device": f.device.ID, "sig": sig})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, msg, err := c.Read(ctx); websocket.CloseStatus(err) != 4426 {
		t.Fatalf("got %s, %v", msg, err)
	}
}

// A message without an id that names a box's agent gets no answer: no frame, and
// no error to reply to.
func TestBoxAddressWithoutAnID(t *testing.T) {
	f := newAPI(t)
	c, _ := connectWelcome(t, f)
	for _, kind := range []string{"screen.view", "chat.seen"} {
		send(t, c, map[string]any{"t": kind, "m": "box:b-1", "term": "a-1", "seq": 1})
		send(t, c, map[string]any{"t": "ping", "id": kind})
		if r := read(t, c); get[string](r, "t") != "pong" {
			t.Fatal(kind, r)
		}
	}
}

// agent.stop names a run of an agent, and its refusals say why.
func TestStopAgentAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var asked []boxes.AgentStop
	var answer error
	f.s.Boxes = &Boxes{Stop: func(_ context.Context, q boxes.AgentStop) error { asked = append(asked, q); return answer }}
	c, _ := connectWelcome(t, f)
	n := 0
	ask := func(change map[string]any) string {
		t.Helper()
		n++
		q := map[string]any{"t": "agent.stop", "id": fmt.Sprint(n), "key": "k1", "box": map[string]any{"box": "b-1", "agent": "a-1"}, "run": "j-1"}
		maps.Copy(q, change)
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		out, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for _, bad := range []map[string]any{{"key": ""}, {"key": "a b"}, {"run": ""}} {
		if got := ask(bad); got != `{"code":"bad_request","t":"err"}` {
			t.Fatal(bad, got)
		}
	}
	if got := ask(map[string]any{"box": map[string]any{"box": "b-9", "agent": "a-1"}}); got != `{"code":"not_found","t":"err"}` || len(asked) != 0 {
		t.Fatal(got, asked)
	}
	if got := ask(nil); got != `{"t":"ok"}` || asked[0] != (boxes.AgentStop{Device: asked[0].Device, Key: "k1", Box: "b-1", Agent: "a-1", Run: "j-1"}) || asked[0].Device == "" {
		t.Fatal(got, asked)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{boxes.AgentState("run_changed"), `{"code":"agent_state","detail":{"reason":"run_changed"},"t":"err"}`},
		{boxes.AgentState("stopping"), `{"code":"agent_state","detail":{"reason":"stopping"},"t":"err"}`},
		{boxes.ErrNoAgent, `{"code":"not_found","t":"err"}`},
		{boxes.ErrKeyReused, `{"code":"rid_conflict","t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.ErrUnknown), `{"code":"outcome_unknown","t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.ErrNotOpen), `{"code":"box_unavailable","detail":{"reason":"recovering"},"t":"err"}`},
	} {
		answer = c.err
		if got := ask(nil); got != c.want {
			t.Fatal(c.err, got)
		}
	}
}

func TestResumeAgentAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var asked []boxes.AgentResume
	var answer error
	f.s.Boxes = &Boxes{Resume: func(_ context.Context, q boxes.AgentResume) (string, error) {
		asked = append(asked, q)
		return "j-2", answer
	}}
	c, _ := connectWelcome(t, f)
	n := 0
	ask := func(change map[string]any) string {
		t.Helper()
		n++
		q := map[string]any{"t": "agent.resume", "id": fmt.Sprint(n), "key": "k1", "box": map[string]any{"box": "b-1", "agent": "a-1"}, "run": "j-1"}
		maps.Copy(q, change)
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		out, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for _, bad := range []map[string]any{{"key": ""}, {"run": ""}} {
		if got := ask(bad); got != `{"code":"bad_request","t":"err"}` {
			t.Fatal(bad, got)
		}
	}
	if got := ask(map[string]any{"box": map[string]any{"box": "b-9", "agent": "a-1"}}); got != `{"code":"not_found","t":"err"}` || len(asked) != 0 {
		t.Fatal(got, asked)
	}
	if got := ask(map[string]any{"acceptIncompleteScan": true}); got != `{"run":"j-2","t":"ok"}` || asked[0].Device == "" ||
		asked[0] != (boxes.AgentResume{Device: asked[0].Device, Key: "k1", Box: "b-1", Agent: "a-1", Run: "j-1", AcceptIncompleteScan: true}) {
		t.Fatal(got, asked)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{boxes.AgentState("session_move"), `{"code":"agent_state","detail":{"reason":"session_move"},"t":"err"}`},
		{boxes.Refusal("session_held"), `{"code":"session_held","t":"err"}`},
		{boxes.Refusal("scan_incomplete"), `{"code":"scan_incomplete","t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.Refusal("scan_failed")), `{"code":"scan_failed","t":"err"}`},
		{fmt.Errorf("%w: %w: x", boxes.ErrNotOpen, boxes.Refusal("mode_unknown")), `{"code":"mode_unknown","t":"err"}`},
		{&boxes.FolderError{Why: "missing", Folder: "~/w"}, `{"code":"bad_request","detail":{"folder":"~/w","reason":"folder","why":"missing"},"t":"err"}`},
		{BoxesOff("the hub listens on TCP"), `{"code":"box_unavailable","detail":{"reason":"failed"},"t":"err"}`},
		{boxes.ErrKeyReused, `{"code":"rid_conflict","t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.ErrUnknown), `{"code":"outcome_unknown","t":"err"}`},
	} {
		answer = c.err
		if got := ask(nil); got != c.want {
			t.Fatal(c.err, got)
		}
	}
}

// agent.configure passes on the choice, and tells what the agent uses then, or why not.
func TestConfigureAgentAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var asked []boxes.AgentChoice
	var got boxes.AgentModels
	var failed error
	f.s.Boxes = &Boxes{Configure: func(_ context.Context, q boxes.AgentChoice) (boxes.AgentModels, error) {
		asked = append(asked, q)
		return got, failed
	}}
	c, _ := connectWelcome(t, f)
	for n, a := range []struct {
		change string // to the request, or the message
		got    boxes.AgentModels
		err    error
		want   string
	}{
		{`"model":"big"`, boxes.AgentModels{Value: "big", Name: "Big 1.0", Effort: "low"}, nil, `{"effort":"low","t":"ok","value":"big"}`},
		{`"effort":"low"`, boxes.AgentModels{Name: "other"}, nil, `{"t":"ok"}`},
		// One for the next turn: value and effort are of that.
		{`"model":"big"`, boxes.AgentModels{Value: "big", Name: "Vast 3.0", Effort: "low", Next: &hub.ModelUse{Model: "Big 1.0", Effort: "max"}}, nil, `{"effort":"max","t":"ok","value":"big"}`},
		{`"model":"big"`, boxes.AgentModels{Value: "big", Name: "Vast 3.0", Effort: "low", Next: &hub.ModelUse{Model: "Big 1.0"}}, nil, `{"t":"ok","value":"big"}`},
		{`"model":"big","effort":"low"`, boxes.AgentModels{}, boxes.NotTaken("Not for you."), `{"code":"harness_refused","msg":"Not for you.","t":"err"}`},
		{`"model":"big"`, boxes.AgentModels{}, boxes.ErrNoModels, `{"code":"not_supported","msg":"not_supported","t":"err"}`},
		{`"model":"big"`, boxes.AgentModels{}, boxes.ErrKeyReused, `{"code":"rid_conflict","msg":"rid_conflict","t":"err"}`},
		{`"model":"big"`, boxes.AgentModels{}, boxes.AgentState("run_changed"), `{"code":"agent_state","detail":{"reason":"run_changed"},"msg":"agent_state","t":"err"}`},
		{`"model":"big"`, boxes.AgentModels{}, boxes.ErrUnknown, `{"code":"outcome_unknown","msg":"outcome_unknown","t":"err"}`},
		{`"box":{"box":"b-9","agent":"a-1"},"model":"big"`, boxes.AgentModels{}, nil, `{"code":"not_found","msg":"not_found","t":"err"}`},
		{`"mode":"plan"`, boxes.AgentModels{}, nil, `{"code":"bad_request","msg":"bad_request","t":"err"}`},
		{`"model":""`, boxes.AgentModels{}, nil, `{"code":"bad_request","msg":"bad_request","t":"err"}`},
		{`"model":"big","effort":"--low"`, boxes.AgentModels{}, nil, `{"code":"bad_request","msg":"bad_request","t":"err"}`},
		{`"model":"big","run":""`, boxes.AgentModels{}, nil, `{"code":"bad_request","msg":"bad_request","t":"err"}`},
		{`"model":"big","key":"a key"`, boxes.AgentModels{}, nil, `{"code":"bad_request","msg":"bad_request","t":"err"}`},
	} {
		got, failed = a.got, a.err
		q := map[string]any{"t": "agent.configure", "id": fmt.Sprint(n), "key": "k", "box": map[string]any{"box": "b-1", "agent": "a-1"}, "run": "j-1"}
		if err := json.Unmarshal([]byte("{"+a.change+"}"), &q); err != nil {
			t.Fatal(err)
		}
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		if out, err := json.Marshal(r); err != nil || string(out) != a.want {
			t.Errorf("%s: %s %v", a.change, out, err)
		}
	}
	want := boxes.AgentChoice{Device: asked[0].Device, Key: "k", Box: "b-1", Agent: "a-1", Run: "j-1", Model: "big", Effort: "low"}
	if len(asked) != 9 || asked[4] != want || want.Device == "" {
		t.Errorf("asked for %+v", asked)
	}
}

// agent.models tells what the agent offers and uses, and leaves out what it doesn't say.
func TestAgentModelsAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var got boxes.AgentModels
	var failed error
	f.s.Boxes = &Boxes{Models: func(_ context.Context, box, agent string) (boxes.AgentModels, error) {
		if box != "b-1" || agent != "a-1" {
			t.Error("asked for", box, agent)
		}
		return got, failed
	}}
	c, _ := connectWelcome(t, f)
	n := 0
	ask := func(box string) string {
		t.Helper()
		n++
		send(t, c, map[string]any{"t": "agent.models", "id": fmt.Sprint(n), "box": map[string]any{"box": box, "agent": "a-1"}})
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		out, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	list := []claude.Model{{Value: "big", Resolved: "big-1", Name: "Big 1.0", Description: "For work", Efforts: []string{"low"}}, {Value: "small", Name: "Small"}}
	const models = `"models":[{"description":"For work","efforts":["low"],"name":"Big 1.0","value":"big"},{"name":"Small","value":"small"}],"t":"ok"`
	for _, c := range []struct {
		box  string
		got  boxes.AgentModels
		err  error
		want string
	}{
		{"b-9", boxes.AgentModels{}, nil, `{"code":"not_found","t":"err"}`},
		{"b-1", boxes.AgentModels{Models: list, Value: "big", Name: "Big 1.0", Effort: "low"}, nil, `{"effort":"low",` + models + `,"value":"big"}`},
		{"b-1", boxes.AgentModels{Models: list, Name: "other-1"}, nil, `{` + models + `}`},
		{"b-1", boxes.AgentModels{}, fmt.Errorf("%w: unsupported", boxes.ErrNoModels), `{"code":"not_supported","t":"err"}`},
		{"b-1", boxes.AgentModels{}, boxes.AgentState("stopped"), `{"code":"agent_state","detail":{"reason":"stopped"},"t":"err"}`},
		{"b-1", boxes.AgentModels{}, fmt.Errorf("%w: no answer", boxes.ErrUnknown), `{"code":"outcome_unknown","t":"err"}`},
	} {
		if got, failed = c.got, c.err; ask(c.box) != c.want {
			t.Error(c, ask(c.box))
		}
	}
}

// agent.commands tells what the agent takes, an empty list too.
func TestAgentCommandsAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var got []claude.SlashCommand
	var failed error
	f.s.Boxes = &Boxes{Commands: func(_ context.Context, box, agent string) ([]claude.SlashCommand, error) {
		if box != "b-1" || agent != "a-1" {
			t.Error("asked for", box, agent)
		}
		return got, failed
	}}
	c, _ := connectWelcome(t, f)
	for i, a := range []struct {
		box  string
		got  []claude.SlashCommand
		err  error
		want string
	}{
		{"b-9", nil, nil, `{"code":"not_found","t":"err"}`},
		{"b-1", nil, boxes.ErrNoAgent, `{"code":"not_found","t":"err"}`},
		{"b-1", []claude.SlashCommand{}, nil, `{"commands":[],"t":"ok"}`},
		{"b-1", []claude.SlashCommand{{Name: "ship", Hint: "[where]", Description: "Ship it", Aliases: []string{"go"}, Own: true}, {Name: "clear"}}, nil,
			`{"commands":[{"aliases":["go"],"description":"Ship it","hint":"[where]","name":"ship","own":true},{"name":"clear"}],"t":"ok"}`},
	} {
		got, failed = a.got, a.err
		send(t, c, map[string]any{"t": "agent.commands", "id": fmt.Sprint(i), "box": map[string]any{"box": a.box, "agent": "a-1"}})
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		if out, _ := json.Marshal(r); string(out) != a.want {
			t.Errorf("%d: %s", i, out)
		}
	}
}

// welcome.boxes says what a host agent's message may carry, only while the hub
// takes files.
func TestWelcomeAttach(t *testing.T) {
	f := newAPI(t)
	limits := blob.DefaultLimits()
	for _, takes := range []*blob.Limits{nil, &limits} {
		f.s.Boxes = &Boxes{Attach: takes}
		c, welcome := connectWelcome(t, f)
		c.CloseNow()
		got := get[map[string]json.RawMessage](welcome, "boxes")["attach"]
		if want, _ := json.Marshal(takes); takes == nil && got != nil || takes != nil && string(got) != string(want) {
			t.Errorf("attach %s", got)
		}
		// With files come comments on lines, and on selected words.
		said := get[map[string]json.RawMessage](welcome, "boxes")["comments"]
		if want := `{"bytes":16384,"count":30,"selection":true}`; takes == nil && said != nil || takes != nil && string(said) != want {
			t.Errorf("comments %s", said)
		}
	}
}

// agent.rename is the user's: an empty name takes theirs away, and one that
// isn't said is refused.
func TestRenameAgentAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running", Harnesses: []string{"claude"}})
	var asked []string
	var answer error
	f.s.Boxes = &Boxes{Rename: func(_ context.Context, box, agent, name string) error {
		asked = append(asked, box+" "+agent+" "+name)
		return answer
	}}
	c, _ := connectWelcome(t, f)
	n := 0
	ask := func(q map[string]any) string {
		t.Helper()
		n++
		q["t"], q["id"] = "agent.rename", fmt.Sprint(n)
		if q["box"] == nil {
			q["box"] = map[string]any{"box": "b-1", "agent": "a-1"}
		}
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		out, err := json.Marshal(r)
		check(t, err)
		return string(out)
	}
	for _, bad := range []map[string]any{{}, {"name": 1}, {"name": nil}} {
		if got := ask(bad); got != `{"code":"bad_request","t":"err"}` || len(asked) != 0 {
			t.Fatal(bad, got, asked)
		}
	}
	if got := ask(map[string]any{"name": "x", "box": map[string]any{"box": "b-9", "agent": "a-1"}}); got != `{"code":"not_found","t":"err"}` || len(asked) != 0 {
		t.Fatal(got, asked)
	}
	for _, name := range []string{"Login work", ""} {
		if got := ask(map[string]any{"name": name}); got != `{"t":"ok"}` || asked[len(asked)-1] != "b-1 a-1 "+name {
			t.Fatal(name, got, asked)
		}
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{boxes.ErrBadName, `{"code":"bad_request","t":"err"}`},
		{boxes.ErrNoAgent, `{"code":"not_found","t":"err"}`},
		{fmt.Errorf("%w: cut", boxes.ErrNotOpen), `{"code":"box_unavailable","detail":{"reason":"recovering"},"t":"err"}`},
	} {
		answer = c.err
		if got := ask(map[string]any{"name": "x"}); got != c.want {
			t.Error(c.err, got)
		}
	}
}

// agent.remove says which run and whether it's removed. A hub that has it says so.
func TestRemoveAgentAnswers(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "stopped", Harnesses: []string{"claude"}})
	var asked []string
	var answer error
	f.s.Boxes = &Boxes{Remove: func(_ context.Context, box, agent, run string, removed bool) error {
		asked = append(asked, fmt.Sprint(box, " ", agent, " ", run, " ", removed))
		return answer
	}}
	c, welcome := connectWelcome(t, f)
	if get[map[string]json.RawMessage](welcome, "boxes")["remove"] == nil {
		t.Error("not offered")
	}
	n := 0
	ask := func(rest string) string {
		t.Helper()
		n++
		var q map[string]any
		check(t, json.Unmarshal([]byte(`{"t":"agent.remove","box":{"box":"b-1","agent":"a-1"},`+rest+`}`), &q))
		q["id"] = fmt.Sprint(n)
		send(t, c, q)
		r := read(t, c)
		delete(r, "re")
		delete(r, "msg")
		out, err := json.Marshal(r)
		check(t, err)
		return string(out)
	}
	for rest, want := range map[string]string{
		`"run":"j"`:                  "bad_request",
		`"run":"j","removed":"true"`: "bad_request",
		`"removed":true`:             "bad_request",
		`"run":"j","removed":true,"box":{"box":"b-9","agent":"a-1"}`: "not_found",
	} {
		if got := ask(rest); got != `{"code":"`+want+`","t":"err"}` || len(asked) != 0 {
			t.Error(rest, got, asked)
		}
	}
	for _, removed := range []string{"true", "false"} {
		if got := ask(`"run":"j","removed":` + removed); got != `{"t":"ok"}` || asked[len(asked)-1] != "b-1 a-1 j "+removed {
			t.Error(removed, got, asked)
		}
	}
	answer = boxes.AgentState("run_changed")
	if got := ask(`"run":"j","removed":true`); got != `{"code":"agent_state","detail":{"reason":"run_changed"},"t":"err"}` {
		t.Error(got)
	}
	f.s.Boxes.Remove = nil
	if got := ask(`"run":"j","removed":true`); got != `{"code":"not_supported","t":"err"}` {
		t.Error(got)
	}
}

func TestBoxDelete(t *testing.T) {
	f := newAPI(t)
	b := hub.Box{Box: "b-" + strings.Repeat("a", 26), Label: "work", Phase: "running"}
	f.s.State.Box(b)
	f.s.State.Box(hub.Box{Box: "host", Phase: "running"})
	a := hub.Agent{M: "box:" + b.Box, Term: "one", Box: &hub.BoxRef{Box: b.Box, Agent: "one"}}
	f.s.State.BoxAgents(b.Box, []hub.Agent{a})
	f.s.Boxes = &Boxes{Delete: func(id string, leave bool) error {
		if id != b.Box || leave {
			t.Error(id, leave)
		}
		return nil
	}}
	c, w := connectWelcome(t, f)
	if !get[bool](get[map[string]json.RawMessage](w, "boxes"), "delete") {
		t.Fatal(w)
	}
	for i, id := range []string{"host", "no-box", b.Box} {
		send(t, c, map[string]any{"t": "box.delete", "id": fmt.Sprint(i), "box": id})
		if r := read(t, c); (get[string](r, "t") == "ok") != (id == b.Box) {
			t.Fatal(r)
		}
	}
	send(t, c, map[string]any{"t": "resume", "id": "r"})
	read(t, c)
	b.Phase = "deleting"
	f.s.State.Box(b)
	f.s.State.BoxAgents(b.Box, []hub.Agent{a})
	_, listed, _ := f.s.State.Get(a.M, a.Term)
	if d := read(t, c); len(get[[]hub.AgentRef](d, "remove")) != 1 || listed {
		t.Fatal(d)
	}
	b.Phase = "removed"
	f.s.State.Box(b)
	if d := read(t, c); string(d["boxRemove"]) != "[\""+b.Box+"\"]" {
		t.Fatal(d)
	}
}
