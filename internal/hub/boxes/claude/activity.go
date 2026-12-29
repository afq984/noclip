package claude

import (
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// ActivityOf is what l says the agent does. folder is as for Activity.Take.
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
		a.Take(e, folder)
	}
	return a
}
