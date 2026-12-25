package claude

// The work Claude Code says still runs beside or after its main turn. It sends
// the whole list on each change (system/background_tasks_changed), and nothing
// when a process starts, so a new process's decoder starts with none.

import (
	"encoding/json"
	"log"
	"reflect"
	"slices"
	"sync"
	"time"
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

// Background is that work, and the subagents that the main turn itself waits for,
// which are in no list of Claude Code's. Agents and Commands count it by what
// waits for it: agents, which the turn's end doesn't finish, and commands, which
// may never end.
type Background struct {
	Agents   int    `json:"agents,omitempty"`
	Commands int    `json:"commands,omitempty"`
	Tasks    []Task `json:"tasks,omitempty"` // those that fit into maxTasks, in the order they came
	// The turn waits for a subagent that had no room, so it isn't counted and nothing
	// tells of its end. Until the turn's.
	Unlisted bool `json:"unlisted,omitempty"`
}

// Task is one of them, as the app gets it (hub.BoxTask).
type Task struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`                  // "agent" or "command", as counted
	Type        string `json:"type,omitempty"`        // a subagent's
	Description string `json:"description,omitempty"` // the model's words, or a command without any
	StartedAt   int64  `json:"startedAt,omitempty"`   // ms, by the harness's clock; 0 if it doesn't say
	Waited      bool   `json:"waited,omitempty"`      // the main turn waits for it
	Call        string `json:"call,omitempty"`        // then, the tool use that started it
}

const (
	maxTasks       = 3 << 10 // the encoded list
	maxDescription = 200
	maxTaskName    = 80 // an ID or a type
)

// tasks takes a system frame, and reports whether it changed the work.
func (s *state) tasks(f fields) bool {
	var b Background
	if s.Background != nil {
		b = *s.Background
	}
	old := b
	switch f.str("subtype") {
	case "background_tasks_changed":
		b = b.listed(f["tasks"])
	case "task_started":
		// Only what Claude Code says isn't in the background: it lists the rest. What
		// a subagent waits for is part of its work.
		if s.Turn == nil || string(f["is_backgrounded"]) != "false" || f.str("task_type") != "local_agent" || f.str("parent_task_id") != "" {
			return false
		}
		t := newTask(f)
		if at, err := time.Parse(time.RFC3339, f.str("written_at")); err == nil {
			t.StartedAt = at.UnixMilli()
		}
		t.Call = clip(f.str("tool_use_id"), maxTaskName)
		if t.Waited = true; b.takes(t) {
			b.wait(t)
		}
	case "task_notification":
		b = b.ended(func(t Task) bool { return t.ID == f.str("task_id") })
	default:
		return false
	}
	s.setBackground(b)
	return !reflect.DeepEqual(old, b)
}

func (s *state) setBackground(b Background) {
	if s.Background = &b; b.Agents+b.Commands == 0 && !b.Unlisted {
		s.Background = nil
	}
}

func newTask(f fields) Task {
	return Task{ID: f.str("task_id"), Kind: "agent", Type: clip(f.str("subagent_type"), maxTaskName),
		Description: clip(f.str("description"), maxDescription)}
}

// takes reports whether a task can be listed if there is room: its ID is one, and
// isn't there yet.
func (b *Background) takes(t Task) bool {
	return t.ID != "" && len(t.ID) <= maxTaskName && !slices.ContainsFunc(b.Tasks, func(o Task) bool { return o.ID == t.ID })
}

// add lists a task, and reports whether it could.
func (b *Background) add(t Task) bool {
	if !b.takes(t) {
		return false
	}
	tasks := append(slices.Clone(b.Tasks), t)
	if data, _ := json.Marshal(tasks); len(data) > maxTasks {
		return false
	}
	b.Tasks = tasks
	return true
}

// wait lists and counts a subagent that the turn waits for.
func (b *Background) wait(t Task) {
	if b.add(t) {
		b.Agents++
	} else {
		b.Unlisted = true // its end couldn't be counted
	}
}

// ended is b without those of the subagents the turn waits for that are over.
func (b Background) ended(over func(Task) bool) (n Background) {
	n.Agents, n.Commands, n.Unlisted = b.Agents, b.Commands, b.Unlisted
	for _, t := range b.Tasks {
		if t.Waited && over(t) {
			n.Agents--
		} else {
			n.Tasks = append(n.Tasks, t)
		}
	}
	return n
}

// listed is b after one list of Claude Code's; a damaged one changes nothing. A
// task of a type not known here counts as an agent, so that "finished" is said
// too late rather than too early. What was there keeps its place, so that no row
// moves in the app, and what the turn waits for stays.
func (b Background) listed(list json.RawMessage) (n Background) {
	var all []fields
	if json.Unmarshal(list, &all) != nil {
		return b
	}
	n.Unlisted = b.Unlisted
	var tasks []Task
	for _, f := range all {
		if string(f["ambient"]) == "true" { // not the user's work
			continue
		}
		t := newTask(f)
		json.Unmarshal(f["start_time"], &t.StartedAt)
		switch kind := f.str("task_type"); kind {
		case "local_bash", "monitor_ws", "monitor_mcp", "mcp_task":
			t.Kind = "command"
			n.Commands++
		case "local_agent", "local_workflow", "remote_agent":
			n.Agents++
		default:
			logUnknownTask(kind)
			n.Agents++
		}
		tasks = append(tasks, t)
	}
	for _, t := range b.Tasks {
		if i := slices.IndexFunc(tasks, func(o Task) bool { return o.ID == t.ID }); i >= 0 {
			n.add(tasks[i])
		} else if t.Waited {
			n.wait(t)
		}
	}
	for _, t := range tasks {
		if n.takes(t) && !n.add(t) {
			break // full: a box can list very many, and each try takes time
		}
	}
	return n
}
