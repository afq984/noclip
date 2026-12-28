package boxes

import (
	"bytes"
	"context"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
	threads "github.com/afq984/noclip/internal/transcript/codex"
)

// A view may need the session ID before it can take even its first live frame.
// Until then the unbound view holds frames for harnesses that can move sessions.
type viewHooks struct {
	newView             func(c *convs, k viewKey, user, session, run string) view
	allowed             func(box string) bool
	find                func(home, session string) (string, error)
	frame               func(claude.Live) frameAction
	bind, nameSubagents bool
	// fileFirst says that the file has a text as soon as it comes live, and can change without
	// a frame or a new size. So the view is of one run, and is read often: as its NextRead says,
	// and every two seconds while someone looks. Frames can go, as nothing is lost with them.
	fileFirst bool
}

type frameAction struct {
	added, read, prompt, over, moved bool
}

type viewSources struct {
	links   func(ctx context.Context, box, session string) (map[int64]agy.Link, error)
	refused func(context.Context, viewKey) (map[string]agy.Refused, error)
	said    func(context.Context, viewKey) ([]codex.Asked, *transcript.Notice, error)
}

var unbound = viewHooks{
	newView:       func(*convs, viewKey, string, string, string) view { return claude.NewView() },
	allowed:       func(string) bool { return true },
	find:          rows.Find,
	nameSubagents: true,
	frame: func(l claude.Live) frameAction {
		return frameAction{
			added:  l.Type == "user" || l.Type == "assistant",
			prompt: l.Type == "user" && !bytes.Contains(l.Frame, []byte(`"type":"tool_result"`)),
			over:   l.Type == "result",
			moved:  l.Type == claude.NowIn,
		}
	},
}

var threadView = viewHooks{
	newView: func(c *convs, k viewKey, user, session, _ string) view {
		short := HomeShort(user)
		return &codexView{codex.NewView(user, session), func(ctx context.Context) ([]codex.Asked, *transcript.Notice, error) {
			asked, top, err := c.said(ctx, k)
			if top != nil {
				for i, folder := range top.LeftOut.Folders {
					top.LeftOut.Folders[i] = short(folder)
				}
			}
			return asked, top, err
		}}
	},
	allowed: func(box string) bool { return box == launch.HostID },
	find:    threads.FindSession,
	bind:    true,
	frame: func(l claude.Live) frameAction {
		return frameAction{
			added: l.Type == "item/completed",
			read:  l.Type == "item/started" || l.Type == "item/completed",
			over:  l.Type == "turn/completed",
		}
	},
}

var stepView = viewHooks{
	newView: func(c *convs, k viewKey, user, session, run string) view {
		v := newAgyView(user, session, run)
		v.known = func(ctx context.Context) (links map[int64]agy.Link, refused map[string]agy.Refused, err error) {
			if links, err = c.links(ctx, k.box, session); err == nil {
				refused, err = c.refused(ctx, k)
			}
			return links, refused, err
		}
		return v
	},
	allowed:   func(box string) bool { return box == launch.HostID },
	bind:      true,
	fileFirst: true,
	frame: func(l claude.Live) frameAction {
		switch l.Type {
		case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update":
			return frameAction{read: true}
		}
		return frameAction{read: l.Unrecognized}
	},
}
