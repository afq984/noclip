package adapter

import (
	"encoding/json"

	"github.com/afq984/noclip/internal/agentwire"
)

// Asked describes a saved question. Only its codec interprets Raw when answering.
type Asked struct {
	Kind      string               // "ask", "plan", or none for what can't be answered
	Questions []agentwire.Question // of an "ask", in the harness's exact words
	Plan      string               // of a "plan", if the request has its text
	Raw       json.RawMessage      `json:"-"`
}

// Answer is the user's: to an "ask" a value for each question's text, or one Text in
// place of them all. A "plan" is approved, or goes back with a Text that says what
// to change.
type Answer struct {
	Values  map[string]string
	Text    string
	Approve bool
}
