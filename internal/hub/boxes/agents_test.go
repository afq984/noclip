package boxes

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

// What the records hold of one attempt, and what the app is told of it.
func TestAgents(t *testing.T) {
	process := func(set string) string { return "UPDATE box_processes SET " + set }
	ready := process("startup='ready'")
	ended := "UPDATE box_drivers SET disposition='ended'"
	target := "UPDATE box_drivers SET resume_job=job"
	fault := func(code string) string {
		return `INSERT INTO box_stream_ranges SELECT box,instance,process,'stdout','fault',0,NULL,'` + code + `','text from the box' FROM box_processes`
	}
	for _, c := range []struct {
		name          string
		queries       []string
		state, reason string
		resume        bool
		outcome       string
		interrupted   string
		live          string
		status        string
	}{
		{name: "not ready yet", queries: []string{process("startup='waiting'")}, state: "initializing"},
		{name: "ready", queries: []string{ready}, state: "live", status: "idle"},
		{name: "no answer yet", queries: []string{"UPDATE box_drivers SET disposition='starting'"}, state: "starting"},
		{name: "the box can't tell", queries: []string{"UPDATE box_drivers SET disposition='unknown'"}, state: "unconfirmed", reason: "start_unconfirmed"},
		{name: "exit unknown", queries: []string{ready, process("exit_unknown=1")}, state: "unconfirmed", reason: "exit_unknown"},
		{name: "input closing", queries: []string{ready, process("input_state='closing'")}, state: "stopping"},
		{name: "input closed", queries: []string{ready, process("input_state='closed'")}, state: "stopping"},
		{name: "exited, not cleaned up", queries: []string{ready, process("exit_code=0")}, state: "stopping"},
		{name: "a fault", queries: []string{ready, fault("oversized")}, state: "live", reason: "output_unusable"},
		{name: "a gap", queries: []string{ready, fault("gap")}, state: "live", reason: "stalled"},
		{name: "a reset", queries: []string{ready, fault("reset")}, state: "live", reason: "session_moved"},
		{name: "another session", queries: []string{ready, fault("session_change")}, state: "live", reason: "session_moved"},
		{name: "a move after another fault", queries: []string{ready, process("bad_move=1"), fault("gap")}, state: "live", reason: "session_moved"},
		{name: "stopped", queries: []string{ready, ended, target}, state: "stopped", resume: true},
		{name: "stopped in a turn", queries: []string{ready, ended, target, "UPDATE box_drivers SET resume_turn='t'"}, state: "stopped", resume: true, outcome: "unknown", interrupted: "itself"},
		{name: "resume under way", queries: []string{target, "UPDATE box_drivers SET resume_turn='t', disposition='starting'"}, state: "starting", outcome: "unknown", interrupted: "itself"},
		{name: "never started", queries: []string{"DELETE FROM box_processes", ended, "UPDATE box_starts SET outcome='notStarted',process=NULL"}, state: "failed", reason: "start_failed"},
		{name: "never ready", queries: []string{process("startup='failed'"), ended}, state: "failed", reason: "init_failed"},
		{name: "ended while getting ready", queries: []string{process("startup='waiting'"), ended}, state: "failed", reason: "init_failed"},
		{name: "ended with the start unanswered", queries: []string{"DELETE FROM box_processes", ended, "UPDATE box_starts SET outcome='unknown',process=NULL"}, state: "failed", reason: "start_failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.live(t, "i")
			start := f.original(t, b, "a", "create", 1, 7)
			f.exec(t, "UPDATE box_starts SET folder='/work'")
			for _, q := range c.queries {
				f.exec(t, q)
			}
			got, bad, err := Agents(t.Context(), f.db, b.ID, untold)
			check(t, errors.Join(bad, err))
			c.live = map[string]string{"initializing": "pending", "starting": "pending", "live": "live", "stopping": "live",
				"unconfirmed": "stale", "stopped": "exited", "failed": "exited"}[c.state]
			if c.state == "live" && c.reason != "" && c.reason != "exit_unknown" { // followed no further
				c.outcome = "unknown"
			}
			want := hub.Agent{M: "box:" + b.ID, Term: "a", StartedBy: "original", Box: &hub.BoxRef{Box: b.ID, Agent: "a"},
				Kind: "claude", HarnessName: "Claude Code", Status: cmp.Or(c.status, "unknown"), Transcript: true, Cwd: "/work", Outcome: c.outcome, Interrupted: c.interrupted,
				Conv:   &hub.Conv{Key: "claude/" + start.Session, Liveness: c.live},
				Driver: &hub.Driver{State: c.state, Reason: c.reason, Run: start.Job, Resume: c.resume}}
			if len(got) == 1 {
				if got[0].Driver.StartedAt == 0 {
					t.Fatal("no start time")
				}
				want.Driver.StartedAt = got[0].Driver.StartedAt
			}
			if !reflect.DeepEqual(got, []hub.Agent{want}) {
				t.Fatalf("got %s, want %s", asJSON(got), asJSON(want))
			}
		})
	}
}

// The status follows what the reader saved of the agent's output. since and asOf
// are set only for a change the hub saw.
func TestAgentsStatus(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	var app hub.Agent
	read := func(status string, completions int64, turn, timed bool) {
		t.Helper()
		got, bad, err := Agents(t.Context(), p.db, p.b.ID, func(string, string) (hub.Agent, bool, bool) { return app, app.Term != "", false })
		check(t, errors.Join(bad, err))
		a := got[0]
		if a.Status != status || a.CompletionSeq != completions || (a.Turn != "") != turn || (a.Since != 0) != timed || a.AsOf != a.Since {
			t.Fatalf("got %s, want %s after %d, turn %v, timed %v", asJSON(a), status, completions, turn, timed)
		}
		if said := completions > 0; (a.SessionID != "") != said || a.Session != a.SessionID || said && a.Conv.Key != "claude/"+a.SessionID {
			t.Fatalf("after %d turns its session is told as %q, %q", completions, a.SessionID, a.Session)
		}
		if strings.Contains(a.Turn, secondLine) {
			t.Fatal("the harness's ID as the turn: ", a.Turn)
		}
		app = a
	}
	read("idle", 0, false, false)
	// noclip refuses a request for permission itself, so the user is never told of it.
	permit := func(q string) string {
		return `{"type":"control_request","request_id":"` + q + `","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"b"}}` + "\n"
	}
	p.feed(t, startedFrame)
	p.feed(t, permit("11111111-1111-4111-8111-111111111111"))
	read("working", 0, true, true)
	turn, since := app.Turn, app.Since
	app.Since, app.AsOf = since-5, since-5 // nothing changed: the times stay
	read("working", 0, true, true)
	if app.Since != since-5 || app.Turn != turn {
		t.Fatal(app.Since, since, app.Turn, turn)
	}
	p.feed(t, askFrame(firstLine, "one"))
	read("blocked", 0, true, true)
	p.feed(t, askFrame(secondLine, "two")+`{"type":"control_cancel_request","request_id":"`+firstLine+`"}`+"\n")
	read("blocked", 0, true, true)
	p.feed(t, `{"type":"control_cancel_request","request_id":"`+secondLine+`"}`+"\n")
	read("working", 0, true, true)
	p.feed(t, askFrame(firstLine, "again")+resultFrame)
	read("idle", 1, false, true)
	p.feed(t, permit("22222222-2222-4222-8222-222222222222")) // a subagent's, between turns
	read("idle", 1, false, true)
	p.feed(t, startedFrame)
	read("working", 1, true, true)
	if app.Turn == turn {
		t.Fatal("a new turn has the old handle")
	}
	p.exec(t, "UPDATE box_processes SET input_state='closing'") // it may still run its turn
	read("unknown", 1, true, true)
}

// Open questions are listed oldest first, each cut to its budget, those that
// don't fit only counted, and keep their date while they stay.
func TestAgentsQuestions(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	id := func(n int) string { return fmt.Sprintf("%08d-1111-4111-8111-111111111111", n) }
	ask := func(n int, tool string, input any) string {
		return string(asJSON(map[string]any{"type": "control_request", "request_id": id(n), "request": map[string]any{
			"subtype": "can_use_tool", "tool_name": tool, "tool_use_id": "u", "requires_user_interaction": true, "input": input}})) + "\n"
	}
	one := func(text string) any {
		return map[string]any{"questions": []any{map[string]any{"header": "Store", "question": text, "multiSelect": true,
			"options": []any{map[string]any{"label": "SQLite", "description": "One file"}, map[string]any{"label": "Files"}}}}}
	}
	var app hub.Agent
	read := func() hub.Agent {
		t.Helper()
		got, bad, err := Agents(t.Context(), p.db, p.b.ID, func(string, string) (hub.Agent, bool, bool) { return app, app.Term != "", false })
		check(t, errors.Join(bad, err))
		app = got[0]
		return app
	}
	read()
	p.feed(t, startedFrame+ask(1, "AskUserQuestion", one("Which store?")))
	a := read()
	want := []hub.QuestionPart{{Header: "Store", Question: "Which store?", Multiple: true,
		Options: []hub.QuestionChoice{{Label: "SQLite", Description: "One file"}, {Label: "Files"}}}}
	if a.Status != "blocked" || len(a.Questions) != 1 || a.Questions[0].Kind != "ask" || a.MoreQuestions != 0 || a.Questions[0].Clipped ||
		!reflect.DeepEqual(a.Questions[0].Parts, want) || strings.Contains(a.Questions[0].ID, id(1)) || a.Questions[0].Since == 0 {
		t.Fatal(string(asJSON(a)))
	}
	app.Questions[0].Since -= 5
	first := app.Questions[0]
	// Characters the encoder writes as six bytes, and ones of several bytes.
	long := strings.Repeat("<é界>", 2000)
	p.feed(t, ask(2, "ExitPlanMode", map[string]any{"plan": long})+ask(3, "AskUserQuestion", one(long))+
		ask(4, "AskUserQuestion", one(long))+ask(5, "AskUserQuestion", one("Short?")))
	a = read()
	if !reflect.DeepEqual(a.Questions[0], first) {
		t.Fatal("the first changed", string(asJSON(a.Questions[0])))
	}
	if len(a.Questions)+a.MoreQuestions != 5 || a.MoreQuestions == 0 || len(asJSON(a.Questions)) > 3072 || len(a.Questions) < 3 {
		t.Fatal(len(a.Questions), a.MoreQuestions, len(asJSON(a.Questions)))
	}
	if a.Questions[1].Kind != "plan" {
		t.Fatal(string(asJSON(a.Questions[1])))
	}
	for _, q := range a.Questions[1:3] {
		text := q.Parts[0].Question
		if !q.Clipped || len(asJSON(q)) > 1024 || len(asJSON(q)) < 800 || !strings.HasPrefix(long, text) || !utf8.ValidString(text) {
			t.Fatal(len(asJSON(q)), string(asJSON(q)))
		}
	}
	p.feed(t, `{"type":"control_cancel_request","request_id":"`+id(1)+`"}`+"\n")
	if a = read(); a.Questions[0].ID == first.ID || len(a.Questions)+a.MoreQuestions != 4 {
		t.Fatal(string(asJSON(a)))
	}
	p.exec(t, "UPDATE box_processes SET input_state='closing'") // it keeps them while its turn may run
	if a = read(); a.Status != "unknown" || len(a.Questions) == 0 {
		t.Fatal(string(asJSON(a)))
	}
	p.exec(t, "UPDATE box_drivers SET disposition='ended'")
	if a = read(); a.Questions != nil || a.MoreQuestions != 0 {
		t.Fatal(string(asJSON(a)))
	}
}

// The words come from the box: what a terminal would obey is made visible, and
// a question that is too long keeps its answers as long as they fit.
func TestQuestionWords(t *testing.T) {
	readTool := func(tool string, input any) hub.BoxQuestion {
		t.Helper()
		asked := claude.ReadAsked(asJSON(map[string]any{"tool_name": tool, "input": input}))
		q := fitQuestion(hub.BoxQuestion{ID: "q-1", Since: 1, Parts: questionParts(asked)})
		if len(asJSON(q)) > 1024 {
			t.Fatal("too big: ", len(asJSON(q)))
		}
		return q
	}
	read := func(input any) hub.BoxQuestion { return readTool("AskUserQuestion", input) }
	ask := func(header, question string, options ...hub.QuestionChoice) map[string]any {
		return map[string]any{"header": header, "question": question, "options": options}
	}
	all := func(parts ...map[string]any) any { return map[string]any{"questions": parts} }

	got := read(all(ask("h\x1b", "a\x00b\u202e", hub.QuestionChoice{Label: "l\x07", Description: "d\u200f"})))
	if want := []hub.QuestionPart{{Header: "h␛", Question: `a␀b\u202e`, Options: []hub.QuestionChoice{{Label: "l␇", Description: `d\u200f`}}}}; !reflect.DeepEqual(got.Parts, want) || got.Clipped {
		t.Fatalf("%q", got.Parts)
	}
	if q := read(map[string]any{}); !reflect.DeepEqual(q.Parts, []hub.QuestionPart{{Question: waits}}) {
		t.Fatalf("%q", q.Parts)
	}
	if q := readTool("Other", all(ask("h", "a"))); !reflect.DeepEqual(q.Parts, []hub.QuestionPart{{Question: waits}}) {
		t.Fatalf("%q", q.Parts)
	}
	for plan, want := range map[string]string{"do\x1b it": "do␛ it", "": ""} {
		if q := readTool("ExitPlanMode", map[string]any{"plan": plan}); !reflect.DeepEqual(q.Parts, []hub.QuestionPart{{Header: "Plan", Question: want}}) {
			t.Fatalf("%q", q.Parts)
		}
	}

	long := strings.Repeat("why ", 500)
	labels := []hub.QuestionChoice{{Label: "Yes", Description: long}, {Label: "No", Description: long}}
	bare := []hub.QuestionChoice{{Label: "Yes"}, {Label: "No"}}
	// The descriptions go first, and then nothing else need.
	q := read(all(ask("Store", "Which?", labels...)))
	if want := []hub.QuestionPart{{Header: "Store", Question: "Which?", Options: bare}}; !q.Clipped || !reflect.DeepEqual(q.Parts, want) {
		t.Fatalf("%q", q.Parts)
	}
	// Then the text, of the longest question first: both keep their answers.
	q = read(all(ask("One", "Short?", labels...), ask("Two", long, labels...)))
	if len(q.Parts) != 2 || q.Parts[0].Question != "Short?" || !strings.HasPrefix(long, q.Parts[1].Question) || len(q.Parts[1].Question) < 500 ||
		q.Parts[1].Header != "Two" || !reflect.DeepEqual(q.Parts[0].Options, bare) || !reflect.DeepEqual(q.Parts[1].Options, bare) || !q.Clipped {
		t.Fatalf("%q", q.Parts)
	}
	// Where the labels of all don't fit, questions go from the end, counted.
	var usual []hub.QuestionChoice
	for _, label := range []string{"Keep it in SQLite (recommended)", "One JSON file per box", "Only in the hub's memory", "Somewhere else: I'll say"} {
		usual = append(usual, hub.QuestionChoice{Label: label, Description: "what follows from it"})
	}
	var four []map[string]any
	for n := range 4 {
		four = append(four, ask(fmt.Sprintf("Choice %d", n), "Where should the hub keep what it has read of each agent?", usual...))
	}
	q = read(all(four...))
	if len(q.Parts) != 3 || q.MoreParts != 1 || !q.Clipped {
		t.Fatalf("%d parts, %d more: %s", len(q.Parts), q.MoreParts, asJSON(q))
	}
	for n, p := range q.Parts {
		if p.Header != fmt.Sprintf("Choice %d", n) || len(p.Options) != 4 || p.Options[3].Label != usual[3].Label || len(p.Question) < 30 {
			t.Fatalf("part %d: %q", n, p)
		}
	}
	q = read(all(ask("h", "First?", bare...), ask("", "Second?", hub.QuestionChoice{Label: long})))
	if want := []hub.QuestionPart{{Header: "h", Question: "First?", Options: bare}}; q.MoreParts != 1 || !reflect.DeepEqual(q.Parts, want) {
		t.Fatalf("%d more: %q", q.MoreParts, q.Parts)
	}
	// Labels of the first that don't fit beside any text leave its text alone.
	q = read(all(ask("h", "Which of these?", hub.QuestionChoice{Label: long}), ask("", "And?")))
	if want := []hub.QuestionPart{{Question: "Which of these?"}}; !q.Clipped || q.MoreParts != 1 || !reflect.DeepEqual(q.Parts, want) {
		t.Fatalf("%d more: %q", q.MoreParts, q.Parts)
	}
}

// The folder is told with the box's home as ~, and no other folder is.
func TestAgentsFolderUnderHome(t *testing.T) {
	f := newFixture(t)
	b := f.live(t, "i")
	f.original(t, b, "a", "create", 1, 7)
	for folder, want := range map[string]string{b.Home: "~", b.Home + "/src/api": "~/src/api", b.Home + "2/src": b.Home + "2/src",
		"/tmp/work": "/tmp/work"} {
		f.exec(t, "UPDATE box_starts SET folder='"+folder+"'")
		got, bad, err := Agents(t.Context(), f.db, b.ID, untold)
		check(t, errors.Join(bad, err))
		if got[0].Cwd != want {
			t.Errorf("%s told as %s, want %s", folder, got[0].Cwd, want)
		}
	}
}

// The count kept on the driver is the count of applied results, whatever is
// saved twice or rolled back.
func TestAgentsCompletionCount(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	count := func(want int) {
		t.Helper()
		var kept, fresh int
		check(t, p.db.DB.QueryRow(`SELECT d.completions,(SELECT count(*) FROM box_starts n JOIN box_events e
			USING(box,instance,process) WHERE n.box=d.box AND n.agent=d.agent AND e.kind='result' AND e.decision='applied')
			FROM box_drivers d WHERE d.box=?`, p.b.ID).Scan(&kept, &fresh))
		if kept != want || fresh != want {
			t.Fatalf("kept %d, counted %d, want %d", kept, fresh, want)
		}
	}
	p.feed(t, startedFrame)
	in, d := p.decode(t, resultFrame, "")
	check(t, p.commit(ctx, p.k, in, d))
	count(1)
	check(t, p.commit(ctx, p.k, in, d)) // the same output again
	p.restart(t)
	check(t, p.commit(ctx, p.k, in, d))
	count(1)
	const add = `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,version,payload,decision)
		SELECT box,instance,process,'stdout',1000000,0,'result','other',1,x'','applied' FROM box_processes`
	cut := errors.New("cut")
	if err := p.db.Tx(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, add)
		return errors.Join(err, cut)
	}); !errors.Is(err, cut) {
		t.Fatal(err)
	}
	count(1)
	p.exec(t, add)
	if _, err := p.db.DB.Exec(add); err == nil {
		t.Fatal("saved an event twice")
	}
	count(2)
}

// A failed start carries what the harness printed, and no other run does.
func TestAgentsDriverError(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='waiting'")
	in, d := p.decode(t, "", "\x1b[31mError:\x1b[0m no such setting\n")
	check(t, p.commit(t.Context(), p.k, in, d))
	said := func() string {
		t.Helper()
		got, bad, err := Agents(t.Context(), p.db, p.b.ID, untold)
		check(t, errors.Join(bad, err))
		return got[0].Driver.State + ":" + got[0].Driver.Error
	}
	if got := said(); got != "initializing:" {
		t.Fatal(got)
	}
	p.exec(t, "UPDATE box_drivers SET disposition='ended'")
	if got := said(); got != "failed:Error: no such setting" {
		t.Fatal(got)
	}
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	if got := said(); got != "stopped:" {
		t.Fatal(got)
	}
}

func TestLastLines(t *testing.T) {
	long := strings.Repeat("é", 400) // 800 B
	for _, c := range []struct{ printed, want string }{
		{"", ""},
		{"  \n\x1b]0;title\x07\x1b[2K\r\n", ""},
		{"one\r\ntwo\ttabbed\x00\u202e\n", "one\ntwo\ttabbed"},
		{"bad \xff byte", "bad \uFFFD byte"},
		{strings.Repeat("first\n", 200) + "last", strings.Repeat("first\n", 84) + "last"},
		{long, strings.Repeat("é", 256)},
		{"x" + long, strings.Repeat("é", 256)},
		{strings.Repeat("a", 600) + "\n" + strings.Repeat("b", 100), strings.Repeat("b", 100)},
	} {
		if got := lastLines([]byte(c.printed)); got != c.want || len(got) > 512 || !utf8.ValidString(got) {
			t.Errorf("%.40q: %d B %.60q, want %.60q", c.printed, len(got), got, c.want)
		}
	}
}

// A recorded run of the pinned CLI with a subagent and a command in the
// background: what is counted, and the turns it starts itself as each ends.
func TestAgentsBackground(t *testing.T) {
	recorded, err := os.ReadFile("claude/testdata/background-agent.jsonl")
	check(t, err)
	lines := strings.SplitAfter(strings.ReplaceAll(string(recorded), "61f04ebb-0000-4000-8000-000000000000", firstLine), "\n")
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	var app hub.Agent
	turns, at := map[string]bool{}, 0
	// then feeds the lines up to upto. since says whether that was a change to
	// date, which the hub does with the time it sees it.
	then := func(upto int, status string, completions int64, background *hub.BoxBackground, since bool) {
		t.Helper()
		if upto > at {
			p.feed(t, strings.Join(lines[at:upto], ""))
			at = upto
		}
		if app.Term != "" {
			app.Since, app.AsOf = 1, 1
		}
		before := time.Now().UnixMilli()
		got, bad, err := Agents(t.Context(), p.db, p.b.ID, func(string, string) (hub.Agent, bool, bool) { return app, app.Term != "", false })
		check(t, errors.Join(bad, err))
		a := got[0]
		if a.Status != status || a.CompletionSeq != completions || !reflect.DeepEqual(a.Background, background) ||
			app.Term != "" && since != (a.Since >= before) || (a.Turn != "") != (status == "working") {
			t.Fatalf("at line %d: %s", upto, asJSON(a))
		}
		if a.Turn != "" && a.Turn != app.Turn {
			if turns[a.Turn] {
				t.Fatal("an old turn's handle again")
			}
			turns[a.Turn] = true
		}
		app = a
	}
	wait := hub.BoxTask{ID: "bdueh1csk", Kind: "command", Description: "wait"}
	command := &hub.BoxBackground{Commands: 1, Tasks: []hub.BoxTask{wait}}
	both := &hub.BoxBackground{Agents: 1, Commands: 1, Tasks: []hub.BoxTask{
		{ID: "a936188cf1290447a", Kind: "agent", Type: "general-purpose", Description: "side work"}, wait}}
	then(0, "idle", 0, nil, false)
	then(23, "working", 0, both, true)
	then(33, "idle", 1, both, true) // the main turn ended: the subagent is still waited for
	p.exec(t, "UPDATE box_processes SET input_state='closing'")
	then(33, "unknown", 1, nil, true)
	p.exec(t, "UPDATE box_processes SET input_state='open'")
	then(33, "idle", 1, both, true)
	then(37, "idle", 1, command, false) // the subagent ended
	then(46, "working", 1, command, true)
	then(47, "idle", 2, command, true)
	then(50, "idle", 2, nil, false) // and the command
	then(59, "working", 2, nil, true)
	then(60, "idle", 3, nil, true)
	if len(turns) != 3 {
		t.Fatal(len(turns), "turns")
	}
}

// A hub that never used boxes has no tables to read.
func TestAgentsWithoutBoxes(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	check(t, err)
	defer db.Close()
	if got, bad, err := Agents(t.Context(), db, "b-1", untold); err != nil || bad != nil || got != nil {
		t.Fatal(got, bad, err)
	}
}

func untold(string, string) (hub.Agent, bool, bool) { return hub.Agent{}, false, false }

// An ended run isn't read again, and a record that can't be read hides no other
// agent and takes nothing from what the app has of its own.
func TestAgentsReadAgain(t *testing.T) {
	f := newFixture(t)
	b := f.live(t, "i")
	f.original(t, b, "a", "create", 1, 7)
	f.original(t, b, "b", "create", 2, 8)
	f.exec(t, "UPDATE box_drivers SET disposition='ended' WHERE agent='a'")
	app := map[string]hub.Agent{}
	read := func(wantBad string) string {
		t.Helper()
		got, bad, err := Agents(t.Context(), f.db, b.ID, func(_, id string) (hub.Agent, bool, bool) { a, ok := app[id]; return a, ok, false })
		check(t, err)
		if (bad == nil) != (wantBad == "") || bad != nil && !strings.Contains(bad.Error(), "agent "+wantBad+":") {
			t.Fatal("bad", bad)
		}
		var told []string
		clear(app)
		for _, a := range got {
			app[a.Term] = a
			told = append(told, a.Term+" "+a.Driver.State+" "+a.Cwd)
		}
		return strings.Join(told, ", ")
	}
	want := func(got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("told %q, want %q", got, want)
		}
	}
	f.exec(t, "UPDATE box_starts SET folder='/one'")
	want(read(""), "a failed /one, b initializing /one")
	f.exec(t, "UPDATE box_starts SET folder='/two'") // no records change like this; it shows which are read
	want(read(""), "a failed /one, b initializing /two")
	f.exec(t, "UPDATE box_drivers SET disposition='starting' WHERE agent='a'")
	want(read(""), "a starting /two, b initializing /two")
	// One record that doesn't fit, as only a damaged one can.
	f.exec(t, "PRAGMA ignore_check_constraints=1")
	f.exec(t, "UPDATE box_processes SET exit_unknown=7 WHERE process=7")
	f.exec(t, "UPDATE box_starts SET folder='/three'")
	want(read("a"), "a starting /two, b initializing /three")
	if !app["a"].Stale || app["b"].Stale {
		t.Fatal("kept copy", app["a"].Stale, app["b"].Stale)
	}
	clear(app)
	want(read("a"), "b initializing /three")
}

func asJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// The turn Claude Code tells of lost work with, in which nothing was asked and
// nobody wrote, ends without counting as a finished one.
func TestAgentsEmptyTurn(t *testing.T) {
	recorded, err := os.ReadFile("claude/testdata/background-agent.jsonl")
	check(t, err)
	lines := strings.SplitAfter(strings.ReplaceAll(string(recorded), "61f04ebb-0000-4000-8000-000000000000", firstLine), "\n")[:33]
	last := len(lines) - 1
	for !strings.Contains(lines[last], `"type":"result"`) {
		last--
	}
	var result map[string]any
	check(t, json.Unmarshal([]byte(lines[last]), &result))
	result["num_turns"] = 0
	delete(result, "user_message_uuid")
	result["origin"] = map[string]string{"kind": "task-notification"}
	b, err := json.Marshal(result)
	check(t, err)
	lines[last] = string(b) + "\n"
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.feed(t, strings.Join(lines, ""))
	agents, bad, err := Agents(t.Context(), p.db, p.b.ID, untold)
	check(t, errors.Join(bad, err))
	a := agents[0]
	if a.Status != "idle" || a.CompletionSeq != 0 || a.Turn != "" {
		t.Fatal(asJSON(a))
	}
}

func TestAgentsLoginRejected(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	agent := func() hub.Agent {
		agents, bad, err := Agents(t.Context(), p.db, p.b.ID, untold)
		check(t, errors.Join(bad, err))
		return agents[0]
	}
	const rejected = `{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":401}` + "\n"
	p.feed(t, startedFrame)
	in, d := p.decode(t, rejected, "")
	check(t, p.commit(t.Context(), p.k, in, d))
	a := agent()
	if a.LoginRejectedAt == 0 || a.LoginRejectedAt != a.LoginRejectedSince || a.Status != "idle" {
		t.Fatal(string(asJSON(a)))
	}
	p.restart(t)
	check(t, p.commit(t.Context(), p.k, in, d))
	if agent().LoginRejectedAt != a.LoginRejectedAt {
		t.Fatal("replay changed rejection time")
	}
	p.feed(t, startedFrame+`{"type":"result","num_turns":0,"origin":{"kind":"task-notification"}}`+"\n")
	if agent().LoginRejectedAt != a.LoginRejectedAt {
		t.Fatal("an empty background turn cleared a rejection")
	}
	p.feed(t, startedFrame+rejected)
	if b := agent(); b.LoginRejectedSince != a.LoginRejectedAt || b.LoginRejectedAt < a.LoginRejectedAt || b.CompletionSeq != 2 {
		t.Fatal(string(asJSON(b)))
	}
	// Turns that say nothing about the login leave the line.
	last := agent().LoginRejectedAt
	for _, other := range []string{
		`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":null}`,
		`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":529}`,
		`{"type":"result","subtype":"error_during_execution","is_error":false,"terminal_reason":"aborted_streaming"}`,
	} {
		p.feed(t, startedFrame+other+"\n")
		if b := agent(); b.LoginRejectedAt != last {
			t.Fatal("cleared by", other, string(asJSON(b)))
		}
	}
	p.feed(t, startedFrame+resultFrame)
	if b := agent(); b.LoginRejectedAt != 0 || b.LoginRejectedSince != 0 {
		t.Fatal(string(asJSON(b)))
	}
}
