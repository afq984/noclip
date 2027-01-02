package boxes

import (
	"bytes"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// unbound is a Claude Code agent's view. Its session can move, and no live frame needs the ID.
var unbound = viewHooks{
	newView:       func(*convs, viewKey, string, string, string) view { return claude.NewView() },
	find:          rows.Find,
	nameSubagents: true,
	frame: func(l adapter.Live) frameAction {
		return frameAction{
			added:  l.Type == "user" || l.Type == "assistant",
			prompt: l.Type == "user" && !bytes.Contains(l.Frame, []byte(`"type":"tool_result"`)),
			over:   l.Type == "result",
			moved:  l.Type == claude.NowIn,
		}
	},
}
