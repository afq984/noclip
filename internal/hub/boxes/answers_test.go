package boxes

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// twoQuestions is the input of an AskUserQuestion. The words that go back are the
// harness's own, control characters and all.
const twoQuestions = `{"questions":[{"question":"Which\u0007 color?","header":"Color","multiSelect":false,` +
	`"options":[{"label":"Red","description":"about Red"},{"label":"Blue\u202e","description":"about Blue"}]},` +
	`{"question":"Which sizes?","header":"Size","multiSelect":true,"options":[{"label":"S","description":""},{"label":"M","description":""}]}]}`

var picked = []agentwire.Answer{{Q: 0, Picks: []int{1}}, {Q: 1, Picks: []int{0, 1}, Text: "and \"L\""}}

// answerPeer is an interruptPeer whose agent asks things in turn "t".
type answerPeer struct{ *interruptPeer }

func newAnswerPeer(t *testing.T) answerPeer {
	p := answerPeer{newInterruptPeer(t)}
	p.paired(t, "other")
	p.exec(t, "UPDATE devices SET name='My phone' WHERE id='device'")
	p.event(t, p.k, "turn", "t", "")
	return p
}

// says records what the harness said of its request n, and returns the app's ID for that.
func (p answerPeer) says(t *testing.T, kind string, n int, payload string) string {
	t.Helper()
	at := p.point(t, p.k)
	e := event{End: at.Stdout + 1, Kind: kind, Turn: "t", Question: requestID(n), Version: 1, Payload: []byte(payload)}
	check(t, p.observe(t.Context(), p.k, at, prefix{[]byte("x"), []event{e}}, prefix{}, at.decoder))
	return questionID(p.k.Job, e.End)
}

func (p answerPeer) asks(t *testing.T, n int, tool, input string) string {
	t.Helper()
	return p.says(t, "question", n, `{"tool_name":"`+tool+`","input":`+input+`}`)
}

func (p answerPeer) send(question string) Send {
	p.n++
	return Send{Device: "device", RID: testRID(p.n), Box: p.b.ID, Agent: firstLine, Kind: "ask", Run: p.k.Job, Question: question, Answers: picked}
}

func (p answerPeer) sends(t *testing.T, q Send) <-chan sendAnswer {
	got := make(chan sendAnswer, 1)
	go func() {
		s, err := p.m.Send(t.Context(), q, 1<<10, 0)
		got <- sendAnswer{s, err}
	}()
	return got
}

func (p answerPeer) reads(t *testing.T, s SendState, want string) {
	t.Helper()
	got := strings.Join(strings.Fields(strings.Join([]string{s.State, s.Outcome, s.Reason, s.By}, " ")), " ")
	if got != want || s.Kind != "ask" || s.PromptUID != "" || s.Version == 0 || s.Receipt != nil {
		t.Fatalf("reads %q, want %q: %+v", got, want, s)
	}
}

func (p answerPeer) refused(t *testing.T, q Send, want string) {
	t.Helper()
	select {
	case a := <-p.sends(t, q):
		check(t, a.error)
		p.reads(t, a.SendState, want)
	case w := <-p.writes:
		t.Fatalf("wrote %s", w.Data)
	}
}

// goes sends an answer that is written with this outcome. The reply says that it's
// saved, and may come before the write.
func (p answerPeer) goes(t *testing.T, q Send, outcome string) (line []byte) {
	t.Helper()
	a := <-p.sends(t, q)
	check(t, a.error)
	p.reads(t, a.SendState, "sending")
	line = (<-p.writes).Data
	p.reply <- outcome
	until(t, "the write", func() bool {
		var n int
		check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_inputs WHERE outcome='pending'").Scan(&n))
		return n == 0
	})
	return line
}

func (p answerPeer) later(t *testing.T, q Send, want string) (version int64) {
	t.Helper()
	s, found, err := ReadSend(t.Context(), p.db, q.Device, q.RID)
	check(t, err)
	if !found {
		t.Fatal("not saved")
	}
	p.reads(t, s, want)
	return s.Version
}

// given reads the line that an agent is sent for an answer.
func given(t *testing.T, line []byte) (request string, answers map[string]string, text string) {
	t.Helper()
	var v struct {
		Type     string
		Response struct {
			Subtype  string
			Request  string `json:"request_id"`
			Response struct {
				Behavior string
				Input    struct {
					Questions json.RawMessage
					Answers   map[string]string
					Response  string
				} `json:"updatedInput"`
			}
		}
	}
	check(t, json.Unmarshal(line, &v))
	in := v.Response.Response.Input
	var asked, went any
	check(t, errors.Join(json.Unmarshal([]byte(twoQuestions), &asked), json.Unmarshal([]byte(`{"questions":`+string(in.Questions)+`}`), &went)))
	if v.Type != "control_response" || v.Response.Subtype != "success" || v.Response.Response.Behavior != "allow" ||
		!bytes.Equal(asJSON(asked), asJSON(went)) || bytes.Count(line, []byte("\n")) != 1 || bytes.Contains(line, []byte("ermission")) {
		t.Fatalf("got %s", line)
	}
	return v.Response.Request, in.Answers, in.Response
}

// What an answer reads after each end of its write, and what lets another go.
func TestAnswerStates(t *testing.T) {
	p := newAnswerPeer(t)
	first := p.asks(t, 1, "AskUserQuestion", twoQuestions)
	q := p.send(first)
	request, answers, text := given(t, p.goes(t, q, "notWritten"))
	if want := map[string]string{"Which\a color?": "Blue\u202e", "Which sizes?": `S, M, and "L"`}; request != requestID(1) ||
		!bytes.Equal(asJSON(answers), asJSON(want)) || text != "" {
		t.Fatalf("answered %s with %q %q", request, answers, text)
	}
	p.later(t, q, "done refused not_written")

	// The harness prints an answer that it took.
	q = p.send(first)
	p.goes(t, q, "written")
	before := p.later(t, q, "sending")
	p.refused(t, p.send(first), "done refused question_answered My phone")
	p.says(t, "answer", 1, `{}`)
	if p.later(t, q, "done delivered") <= before {
		t.Error("the app isn't told")
	}
	p.refused(t, p.send(first), "done refused question_answered My phone")

	// In the user's own words, and the harness withdrew the question before it read them.
	second := p.asks(t, 2, "AskUserQuestion", twoQuestions)
	q = p.send(second)
	q.Answers, q.Text = nil, "Neither.\n\tAsk me later."
	if request, answers, text := given(t, p.goes(t, q, "written")); request != requestID(2) || len(answers) != 0 || text != q.Text {
		t.Fatalf("answered %s with %q %q", request, answers, text)
	}
	before = p.later(t, q, "sending")
	p.says(t, "withdrawn", 2, `{}`)
	if p.later(t, q, "done failed question_gone") <= before {
		t.Error("the app isn't told")
	}
	p.refused(t, p.send(second), "done refused question_gone")

	// Whether this one arrived nobody knows. No second one goes.
	// The harness gets no other line either, as it may be cut off in this one.
	third := p.asks(t, 3, "AskUserQuestion", twoQuestions)
	q = p.send(third)
	p.goes(t, q, "unknown")
	p.later(t, q, "done unknown")
	p.refused(t, p.send(third), "done refused agent_gone")
	p.says(t, "answer", 3, `{}`) // it had arrived
	p.later(t, q, "done delivered")
}

// An answer that the harness says nothing of is unconfirmed once its turn is over.
func TestAnswerUnconfirmed(t *testing.T) {
	p := newAnswerPeer(t)
	q := p.send(p.asks(t, 1, "AskUserQuestion", twoQuestions))
	p.goes(t, q, "written")
	before := p.later(t, q, "sending")
	p.event(t, p.k, "result", "t", "")
	if p.later(t, q, "done unconfirmed") <= before {
		t.Error("the app isn't told")
	}
	p.refused(t, p.send(q.Question), "done refused question_gone")
}

// Claude Code takes the line that answers a question as the approval of a plan too.
// It's never written to a plan, nor to what waits for permission, nor for a question
// that is over, whatever ID an app sends.
func TestAnswerOnlyQuestions(t *testing.T) {
	p := newAnswerPeer(t)
	old := p.asks(t, 1, "AskUserQuestion", twoQuestions)
	p.says(t, "withdrawn", 1, `{}`)
	question := p.asks(t, 2, "AskUserQuestion", twoQuestions)
	plan := p.asks(t, 3, "ExitPlanMode", `{"plan":"Do it.",`+twoQuestions[1:])
	other := p.asks(t, 4, "mcp__server__AskUserQuestion", twoQuestions)
	broken := p.asks(t, 5, "AskUserQuestion", `{"questions":"none"}`)
	permission := p.says(t, "permission", 6, `{"tool_name":"AskUserQuestion","input":`+twoQuestions+`}`)
	unsettled := p.asks(t, 7, "AskUserQuestion", twoQuestions)
	p.exec(t, "UPDATE box_events SET decision='recorded' WHERE question=?", requestID(7))
	for _, form := range []Send{{Answers: picked}, {Text: "yes"}, {Approve: true}} {
		for id, want := range map[string]string{other: "not_supported", broken: "not_supported",
			old: "question_gone", permission: "question_gone", unsettled: "question_gone",
			questionID(p.k.Job, 0): "question_gone", questionID(p.k.Job, 1<<40): "question_gone",
			strings.Replace(plan, "-", "-0", 2): "question_gone", plan + " ": "question_gone", questionID("another", 9): "question_gone",
			requestID(3): "question_gone", requestID(6): "question_gone", "q-": "question_gone", "x": "question_gone"} {
			q := p.send(id)
			q.Answers, q.Text, q.Approve = form.Answers, form.Text, form.Approve
			p.refused(t, q, "done refused "+want)
		}
	}
	// What doesn't fit the question saves nothing.
	for name, change := range map[string]func(*Send){
		"no such option":              func(q *Send) { q.Answers = []agentwire.Answer{{Q: 0, Picks: []int{2}}, picked[1]} },
		"one left out":                func(q *Send) { q.Answers = picked[:1] },
		"two for one":                 func(q *Send) { q.Answers = []agentwire.Answer{{Q: 0, Picks: []int{0, 1}}, picked[1]} },
		"both forms":                  func(q *Send) { q.Text = "x" },
		"neither":                     func(q *Send) { q.Answers = nil },
		"control":                     func(q *Send) { q.Answers = nil; q.Text = "\x1b" },
		"control in one":              func(q *Send) { q.Answers = []agentwire.Answer{{Q: 0, Text: "\x1b"}, picked[1]} },
		"a turn":                      func(q *Send) { q.Turn = "t" },
		"a prompt":                    func(q *Send) { q.Kind = "text" },
		"no question":                 func(q *Send) { q.Question = "" },
		"an approval":                 func(q *Send) { q.Answers, q.Approve = nil, true },
		"approval too":                func(q *Send) { q.Approve = true },
		"a plan":                      func(q *Send) { q.Question = plan },
		"a plan, twice":               func(q *Send) { q.Question, q.Answers, q.Approve, q.Text = plan, nil, true, "yes" },
		"an approval of an Interrupt": func(q *Send) { q.Kind, q.Question, q.Answers, q.Approve, q.Turn = "interrupt", "", nil, true, "t" },
	} {
		q := p.send(question)
		change(&q)
		a := <-p.sends(t, q)
		if code, _ := SendCode(a.error); code != "bad_request" {
			t.Errorf("%s: %+v", name, a)
		}
		if _, found, err := ReadSend(t.Context(), p.db, "device", q.RID); found || err != nil {
			t.Errorf("%s: saved %v, %v", name, found, err)
		}
	}
	q := p.send(question)
	q.Answers = []agentwire.Answer{{Q: 0, Text: strings.Repeat("x", 600)}, {Q: 1, Text: strings.Repeat("y", 600)}}
	p.refused(t, q, "done refused too_large")
	if n := p.requests(t); n != 0 {
		t.Fatal(n, "requests")
	}
	// After all that the question still takes its answer.
	p.goes(t, p.send(question), "written")
}

// A plan is approved in so many words, or goes back with the user's, which never
// approve it.
func TestAnswerPlan(t *testing.T) {
	p := newAnswerPeer(t)
	for n, c := range []struct{ text, want string }{
		{"Yes, go ahead.", `"behavior":"deny","message":"The user read this plan and doesn't approve it yet. To tell you what to change, the user said:\n\nYes, go ahead."`},
		{"", `"behavior":"allow","updatedInput":{"plan":"Do it.","planFilePath":"/p"}`},
	} {
		plan := p.asks(t, n+1, "ExitPlanMode", `{"plan":"Do it.","planFilePath":"/p"}`)
		q := p.send(plan)
		q.Answers, q.Text, q.Approve = nil, c.text, c.text == ""
		if line := p.goes(t, q, "written"); !bytes.Contains(line, []byte(c.want)) || !bytes.Contains(line, []byte(requestID(n+1))) {
			t.Fatalf("wrote %s", line)
		}
		again := q
		again.RID = testRID(90 + n)
		p.refused(t, again, "done refused question_answered My phone")
		p.says(t, "answer", n+1, `{}`)
		p.later(t, q, "done delivered")
	}
}

// Two devices answer at once, and each says it again: one line goes, and the
// other device hears whose it was.
func TestAnswerOnce(t *testing.T) {
	p := newAnswerPeer(t)
	question := p.asks(t, 1, "AskUserQuestion", twoQuestions)
	q := p.send(question)
	other := p.send(question)
	other.Device = "other"
	p.exec(t, "UPDATE devices SET name='The \"laptop\"' WHERE id='other'")
	got := map[string][]<-chan sendAnswer{}
	for range 5 {
		got["My phone"] = append(got["My phone"], p.sends(t, q))
		got["The \"laptop\""] = append(got["The \"laptop\""], p.sends(t, other))
	}
	line := <-p.writes
	p.reply <- "written"
	var sent, refused string
	for name, all := range got {
		for i, c := range all {
			a := <-c
			check(t, a.error)
			switch {
			case a.State == "sending" && refused != name:
				sent = name
			case a.Reason == "question_answered" && a.By != "" && a.By != name && sent != name:
				refused = name
			default:
				t.Fatalf("%s, %d: %+v", name, i, a)
			}
		}
	}
	if sent == "" || refused == "" || p.requests(t) != 1 {
		t.Fatalf("sent %q, refused %q, %d requests", sent, refused, p.requests(t))
	}
	given(t, line.Data)
	p.says(t, "answer", 1, `{}`)
	select {
	case w := <-p.writes:
		t.Fatalf("wrote again: %s", w.Data)
	case <-time.After(100 * time.Millisecond):
	}
	// The app's socket takes 400 bytes of a state.
	p.exec(t, "UPDATE devices SET name=?", strings.Repeat("\u202e\"é界", 16))
	a := <-p.sends(t, p.send(question))
	check(t, a.error)
	if n := len(asJSON(a.SendState)); a.By == "" || n > 400 {
		t.Fatalf("%d bytes: %s", n, asJSON(a.SendState))
	}
}

// An answer counts as the user writing to the agent.
func TestAnswerIsTheUsers(t *testing.T) {
	p := newAnswerPeer(t)
	turns := func() Turns {
		t.Helper()
		got, err := ReadTurns(t.Context(), p.db, p.k.Box, p.k.Job, 1)
		check(t, err)
		return got
	}
	q := p.send(p.asks(t, 1, "AskUserQuestion", twoQuestions))
	p.goes(t, q, "written")
	if turns().OpenUser {
		t.Error("before the agent has it")
	}
	p.says(t, "answer", 1, `{}`)
	if !turns().OpenUser {
		t.Error("the open turn isn't the user's")
	}
	at := func() time.Time {
		p.m.bound.mu.Lock()
		defer p.m.bound.mu.Unlock()
		return p.m.bound.wrote[p.b.ID+"/"+firstLine]
	}
	wrote := at()
	if wrote.IsZero() {
		t.Error("the counts go on")
	}
	<-p.sends(t, q) // again
	<-p.sends(t, p.send(q.Question))
	if at() != wrote {
		t.Error("a repeat or a refusal counts")
	}
	p.event(t, p.k, "result", "t", "")
	p.exec(t, `UPDATE box_events SET payload=CAST('{"subtype":"success"}' AS BLOB) WHERE kind='result'`)
	if !turns().User {
		t.Error("the ended turn isn't the user's")
	}
}

// takesAnswer is a Claude Code that asks, takes the first answer, and says ok.
func takesAnswer(id, name string) string {
	return `printf '%s\n' '{"type":"command_lifecycle","command_uuid":"` + requestID(8) + `","state":"started","session_id":"` + adapter.LineID(id, "session", name) + `"}'; ` +
		`printf '%s\n' '{"type":"control_request","request_id":"` + requestID(1) + `","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion",` +
		`"tool_use_id":"toolu_1","requires_user_interaction":true,"input":` + strings.ReplaceAll(twoQuestions, `\u`, `\\u`) + `}}'` + ` | sed 's/\\\\u/\\u/g'; ` +
		`took=; while read -r line; do printf '%s\n' "$line" >>"$dir/in"; [ -n "$took" ] || printf '%s\n' "$line"; took=1; done`
}

// The hub restarts while an answer is written. If the box never got it the user
// can answer again. If it did, or can't say, no second one is written.
func TestAnswerRestart(t *testing.T) {
	isAnswer := func(q wire.Request) bool {
		return q.Op == "write" && bytes.Contains(q.Data, []byte(requestID(1)))
	}
	for _, c := range []struct {
		name  string
		at    int
		reads string // after the restart
		lines int
	}{
		{"never sent", unsent, "done refused not_written", 0},
		{"not heard", unheard, "done delivered ", 1},
		{"the box can't say", unheard, "done delivered ", 1},
		{"nobody can say", unsent, "done unknown ", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := liveFleet(t, 1)
			f.paired(t, "device")
			id := f.ids[0]
			p := tapBox(t, f.s.RuntimeDir, id)
			f.hub(t) // through the tap
			dir := f.agent(t, id, "a", takesAnswer(id, "a"))
			var question string
			until(t, "the question", func() bool {
				a, err := readAgent(t.Context(), f.db, id, "a")
				if err != nil || a.Status != "blocked" {
					return false
				}
				question = a.Questions[0].ID
				return a.Questions[0].Kind == "ask"
			})
			d, err := f.loadDriver(t.Context(), id, "a")
			check(t, err)
			var cuts, doubts atomic.Int32
			cut := once(c.at, isAnswer, &cuts)
			p.mu.Lock()
			p.at = func(q wire.Request) int {
				if q.Op == "query" && cuts.Load() > 0 && strings.Contains(c.name, "say") {
					doubts.Add(1)
					return doubted
				}
				return cut(q)
			}
			p.mu.Unlock()
			q := Send{Device: "device", RID: randomRID(), Box: id, Agent: "a", Kind: "ask", Run: d.Job, Question: question, Answers: picked}
			if s, err := f.m.Send(t.Context(), q, 1<<10, 0); err != nil || s.State != "sending" {
				t.Fatalf("%+v %v", s, err)
			}
			until(t, "the cut", func() bool { return cuts.Load() == 1 })
			f.hub(t)
			until(t, c.reads, func() bool {
				s, _, err := ReadSend(t.Context(), f.db, "device", q.RID)
				check(t, err)
				return s.State+" "+s.Outcome+" "+s.Reason == c.reads
			})
			if strings.Contains(c.name, "say") != (doubts.Load() > 0) {
				t.Error(doubts.Load(), "doubts")
			}
			// The same post again, and a new one.
			s, err := f.m.Send(t.Context(), q, 1<<10, 0)
			check(t, err)
			if s.State+" "+s.Outcome+" "+s.Reason != c.reads {
				t.Errorf("the same post again reads %+v", s)
			}
			lines := c.lines
			q.RID = randomRID()
			until(t, "the box", func() bool {
				s, err = f.m.Send(t.Context(), q, 1<<10, 0)
				return err != sendError("box_unavailable")
			})
			if c.reads == "done refused not_written" {
				lines++
				until(t, "the second answer", func() bool {
					s, _, err := ReadSend(t.Context(), f.db, "device", q.RID)
					check(t, err)
					return s.Outcome == "delivered"
				})
			} else if err != nil || s.Outcome != "refused" {
				t.Errorf("a second answer reads %+v, %v", s, err)
			}
			time.Sleep(300 * time.Millisecond) // for anything written twice
			if data, _ := os.ReadFile(dir + "/in"); bytes.Count(data, []byte(requestID(1))) != lines {
				t.Errorf("the agent got %s", data)
			}
		})
	}
}

// A question from an agent that another one started is the user's to answer. The
// one that started it hears of the turn's end, and nothing of the answer.
func TestAnswerStartedAgent(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "asks", opens, `{"type":"control_request","request_id":"`+requestID(1)+`","request":{"subtype":"can_use_tool",`+
		`"tool_name":"AskUserQuestion","tool_use_id":"toolu_1","requires_user_interaction":true,"input":`+strings.ReplaceAll(twoQuestions, `\u`, `\\u`)+`}}`,
		"hear answer", says("Thanks."))
	who := f.start(t, "helper", "@asks")
	who = f.up(t, launch.HostID, who.Agent)
	var question string
	until(t, "the question", func() bool {
		a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
		if err != nil || len(a.Questions) == 0 {
			return false
		}
		question = a.Questions[0].ID
		return true
	})
	q := Send{Device: "dev_phone", RID: randomRID(), Box: launch.HostID, Agent: who.Agent, Kind: "ask", Run: who.Run, Question: question, Answers: picked}
	s, err := f.m.Send(t.Context(), q, 1<<10, 0)
	if check(t, err); s.State != "sending" {
		t.Fatalf("%+v", s)
	}
	until(t, "the answer", func() bool {
		s, _, err = ReadSend(t.Context(), f.db, "dev_phone", q.RID)
		check(t, err)
		return s.Outcome == "delivered"
	})
	f.turns(t, who, 1)
	got := f.heard(t, f.boss, "ended its turn: "+who.Agent)
	if strings.Contains(got, "Blue") || !strings.Contains(got, "Thanks.") {
		t.Errorf("heard %q", got)
	}
	if got := f.notices(t, who); got != "ended" {
		t.Error("notices", got)
	}
}

// A question is named by where it stands, and only so.
func TestQuestionID(t *testing.T) {
	id := questionID("job", 12)
	if end, ok := questionEnd("job", id); !ok || end != 12 {
		t.Fatal(id, end, ok)
	}
	for _, bad := range []string{"", "q-job-", "q-job-+12", "q-job-012", "q-other-12", "q-job-12 ", "job-12", "12", "q-job-99999999999999999999"} {
		if end, ok := questionEnd("job", bad); ok {
			t.Errorf("%q is at %d", bad, end)
		}
	}
}

// The app fetches the whole of a question that was cut to fit its list, a plan's
// text too, for as long as it's open.
func TestWholeQuestion(t *testing.T) {
	p := newAnswerPeer(t)
	long := strings.Repeat("why ", 1000)
	preview := `{"questions":[{"question":"Which?","options":[{"label":"One","preview":"<b>\u0007"},{"label":"Two"}]}]}`
	cut := p.asks(t, 1, "AskUserQuestion", `{"questions":[{"question":"`+long+`","options":[{"label":"One","description":"1"}]}]}`)
	shown := p.asks(t, 2, "AskUserQuestion", preview)
	plan := p.asks(t, 3, "ExitPlanMode", `{"plan":"`+long+`"}`)
	bare := p.asks(t, 4, "ExitPlanMode", `{}`)
	other := p.asks(t, 5, "Other", preview)
	read := func(agent, id string) string {
		t.Helper()
		parts, ok, err := ReadQuestion(t.Context(), p.db, p.b.ID, agent, id)
		check(t, err)
		if !ok {
			return "none"
		}
		return string(asJSON(parts))
	}
	for id, want := range map[string]string{
		cut:   `[{"question":"` + long + `","multiSelect":false,"options":[{"label":"One","description":"1"}]}]`,
		shown: string(asJSON([]agentwire.Question{{Question: "Which?", Options: []agentwire.QuestionOption{{Label: "One", Preview: "<b>\a"}, {Label: "Two"}}}})),
		plan:  `[{"header":"Plan","question":"` + long + `","multiSelect":false,"options":null}]`,
		bare:  "none", other: "none", questionID(p.k.Job, 1): "none", questionID("j", 9): "none", "": "none", "x": "none", cut + "0": "none",
	} {
		if got := read(firstLine, id); got != want {
			t.Errorf("%s reads %.200s, want %.200s", id, got, want)
		}
		if got := read("another", id); got != "none" {
			t.Errorf("of another agent %s reads %.200s", id, got)
		}
	}
	a, err := readAgent(t.Context(), p.db, p.b.ID, firstLine)
	check(t, err)
	for i, id := range []string{cut, shown, plan} { // each says that there's more to fetch
		if q := a.Questions[i]; q.ID != id || !q.Clipped {
			t.Errorf("listed %+v", q)
		}
	}
	p.says(t, "withdrawn", 1, `{}`)
	if read(firstLine, cut) != "none" || read(firstLine, plan) == "none" {
		t.Error("a closed question is read, or an open one isn't")
	}
	p.event(t, p.k, "result", "t", "")
	if read(firstLine, plan) != "none" {
		t.Error("a question is read after its turn")
	}
}
