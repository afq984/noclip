package api

import (
	"crypto/sha256"
	"encoding/binary"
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

	"github.com/afq984/noclip/internal/hub"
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

// In a conversation read from its file, a message that was sent with files has them in
// the place of noclip's note about them, unless the page would get too long.
func TestFilesOfPastMessages(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	f.fake.Up, f.s.Local = false, history.New(home)
	const one, two = "blb_aaaaaaaaaaaaaaaa", "blb_bbbbbbbbbbbbbbbb"
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	hostAgent(exec, "/home/u", sessionID(9))
	for n, words := range []string{"Look <here>", ""} { // as the hub saves the two that it sent
		sum := sha256.New()
		for _, field := range []string{"text", "", words} {
			sum.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
			sum.Write([]byte(field))
		}
		exec(`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha,line_id,line_version,line_bytes)
			VALUES('host',?,'dev_other','send/'||?,'j-1','message','dispatched',?,?,'1',1)`, n+1, n, sum.Sum(nil), sessionID(n+1))
		for i, id := range []string{one, two} {
			exec(`INSERT INTO send_files VALUES('host','dev_other','send/'||?,?,?,?,'image/png',5,3,4)`, n, i, id, id[4:6]+".png")
		}
	}
	note := transcript.AttachedNote + ", saved on this computer. Read them first:\n> /home/u/attached/" + one + "/aa.png\n> /home/u/attached/" + two + "/bb.png"
	path := filepath.Join(home, ".claude/projects/-w", sessionID(1)+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0o700))
	add := func(text string) {
		row, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
		check(t, err)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		check(t, err)
		_, err = file.Write(append(row, '\n'))
		check(t, errors.Join(err, file.Close()))
	}
	add("Look <here>\n\n" + note)
	add("Not at the end: " + note)
	add("What's this?\n\n" + note) // it never went out with files
	c, _ := connectWelcome(t, f)
	is := func(page map[string]json.RawMessage, want ...string) {
		t.Helper()
		var got []string
		for _, e := range get[[]struct {
			Text  string
			Files []transcript.File
		}](page, "events") {
			said, _, noted := strings.Cut(e.Text, "[noclip]")
			for _, file := range e.Files {
				if !strings.HasPrefix(file.URL, "/v1/blob/"+file.Blob+"?t=") || file.Media != "image/png" || file.Bytes != 5 || file.Width != 3 || file.Height != 4 {
					t.Errorf("file %+v", file)
				}
				said += " " + file.Name
			}
			got = append(got, fmt.Sprint(said, " ", noted))
		}
		if !slices.Equal(got, want) {
			t.Errorf("shows %q, want %q", got, want)
		}
	}
	key := "claude/" + sessionID(1)
	send(t, c, map[string]any{"t": "conv.open", "id": "1", "m": "local", "key": key})
	is(until(t, c, "conv.page"), "Look <here> aa.png bb.png false", "Not at the end:  true", "What's this?\n\n true")
	add(note) // while it's open
	news := until(t, c, "conv.events")
	for string(news["events"]) == "[]" {
		news = until(t, c, "conv.events")
	}
	is(news, " aa.png bb.png false")

	// Where only one of two fits, the second message keeps its note. An agent's words
	// are left alone.
	x := &connection{s: f.s, ctx: t.Context(), device: "dev_phone"}
	size := func(page map[string]json.RawMessage) int {
		whole, err := json.Marshal(page)
		check(t, err)
		return len(whole)
	}
	page := func(kinds ...string) map[string]json.RawMessage {
		var events []map[string]string
		for _, kind := range kinds {
			events = append(events, map[string]string{"kind": kind, "text": note})
		}
		raw, err := json.Marshal(events)
		check(t, err)
		return map[string]json.RawMessage{"events": raw}
	}
	single, all := page("user"), page("text", "user", "user")
	grown := -size(single)
	x.showFiles(single, 1<<20)
	grown += size(single)
	limit := size(all) + grown*3/2
	x.showFiles(all, limit)
	is(all, " true", " aa.png bb.png false", " true")
	if size(all) > limit {
		t.Errorf("%d bytes, over %d", size(all), limit)
	}

	// A message with comments shows them beside the user's words.
	said := "Fix it\n\n1 comment on files. " + transcript.CommentsNote + "\n\n1. /a, line 1"
	sum := sha256.Sum256([]byte(said))
	exec(`INSERT INTO send_comments VALUES('host','dev_other','send/c',?,'Fix it','[{"path":"/a","line":1,"text":"why"}]')`, sum[:])
	raw, err := json.Marshal([]map[string]string{{"kind": "user", "text": said}})
	check(t, err)
	commented := map[string]json.RawMessage{"events": raw}
	x.showFiles(commented, 1<<20)
	got := get[[]struct {
		Text     string
		Comments []transcript.Comment
	}](commented, "events")
	if got[0].Text != "Fix it" || len(got[0].Comments) != 1 || got[0].Comments[0].Text != "why" {
		t.Errorf("%+v", got)
	}
}

func cmpTitle(r historyRow) string {
	if r.Label != "" {
		return r.Label
	}
	return r.Title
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
