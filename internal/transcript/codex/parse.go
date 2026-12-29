// Portions adapted from Collie (MIT), Copyright (c) 2026 Altan Sarisin. See internal/transcript/NOTICE.

package codex

import (
	"cmp"
	"encoding/json"
	t "github.com/afq984/noclip/internal/transcript"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const Version = "codex11"

var hookWrapper = regexp.MustCompile(`(?s)^<hook_prompt(?:[[:space:]]+([^>]*))?>(.*)</hook_prompt>$`)
var hookRunID = regexp.MustCompile(`(?:^|[[:space:]])hook_run_id[[:space:]]*=`)

var refused = regexp.MustCompile(`(?i)rejected by user|aborted by user`)

func Parse(v *t.Value, ctx t.Context) (got []t.Event) {
	defer t.Guard(&got, v, ctx.Off)
	p := v.Get("payload")
	var out []t.Event
	switch typ := v.Get("type").String(); typ {
	case "session_meta":
		if p.Has("history_base") {
			out = []t.Event{{Kind: "boundary", Boundary: &t.Boundary{Type: "rewound"}}}
		}
	case "response_item":
		switch sub := p.Get("type").String(); sub {
		case "message":
			role := p.Get("role").String()
			if v.Get("metadata", "compaction_output").Bool() {
				break // the summary for the model, of which "compacted" tells
			}
			var pieces []string
			blockType := "output_text"
			if role == "user" {
				blockType = "input_text"
			}
			content := p.Get("content").List()
			kinds := p.Get("internal_chat_message_metadata_passthrough", "content_item_kinds").List()
			theirs := func(kind *t.Value) bool { return !ownKinds[kind.String()] }
			typed := v.Get("metadata", "client_authored").Bool() || slices.ContainsFunc(kinds, func(kind *t.Value) bool { return kind.String() == "user.text" })
			all := len(kinds) > 0 && !slices.ContainsFunc(kinds, theirs)
			for i, b := range content {
				own := role == "user" && (all || len(kinds) == len(content) && !theirs(kinds[i]))
				if b.Get("type").String() == blockType && !own {
					pieces = append(pieces, b.Get("text").String())
				}
			}
			text := strings.Join(pieces, "\n")
			if len(kinds) == 1 && kinds[0].String() == "multi_agent.subagent_notification" {
				out = []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "task-notification", Clip: t.Clip{Text: reportOf(text)}}}}
			} else if role == "user" && !strings.HasPrefix(strings.TrimSpace(text), "<environment_context>") && (typed || !reviewed.MatchString(text)) {
				u := &t.UserMsg{Source: "prompt", Clip: t.Clip{Text: text}}
				for _, b := range p.Get("content").List() {
					if b.Get("type").String() == "input_image" {
						u.Images = append(u.Images, t.ImageBlock(b))
					}
				}
				if len(u.Images) == 0 {
					if notice := userNotice(p, text); notice != nil {
						out = []t.Event{{Kind: "notice", Notice: notice}}
						break
					}
				}
				if text != "" || len(u.Images) > 0 {
					out = []t.Event{{Kind: "user", User: u}}
				}
			} else if role == "assistant" && text != "" {
				out = []t.Event{{Kind: "text", Text: &t.Text{Clip: t.Clip{Text: text}}}}
			}
		case "additional_tools", "configuration_update":
			// Tool definitions, and the effort once it has changed, are harness context, not
			// conversation speech.
		case "agent_message":
			// These are inter-agent words, never operator prompts. Encrypted
			// blocks are transport context and must not enter displayed text.
			text := t.Flatten(p.Get("content"))
			if text != "" {
				out = []t.Event{{Kind: "text", Text: &t.Text{Clip: t.Clip{Text: text}}}}
			}
		case "reasoning":
			var parts []string
			for _, x := range p.Get("summary").List() {
				if s := x.Get("text").String(); s != "" {
					parts = append(parts, s)
				}
			}
			s := strings.Join(parts, "\n")
			out = []t.Event{{Kind: "thinking", Thinking: &t.Thinking{Clip: t.Clip{Text: s}, Hidden: strings.TrimSpace(s) == ""}}}
		case "function_call", "custom_tool_call":
			name := p.Get("name").String()
			id := t.Pick(p, "call_id", "id")
			if sub == "custom_tool_call" && name == "exec" {
				script := p.Get("input").String()
				call := &t.ToolCall{CallID: id, Name: name, Label: t.Word(name), Tool: "other", Quiet: true, Title: t.FirstLine(script)}
				if command := codeModeCommand(script); command != "" {
					if channel := t.ParseChannelCall(command); channel != nil {
						call.Tool, call.Quiet, call.Title = "exec", false, t.FirstLine(command)
						call.Command = &t.Clip{Text: command}
						call.Channel = channel
					}
				}
				out = []t.Event{{Kind: "call", Call: call}}
				break
			}
			arg := p.Get("arguments")
			if sub == "custom_tool_call" {
				arg = p.Get("input")
			}
			input := arg
			raw := arg.String()
			if raw != "" {
				input, _ = t.Decode([]byte(raw))
				if input == nil && sub == "custom_tool_call" {
					input = &t.Value{IsObject: true, Object: []t.Pair{{Key: "script", Value: &t.Value{Scalar: raw}}}}
				}
			}
			c := t.Tool(id, name, input)
			if c.Title == "" {
				c.Title = t.OneLine(raw)
			}
			// Another namespace is a tool of someone else's, which can have any name.
			if in := p.Get("namespace").String(); in != "" {
				name = in + "." + name
			}
			c.Label = t.Word(name)
			out = []t.Event{{Kind: "call", Call: c}}
		case "function_call_output", "custom_tool_call_output":
			text, exit := Output(p.Get("output"))
			status := "ok"
			if exit != nil && *exit != 0 {
				status = "error"
			}
			if refused.MatchString(text) {
				status = "denied"
			}
			r := &t.ToolResult{Channel: t.ParseChannelResult(t.StripANSI(text)), CallID: t.Pick(p, "call_id", "id"), Status: status, Clip: t.Clip{Text: t.StripANSI(text)}, Lines: t.Lines(t.StripANSI(text)), Exit: exit}
			if sub == "custom_tool_call_output" && (p.Get("name").String() == "" || p.Get("name").String() == "exec") {
				r.Script = true
				if r.Channel == nil {
					r.More = &t.More{}
					r.Status = "ok"
				}
			}
			out = []t.Event{{Kind: "result", Result: r}}
		case "web_search_call": // the item WebSearch says the same
		default:
			out = []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:response_item/" + sub}}}
		}
	case "event_msg":
		switch p.Get("type").String() {
		case "turn_aborted":
			if p.Get("reason").String() == "interrupted" {
				out = []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "interrupted", Clip: t.Clip{Text: "Interrupted"}}}}
			}
		case "task_complete":
			// Of a turn that failed. Codex writes no message then.
			if e := p.Get("error"); e != nil && e.IsObject {
				out = []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "failed", Clip: t.Clip{Text: t.StripANSI(e.Get("message").String())}}}}
			}
		case "item_completed":
			item := p.Get("item")
			switch typ := item.Get("type").String(); typ {
			case "CommandExecution":
				out = command(item)
			case "FileChange":
				out = fileChange(item)
			case "SubAgentActivity":
				out = subagent(item)
			case "Extension":
				out = extension(item)
			case "WebSearch":
				out = webSearch(item)
			case "UserMessage", "Reasoning", "HookPrompt":
			case "AgentMessage":
				out = toUser(item) // any other is a "message" too
			case "McpToolCall", "ImageView": // the call and its output have rows of their own
			case "ContextCompaction": // "compacted" says so
			case "EnteredReviewMode":
				out = []t.Event{{Kind: "user", User: &t.UserMsg{Source: "command", Clip: t.Clip{Text: reviewOf(item)}}}}
			case "ExitedReviewMode": // the agent's message after it has the same text
			default:
				out = []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:item/" + typ}}}
			}
		}
	case "compacted":
		out = []t.Event{{Kind: "boundary", Boundary: &t.Boundary{Type: "compaction"}}}
	case "turn_context", "world_state", "token_usage_record", "metadata", "internal_chat_message_metadata_passthrough", "inter_agent_communication_metadata":
	default:
		out = []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:" + typ}}}
	}
	return t.Stamp(out, v, ctx.Off)
}

// Async is the delivery of a message that Codex sends the user with a tool while it works on. One
// with questions has them and their choices as a list in its text. What the user answers is a
// message of theirs like any other.
const Async = "async"

func toUser(item *t.Value) []t.Event {
	var pieces []string
	for _, b := range item.Get("content").List() {
		pieces = append(pieces, b.Get("text").String())
	}
	text := strings.Join(pieces, "\n")
	if item.Get("delivery").String() != Async || text == "" {
		return nil
	}
	return []t.Event{{Kind: "text", Text: &t.Text{Clip: t.Clip{Text: text}, ToUser: true}}}
}

// ownKinds are the kinds of what Codex tells the model in the user's messages, or under
// the user's name. Pieces of any other kind are shown, as they may have the user's words.
var ownKinds = map[string]bool{
	"agents_md.instructions":             true,
	"environments.environment_context":   true,
	"generic.turn_aborted":               true, // after an Interrupt, which has a row of its own
	"images.resize_notice":               true,
	"images.wrapper":                     true, // the name and the path around a picture
	"skills.selected_skill_instructions": true, // after the message that names the skill
}

// reviewed is what Codex tells the model of a review, in the user's name. The user can have typed
// the same, and that is shown.
var reviewed = regexp.MustCompile(`^\s*<user_action>\s*<context>User initiated a review task`)

// reviewOf is the command that began a review, as one types it.
func reviewOf(item *t.Value) string {
	target := item.Get("target")
	switch target.Get("type").String() {
	case "uncommittedChanges":
		return "/review"
	case "custom":
		return strings.TrimSpace("/review " + target.Get("instructions").String())
	}
	return strings.TrimSpace("/review " + item.Get("user_facing_hint").String())
}

// reportOf is what a subagent said last, or else its state, from Codex's note about it.
func reportOf(note string) string {
	said := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(note), "<subagent_notification>"), "</subagent_notification>")
	v, _ := t.Decode([]byte(said)) // of a damaged note the whole is shown
	status := v.Get("status")
	for _, state := range status.Pairs() { // one, with what goes with it
		return cmp.Or(state.Value.String(), state.Key)
	}
	return cmp.Or(status.String(), note)
}

func userNotice(p *t.Value, text string) *t.Notice {
	asHook := false
	for _, entry := range p.Get("internal_chat_message_metadata_passthrough", "content_item_metadata").List() {
		source := entry.Get("provenance")
		if source.Get("type").String() == "harness" && source.Get("hook").Bool() {
			asHook = true
			break
		}
	}
	if wrapped := hookWrapper.FindStringSubmatch(strings.TrimSpace(text)); wrapped != nil && (asHook || hookRunID.MatchString(wrapped[1])) {
		asHook = true
		text = strings.TrimSpace(wrapped[2])
	}
	if notice := t.Doorbell(text); notice != nil {
		return notice
	}
	if asHook {
		return &t.Notice{Code: "hook-prompt", Clip: t.Clip{Text: text}}
	}
	return nil
}

func Output(v *t.Value) (string, *int) {
	raw := v.String()
	if raw == "" {
		return t.Flatten(v), nil
	}
	wrapped, e := t.Decode([]byte(raw))
	if e != nil || !wrapped.Has("output") {
		if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") {
			if output := codeModeOutput(wrapped); output != "" {
				return output, nil
			}
		}
		return raw, nil
	}
	text := wrapped.Get("output").String()
	if text == "" {
		text = t.Flatten(wrapped.Get("output"))
	}
	var exit *int
	if x := wrapped.Get("metadata", "exit_code"); x != nil {
		n := x.Int()
		exit = &n
	}
	return text, exit
}
func command(v *t.Value) []t.Event {
	var argv []string
	for _, x := range v.Get("command").List() {
		argv = append(argv, x.String())
	}
	s := strings.Join(argv, " ")
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		s = argv[2]
	}
	c := &t.ToolCall{CallID: v.Get("id").String(), Name: "exec_command", Label: t.Word("exec_command"), Tool: "exec", Title: t.FirstLine(s), Channel: t.ParseChannelCall(s), Command: &t.Clip{Text: s}}
	parsed := v.Get("parsed_cmd").List()
	read := len(parsed) > 0
	for _, x := range parsed {
		if x.Get("type").String() != "read" {
			read = false
		}
	}
	if read {
		c.Tool = "read"
		if c.Path = parsed[0].Get("path").String(); c.Path != "" {
			c.Label = "Read"
		}
	}
	status := "error"
	code := v.Get("exit_code")
	var exit *int
	if code != nil && code.Scalar != nil {
		n := code.Int()
		exit = &n
	}
	if v.Get("status").String() == "completed" && exit != nil && *exit == 0 {
		status = "ok"
	}
	text := t.StripANSI(v.Get("aggregated_output").String())
	r := &t.ToolResult{Channel: t.ParseChannelResult(text), CallID: c.CallID, Status: status, Exit: exit, Clip: t.Clip{Text: text}, Lines: t.Lines(text)}
	return []t.Event{{Kind: "call", Call: c}, {Kind: "result", Result: r}}
}
func fileChange(v *t.Value) []t.Event {
	changes := append([]t.Pair(nil), v.Get("changes").Pairs()...)
	sort.Slice(changes, func(i, j int) bool { return changes[i].Key < changes[j].Key })
	d := &t.Diff{Files: []t.FileDiff{}}
	for _, p := range changes {
		op := p.Value.Get("type").String()
		if op == "update" {
			op = "modify"
		}
		move := p.Value.Get("move_path").String()
		if move != "" {
			op = "move"
		}
		f := t.FileDiff{Path: p.Key, MoveTo: move, Op: op, Hunks: Unified(p.Value.Get("unified_diff").String())}
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				if strings.HasPrefix(line, "+") {
					f.Added++
				}
				if strings.HasPrefix(line, "-") {
					f.Removed++
				}
			}
		}
		d.Files = append(d.Files, f)
	}
	id := v.Get("id").String()
	path := ""
	if len(d.Files) > 0 {
		path = d.Files[0].Path
	}
	c := &t.ToolCall{CallID: id, Name: "apply_patch", Label: t.Word("apply_patch"), Tool: "edit", Title: t.OneLine(path), Path: path, Diff: d}
	status := "error"
	if v.Get("status").String() == "completed" {
		status = "ok"
	}
	text := t.StripANSI(v.Get("stderr").String())
	return []t.Event{{Kind: "call", Call: c}, {Kind: "result", Result: &t.ToolResult{CallID: id, Status: status, Clip: t.Clip{Text: text}, Lines: t.Lines(text)}}}
}

var hunk = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func Unified(s string) []t.Hunk {
	var out []t.Hunk
	for _, line := range strings.Split(s, "\n") {
		if m := hunk.FindStringSubmatch(line); m != nil {
			num := func(s string, def int) int {
				if s == "" {
					return def
				}
				n, _ := strconv.Atoi(s)
				return n
			}
			out = append(out, t.Hunk{Old: [2]int{num(m[1], 0), num(m[2], 1)}, New: [2]int{num(m[3], 0), num(m[4], 1)}, Lines: []string{}})
			continue
		}
		if len(out) > 0 && len(line) > 0 && (line[0] == ' ' || line[0] == '+' || line[0] == '-') {
			out[len(out)-1].Lines = append(out[len(out)-1].Lines, line)
		}
	}
	return out
}

// Lifecycle item ids are unique per activity, not per child. A namespaced
// thread id gives all row-local parses the same pairing key without state.
func subagent(v *t.Value) []t.Event {
	id := v.Get("agent_thread_id").String()
	kind := v.Get("kind").String()
	callID := "codex-agent:" + id
	if id == "" {
		return []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:item/SubAgentActivity"}}}
	}
	switch kind {
	case "started":
		return []t.Event{{Kind: "call", Call: &t.ToolCall{CallID: callID, Name: "subagent", Label: t.Word("subagent"), Tool: "task", Title: "Subagent started", Agent: &t.AgentRef{Type: v.Get("model").String(), Desc: v.Get("agent_path").String()}}}}
	case "interacted", "completed":
		return []t.Event{{Kind: "task", Task: &t.TaskUpdate{CallID: callID, AgentID: id, Status: kind}}}
	default:
		return []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:subagent/" + kind}}}
	}
}

func extension(v *t.Value) []t.Event {
	kind := v.Get("kind").String()
	if kind == "clock.sleep" {
		return nil // the call and its output have rows of their own
	}
	if kind != "web.search" {
		return []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:extension/" + kind}}}
	}
	return webSearch(v)
}

// webSearch is one that the model's own service or an extension made.
func webSearch(v *t.Value) []t.Event {
	action := v.Get("action")
	c := &t.ToolCall{CallID: v.Get("id").String(), Name: "web.search", Label: "Web search", Tool: "search", Where: "web"}
	switch action.Get("type").String() {
	case "search":
		c.Query = action.Get("query").String()
		if c.Query == "" {
			var queries []string
			for _, q := range action.Get("queries").List() {
				queries = append(queries, q.String())
			}
			c.Query = strings.Join(queries, "\n")
		}
		if c.Query == "" {
			c.Query = v.Get("query").String()
		}
		c.Title = t.OneLine(c.Query)
	case "openPage", "open_page":
		c.Tool, c.Label = "fetch", "Web page"
		c.Where = ""
		c.URL = action.Get("url").String()
		c.Title = t.OneLine(c.URL)
	case "findInPage", "find_in_page":
		c.Label, c.Query = "Find in page", action.Get("pattern").String()
		c.Where = action.Get("url").String()
		if c.Where == "" {
			c.Where = "web"
		}
		c.Title = t.OneLine(c.Query)
	default:
		return []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "codex:web/" + action.Get("type").String()}}}
	}
	if c.Title == "" {
		c.Title = "Web search"
	}
	var results []string
	for _, result := range v.Get("results").List() {
		var parts []string
		for _, key := range []string{"title", "url", "snippet"} {
			if s := result.Get(key).String(); s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			results = append(results, strings.Join(parts, "\n"))
		}
	}
	text := strings.Join(results, "\n\n")
	return []t.Event{{Kind: "call", Call: c}, {Kind: "result", Result: &t.ToolResult{CallID: c.CallID, Status: "ok", Clip: t.Clip{Text: text}, Lines: t.Lines(text)}}}
}

func codeModeCommand(script string) string {
	const call = "tools.exec_command("
	_, body, ok := strings.Cut(script, call)
	if !ok {
		return ""
	}
	var args struct{ Cmd string }
	if json.NewDecoder(strings.NewReader(body)).Decode(&args) != nil {
		return ""
	}
	return args.Cmd
}

func codeModeOutput(value *t.Value) string {
	for _, key := range []string{"stdout", "text", "content"} {
		if out := value.Get(key); out != nil {
			if text := out.String(); text != "" {
				if inner, err := t.Decode([]byte(text)); err == nil {
					if nested := inner.Get("output").String(); nested != "" {
						return nested
					}
				}
				return text
			}
		}
	}
	return ""
}
