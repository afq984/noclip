package adapter

import (
	"cmp"
	"path/filepath"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/transcript"
)

// Activity is what an agent is doing: the tool it has begun to use, the start of
// what it wrote, or that its turn is over. It's from the agent's output or its
// session's file, so it's only for showing.
type Activity struct {
	Step, Reply string
	Done        bool
}

// Take adds what an event of the conversation says. folder is the agent's, which
// a tool's path is told under.
func (a *Activity) Take(e transcript.Event, folder string) {
	switch {
	case e.User != nil && e.User.Source == "prompt":
		a.Step = ""
	case e.Text != nil:
		if line := transcript.FirstLine(e.Text.Text); line != "" {
			a.Reply = line
		}
	case e.Call != nil:
		a.Step = step(e.Call, folder)
		if q := e.Call.Questions; len(q) > 0 { // it wrote that too
			a.Reply = transcript.FirstLine(q[0].Question)
		}
	}
}

// Last is what the events at the end of a session's file say its agent did last:
// the tool of the last turn, the first line of what it last wrote, when the last
// of them was, and when each tool call was, by its ID.
func Last(events []transcript.Event, folder string) (a Activity, at time.Time, calls map[string]time.Time) {
	calls = map[string]time.Time{}
	for _, e := range events {
		if e.TS.After(at) {
			at = e.TS
		}
		if a.Take(e, folder); e.Call != nil && !e.TS.IsZero() {
			calls[e.Call.CallID] = e.TS
		}
	}
	return a, at, calls
}

// step is a tool in a few words: "Edit docs/start.md", or the command.
func step(c *transcript.ToolCall, folder string) string {
	if c.Command != nil && c.Path == "" {
		if line := transcript.FirstLine(c.Command.Text); line != "" {
			return line
		}
	}
	what := cmp.Or(c.Path, c.Title)
	if rel, err := filepath.Rel(folder, c.Path); err == nil && folder != "" && filepath.IsAbs(c.Path) && filepath.IsLocal(rel) {
		what = rel
	}
	return strings.TrimSpace(cmp.Or(c.Label, c.Name) + " " + transcript.Chars(what, 200))
}
