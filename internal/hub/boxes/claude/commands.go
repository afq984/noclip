package claude

import (
	"cmp"
	"encoding/json"
	"strings"
)

// SlashCommand is an entry of the list of commands that Claude Code gives as it starts:
// "/name words" in a message runs it.
type SlashCommand struct {
	Name        string   `json:"name"`
	Hint        string   `json:"hint,omitempty"` // what the words are, as "[interval] [prompt]"
	Description string   `json:"description,omitempty"`
	Aliases     []string `json:"aliases,omitempty"` // names that do the same
	Own         bool     `json:"own,omitempty"`     // the user's or the project's, not Claude Code's own
}

// UnmarshalJSON also takes a name alone, which is all that an earlier hub saved.
func (c *SlashCommand) UnmarshalJSON(b []byte) error {
	type plain SlashCommand
	if kind(b) == '"' {
		return json.Unmarshal(b, &c.Name)
	}
	return json.Unmarshal(b, (*plain)(c))
}

// readCommand is an entry of the list, or nil without a name, or for one over maxName.
func readCommand(f fields) any {
	c := SlashCommand{Name: f.str("name"), Hint: clip(f.str("argumentHint"), 128), Own: string(f["builtin"]) != "true"}
	if c.Name == "" || len(c.Name) > maxName {
		return nil
	}
	// The shorter one is written for a menu. The other can be the model's whole
	// instructions on when to use a skill, and ends with whose the command is.
	text := cmp.Or(f.str("menuDescription"), strings.TrimSuffix(f.str("description"), f.str("descriptionEnding")))
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	c.Description = clip(text, 200)
	for _, name := range f.strs("aliases") {
		if name != "" && len(name) <= maxName && len(c.Aliases) < 8 {
			c.Aliases = append(c.Aliases, name)
		}
	}
	return c
}

// commands reports the new list of a frame that says that the list changed, as when
// a skill was added.
func (d *decoder) commands(end int64, f fields) {
	p, room := summary{}, maxPayload-256 // the rest of the observation
	if p.entries(f, "commands", &room, readCommand); p["commands"] != nil {
		d.observe(end, "commands", "", "", "", p)
	}
}
