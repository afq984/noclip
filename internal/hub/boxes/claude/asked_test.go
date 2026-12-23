package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
)

// Only an AskUserQuestion with questions takes an answer.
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
		_, err := a.AnswerLine(session, session, nil, "yes")
		if (err == nil) != (want == "ask") {
			t.Errorf("%s: answered, %v", payload, err)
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
	l, err := a.AnswerLine(id, request, map[string]string{"Which <one>?": "A & \"B\"\n"}, "")
	if want := line(`{"Which <one>?":"A & \"B\"\n"}`); err != nil || string(l.Bytes) != want || l.ID != id {
		t.Errorf("%v\n got %s\nwant %s", err, l.Bytes, want)
	}
	// Half a character in a question stays as it came, and names it in the answers.
	cut := ReadAsked([]byte(`{"tool_name":"AskUserQuestion","input":{"questions":[{"question":"Which \ud83c one?"},{"question":"And?"},{"question":null}]}}`))
	l, err = cut.AnswerLine(id, request, map[string]string{cut.Questions[0].Question: "A", "And?": "B", "": "C"}, "")
	if want := `"answers":{"Which \ud83c one?":"A","And?":"B","":"C"},"questions":[{"question":"Which \ud83c one?"},`; err != nil || !strings.Contains(string(l.Bytes), want) {
		t.Errorf("%v\n got %s\nwant %s", err, l.Bytes, want)
	}
	l, err = a.AnswerLine(id, request, nil, "Neither")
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
	for name, bad := range map[string]func() (Line, error){
		"no answer":  func() (Line, error) { return a.AnswerLine(id, request, nil, "") },
		"both":       func() (Line, error) { return a.AnswerLine(id, request, map[string]string{"Which <one>?": "A"}, "x") },
		"no request": func() (Line, error) { return a.AnswerLine(id, "", nil, "x") },
	} {
		if _, err := bad(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
