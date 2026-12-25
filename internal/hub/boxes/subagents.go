package boxes

import (
	"log"

	"github.com/afq984/noclip/internal/box/launch"
	rows "github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// nameSubagents puts the subagent's ID into the result of a step that doesn't have
// it, as that of a subagent that was interrupted: Claude Code writes it only into a
// file beside the subagent's own. A box's files aren't read for it.
func (m *Manager) nameSubagents(box, session string, entries []conv.Entry) {
	if box != launch.HostID {
		return
	}
	var started map[string]rows.Meta // by the step, once one is asked for
	for _, e := range entries {
		for _, event := range e.Events {
			r := event.Result
			if r == nil || r.Status == "ok" || r.AgentID != "" {
				continue
			}
			if started == nil {
				var home string
				if err := m.store.DB.QueryRowContext(m.ctx, "SELECT home FROM boxes WHERE id=?", box).Scan(&home); err != nil {
					log.Printf("box %s: the home, for its subagents: %v", box, err)
					return
				}
				started = rows.Agents(home, session)
			}
			r.AgentID = started[r.CallID].AgentID
		}
	}
}
