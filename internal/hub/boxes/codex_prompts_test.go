package boxes

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/transcript"
)

// A Codex agent gets its messages one at a time, each between two turns and with its text
// whole: its starter's first one, the user's and another agent's. A restart of the hub in
// a turn sends none twice or early, and one that Codex refuses doesn't hold up the next.
func TestCodexPrompts(t *testing.T) {
	noneLost(t)
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	f.agent(t, id, "a", idles)
	f.ready(t, id, "a")
	i := codexIntent(t, "x", map[string]string{"thread": thread1,
		"says-prompt": codexTurn(thread1, "one", "inProgress"), "until-prompt": "", "ends-prompt": codexTurn(thread1, "one", "completed"),
		"fails-prompt2": "", "says-prompt3": codexTurn(thread1, "three", "inProgress") + codexTurn(thread1, "three", "completed"), "later-prompt4": ""})
	dir := i.Requested.Folder
	first := StartMessage{RID: randomRID(), Text: "Why is a <b> \"red\"?\n\nLook \u2028 here"}
	i.Source, i.Message = agentSource+"a", first.digest()
	by := AgentRequest{Box: id, Agent: "a", Run: f.childOf(t, id, "a").Job}
	_, err := f.opened(t, id).startCodex(t.Context(), i, messaging{}, startIn{first: first, asked: &asked{by, heading("the agent that started you", "a", ""), ""}})
	check(t, err)
	f.m.Wake(id)
	heard := []string{heading("the agent that started you", "a", "") + quote(first.Text)}
	hears := func(n int) {
		t.Helper()
		until(t, fmt.Sprint(n, " prompts"), func() bool { return strings.Count(codexSent(t, dir), "turn/start") >= n })
		f.m.Wake(id)
		f.quiet(id, "x")
		if got := codexHeard(t, dir); !slices.Equal(got, heard[:n]) {
			t.Fatalf("heard %q, want %q", got, heard[:n])
		}
	}
	hears(1)

	run := f.childOf(t, id, "x").Job
	sends := func(text string) string {
		t.Helper()
		s := Send{Device: "device", RID: randomRID(), Box: id, Agent: "x", Run: run, Kind: "text", Text: text}
		if got, err := f.m.Send(t.Context(), s, 1000, 10); err != nil || got.State != "queued" {
			t.Fatalf("%+v (%v)", got, err)
		}
		heard = append(heard, text)
		return s.RID
	}
	reads := func(rid, state, outcome string) {
		t.Helper()
		until(t, state+" "+outcome, func() bool { s := f.appSays(t, "device")[rid]; return s.State == state && s.Outcome == outcome })
	}
	asks := func(text string) {
		t.Helper()
		by.Key, by.To, by.Text = text, "x", text
		if _, err := f.m.SaveAgentRequest(t.Context(), f.s, by, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		heard = append(heard, heading("the agent that started you", "a", "")+quote(text))
	}
	refused := sends("/model big")
	asks("Say <it>.")
	unanswered := sends("/clear")
	asks("Last.")
	hears(1)
	f.hub(t)
	f.hear()
	f.opened(t, id)
	hears(1)
	reads(refused, "queued", "")

	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	hears(4) // the fourth waits for its answer, and may begin a turn
	reads(refused, "done", "failed")
	check(t, os.WriteFile(dir+"/go-prompt4", nil, 0600))
	reads(unanswered, "done", "delivered")
	hears(4)
	for _, table := range []string{"agent_choices", "agent_clears"} { // what Claude Code makes of such messages
		if n := count(t, f.db, table); n != 0 {
			t.Error(n, "rows in", table)
		}
	}
	f.stopAgent(t, id, "x")
	f.ended(t, id, "x")
	var saved inputLine
	check(t, f.db.DB.QueryRow("SELECT body,line_version FROM box_requests WHERE request_key GLOB 'notice/undelivered/*'").Scan(&saved.Body, &saved.LineVersion))
	if said := saved.heldText(); !strings.HasSuffix(said, "\n\n"+quote("Last.")) {
		t.Errorf("its sender hears %q", said)
	}
	if n := len(codexHeard(t, dir)); n != 4 {
		t.Error("heard", n)
	}
}

// holdFor saves a message for an agent, as a later hub does, and returns its rid.
func (f *fixture) holdFor(t *testing.T, k child, agent, text string) (rid string) {
	t.Helper()
	s := boxSend{Device: "device", RID: randomRID(), Box: k.Box, Agent: agent, Kind: "text", Run: k.Job, Text: text}
	line, err := s.lineFor("codex")
	check(t, err)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		_, err := saveSend(t.Context(), c, s, k, "", line)
		return err
	}))
	return s.RID
}

// reserves makes the message that an agent has on hold its next write, without writing it.
func (f *fixture) reserves(t *testing.T, k child) input {
	t.Helper()
	all, err := f.inputs(t.Context(), " WHERE r.box=? AND r.job=? AND r.state='held'", k.Box, k.Job)
	check(t, err)
	if len(all) != 1 {
		t.Fatalf("holds %+v", all)
	}
	w, send, err := f.dispatchHeld(t.Context(), all[0])
	if err != nil || !send {
		t.Fatal(send, err)
	}
	return w
}

// A hub leaves Codex agents at every point of a turn. The next one tells the user what
// became of each message, goes on with each turn and keeps what there is to resume, while
// a Claude Code agent in their box works.
func TestCodexTurnCut(t *testing.T) {
	noneLost(t)
	grace := stopGrace
	stopGrace = time.Second
	t.Cleanup(func() { stopGrace = grace })
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	other := f.agent(t, id, "a", `wait one; say 1; `+idles)
	f.ready(t, id, "a")
	begins := codexTurn(thread1, "one", "inProgress")
	ends := codexTurn(thread1, "one", "completed")
	const text = "Why is \"it\" <red>?"
	// What an agent has beside its thread, and how it and its message read then: under a
	// hub that ends, under the next one, and once the agent is stopped.
	agents := map[string]struct {
		files               map[string]string
		then, stopped, turn string
	}{
		"held":       {nil, "working delivered", "delivered", "one"},
		"unwritten":  {nil, "working delivered", "delivered", "one"},
		"unsettled":  {map[string]string{"says-prompt": begins}, "working delivered", "delivered", "one"},
		"unanswered": {map[string]string{"later-prompt": "", "says-prompt": begins}, "working delivered", "delivered", "one"},
		"accepted":   {map[string]string{"then-prompt": "", "says-prompt": begins}, "working delivered", "delivered", "one"},
		"beginning":  {map[string]string{"then-prompt": "", "says-prompt": begins}, "working delivered", "delivered", "one"},
		"working":    {map[string]string{"says-prompt": begins}, "working delivered", "delivered", "one"},
		"declined":   {map[string]string{"fails-prompt": ""}, "idle failed", "failed", ""},
		"done":       {map[string]string{"says-prompt": begins + ends}, "idle delivered", "delivered", ""},
		"unread":     {map[string]string{"later-prompt": "", "says-prompt": begins + ends}, "idle delivered", "delivered", ""},
	}
	r := f.opened(t, id)
	by := &asked{AgentRequest{Box: id, Agent: "a", Run: f.childOf(t, id, "a").Job}, "", ""}
	dirs, rids, kids := map[string]string{}, map[string]string{}, map[string]child{}
	for name, a := range agents {
		i := codexIntent(t, name, a.files)
		dirs[name] = i.Requested.Folder
		thread := thread1[:len(thread1)-2] + fmt.Sprintf("%02d", 10+len(dirs))
		for file, says := range a.files { // about its own thread
			check(t, os.WriteFile(dirs[name]+"/"+file, []byte(strings.ReplaceAll(says, thread1, thread)), 0600))
		}
		check(t, os.WriteFile(dirs[name]+"/thread", []byte(thread), 0600))
		_, err := r.startCodex(t.Context(), i, messaging{}, startIn{asked: by})
		check(t, err)
		f.m.Wake(id)
	}
	reads := func(name string) string {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, id, name)
		check(t, err)
		s := f.appSays(t, "device")[rids[name]]
		if s.State != "done" {
			return a.Status + " " + s.State
		}
		return a.Status + " " + s.Outcome
	}
	for name, a := range agents {
		f.ready(t, id, name)
		kids[name] = f.childOf(t, id, name)
		if name == "held" || name == "unwritten" {
			continue
		}
		rids[name] = f.holdFor(t, kids[name], name, text)
		f.m.Wake(id)
		until(t, name+" to be sent it", func() (sent bool) {
			check(t, f.db.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM box_inputs WHERE request_key=? AND outcome='written')", "send/"+rids[name]).Scan(&sent))
			return sent
		})
		if _, waits := a.files["later-prompt"]; !waits {
			until(t, name, func() bool { return reads(name) == a.then })
		}
	}

	turn := func() string {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, id, "beginning")
		check(t, err)
		return a.Turn
	}
	called := turn()

	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("shutdown left a box call behind")
	}
	f.m = nil
	for _, name := range []string{"held", "unwritten"} {
		rids[name] = f.holdFor(t, kids[name], name, text)
	}
	f.reserves(t, kids["unwritten"])
	f.exec(t, "UPDATE box_inputs SET outcome='pending' WHERE request_key=?", "send/"+rids["unsettled"])
	f.exec(t, "UPDATE box_requests SET body=CAST(printf('%.*c',line_bytes-1,'x')||char(10) AS BLOB) WHERE request_key=?", "send/"+rids["unsettled"])
	check(t, os.WriteFile(dirs["unread"]+"/go-prompt", nil, 0600))

	f.hub(t)
	f.hear()
	r = f.opened(t, id)
	check(t, os.WriteFile(other+"/one", nil, 0600))
	until(t, "the other agent", func() bool { return slices.Contains(f.told(id, "a"), `{"type":"assistant","n":"1"}`+"\n") })
	check(t, os.WriteFile(dirs["unanswered"]+"/go-prompt", nil, 0600))
	check(t, os.WriteFile(dirs["beginning"]+"/go-prompt", nil, 0600))
	until(t, "the turn to begin", func() (begun bool) {
		check(t, f.db.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM box_events WHERE kind='turn' AND process=?)", kids["beginning"].Process).Scan(&begun))
		return begun
	})
	if now := turn(); now != called || strings.HasSuffix(now, "-0") { // the app has it for an Interrupt
		t.Errorf("the turn called %s is called %s once it begins", called, now)
	}
	for name, a := range agents {
		until(t, name+" to read "+a.then, func() bool { return reads(name) == a.then })
		if got := codexSent(t, dirs[name]); got != upTo["thread"]+" turn/start" {
			t.Errorf("%s was sent %s", name, got)
		}
	}
	for name, want := range map[string]Turns{"done": {User: true, Succeeded: true, Last: "done"}, "working": {OpenUser: true, Last: "done"},
		"accepted": {OpenUser: true, Last: "done"}, "declined": {Last: "done"}} {
		if got, err := ReadTurns(t.Context(), f.db, id, kids[name].Job, 1); err != nil || got != want {
			t.Errorf("%s: its turns %+v (%v), want %+v", name, got, err, want)
		}
	}
	// The user's own turns are no news to the agent that started these.
	var told int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE request_key GLOB 'notice/*'").Scan(&told))
	if told != 0 {
		t.Error(told, "notices")
	}

	for name := range agents {
		f.stopAgent(t, id, name)
	}
	for name, a := range agents {
		f.ended(t, id, name)
		d, err := f.loadDriver(t.Context(), id, name)
		if err != nil || d.ResumeJob != kids[name].Job || d.ResumeTurn != a.turn {
			t.Errorf("%s: left %+v (%v), want its turn %q", name, d, err, a.turn)
		}
		if got := strings.TrimPrefix(reads(name), "unknown "); got != a.stopped {
			t.Errorf("%s: its message reads %s, want %s", name, got, a.stopped)
		}
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// A box isn't retired unless each run in it leaves what there is to resume.
func TestCodexRetired(t *testing.T) {
	p := newCodexPeer(t, "attach", thread1)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.writes(t, p.k, codexTurn(thread1, "one", "inProgress"))
	p.exec(t, "CREATE TRIGGER skip BEFORE UPDATE OF resume_job ON box_drivers BEGIN SELECT RAISE(IGNORE); END")
	refused(t, "a run that ends without it", p.ended(t.Context(), p.b, "stopped", false))
	p.reads(t, p.k, thread1, "one", "")
	p.exec(t, "DROP TRIGGER skip")
	check(t, p.ended(t.Context(), p.b, "stopped", false))
	d, err := p.loadDriver(t.Context(), p.b.ID, "x"+thread1)
	if err != nil || d.Disposition != "ended" || d.ResumeJob != p.k.Job || d.ResumeTurn != "one" {
		t.Errorf("leaves %+v (%v)", d, err)
	}
}

// What is on hold for a Codex agent is read as its text, also if it is the line that a
// box didn't take.
func TestHeldText(t *testing.T) {
	const text = "a \"b\" <c>\nd"
	s := boxSend{Device: "device", RID: testRID(1), Box: "b", Text: text}
	for _, harness := range []string{"claude", "codex"} {
		line, err := s.lineFor(harness)
		check(t, err)
		if got := line.heldText(); got != text {
			t.Errorf("%s: %q reads %q", harness, line.Body, got)
		}
	}
	line, err := codexLine(codex.PromptLine(firstLine, thread1, text, nil, "", ""))
	check(t, err)
	if got := line.heldText(); got != text {
		t.Errorf("%q reads %q", line.Body, got)
	}
	if line, err = codexLine(codex.InitializeLine(firstLine)); err != nil || line.heldText() != "" {
		t.Errorf("%q reads %q (%v)", line.Body, line.heldText(), err)
	}
}

// A /clear is one for Claude Code alone. To Codex it is text, on hold and as the line that a
// box didn't take.
func TestClears(t *testing.T) {
	held := func(harness, text string) inputLine {
		line, err := heldLine(harness, firstLine, text)
		check(t, err)
		return line
	}
	sent, err := codexLine(codex.PromptLine(firstLine, thread1, "/clear", nil, "", ""))
	check(t, err)
	for _, x := range []struct {
		line inputLine
		want bool
	}{{held("claude", "/clear old one"), true}, {held("claude", "no /clear"), false}, {held("codex", "/clear"), false}, {sent, false}} {
		if got := (input{inputLine: x.line}).clears(); got != x.want {
			t.Errorf("%s: %v", x.line.Body, got)
		}
	}
}

// What the user attaches to a message for a Codex agent is named under the words, as for a
// Claude Code agent. It has Codex's own commands, though it has listed none.
func TestCodexFiles(t *testing.T) {
	withCodex(t)
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	turn := func(n string) string { return codexTurn(thread1, n, "inProgress") + codexTurn(thread1, n, "completed") }
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "says-prompt": turn("one"), "says-prompt2": turn("two"), "says-prompt3": turn("three")}).Requested.Folder
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "k", Box: launch.HostID, Harness: "codex", Folder: dir, Name: "helper",
		Message: StartMessage{RID: randomRID(), Text: "first", Blocks: string(blocksOf(f.upload(t, "dev_phone", "a.png", "x")))}})
	check(t, err)
	f.ready(t, launch.HostID, a.Agent)
	comments, _ := json.Marshal([]transcript.Comment{{Path: "/f", Line: 1, Lines: []string{"x"}, SeenAt: 1, Text: "why?"}})
	for _, s := range []Send{{Text: "look", Blocks: blocksOf(f.upload(t, "dev_phone", "b.png", "y"))}, {Text: "see", Comments: comments}} {
		s.Device, s.RID, s.Box, s.Agent, s.Kind, s.Run = "dev_phone", randomRID(), launch.HostID, a.Agent, "text", a.Run
		_, err := f.m.Send(t.Context(), s, 1<<10, 8)
		check(t, err)
	}
	var heard []string
	until(t, "three prompts", func() bool { heard = codexHeard(t, dir); return len(heard) == 3 })
	for i, want := range [][]string{{"first\n", "/a.png"}, {"look\n", "/b.png"}, {"see\n", "why?"}} {
		if !strings.HasPrefix(heard[i], want[0]) || !strings.Contains(heard[i], want[1]) {
			t.Errorf("heard %q, want %q", heard[i], want)
		}
	}
	if list, err := f.m.AgentCommands(t.Context(), launch.HostID, a.Agent); err != nil || len(list) != 2 || list[0].Name != "compact" || !list[0].Bare || list[1].Name != "review" {
		t.Error("it has the commands", list, err)
	}
}
