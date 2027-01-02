package adapter

import (
	"bytes"
	"encoding/json"
)

// SlashCommand is an entry of the list of commands that a harness takes:
// "/name words" in a message runs it.
type SlashCommand struct {
	Name        string   `json:"name"`
	Hint        string   `json:"hint,omitempty"` // what the words are, as "[interval] [prompt]"
	Description string   `json:"description,omitempty"`
	Aliases     []string `json:"aliases,omitempty"` // names that do the same
	Own         bool     `json:"own,omitempty"`     // not one of the harness's built-ins
	Files       bool     `json:"files,omitempty"`   // the user's files and comments go with it, though not their own
	Bare        bool     `json:"bare,omitempty"`    // it takes no words
	Alone       bool     `json:"alone,omitempty"`   // it has a turn of its own, which takes no message
	Gone        bool     `json:"gone,omitempty"`    // the agent had it, and hasn't any more
}

// UnmarshalJSON also takes a name alone, which is all that an earlier hub saved.
func (c *SlashCommand) UnmarshalJSON(b []byte) error {
	type plain SlashCommand
	if b := bytes.TrimSpace(b); len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &c.Name)
	}
	return json.Unmarshal(b, (*plain)(c))
}
