package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// add writes lines to a file of Claude Code's.
func add(t *testing.T, path string, lines ...string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(path), 0o700))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	check(t, err)
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	check(t, errors.Join(err, f.Close()))
}

// moved says that an agent of the box went on in another session with a /clear.
func moved(t *testing.T, f *apiFixture, box, job, before, session string, at int) {
	t.Helper()
	_, err := f.s.Store.DB.Exec(`INSERT INTO agent_moves(box,job,n,session,before,at)
		SELECT ?1,?2,count(*),?3,?4,?5 FROM agent_moves WHERE (box,job)=(?1,?2)`, box, job, session, before, at)
	check(t, err)
}

type clearedFrame struct {
	pageFrame
	Subagent *struct{ Desc string }
	Cleared  *clearedPage
}

func nextCleared(t *testing.T, c *websocket.Conn) (p clearedFrame) {
	t.Helper()
	check(t, json.Unmarshal(raw(read(t, c)), &p))
	return p
}

// replyTo waits for the answer to the request id. A conversation opened before may
// send news of itself first, as a file's does once it's found to be unwatched.
func replyTo(t *testing.T, c *websocket.Conn, id string) []byte {
	t.Helper()
	for {
		m := read(t, c)
		if string(m["re"]) == `"`+id+`"` {
			return raw(m)
		}
	}
}

func (p clearedFrame) is(t *testing.T, typ, key, texts string, cleared clearedPage) {
	t.Helper()
	if at := cmp.Or(p.Cleared, &clearedPage{}); p.T != typ || p.Key != key || p.texts() != texts || *at != cleared {
		t.Errorf("%s of %s: %q, cleared %+v (%s)", p.T, p.Key, p.texts(), at, p.Code)
	}
}

// The page of a conversation that began with a /clear says when, and names the one
// before it if the hub can show that: one of a host's agent that has a file.
func TestCleared(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	f.s.Local = history.New(home)
	f.s.Boxes = &Boxes{Converse: func(_, agent string) (Conversation, error) {
		if agent != "a-5" {
			return newReader(whole(said(10, agent))), nil
		}
		var long []conv.Entry
		for n := range 3000 {
			long = append(long, said(1e17+int64(n), "x"))
		}
		return newReader(whole(long...)), nil
	}}
	for n := range 4 {
		onDisk(t, home, n+1, 1)
	}
	for _, box := range []string{"host", "b-1"} {
		moved(t, f, box, "j-1", sessionID(1), sessionID(2), 1000)
		moved(t, f, box, "j-1", sessionID(2), sessionID(3), 2000)
		moved(t, f, box, "j-2", sessionID(8), sessionID(9), 3000) // no message came before it
		moved(t, f, box, "j-3", sessionID(4), sessionID(5), 1794016800000)
		f.s.State.Box(hub.Box{Box: box, Phase: "running"})
		var agents []hub.Agent
		for _, n := range []int{1, 3, 5, 9} {
			term := "a-" + sessionID(n)[7:8]
			agents = append(agents, hub.Agent{M: "box:" + box, Term: term, Box: &hub.BoxRef{Box: box, Agent: term},
				Conv: &hub.Conv{Key: "claude/" + sessionID(n), Liveness: "live"}})
		}
		f.s.State.BoxAgents(box, agents)
	}
	c, _ := connectWelcome(t, f)
	for i, want := range []struct {
		m, texts string
		n        int
		cleared  clearedPage
	}{
		{"box:host", "a-1", 1, clearedPage{}},
		{"box:host", "a-3", 3, clearedPage{2000, "claude/" + sessionID(2)}},
		{"box:host", "a-9", 9, clearedPage{At: 3000}},
		{"box:b-1", "a-1", 1, clearedPage{}},
		{"box:b-1", "a-3", 3, clearedPage{At: 2000}}, // its files are in the box
		{"local", "Task 1", 1, clearedPage{}},
		{"local", "Task 2", 2, clearedPage{1000, "claude/" + sessionID(1)}},
	} {
		key := "claude/" + sessionID(want.n)
		id := string(rune('a' + i))
		send(t, c, map[string]any{"t": "conv.open", "id": id, "m": want.m, "key": key})
		var page clearedFrame
		check(t, json.Unmarshal(replyTo(t, c, id), &page))
		page.is(t, "conv.page", key, want.texts, want.cleared)
	}
	send(t, c, map[string]any{"t": "conv.open", "id": "long", "m": "box:host", "key": "claude/" + sessionID(5)})
	c.SetReadLimit(1 << 20)
	page := replyTo(t, c, "long") // as many texts as go in with it
	if n := len(page); n > 64<<10 || n < 64<<10-100 || !strings.Contains(string(page), `"cleared":{"at":1794016800000,`) {
		t.Errorf("a page of %d bytes", n)
	}
}

// A subagent that runs over a /clear goes on in the new session's folder, with its next
// step. Until then its page shows the part before, and then the new one with the way back.
func TestSubagentOverClear(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	f.s.Local = history.New(home)
	const aid, meta = "a1234567", `{"agentType":"Explore","description":"Check the links","toolUseId":"call"}`
	folder := func(n int) string {
		return filepath.Join(home, ".claude/projects/-home-u-web", sessionID(n), "subagents")
	}
	file := func(n int) string { return filepath.Join(folder(n), "agent-"+aid+".jsonl") }
	key := func(n int) string { return "claude/" + sessionID(n) + "/" + aid }
	row := func(text string) string {
		return `{"isSidechain":true,"type":"assistant","message":{"content":[{"type":"text","text":"` + text + `"}]}}`
	}
	task := func(text string) string {
		return `{"isSidechain":true,"type":"user","cwd":"/home/u/web","message":{"content":"` + text + `"}}`
	}
	for n := range 3 {
		onDisk(t, home, n+1, 1)
		add(t, filepath.Join(folder(n+1), "agent-"+aid+".meta.json"), meta)
	}
	moved(t, f, "host", "j-1", sessionID(1), sessionID(2), 1000) // it wrote nothing between these two
	moved(t, f, "host", "j-1", sessionID(2), sessionID(3), 2000)
	add(t, file(1), task("Look"), row("one"))

	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "conv.open", "id": "1", "m": "local", "key": key(3)})
	page := nextCleared(t, c)
	page.is(t, "conv.page", key(3), "Look,one", clearedPage{})
	if page.Subagent == nil || page.Subagent.Desc != "Check the links" {
		t.Errorf("%+v", page.Subagent)
	}
	news := func(typ, texts string, cleared clearedPage) clearedFrame {
		t.Helper()
		p := nextCleared(t, c)
		for p.T == "conv.events" && len(p.Events) == 0 {
			p = nextCleared(t, c)
		}
		p.is(t, typ, key(3), texts, cleared)
		return p
	}
	add(t, file(1), row("two"))
	news("conv.events", "two", clearedPage{})
	add(t, file(3), row("three"))
	news("conv.page", "three", clearedPage{2000, key(1)})
	add(t, file(3), row("four"))
	news("conv.events", "four", clearedPage{})

	add(t, file(2), row("between"))
	send(t, c, map[string]any{"t": "conv.open", "id": "2", "m": "local", "key": key(3)})
	news("conv.page", "three,four", clearedPage{2000, key(2)})

	// One that began after the /clear, before it has written anything.
	other := "claude/" + sessionID(3) + "/a7654321"
	send(t, c, map[string]any{"t": "conv.open", "id": "3", "m": "local", "key": other})
	nextCleared(t, c).is(t, "conv.page", other, "", clearedPage{})
}

// A box's conversations are read in the box: the one before a /clear is offered, opens and is
// in History. One that nothing was said in has no file, and is neither.
func TestClearedInBox(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files = computer, computer
	var opened []string
	f.s.Boxes = &Boxes{
		Converse: func(_, agent string) (Conversation, error) { return newReader(whole(said(10, "now"))), nil },
		ConversePast: func(box, agent, session string) (Conversation, error) {
			opened = append(opened, box+" "+agent+" "+session)
			return newReader(whole(said(10, "then"))), nil
		},
	}
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	hostAgent(exec, home, sessionID(9)) // Host's /clears aren't listed from the records
	exec(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
		create_device,create_key,create_label,create_harnesses)
		VALUES('b-1','Work',1,'creating','/h','/c','/d','/r2','/s2','phone','k2','Work','["claude"]')`)
	exec(`INSERT INTO box_settings VALUES('b-1',1,'program','["claude"]','[]','/s2','[]')`)
	exec(`UPDATE boxes SET desired_revision=1,launch_revision=1,phase='running' WHERE id='b-1'`)
	exec(`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('b-1','i',1,1,1)`)
	exec(`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,
		operation,folder,mode,model,starter,stock_version,snapshot_policy,accept_incomplete_scan)
		VALUES('b-1','i',1,'j-1','agent','device','k','a-1','claude',1,?,'create','/h','m','m','owner',1,'default',0)`, sessionID(4))
	exec(`UPDATE box_starts SET requested_name='Mend the login page' WHERE job='j-1'`)
	// A message into each of the first two sessions, none into the third.
	for hub, clears := range map[int]bool{5: false, 10: true, 15: false, 20: true, 30: true} {
		exec(`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha)
			VALUES('b-1',?1,'phone','m'||?1,'j-1','message','dispatched',zeroblob(32))`, hub)
		if clears {
			exec(`INSERT INTO agent_clears(box,hub_id) VALUES('b-1',?)`, hub)
		}
	}
	for n := range 3 {
		moved(t, f, "b-1", "j-1", sessionID(n+1), sessionID(n+2), 1000*(n+1))
	}
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "running"})
	f.s.State.BoxAgents("b-1", []hub.Agent{{M: "box:b-1", Term: "a-1", Name: "Helper", Cwd: "~", Kind: "claude",
		Box: &hub.BoxRef{Box: "b-1", Agent: "a-1"}, Driver: &hub.Driver{State: "live"},
		Conv: &hub.Conv{Key: "claude/" + sessionID(4), Liveness: "live"}}})
	c, _ := connectWelcome(t, f)

	for i, want := range []struct {
		n       int
		texts   string
		cleared clearedPage
	}{
		{4, "now", clearedPage{3000, "claude/" + sessionID(3)}},
		{3, "then", clearedPage{2000, "claude/" + sessionID(2)}}, // only its /clear is in it
		{2, "then", clearedPage{1000, "claude/" + sessionID(1)}},
		{1, "then", clearedPage{}},
	} {
		key, id := "claude/"+sessionID(want.n), string(rune('a'+i))
		send(t, c, map[string]any{"t": "conv.open", "id": id, "m": "box:b-1", "key": key})
		var page clearedFrame
		check(t, json.Unmarshal(replyTo(t, c, id), &page))
		page.is(t, "conv.page", key, want.texts, want.cleared)
	}
	if got, want := strings.Join(opened, ","), "b-1 a-1 "+sessionID(3)+",b-1 a-1 "+sessionID(2)+",b-1 a-1 "+sessionID(1); got != want {
		t.Errorf("opened %q, want %q", got, want)
	}
	send(t, c, map[string]any{"t": "conv.open", "id": "none", "m": "box:b-1", "key": "claude/" + sessionID(7)})
	if page := string(replyTo(t, c, "none")); !strings.Contains(page, `"code":"not_found"`) {
		t.Error("one that the box never had opens:", page)
	}

	send(t, c, map[string]any{"t": "history.query", "id": "h"})
	var got []string
	reply := replyTo(t, c, "h")
	var page struct{ Rows []historyRow }
	check(t, json.Unmarshal(reply, &page))
	if page.Rows == nil {
		t.Fatal(string(reply))
	}
	for _, r := range page.Rows {
		if r.M != "box:b-1" {
			continue // Host's own
		}
		got = append(got, fmt.Sprintf("%s %s term=%q open=%v at=%d", r.Label, r.Key, r.Term, r.Open, r.LastSeenAt))
	}
	want := []string{`Earlier conversation of Helper claude/` + sessionID(2) + ` term="" open=true at=2000`,
		`Mend the login page claude/` + sessionID(1) + ` term="" open=true at=1000`,
		`Helper claude/` + sessionID(4) + ` term="a-1" open=true at=0`}
	if !slices.Equal(got, want) {
		t.Errorf("History has %q, want %q", got, want)
	}
}
