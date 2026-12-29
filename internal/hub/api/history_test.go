package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/transcript"
)

func sessionID(n int) string { return fmt.Sprintf("%08d-1111-4111-8111-111111111111", n) }

// onDisk writes a made-up conversation below home, last written at minute.
func onDisk(t *testing.T, home string, n, minute int) {
	t.Helper()
	path := filepath.Join(home, ".claude/projects/-home-u-web", sessionID(n)+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0o700))
	row := fmt.Sprintf(`{"type":"user","cwd":"%s/web","message":{"content":"Task %d"}}`+"\n", home, n)
	check(t, os.WriteFile(path, []byte(row), 0o600))
	at := time.UnixMilli(int64(minute) * 60000)
	check(t, os.Chtimes(path, at, at))
}

// hostAgent records an ended agent of the host's, with a session, in run j-1.
func hostAgent(exec func(string, ...any), home, session string) {
	exec(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
		create_device,create_key,create_label,create_harnesses)
		VALUES('host','Host',1,'creating','/h','/c','/d','/r','/s','phone','k','Host','["claude"]')`)
	exec(`INSERT INTO box_settings VALUES('host',1,'program','["claude"]','[]','/s','[]')`)
	exec(`UPDATE boxes SET desired_revision=1,launch_revision=1,phase='running' WHERE id='host'`)
	exec(`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('host','i',1,1,1)`)
	exec(`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,
		operation,folder,mode,model,starter,stock_version,snapshot_policy,accept_incomplete_scan)
		VALUES('host','i',1,'j-1','agent','device','k','a-1','claude',1,?,'create',?,'m','m','owner',1,'default',0)`, session, home+"/src")
	exec(`INSERT INTO box_drivers(box,agent,job,harness,name,session,disposition) VALUES('host','a-1','j-1','claude','Helper',?,'ended')`, session)
}

// The list holds what terminals showed, what the files hold and what host agents
// did, one row each, in one order across pages.
func TestHistoryOfThisComputer(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files, f.s.Boxes = computer, computer, &Boxes{}
	for n, minute := range map[int]int{1: 10, 2: 20, 3: 30, 4: 40} {
		onDisk(t, home, n, minute)
	}
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	for _, q := range []string{
		`DELETE FROM sightings`,
		// 2 was seen in a terminal too, 9 only there, with no file left.
		`INSERT INTO sightings(machine,conv_key,kind,terminal,title,first_seen_at,last_seen_at) VALUES
			('local','claude/` + sessionID(2) + `','claude','t2','In a terminal',1,2),
			('local','claude/` + sessionID(9) + `','claude','t9','Gone',1,3),
			('elsewhere','claude/` + sessionID(8) + `','claude','t8','Away',1,4)`,
		`UPDATE sightings SET cwd='` + home + `/pane' WHERE terminal IN ('t2','t8')`,
	} {
		exec(q)
	}
	hostAgent(exec, home, sessionID(3))
	c, _ := connectWelcome(t, f)
	asked := 0
	ask := func(q map[string]any) (rows []historyRow, next string) {
		t.Helper()
		asked++
		q["t"], q["id"] = "history.query", fmt.Sprint("h", asked)
		send(t, c, q)
		page := until(t, c, "history.page")
		return get[[]historyRow](page, "rows"), get[string](page, "next")
	}
	describe := func(rows []historyRow) (out []string) {
		for _, r := range rows {
			out = append(out, fmt.Sprintf("%s %s %s open=%v", r.M, r.Key[len("claude/"):][:8], cmpTitle(r), r.Open))
		}
		return out
	}
	expect := func(got []historyRow, want ...string) {
		t.Helper()
		a, _ := json.Marshal(describe(got))
		b, _ := json.Marshal(want)
		if string(a) != string(b) {
			t.Fatalf("got %s\nwant %s", a, b)
		}
	}
	// newAPI's machine is up: the files are listed all the same, and what the link
	// says of a sighted conversation wins.
	linked, _ := ask(map[string]any{})
	expect(linked, "local 00000004 Task 4 open=true", "box:host 00000003 Helper open=true",
		"local 00000002 In a terminal open=true", "local 00000001 Task 1 open=true",
		"elsewhere 00000008 Away open=true", "local 00000009 Gone open=true")
	if !linked[2].Live || linked[2].Term == "" {
		t.Fatalf("%+v", linked[2])
	}
	// Only a Claude Code conversation of this computer's that no agent has can
	// go on, and on the host while it is on.
	goesOn := func(rows []historyRow) (out []string) {
		for _, r := range rows {
			if c := r.Continue; c != nil {
				out = append(out, r.Key[len("claude/"):][:8]+" "+c.Box+c.Why)
			}
		}
		return out
	}
	// Not one that a terminal runs now.
	if got := fmt.Sprint(goesOn(linked)); got != "[00000004 host_off 00000001 host_off]" {
		t.Fatal(got)
	}
	f.fake.Up = false
	var rows []historyRow
	rows, _ = ask(map[string]any{})
	expect(rows, "local 00000004 Task 4 open=true", "box:host 00000003 Helper open=true",
		"local 00000002 In a terminal open=true", "local 00000001 Task 1 open=true",
		"elsewhere 00000008 Away open=false", "local 00000009 Gone open=false")
	if got := fmt.Sprint(goesOn(rows)); got != "[00000004 host_off 00000002 host_off 00000001 host_off]" {
		t.Fatal(got)
	}
	f.s.State.Box(hub.Box{Box: "host", Kind: "host", Harnesses: []string{"claude"}, Phase: "running"})
	on, _ := ask(map[string]any{})
	if got := fmt.Sprint(goesOn(on)); got != "[00000004 host 00000002 host 00000001 host]" {
		t.Fatal(got)
	}
	// A start that failed to take one over leaves it to be taken again.
	for _, q := range []string{
		`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,
			operation,folder,mode,model,starter,stock_version,snapshot_policy,accept_incomplete_scan,outcome)
			VALUES('host','i',2,'j-2','agent','device','k2','a-2','claude',1,'` + sessionID(4) + `','attach','/h/src','m','m','owner',1,'off',0,'notStarted')`,
		`INSERT INTO box_drivers(box,agent,job,harness,name,session,disposition) VALUES('host','a-2','j-2','claude','Took','` + sessionID(4) + `','ended')`,
	} {
		_, err := f.s.Store.DB.Exec(q)
		check(t, err)
	}
	failed, _ := ask(map[string]any{})
	expect(failed[:1], "local 00000004 Task 4 open=true")
	_, err := f.s.Store.DB.Exec(`UPDATE box_drivers SET disposition='live' WHERE agent='a-2'`)
	check(t, err)
	taken, _ := ask(map[string]any{"q": "Took"})
	expect(taken, "box:host 00000004 Took open=true")
	if got := fmt.Sprint(goesOn(taken), len(taken)); got != "[] 1" {
		t.Fatal(got)
	}
	_, err = f.s.Store.DB.Exec(`DELETE FROM box_drivers WHERE agent='a-2'`)
	check(t, err)
	if rows[0].Cwd != "~/web" || rows[0].Live || rows[0].Term != "" || rows[2].Live {
		t.Fatalf("%+v", rows)
	}
	latest, next := ask(map[string]any{"open": true, "limit": 2})
	expect(latest, "local 00000004 Task 4 open=true", "box:host 00000003 Helper open=true")
	rest, end := ask(map[string]any{"open": true, "limit": 5, "before": next})
	expect(rest, "local 00000002 In a terminal open=true", "local 00000001 Task 1 open=true")
	if end != "" {
		t.Fatal(end)
	}
	// This computer's folders and the host agents' read with the home as ~, and
	// are found both ways. Another machine's stays as it was sighted.
	for _, q := range []struct{ search, want string }{
		{"~/src", "box:host 00000003 Helper open=true"},
		{home + "/src", "box:host 00000003 Helper open=true"},
		{"~/pane", "local 00000002 In a terminal open=true"},
	} {
		got, _ := ask(map[string]any{"q": q.search})
		expect(got, q.want)
	}
	all, _ := ask(map[string]any{})
	var folders []string
	for _, r := range all {
		folders = append(folders, r.Cwd)
	}
	if want := []string{"~/web", "~/src", "~/pane", "~/web", home + "/pane", ""}; !slices.Equal(folders, want) {
		t.Fatal(folders)
	}
	for _, search := range []string{"~/web", home + "/web"} {
		if got, _ := ask(map[string]any{"q": search}); len(got) != 2 {
			t.Fatal(search, got)
		}
	}
	found, _ := ask(map[string]any{"q": "task 4"})
	expect(found, "local 00000004 Task 4 open=true")

	// A conversation a host agent had and a terminal showed is one row, the
	// terminal's while it runs there. Boxes off, the host agent's isn't listed
	// as this computer's.
	_, err = f.s.Store.DB.Exec(`INSERT INTO sightings(machine,conv_key,kind,terminal,title,first_seen_at,last_seen_at,ended_at)
		VALUES('local','claude/` + sessionID(3) + `','claude','t3','Resumed',1,5,6)`)
	check(t, err)
	only := map[string]any{"q": "Helper"}
	rows, _ = ask(only)
	expect(rows, "box:host 00000003 Helper open=true")
	rows, _ = ask(map[string]any{"q": "Resumed"})
	expect(rows)
	f.fake.Up = true
	rows, _ = ask(map[string]any{"q": "Resumed"})
	expect(rows)
	_, err = f.s.Store.DB.Exec("UPDATE sightings SET ended_at=NULL WHERE terminal='t3'")
	check(t, err)
	rows, _ = ask(map[string]any{"q": "Resumed"})
	expect(rows, "local 00000003 Resumed open=true")
	rows, _ = ask(map[string]any{"q": "Helper"})
	expect(rows)
	// The link gone, what was sighted as running says nothing any more.
	f.fake.Up = false
	rows, _ = ask(only)
	expect(rows, "box:host 00000003 Helper open=true")
	rows, _ = ask(map[string]any{"q": "Resumed"})
	expect(rows)
	f.fake.Up, f.s.Boxes.Off = false, "failed"
	rows, _ = ask(map[string]any{"q": "Task 3"})
	expect(rows)
}

// A rewound Codex session, seen in a terminal under its first key, is one row.
func TestHistoryOfARewoundSession(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files = computer, computer
	first := sessionID(1)
	path := filepath.Join(home, ".codex/sessions/2026/12/24/rollout-2026-12-24T10-00-00-"+first+"_"+sessionID(2)+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0o700))
	check(t, os.WriteFile(path, []byte(`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Again"}]}}`+"\n"), 0o600))
	_, err := f.s.Store.DB.Exec(`DELETE FROM sightings;
		INSERT INTO sightings(machine,conv_key,kind,terminal,title,first_seen_at,last_seen_at,ended_at)
			VALUES('local','codex/` + first + `','codex','t1','Before the rewind',1,2,2);
		INSERT INTO sightings(machine,conv_key,kind,terminal,title,first_seen_at,last_seen_at)
			VALUES('local','codex/` + first + `_` + sessionID(2) + `','codex','t1','Seen',3,4)`)
	check(t, err)
	c, _ := connectWelcome(t, f)
	for i, up := range []bool{true, false} {
		f.fake.Up = up
		send(t, c, map[string]any{"t": "history.query", "id": strconv.Itoa(i)})
		rows := get[[]historyRow](until(t, c, "history.page"), "rows")
		if len(rows) != 1 || rows[0].Key != "codex/"+first+"_"+sessionID(2) || !rows[0].Open || rows[0].Live != up {
			t.Fatalf("linked %v: %+v", up, rows)
		}
	}
}

// In a conversation read from its file, a message sent with files has them in the
// place of noclip's note about them, each with an address for the device that asks,
// and an agent's message says whose it is. Both also come while the file grows.
func TestPastMessages(t *testing.T) {
	f := newAPI(t)
	home, run := t.TempDir(), t.TempDir()
	check(t, os.Chmod(run, 0o700))
	check(t, f.s.Store.InstallBoxes())
	m, err := boxes.LockRuntime(run)
	check(t, err)
	t.Cleanup(func() { m.Close() })
	check(t, m.Attach(f.s.Store))
	computer := history.New(home)
	computer.Mark(m.MarkFile)
	f.fake.Up, f.s.Local = false, computer
	exec := func(q string, args ...any) {
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	hostAgent(exec, "/home/u", sessionID(9))
	sent := func(n int, source string) string {
		exec(`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha,line_id,line_version,line_bytes)
			VALUES('host',?,?,'send/'||?,'j-1','message','dispatched',zeroblob(32),?,'1',1)`, n, source, n, sessionID(n))
		return sessionID(n)
	}
	const last, most = 80, 8 // messages, and files of one
	ids := []string{sent(1, "agent:a-2")}
	for n := 2; n < last; n++ {
		ids = append(ids, sent(n, "dev_other"))
		for i := range most {
			if n > 3 || i == 0 {
				exec(`INSERT INTO send_files VALUES('host','dev_other','send/'||?,?,'blb_aaaaaaaaaaaaaaaa','aa.png','image/png',5,3,4)`, n, i)
			}
		}
	}
	path := filepath.Join(home, ".claude/projects/-w", sessionID(1)+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0o700))
	add := func(id, text string) {
		row, err := json.Marshal(map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": text}})
		check(t, err)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		check(t, err)
		_, err = file.Write(append(row, '\n'))
		check(t, errors.Join(err, file.Close()))
	}
	note := transcript.AttachedNote + ", saved on this computer. Read them first:\n> /home/u/attached/blb_aaaaaaaaaaaaaaaa/aa.png"
	const heading = "[noclip] Not from the user. From another agent, a-2. Its message is every line that starts with >:\n\n> "
	add(ids[1], "Look <here>\n\n"+note)
	add(ids[0], heading+"Done.")
	c, _ := connectWelcome(t, f)
	c.SetReadLimit(1 << 20)
	is := func(page map[string]json.RawMessage, want ...string) {
		t.Helper()
		var got []string
		for _, e := range get[[]struct {
			Text  string
			From  transcript.From
			Files []transcript.File
		}](page, "events") {
			said := e.From.Agent + ": " + e.Text
			for _, file := range e.Files {
				if !strings.HasPrefix(file.URL, "/v1/blob/"+file.Blob+"?t=") || file.Media != "image/png" || file.Bytes != 5 || file.Width != 3 || file.Height != 4 {
					t.Errorf("file %+v", file)
				}
				said += " " + file.Name
			}
			got = append(got, said)
		}
		if !slices.Equal(got, want) {
			t.Errorf("shows %q, want %q", got, want)
		}
	}
	open := map[string]any{"t": "conv.open", "id": "1", "m": "local", "key": "claude/" + sessionID(1)}
	send(t, c, open)
	is(until(t, c, "conv.page"), ": Look <here> aa.png", "a-2: Done.")
	add(ids[2], note) // while it's open
	news := until(t, c, "conv.events")
	for string(news["events"]) == "[]" {
		news = until(t, c, "conv.events")
	}
	is(news, ":  aa.png")

	// The addresses count in the size of a page.
	for _, id := range ids[3:] {
		add(id, note)
	}
	open["id"], open["budget"] = "2", map[string]int{"turns": last, "bytes": 60 << 10}
	send(t, c, open)
	page := until(t, c, "conv.page")
	whole, err := json.Marshal(page)
	check(t, err)
	if n := len(get[[]json.RawMessage](page, "events")); n < 10 || n >= last-1 || len(whole) > 64<<10 {
		t.Errorf("%d events in %d bytes", n, len(whole))
	}
}

func cmpTitle(r historyRow) string {
	if r.Label != "" {
		return r.Label
	}
	return r.Title
}

// The host's Codex agents have their rows as Claude Code's do, also one that was
// rewound, whose file and terminal have the stretch in their key.
func TestHistoryOfHostCodexAgents(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files, f.s.Boxes = computer, computer, &Boxes{}
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	stretch := sessionID(2) + "_" + sessionID(7)
	for minute, id := range []string{sessionID(1), stretch, sessionID(3)} {
		path := filepath.Join(home, ".codex/sessions/2026/12/24/rollout-2026-12-24T10-00-00-"+id+".jsonl")
		check(t, os.MkdirAll(filepath.Dir(path), 0o700))
		check(t, os.WriteFile(path, []byte(`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Asked `+id[:8]+`"}]}}`+"\n"), 0o600))
		at := time.UnixMilli(int64(minute) * 60000)
		check(t, os.Chtimes(path, at, at))
	}
	exec(`DELETE FROM sightings`)
	hostAgent(exec, home, sessionID(9))
	for i, session := range []string{sessionID(1), sessionID(2)} {
		agent, job := fmt.Sprint("a-c", i), fmt.Sprint("j-c", i)
		exec(`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,outcome)
			VALUES('host','i',?,?,'agent','device',?,?,'codex',1,?,'notStarted')`, i+2, job, job, agent, session)
		exec(`INSERT INTO agent_starts(box,job,operation,folder,mode,model,starter,stock_version) VALUES('host',?,'create',?,'m','m','owner',1)`, job, home+"/src")
		exec(`INSERT INTO box_drivers(box,agent,job,harness,name,session,disposition) VALUES('host',?,?,'codex',?,?,'ended')`, agent, job, "Codex "+strconv.Itoa(i), session)
	}
	// The rewound one was opened in a terminal, which has ended.
	exec(`INSERT INTO sightings(machine,conv_key,kind,terminal,title,first_seen_at,last_seen_at,ended_at)
		VALUES('local',?,'codex','t1','In a terminal',1,2,2)`, "codex/"+stretch)
	c, _ := connectWelcome(t, f)
	asked := 0
	rows := func() (out []string) {
		t.Helper()
		asked++
		send(t, c, map[string]any{"t": "history.query", "id": fmt.Sprint("h", asked), "kind": "codex"})
		for _, r := range get[[]historyRow](until(t, c, "history.page"), "rows") {
			out = append(out, fmt.Sprintf("%s %s %s %s %s at=%d", r.M, strings.TrimPrefix(r.Key, "codex/"), r.Term, cmpTitle(r), r.Cwd, r.LastSeenAt/60000))
			if r.Continue != nil {
				t.Errorf("%+v", r)
			}
		}
		return out
	}
	want := []string{
		"local " + sessionID(3) + "  Asked 00000003  at=2",
		"box:host " + sessionID(2) + " a-c1 Codex 1 ~/src at=1",
		"box:host " + sessionID(1) + " a-c0 Codex 0 ~/src at=0",
	}
	for _, up := range []bool{false, true} {
		f.fake.Up = up
		if got := rows(); !slices.Equal(got, want) {
			t.Errorf("linked %v: %q", up, got)
		}
	}
	// While the terminal runs it, the row is the terminal's.
	exec(`UPDATE sightings SET ended_at=NULL`)
	want[1] = "local " + stretch + " t1 In a terminal  at=1"
	if got := rows(); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	// Without the files, what terminals showed is asked for in one go.
	f.s.Files = nil
	exec(`UPDATE sightings SET ended_at=3`)
	if got := rows(); len(got) != 2 || strings.Contains(strings.Join(got, "\n"), "local") {
		t.Errorf("%q", got)
	}
}

// A host agent's conversation is listed and found under the name it was given.
func TestHistoryShowsAGivenName(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files, f.s.Boxes = computer, computer, &Boxes{}
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	onDisk(t, home, 3, 30)
	hostAgent(exec, home, sessionID(3))
	exec(`INSERT INTO agent_names(box,agent,name,by) VALUES('host','a-1','Login work','user')`)
	c, _ := connectWelcome(t, f)
	send(t, c, map[string]any{"t": "history.query", "id": "h", "q": "login"})
	rows := get[[]historyRow](until(t, c, "history.page"), "rows")
	if len(rows) != 1 || rows[0].Label != "Login work" {
		t.Errorf("%+v", rows)
	}
}

// Each agent that the user removed from the list has a row that names it, with a conversation or
// without, and none has two. Those that are in the list have none for it, but a host agent's
// conversation has its row as before.
func TestHistoryOfRemovedAgents(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files, f.s.Boxes = computer, computer, &Boxes{}
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	exec(`DELETE FROM sightings`)
	onDisk(t, home, 3, 30)
	hostAgent(exec, home, sessionID(3))
	agent := func(box, term, state, session string, since int64, removed bool) hub.Agent {
		a := hub.Agent{M: "box:" + box, Term: term, Box: &hub.BoxRef{Box: box, Agent: term}, Kind: "agy", Name: "Name " + term, Cwd: "~/work",
			Driver: &hub.Driver{Run: "j", State: state, StartedAt: 60000}, Since: since * 60000, Removed: removed}
		if session != "" {
			a.Conv = &hub.Conv{Key: session, Liveness: "exited"}
		}
		return a
	}
	f.s.State.Box(hub.Box{Box: launch.HostID, Phase: "running"})
	f.s.State.Box(hub.Box{Box: "b-1", Phase: "stopped"})
	f.s.State.BoxAgents(launch.HostID, []hub.Agent{
		agent(launch.HostID, "a-1", "stopped", "claude/"+sessionID(3), 40, true),
		agent(launch.HostID, "a-2", "stopped", "agy/"+sessionID(4), 20, true),
		agent(launch.HostID, "a-3", "failed", "", 0, true),
		agent(launch.HostID, "a-4", "failed", "", 0, true),
		agent(launch.HostID, "a-5", "stopped", "agy/"+sessionID(5), 50, false),
	})
	f.s.State.BoxAgents("b-1", []hub.Agent{agent("b-1", "a-6", "stopped", "claude/"+sessionID(6), 25, true)})
	c, _ := connectWelcome(t, f)
	asked := 0
	rows := func(q map[string]any) (out []string) {
		t.Helper()
		for next := "-"; next != ""; {
			asked++
			q["t"], q["id"] = "history.query", fmt.Sprint("h", asked)
			if next != "-" {
				q["before"] = next
			}
			send(t, c, q)
			page := until(t, c, "history.page")
			for _, r := range get[[]historyRow](page, "rows") {
				if r.Live || r.Open != (r.Key != "") || r.EndedAt == nil || r.Continue != nil {
					t.Errorf("%+v", r)
				}
				out = append(out, fmt.Sprintf("%s %s %s %s %s at=%d", r.M, r.Term, r.Key, r.Label, r.Cwd, r.LastSeenAt/60000))
			}
			next = get[string](page, "next")
		}
		return out
	}
	want := []string{
		"box:host a-1 claude/" + sessionID(3) + " Helper ~/src at=30",
		"box:b-1 a-6 claude/" + sessionID(6) + " Name a-6 ~/work at=25",
		"box:host a-2 agy/" + sessionID(4) + " Name a-2 ~/work at=20",
		"box:host a-3  Name a-3 ~/work at=1",
		"box:host a-4  Name a-4 ~/work at=1",
	}
	if got := rows(map[string]any{}); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if got := rows(map[string]any{"limit": 1}); !slices.Equal(got, want) {
		t.Errorf("one by one: %q", got)
	}
	if got := rows(map[string]any{"q": "name a-3"}); !slices.Equal(got, want[3:4]) {
		t.Errorf("found: %q", got)
	}
	if got := rows(map[string]any{"q": home + "/work"}); !slices.Equal(got, want[2:]) {
		t.Errorf("found by the full folder: %q", got)
	}
	if got := rows(map[string]any{"q": "~/work"}); !slices.Equal(got, want[1:]) {
		t.Errorf("found by the folder as it's shown: %q", got)
	}
}
