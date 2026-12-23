package claude

// The work Claude Code says still runs beside or after its main turn. It sends
// the whole list on each change (system/background_tasks_changed), and nothing
// when a process starts, so a new process's decoder starts with none.

import "encoding/json"

// Background counts that work by what waits for it: agents, which the turn's
// end doesn't finish, and commands, which may never end.
type Background struct {
	Agents   int `json:"agents,omitempty"`
	Commands int `json:"commands,omitempty"`
}

// background takes one list, and reports whether the counts changed. A damaged
// list changes nothing. A task of a type not known here counts as an agent, so
// that "finished" is said too late rather than too early.
func (s *state) background(list json.RawMessage) bool {
	var tasks []struct {
		Type    string `json:"task_type"`
		Ambient bool   `json:"ambient"` // not the user's work
	}
	if json.Unmarshal(list, &tasks) != nil {
		return false
	}
	var n, old Background
	for _, t := range tasks {
		switch {
		case t.Ambient:
		case t.Type == "local_bash", t.Type == "monitor_ws", t.Type == "monitor_mcp", t.Type == "mcp_task":
			n.Commands++
		default:
			n.Agents++
		}
	}
	if s.Background != nil {
		old = *s.Background
	}
	if s.Background = &n; n == (Background{}) {
		s.Background = nil
	}
	return n != old
}
