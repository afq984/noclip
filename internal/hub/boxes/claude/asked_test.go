package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
)

// Only an AskUserQuestion with questions and a plan take an answer, and only the
// one that is theirs. No words approve a plan.
func TestReadAsked(t *testing.T) {
	const input = `{"plan":"Do\u0007 it.","questions":[{"question":"Which?","options":[{"label":"One","preview":"1"}]}]}`
	for payload, want := range map[string]string{
		`{"tool_name":"AskUserQuestion","input":` + input + `}`:          "ask",
		`{"tool_name":"AskUserQuestion","input":{"questions":[]}}`:       "",
		`{"tool_name":"AskUserQuestion","input":{"questions":"Which?"}}`: "",
		`{"tool_name":"AskUserQuestion"}`:                                "",
		`{"tool_name":"ExitPlanMode","input":` + input + `}`:             "plan",
		`{"tool_name":"ExitPlanMode","input":{}}`:                        "plan",
		`{"tool_name":"Bash","input":` + input + `}`:                     "",
		`{"tool_name":"mcp__a__AskUserQuestion","input":` + input + `}`:  "",
		`{"tool_name":"askuserquestion","input":` + input + `}`:          "",
		`{"tool_name":["AskUserQuestion"],"input":` + input + `}`:        "",
		`{"input":` + input + `}`:                                        "",
		``:                                                               "",
	} {
		a := ReadAsked([]byte(payload))
		if a.Kind != want || (len(a.Questions) > 0) != (want == "ask") {
			t.Errorf("%s is %+v", payload, a)
		}
		for name, c := range map[string]struct {
			with Answer
			by   string // the kinds that take it
		}{"values": {Answer{Values: map[string]string{"Which?": "One"}}, "ask"}, "text": {Answer{Text: "yes"}, "ask plan"}, "approval": {Answer{Approve: true}, "plan"},
			"none": {}, "text and approval": {with: Answer{Text: "yes", Approve: true}}, "values and approval": {with: Answer{Values: map[string]string{"Which?": "One"}, Approve: true}},
			"values and text": {with: Answer{Values: map[string]string{"Which?": "One"}, Text: "yes"}}} {
			l, err := AnswerLine(a, session, session, c.with)
			if (err == nil) != (want != "" && strings.Contains(c.by, want)) {
				t.Errorf("%s: %s is taken: %v", payload, name, err)
			}
			if want == "plan" && !c.with.Approve && strings.Contains(string(l.Bytes), "allow") {
				t.Errorf("%s: %s approves it: %s", payload, name, l.Bytes)
			}
		}
		if want == "plan" && a.Plan != "" && a.Plan != "Do\a it." {
			t.Errorf("the plan is %q", a.Plan)
		}
	}
}

func TestAnswerLine(t *testing.T) {
	const id, request = "d2ae018c-2008-5e33-846d-34e9d6734ae1", "357664db-4d3b-4bf4-abf5-4b3fce679d31"
	// The questions go back with all they came with, known here or not.
	const questions = `[{"question":"Which <one>?","header":"H","multiSelect":false,"later":1.50,"options":[{"label":"A","description":"a"}]}]`
	a := ReadAsked([]byte(`{"tool_name":"AskUserQuestion","input":{"questions":` + questions + `}}`))
	if len(a.Questions) != 1 || a.Questions[0].Options[0] != (agentwire.QuestionOption{Label: "A", Description: "a"}) {
		t.Fatalf("%+v", a)
	}
	line := func(answers string) string {
		return `{"response":{"request_id":"` + request + `","response":{"behavior":"allow","updatedInput":{"answers":` + answers +
			`,"questions":` + questions + `}},"subtype":"success"},"type":"control_response"}` + "\n"
	}
	l, err := AnswerLine(a, id, request, Answer{Values: map[string]string{"Which <one>?": "A & \"B\"\n"}})
	if want := line(`{"Which <one>?":"A & \"B\"\n"}`); err != nil || string(l.Bytes) != want || l.ID != id {
		t.Errorf("%v\n got %s\nwant %s", err, l.Bytes, want)
	}
	// Half a character in a question stays as it came, and names it in the answers.
	cut := ReadAsked([]byte(`{"tool_name":"AskUserQuestion","input":{"questions":[{"question":"Which \ud83c one?"},{"question":"And?"},{"question":null}]}}`))
	l, err = AnswerLine(cut, id, request, Answer{Values: map[string]string{cut.Questions[0].Question: "A", "And?": "B", "": "C"}})
	if want := `"answers":{"Which \ud83c one?":"A","And?":"B","":"C"},"questions":[{"question":"Which \ud83c one?"},`; err != nil || !strings.Contains(string(l.Bytes), want) {
		t.Errorf("%v\n got %s\nwant %s", err, l.Bytes, want)
	}
	l, err = AnswerLine(a, id, request, Answer{Text: "Neither"})
	var got struct {
		Response struct {
			Response struct {
				UpdatedInput struct {
					Answers  map[string]string
					Response string
				}
			}
		}
	}
	if err := json.Unmarshal(l.Bytes, &got); err != nil {
		t.Fatal(err)
	}
	if in := got.Response.Response.UpdatedInput; err != nil || in.Response != "Neither" || in.Answers == nil || len(in.Answers) != 0 {
		t.Errorf("%v: %s", err, l.Bytes)
	}
	if _, err := AnswerLine(a, id, "", Answer{Text: "x"}); err == nil {
		t.Error("answered no request")
	}

	// A plan's input goes back as it came too, and the user's words say whose they are.
	for input, want := range map[string]string{`{"plan":"Do <it>","planFilePath":"/p"}`: `{"plan":"Do <it>","planFilePath":"/p"}`, `{}`: `{}`, `null`: `{}`, `7`: `{}`} {
		l, err := AnswerLine(ReadAsked([]byte(`{"tool_name":"ExitPlanMode","input":`+input+`}`)), id, request, Answer{Approve: true})
		if want := `{"response":{"request_id":"` + request + `","response":{"behavior":"allow","updatedInput":` + want + `},"subtype":"success"},"type":"control_response"}` + "\n"; err != nil || string(l.Bytes) != want {
			t.Errorf("%v\n got %s\nwant %s", err, l.Bytes, want)
		}
	}
	l, err = AnswerLine(ReadAsked([]byte(`{"tool_name":"ExitPlanMode","input":{}}`)), id, request, Answer{Text: "Smaller.\nAnd \"sooner\"."})
	if want := `{"response":{"request_id":"` + request + `","response":{"behavior":"deny","message":"The user read this plan and doesn't approve it yet. ` +
		`To tell you what to change, the user said:\n\nSmaller.\nAnd \"sooner\"."},"subtype":"success"},"type":"control_response"}` + "\n"; err != nil || string(l.Bytes) != want {
		t.Errorf("%v\n got %s\nwant %s", err, l.Bytes, want)
	}
}
