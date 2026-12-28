package claude

import (
	"cmp"
	"encoding/json"
	"strings"
	"unicode"
)

// SlashCommand is an entry of the list of commands that Claude Code gives as it starts:
// "/name words" in a message runs it.
type SlashCommand struct {
	Name        string   `json:"name"`
	Hint        string   `json:"hint,omitempty"` // what the words are, as "[interval] [prompt]"
	Description string   `json:"description,omitempty"`
	Aliases     []string `json:"aliases,omitempty"` // names that do the same
	Own         bool     `json:"own,omitempty"`     // not one of Claude Code's
	Files       bool     `json:"files,omitempty"`   // the user's files and comments go with it, though not their own
	Bare        bool     `json:"bare,omitempty"`    // it takes no words
	Alone       bool     `json:"alone,omitempty"`   // it has a turn of its own, which takes no message
	Gone        bool     `json:"gone,omitempty"`    // the agent had it, and hasn't any more
}

// UnmarshalJSON also takes a name alone, which is all that an earlier hub saved.
func (c *SlashCommand) UnmarshalJSON(b []byte) error {
	type plain SlashCommand
	if kind(b) == '"' {
		return json.Unmarshal(b, &c.Name)
	}
	return json.Unmarshal(b, (*plain)(c))
}

// oneLine is the first line of a text that Claude Code shows, as text for a menu.
func oneLine(text string) string {
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, text)
}

// goodName says whether a message can begin with the name. It can have spaces, as
// an MCP server's "server:prompt (MCP)".
func goodName(name string) bool {
	return name != "" && len(name) <= maxName && !strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) })
}

// readCommand is an entry of the list, or nil without a good name.
func readCommand(f fields) any {
	c := SlashCommand{Name: f.str("name"), Hint: clip(oneLine(f.str("argumentHint")), 128), Own: string(f["builtin"]) != "true"}
	if !goodName(c.Name) {
		return nil
	}
	// The shorter one is written for a menu. The other can be the model's whole
	// instructions on when to use a skill, and ends with whose the command is.
	text := cmp.Or(f.str("menuDescription"), strings.TrimSuffix(f.str("description"), f.str("descriptionEnding")))
	c.Description = clip(oneLine(text), 200)
	for _, name := range f.strs("aliases") {
		if goodName(name) && len(c.Aliases) < 8 {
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
