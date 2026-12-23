package claude

import (
	"bytes"
	"encoding/json"

	"github.com/afq984/noclip/internal/agentwire"
)

// askUser is the tool with which an agent asks the user something.
const askUser = "AskUserQuestion"

// Asked is what a saved question asks. Only the two tools known here take an
// answer: the line for one could be a permission for another, as the one for a
// question approves a plan too (measured with 2.1.332).
type Asked struct {
	Kind      string               // "ask", "plan", or none for what can't be answered
	Questions []agentwire.Question // of an "ask", in the harness's exact words
	Plan      string               // of a "plan", if the request has its text
	raw       json.RawMessage      // an ask's questions, or a plan's whole input
}

// ReadAsked reads a question observation's payload.
func ReadAsked(payload []byte) (a Asked) {
	var p, input fields
	json.Unmarshal(payload, &p)
	json.Unmarshal(p["input"], &input)
	switch p.str("tool_name") {
	case askUser:
		if a.raw = input["questions"]; json.Unmarshal(a.raw, &a.Questions) == nil && len(a.Questions) > 0 {
			a.Kind = "ask"
		}
	case exitPlan:
		if a.Kind, a.Plan, a.raw = "plan", input.str("plan"), p["input"]; input == nil {
			a.raw = json.RawMessage("{}")
		}
	}
	return a
}

// Answer is the user's: to an "ask" a value for each question's text, or one Text in
// place of them all. A "plan" is approved, or goes back with a Text that says what
// to change.
type Answer struct {
	Values  map[string]string
	Text    string
	Approve bool
}

// changes goes before the user's words about a plan. Claude Code hands them to the
// model as the tool's error, which doesn't say whose they are.
const changes = "The user read this plan and doesn't approve it yet. To tell you what to change, the user said:\n\n"

// AnswerLine answers a request that asked. What came with it goes back as it came.
// The line carries no permission rules. id is the records' own.
func (a Asked) AnswerLine(id, request string, with Answer) (Line, error) {
	response := object{"behavior": "allow"}
	switch values := len(with.Values) > 0; {
	case !validUUID(request):
		return Line{}, errLine
	case a.Kind == "ask" && values && with.Text == "" && !with.Approve:
		response["updatedInput"] = object{"questions": a.raw, "answers": a.byQuestion(with.Values)}
	case a.Kind == "ask" && !values && with.Text != "" && !with.Approve:
		response["updatedInput"] = object{"questions": a.raw, "answers": object{}, "response": with.Text}
	case a.Kind == "plan" && !values && with.Text == "" && with.Approve:
		response["updatedInput"] = a.raw
	case a.Kind == "plan" && !values && with.Text != "" && !with.Approve:
		response = object{"behavior": "deny", "message": changes + with.Text}
	default:
		return Line{}, errLine
	}
	return line(id, object{"type": "control_response", "response": object{"subtype": "success", "request_id": request, "response": response}})
}

// byQuestion puts the values under the questions' texts as they came. In half of a
// character that the model cut in two, Go reads another one, and an answer under
// that would match no question: the harness takes it and tells the model of none.
func (a Asked) byQuestion(values map[string]string) json.RawMessage {
	var came []fields
	json.Unmarshal(a.raw, &came)
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	next := byte('{')
	for i, q := range a.Questions {
		text := came[i]["question"]
		if kind(text) != '"' {
			text = json.RawMessage(`""`)
		}
		b.WriteByte(next)
		next = ','
		b.Write(text)
		b.WriteByte(':')
		e.Encode(values[q.Question])
	}
	b.WriteByte('}')
	return b.Bytes()
}
