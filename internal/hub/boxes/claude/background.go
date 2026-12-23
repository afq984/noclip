package claude

// The work Claude Code says still runs beside or after its main turn. It sends
// the whole list on each change (system/background_tasks_changed), and nothing
// when a process starts, so a new process's decoder starts with none.

import (
	"encoding/json"
	"log"
	"sync"
)

var unknownTasks struct {
	sync.Mutex
	seen map[string]bool
}

// logUnknownTask logs a task type once. The box wrote it, so it is cut short and
// quoted, and no more than a few are kept.
func logUnknownTask(kind string) {
	kind = kind[:min(len(kind), 64)]
	unknownTasks.Lock()
	defer unknownTasks.Unlock()
	if unknownTasks.seen[kind] || len(unknownTasks.seen) >= 16 {
		return
	}
	if unknownTasks.seen == nil {
		unknownTasks.seen = map[string]bool{}
	}
	unknownTasks.seen[kind] = true
	log.Printf("claude: background task of the unknown type %q counts as an agent", kind)
}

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
		case t.Type == "local_agent", t.Type == "local_workflow", t.Type == "remote_agent":
			n.Agents++
		default:
			logUnknownTask(t.Type)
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
