// Portions adapted from Collie (MIT), Copyright (c) 2026 Altan Sarisin. See NOTICE.

package transcript

import (
	"strings"
)

var toolNames = func() map[string]string {
	m := map[string]string{}
	groups := map[string]string{"edit": "edit multiedit write notebookedit apply_patch str_replace_editor patch edit_file write_file fs_write str_replace", "exec": "bash shell execute exec run bashoutput exec_command execute_bash bash_background monitor", "read": "read read_file view", "search": "grep glob websearch web_search search list ls google_search source_check", "fetch": "webfetch web_fetch fetch fetch_content", "delete": "delete remove rm", "move": "move rename", "task": "task agent subagent subagent_run subagent_continue subagent_result", "plan": "todo todowrite update_plan", "proposal": "exitplanmode"}
	for kind, names := range groups {
		for _, n := range strings.Fields(names) {
			m[n] = kind
		}
	}
	return m
}()

// words are for the tools of Codex and Antigravity, whose names are for the model: the same for the
// same thing. A name with a namespace has it before the dot. Claude Code's names are words already.
var words = map[string]string{
	"apply_patch":                "Edit",
	"clock.sleep":                "Wait",
	"collaboration.send_message": "Message to agent",
	"collaboration.spawn_agent":  "Agent",
	"edit_file":                  "Edit",
	"exec":                       "Script",
	"exec_command":               "Command",
	"invoke_subagent":            "Agent",
	"manage_task":                "Background command",
	"read_file":                  "Read",
	"run_command":                "Command",
	"search_web":                 "Web search",
	"send_message":               "Message to agent",
	"spawn_agent":                "Agent",
	"subagent":                   "Agent",
	"update_plan":                "To do",
	"view_image":                 "Image",
	"wait":                       "Wait",
	"write_file":                 "Write",
	"write_stdin":                "Input to command",
}

// Word is a ToolCall's Label for a tool of Codex's or Antigravity's, or "" for one that has none.
func Word(name string) string { return words[name] }

func Pick(v *Value, keys ...string) string {
	for _, k := range keys {
		x := v.Get(k)
		s := x.String()
		if strings.TrimSpace(s) != "" {
			return s
		}
		var parts []string
		for _, a := range x.List() {
			if s := a.String(); s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return ""
}
func Summarize(v *Value) string {
	q := v.Get("questions").List()
	if len(q) > 0 {
		if s := q[0].Get("question").String(); s != "" {
			return OneLine(s)
		}
	}
	if s := Pick(v, "file_path", "command", "pattern", "query", "url", "path", "description", "task", "prompt"); s != "" {
		return OneLine(s)
	}
	for _, p := range v.Pairs() {
		if strings.TrimSpace(p.Value.String()) != "" {
			return OneLine(p.Value.String())
		}
	}
	for _, p := range v.List() {
		if strings.TrimSpace(p.String()) != "" {
			return OneLine(p.String())
		}
	}
	return ""
}
func Tool(id, name string, v *Value) *ToolCall {
	lower := strings.ToLower(name)
	kind := toolNames[lower]
	if kind == "" {
		kind = "other"
	}
	c := &ToolCall{CallID: id, Name: name, Tool: kind, Title: Summarize(v)}
	if qs := questions(v); len(qs) > 0 {
		c.Tool = "question"
		c.Questions = qs
		c.Title = OneLine(qs[0].Question)
		return c
	}
	switch kind {
	case "edit":
		c.Path = Pick(v, "file_path", "notebook_path", "path", "filePath")
		c.ReplaceAll = v.Get("replace_all").Bool()
		if lower == "edit" || lower == "write" {
			f := FileDiff{Path: c.Path, Op: "modify"}
			hu := Hunk{Lines: []string{}}
			if lower == "write" {
				f.Op = "write"
			} else {
				for _, s := range splitContent(v.Get("old_string").String()) {
					hu.Lines = append(hu.Lines, "-"+s)
					f.Removed++
				}
			}
			content := v.Get("new_string").String()
			if lower == "write" {
				content = v.Get("content").String()
			}
			for _, s := range splitContent(content) {
				hu.Lines = append(hu.Lines, "+"+s)
				f.Added++
			}
			f.Hunks = []Hunk{hu}
			c.Diff = &Diff{Files: []FileDiff{f}}
		}
	case "exec":
		c.Command = &Clip{Text: Pick(v, "command", "cmd", "script")}
		c.Channel = ParseChannelCall(c.Command.Text)
	case "read":
		c.Path = Pick(v, "file_path", "path", "filePath")
		start := first(v, "offset", "line", "startLine")
		limit := first(v, "limit", "count")
		if start != nil && start.Int() > 0 {
			c.Line = start.Int()
		}
		if start != nil && limit != nil {
			c.Range = &[2]int{start.Int(), start.Int() + limit.Int()}
		}
	case "search":
		c.Query = Pick(v, "pattern", "query", "q", "claim")
		c.Where = Pick(v, "path", "glob", "include")
		if c.Where == "" && (strings.Contains(lower, "web") || lower == "google_search" || lower == "source_check") {
			c.Where = "web"
		}
	case "fetch":
		c.URL = Pick(v, "url", "uri")
	case "delete", "move":
		c.Path = Pick(v, "file_path", "path", "source", "from")
		c.To = Pick(v, "to", "destination", "new_path")
	case "task":
		c.Agent = &AgentRef{Type: Pick(v, "subagent_type", "agent", "agent_type", "model"), Desc: Pick(v, "description", "label", "task"), Prompt: &Clip{Text: v.Get("prompt").String()}}
	case "plan":
		if v.Get("merge").Bool() {
			c.Tool = "other"
			break
		}
		items := first(v, "tasks", "todos", "plan").List()
		for i, x := range items {
			if i >= 200 {
				break
			}
			title := Chars(strings.TrimSpace(Pick(x, "title", "content", "step")), 200)
			if title == "" {
				continue
			}
			status := strings.ToLower(x.Get("status").String())
			switch status {
			case "done", "completed", "complete":
				status = "done"
			case "in_progress", "in-progress", "inprogress", "active":
				status = "in_progress"
			case "blocked":
			case "dropped", "cancelled", "canceled":
				status = "dropped"
			default:
				status = "pending"
			}
			c.Plan = append(c.Plan, PlanItem{title, status})
		}
	case "proposal":
		text := v.Get("plan").String()
		if c.Title = PlanTitle(text); text != "" {
			c.Proposal = NewProposal(text)
		}
	case "other":
		c.Quiet = strings.HasPrefix(lower, "mem_") || lower == "gentle_odd_phase" || lower == "job_list"
	}
	return c
}
func first(v *Value, keys ...string) *Value {
	for _, k := range keys {
		if x := v.Get(k); x != nil {
			return x
		}
	}
	return nil
}
func splitContent(s string) []string {
	if s == "" {
		return nil
	}
	// A final newline ends the last line and begins none.
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
func questions(v *Value) []Question {
	items := v.Get("questions").List()
	if len(items) == 0 && v.Get("question").String() != "" {
		items = []*Value{v}
	}
	var out []Question
	for i, q := range items {
		if i >= 9 {
			break
		}
		opts := q.Get("options")
		if s := opts.String(); s != "" && len(s) <= 20000 {
			opts, _ = decodeArray(s)
		}
		if opts == nil || !opts.IsArray {
			continue
		}
		text := Chars(strings.TrimSpace(q.Get("question").String()), 500)
		if text == "" {
			continue
		}
		x := Question{Question: text, Header: Chars(strings.TrimSpace(q.Get("header").String()), 80), Multiple: q.Get("multiple").Bool() || q.Get("multiSelect").Bool() || q.Get("selection", "mode").String() == "multiple"}
		for j, o := range opts.List() {
			if j >= 20 {
				break
			}
			label := o.String()
			if o.IsObject {
				label = o.Get("label").String()
			}
			label = Chars(strings.TrimSpace(label), 200)
			if label == "" {
				continue
			}
			x.Options = append(x.Options, Option{label, Chars(strings.TrimSpace(o.Get("description").String()), 500)})
		}
		out = append(out, x)
	}
	return out
}
func decodeArray(s string) (*Value, error) {
	v, e := Decode([]byte(`{"array":` + s + `}`))
	return v.Get("array"), e
}
