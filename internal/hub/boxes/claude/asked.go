package claude

import (
	"bytes"
	"encoding/json"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// askUser is the tool with which an agent asks the user something.
const askUser = "AskUserQuestion"

// Asked is what a saved question asks. Only the two tools known here take an
// answer: the line for one could be a permission for another, as the one for a
// question approves a plan too (measured with 2.1.332).
type Asked = adapter.Asked

// ReadAsked reads a question observation's payload.
func ReadAsked(payload []byte) (a Asked) {
	var p, input fields
	json.Unmarshal(payload, &p)
	json.Unmarshal(p["input"], &input)
	switch p.str("tool_name") {
	case askUser:
		if a.Raw = input["questions"]; json.Unmarshal(a.Raw, &a.Questions) == nil && len(a.Questions) > 0 {
			a.Kind = "ask"
		}
	case exitPlan:
		if a.Kind, a.Plan, a.Raw = "plan", input.str("plan"), p["input"]; input == nil {
			a.Raw = json.RawMessage("{}")
		}
	}
	return a
}

type Answer = adapter.Answer

// AnswerLine answers a request that asked. What came with it goes back as it came.
// The line carries no permission rules. id is the records' own.
func AnswerLine(a Asked, id, request string, with Answer) (Line, error) {
	response := object{"behavior": "allow"}
	switch values := len(with.Values) > 0; {
	case !validUUID(request):
		return Line{}, errLine
	case a.Kind == "ask" && values && with.Text == "" && !with.Approve:
		response["updatedInput"] = object{"questions": a.Raw, "answers": byQuestion(a, with.Values)}
	case a.Kind == "ask" && !values && with.Text != "" && !with.Approve:
		response["updatedInput"] = object{"questions": a.Raw, "answers": object{}, "response": with.Text}
	case a.Kind == "plan" && !values && with.Text == "" && with.Approve:
		response["updatedInput"] = a.Raw
	case a.Kind == "plan" && !values && with.Text != "" && !with.Approve:
		response = object{"behavior": "deny", "message": rows.PlanSaid + with.Text}
	default:
		return Line{}, errLine
	}
	return line(id, object{"type": "control_response", "response": object{"subtype": "success", "request_id": request, "response": response}})
}

// byQuestion puts the values under the questions' texts as they came. In half of a
// character that the model cut in two, Go reads another one, and an answer under
// that would match no question: the harness takes it and tells the model of none.
func byQuestion(a Asked, values map[string]string) json.RawMessage {
	var came []fields
	json.Unmarshal(a.Raw, &came)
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
