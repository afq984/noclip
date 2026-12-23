package claude

import (
	"bytes"
	"encoding/json"

	"github.com/afq984/noclip/internal/agentwire"
)

// askUser is the tool with which an agent asks the user something. Only its
// requests take an answer. The same line sent to a waiting plan approves the plan
// (measured with 2.1.332), so any other tool, a later one too, takes none.
const askUser = "AskUserQuestion"

// Asked is what a saved question asks.
type Asked struct {
	Kind      string               // "ask" can be answered, a "plan" can't, nor what has none
	Questions []agentwire.Question // of an "ask", in the harness's exact words
	Plan      string               // of a "plan", if the request has its text
	raw       json.RawMessage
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
		a.Kind, a.Plan = "plan", input.str("plan")
	}
	return a
}

// AnswerLine answers a request that asked: with a value for each question's text,
// or with one text in place of them all. The questions go back as they came. The
// line carries no permission rules. id is the records' own.
func (a Asked) AnswerLine(id, request string, answers map[string]string, text string) (Line, error) {
	if a.Kind != "ask" || !validUUID(request) || (len(answers) > 0) == (text != "") {
		return Line{}, errLine
	}
	input := object{"questions": a.raw, "answers": a.byQuestion(answers)}
	if text != "" {
		input["answers"], input["response"] = object{}, text
	}
	return line(id, object{"type": "control_response", "response": object{"subtype": "success", "request_id": request,
		"response": object{"behavior": "allow", "updatedInput": input}}})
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
