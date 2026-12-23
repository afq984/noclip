package claude

import (
	"cmp"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// Activity is what one frame says an agent is doing: the tool it has begun to
// use, the start of what it wrote, or that its turn is over. It's from the
// box's output, so it's only for showing.
type Activity struct {
	Step, Reply string
	Done        bool
}

// ActivityOf reads l. folder is the agent's, which a tool's path is told under.
// Only a whole message counts, so a line doesn't grow letter by letter.
func ActivityOf(l Live, folder string) (a Activity) {
	if l.Unrecognized || l.Type != "assistant" && l.Type != "result" {
		return a
	}
	if l.Type == "result" {
		return Activity{Done: true}
	}
	parsing.Lock()
	defer parsing.Unlock()
	if values(l.Frame) > valueBound {
		return a
	}
	f, err := transcript.Decode(l.Frame)
	if err != nil || f.Get("parent_tool_use_id").String() != "" || f.Get("isSynthetic").Bool() {
		return a // a subagent's, or not the agent's own
	}
	for _, e := range rows.Parse(f, transcript.Context{}) {
		switch {
		case e.Text != nil:
			if line := transcript.FirstLine(e.Text.Text); line != "" {
				a.Reply = line
			}
		case e.Call != nil:
			a.Step = step(e.Call, folder)
		}
	}
	return a
}

// step is a tool in a few words: "Edit docs/start.md", or the command.
func step(c *transcript.ToolCall, folder string) string {
	if c.Command != nil {
		if line := transcript.FirstLine(c.Command.Text); line != "" {
			return line
		}
	}
	what := cmp.Or(c.Path, c.Title)
	if rel, err := filepath.Rel(folder, c.Path); err == nil && folder != "" && filepath.IsAbs(c.Path) && filepath.IsLocal(rel) {
		what = rel
	}
	return strings.TrimSpace(c.Name + " " + transcript.Chars(what, 200))
}
