package boxes

import (
	"bytes"
	"context"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// unbound is for Claude Code's conversations, whose frames a view takes before it knows the session.
var unbound = viewHooks{
	newView:       func(*convs, viewKey, string, string, string) view { return claude.NewView() },
	find:          rows.Find,
	nameSubagents: true,
	hasRecord: func(ctx context.Context, place ops.Place, session string) (bool, error) {
		part, err := claude.ReadRange(ctx, place, session, 0, 1) // without a file it's empty, and no error
		return part.Size > 0, err
	},
	last: func(ctx context.Context, place ops.Place, folder, session string) (adapter.Activity, time.Time, map[string]time.Time, error) {
		return claude.Last(ctx, folder, func(off, n int64) (adapter.Range, error) {
			return claude.ReadRange(ctx, place, session, off, n)
		})
	},
	frame: func(l adapter.Live) frameAction {
		return frameAction{
			added:  l.Type == "user" || l.Type == "assistant",
			prompt: l.Type == "user" && !bytes.Contains(l.Frame, []byte(`"type":"tool_result"`)),
			over:   l.Type == "result",
			moved:  l.Type == claude.NowIn,
		}
	},
}

// readSession reads a session's file in its box, if that's open.
func (m *Manager) readSession(ctx context.Context, box, session string, off, n int64) (adapter.Range, error) {
	r := m.opened(box)
	if r == nil {
		return adapter.Range{}, ErrAway
	}
	return claude.ReadRange(ctx, r.place(), session, off, n)
}
