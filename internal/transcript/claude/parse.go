// Portions adapted from Collie (MIT), Copyright (c) 2026 Altan Sarisin. See internal/transcript/NOTICE.

// Package claude maps one Claude Code row without depending on previous rows.
package claude

import (
	"cmp"
	t "github.com/afq984/noclip/internal/transcript"
	"regexp"
	"slices"
	"strings"
	"time"
)

const Version = "claude15"

// PlanSaid goes before the user's words about a plan that they send back from the
// app. Claude Code hands them to the model as the tool's error, which doesn't say
// whose they are.
const PlanSaid = "The user read this plan and doesn't approve it yet. To tell you what to change, the user said:\n\n"

var agentID = regexp.MustCompile(`(?i)^a[0-9a-f]{6,32}$`)

// refused is how Claude Code's own words begin when a call wasn't let run. A tool's
// output may hold any of them further on.
var refused = regexp.MustCompile(`(?i)^(?:The user doesn't want to proceed|Permission for this tool use was denied|The agent proposed a plan that was rejected|\[?Request interrupted by user for tool use|User rejected)`)

// stoppedRunning is how they go on, in the same line, if the call was running when
// the user pressed Interrupt. What the user said stands in lines of its own.
var stoppedRunning = regexp.MustCompile(`^The user doesn't want to proceed.* this call was stopped while running, not refused before it ran`)

var pasteOpen = regexp.MustCompile(`<pasted_content id="([0-9a-f]+)">\n?`)
var pasteClose = regexp.MustCompile(`</pasted_content(?: id="([0-9a-f]+)")?>`)
var promptID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// stamp records which prompts a row's user messages stand for: each well-formed
// ID, in order. A merged row names the earlier sends; the row's own ID is the
// last. An ID given twice counts once, at its last place.
func stamp(events []t.Event, ids ...*t.Value) {
	var sends []string
	seen := map[string]bool{}
	for i := len(ids) - 1; i >= 0; i-- {
		if id := ids[i].String(); promptID.MatchString(id) && !seen[id] {
			seen[id] = true
			sends = append(sends, id)
		}
	}
	slices.Reverse(sends)
	for i := range events {
		if events[i].User != nil && len(sends) > 0 {
			events[i].User.Sends = sends
		}
	}
}

// keepParts tells the texts apart of a message that is nothing but several. When
// Claude Code joins prompts, it ends all but the last with a newline of its own.
// The parts are pieces of the message's text, so they take no more memory, and
// there are none if it doesn't consist of them, as where a paste's tags went.
func keepParts(events []t.Event, blocks []*t.Value, exact bool) {
	other := func(b *t.Value) bool { return b.Get("type").String() != "text" }
	if len(events) != 1 || events[0].User == nil || len(blocks) < 2 || slices.ContainsFunc(blocks, other) {
		return
	}
	rest, parts := events[0].User.Text, make([]t.Part, len(blocks))
	for i, b := range blocks {
		text, last := unwrapPastes(t.StripANSI(b.Get("text").String()), exact), i == len(blocks)-1
		n := len(text)
		if !strings.HasPrefix(rest, text) || last && n < len(rest) || !last && !strings.HasPrefix(rest[n:], "\n") {
			return
		}
		if parts[i].Text = rest[:n]; !last {
			parts[i].Text, rest = strings.TrimSuffix(rest[:n], "\n"), rest[n+1:]
		}
	}
	events[0].User.Parts = parts
}

func UnwrapPastes(s string) string { return unwrapPastes(s, false) }
func unwrapPastes(s string, exact bool) string {
	if !strings.Contains(s, "<pasted_content ") {
		return s
	}
	if exact {
		s = strings.Trim(s, "\r\n")
	}
	// Rows may be hostile, so the text is gone through once. closes holds the
	// closing tags not yet passed, by ID; the tag without one is under "".
	closes := map[string][][]int{}
	for _, c := range pasteClose.FindAllStringSubmatchIndex(s, -1) {
		id := ""
		if c[2] >= 0 {
			id = s[c[2]:c[3]]
		}
		closes[id] = append(closes[id], c)
	}
	first := func(id string, from int) []int {
		l := closes[id]
		for len(l) > 0 && l[0][0] < from {
			l = l[1:]
		}
		closes[id] = l
		if len(l) == 0 {
			return nil
		}
		return l[0]
	}
	var out strings.Builder
	written, from := 0, 0 // copied to out; where reading goes on
	for _, m := range pasteOpen.FindAllStringSubmatchIndex(s, -1) {
		// A tag opens a paste at the start of a line, or where reading goes on.
		if m[0] < from || m[0] > from && s[m[0]-1] != '\n' {
			continue
		}
		from = m[1]
		end := first("", from)
		if c := first(s[m[2]:m[3]], from); c != nil && (end == nil || c[0] < end[0]) {
			end = c
		}
		if end != nil {
			out.WriteString(s[written:m[0]])
			out.WriteString(strings.TrimSuffix(s[from:end[0]], "\n"))
			written, from = end[1], end[1]
		}
	}
	out.WriteString(s[written:])
	s = out.String()
	if exact {
		return s
	}
	return strings.TrimSpace(s)
}
func inner(s, tag string) string {
	open := "<" + tag + ">"
	start := strings.Index(s, open)
	if start < 0 {
		return ""
	}
	s = s[start+len(open):]
	end := strings.Index(s, "</"+tag+">")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(s[:end])
}

// escapedText matches a text in which nothing but an escape begins with "&", and
// which has none of the characters that are escaped.
var escapedText = regexp.MustCompile(`^(?:[^&<>]|&(?:amp|lt|gt);)*$`)

// unescaped is a notification's report or summary as it was written: Claude Code
// records &, < and > in them as entities (seen in 2.1.358). A text that can't have
// been escaped, as in older records, stays as it is. Each entity is undone once, so
// that what was written as one stays one.
func unescaped(s string) string {
	if !escapedText.MatchString(s) {
		return s
	}
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(s)
}

func envelope(s, tag string) bool { return strings.HasPrefix(strings.TrimSpace(s), "<"+tag+">") }
func userText(raw, source string, exact bool) []t.Event {
	s := t.StripANSI(raw)
	switch {
	case envelope(s, "system-reminder"), envelope(s, "local-command-caveat"):
		return nil
	case envelope(s, "command-name"):
		s = strings.TrimSpace(inner(s, "command-name") + " " + inner(s, "command-args"))
		if s == "" {
			return nil
		}
		return []t.Event{{Kind: "user", User: &t.UserMsg{Source: "command", Clip: t.Clip{Text: s}}}}
	case envelope(s, "local-command-stdout"):
		return commandOutput(inner(s, "local-command-stdout"))
	case envelope(s, "task-notification"):
		call := inner(s, "tool-use-id")
		aid := inner(s, "task-id")
		if !agentID.MatchString(aid) {
			aid = ""
		}
		report := unescaped(inner(s, "result"))
		if report == "" {
			report = unescaped(inner(s, "summary"))
		}
		if call != "" || aid != "" {
			var desc string
			if aid != "" {
				desc = subagentDesc(unescaped(inner(s, "summary")))
			}
			return []t.Event{{Kind: "task", Task: &t.TaskUpdate{CallID: call, AgentID: aid, Status: strings.ToLower(inner(s, "status")), Desc: desc, Clip: t.Clip{Text: report}}}}
		}
		s = unescaped(inner(s, "summary"))
		if s == "" {
			return nil
		}
		return []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "background", Clip: t.Clip{Text: s}}}}
	}
	s = unwrapPastes(s, exact)
	if notice := t.Doorbell(s); notice != nil {
		return []t.Event{{Kind: "notice", Notice: notice}}
	}
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return []t.Event{{Kind: "user", User: &t.UserMsg{Source: source, Clip: t.Clip{Text: s}}}}
}

// underWords matches the beginning of what noclip writes under the user's words:
// their comments, or their files.
var underWords = regexp.MustCompile(`^(?:[0-9]+ comments? on files\. ` + regexp.QuoteMeta(t.CommentsNote) + `|` + regexp.QuoteMeta(t.AttachedNote) + `)`)

// ranCommand is what the user typed to run a skill or a command that is a prompt,
// such as one of their own. Claude Code puts these tags in the place of it, and
// nothing else in the row. It starts a turn, so it is a prompt as any other, and
// not like a command that Claude Code runs itself, whose name comes first.
func ranCommand(s string) (typed string, ok bool) {
	s, ok = strings.CutPrefix(s, "<command-message>")
	_, s, named := strings.Cut(s, "</command-message>\n<command-name>/")
	name, args, ended := strings.Cut(s, "</command-name>")
	if !ok || !named || !ended {
		return "", false
	}
	if args != "" {
		var opened, closed bool
		args, opened = strings.CutPrefix(args, "\n<command-args>")
		args, closed = strings.CutSuffix(args, "</command-args>") // the last: they can hold these tags too
		if !opened || !closed {
			return "", false
		}
	}
	between := " "
	if underWords.MatchString(args) { // there were no words, only a file or a comment
		between = "\n\n"
	}
	return strings.TrimSpace("/" + name + between + args), true
}

func commandOutput(s string) []t.Event {
	if s == "" {
		return nil
	}
	return []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "command-output", Clip: t.Clip{Text: s}}}}
}

var dropped = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Fields("api-request api-request-blob api-request-shape bridge-session tools-used mode permission-mode atis-latch ai-title custom-title agent-name last-prompt cost-state file-history-snapshot file-history-delta fork-context-ref session-owner started result launched summary continued-in queue-operation api-request-route data-flow-records data-flow-incomplete derived-from artifact-autoreact-ledger call-started") {
		m[s] = true
	}
	return m
}()

func Parse(v *t.Value, ctx t.Context) (got []t.Event) {
	defer t.Guard(&got, v, ctx.Off)
	if v.Get("isMeta").Bool() && v.Get("promptSource").String() != "system" {
		return nil
	}
	if v.Get("isSidechain").Bool() && !ctx.Subagent {
		return nil
	}
	if v.Get("noCommandRan").Bool() { // "/model x", which a program chose and nobody typed
		return nil
	}
	source := "prompt"
	if v.Get("isMeta").Bool() {
		source = "system"
	}
	typ := v.Get("type").String()
	content := v.Get("message", "content")
	var out []t.Event
	switch typ {
	case "attachment":
		a := v.Get("attachment")
		if a.Get("type").String() != "queued_command" {
			break
		}
		// A prompt queued mid-turn through stream-json is a list of blocks,
		// mapped as a user row's are. Older rows hold a string, or no prompt
		// and the text in content or text. A prompt of another type is
		// damaged: its text is empty, so it shows nothing.
		prompt := a.Get("prompt")
		blocks, text := prompt != nil && prompt.IsArray, prompt.String()
		if prompt == nil {
			if text = a.Get("content").String(); text == "" {
				text = a.Get("text").String()
			}
		}
		if envelope(text, "task-notification") {
			out = userText(text, source, ctx.PromptHash)
			break
		}
		mode := !a.Has("commandMode") || a.Get("commandMode").String() == "prompt"
		// The host's own prompts carry their ID, and no origin, as stream-json writes them.
		sent := promptID.MatchString(a.Get("source_uuid").String())
		human := a.Get("origin", "kind").String() == "human" || (!a.Has("origin") && (a.Get("humanTurn").Bool() || sent))
		if human && mode {
			if blocks {
				out = userBlocks(v, prompt.List(), "prompt", ctx)
			} else {
				out = userText(text, "prompt", ctx.PromptHash)
			}
			ts, _ := time.Parse(time.RFC3339Nano, a.Get("timestamp").String())
			for i := range out {
				out[i].TS = ts
				if out[i].User != nil {
					out[i].User.Mid = true
				}
			}
			stamp(out, a.Get("source_uuid"))
		}
	case "system":
		switch v.Get("subtype").String() {
		case "compact_boundary":
			out = []t.Event{{Kind: "boundary", Boundary: &t.Boundary{Type: "compaction"}}}
		case "local_command":
			s := v.Get("content").String()
			if envelope(t.StripANSI(s), "command-name") || envelope(t.StripANSI(s), "local-command-stdout") {
				out = userText(s, source, ctx.PromptHash)
			} else if envelope(t.StripANSI(s), "local-command-stderr") { // a failed command, only here: a user row may quote it
				out = commandOutput(inner(t.StripANSI(s), "local-command-stderr"))
			}
		}
	case "user":
		if origin := v.Get("origin"); origin != nil && origin.Get("kind").String() != "human" {
			out = []t.Event{originNotice(origin.Get("kind").String(), content)}
			break
		}
		if v.Get("isCompactSummary").Bool() {
			out = []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "summary", Clip: t.Clip{Text: t.Flatten(content)}}}}
			break
		}
		if interrupted(v, content) {
			out = []t.Event{{Kind: "notice", Notice: &t.Notice{Code: "interrupted", Clip: t.Clip{Text: "Interrupted"}}}}
		} else if text, ok := scalarString(content); ok {
			// What the user wrote has a promptSource, or is a list on stream-json.
			if typed, ran := ranCommand(text); ran && !v.Has("promptSource") {
				text = typed
			}
			out = userText(text, source, ctx.PromptHash)
		} else {
			out = userBlocks(v, content.List(), source, ctx)
			keepParts(out, content.List(), ctx.PromptHash)
		}
		stamp(out, append(v.Get("mergedSendUuids").List(), v.Get("uuid"))...)
	case "assistant":
		// Said by no model, as a resume after an interrupt files. The same model
		// name is on rows that must show, as an API error.
		if v.Get("message", "model").String() == "<synthetic>" && !v.Get("isApiErrorMessage").Bool() &&
			onlyText(content) == "No response requested." {
			break
		}
		ms := v.Get("thinkingDurationMs").Int() // once: each Get reads through the row's keys
		for _, b := range content.List() {
			switch b.Get("type").String() {
			case "text":
				out = append(out, t.Event{Kind: "text", Text: &t.Text{Clip: t.Clip{Text: b.Get("text").String()}}})
			case "thinking", "redacted_thinking":
				s := b.Get("thinking").String()
				out = append(out, t.Event{Kind: "thinking", Thinking: &t.Thinking{Clip: t.Clip{Text: s}, Hidden: strings.TrimSpace(s) == "", Ms: ms}})
			case "tool_use":
				out = append(out, t.Event{Kind: "call", Call: t.Tool(b.Get("id").String(), b.Get("name").String(), b.Get("input"))})
			default:
				out = append(out, t.Event{Kind: "unknown", Unknown: &t.Unknown{Type: "claude:block/" + b.Get("type").String()}})
			}
		}
	default:
		if !dropped[typ] {
			out = []t.Event{{Kind: "unknown", Unknown: &t.Unknown{Type: "claude:" + typ}}}
		}
	}
	return t.Stamp(out, v, ctx.Off)
}

// onlyText is the text of content that is one text block, or empty.
func onlyText(content *t.Value) string {
	if b := content.List(); len(b) == 1 && b[0].Get("type").String() == "text" {
		return b[0].Get("text").String()
	}
	return ""
}

// interrupted reports whether a user row is what Claude Code writes after an
// Interrupt. A user can type the same words, so the row's marks count too: a
// file row says that the harness made it, or names the message it stopped, and
// on stream-json output, unlike a prompt, it isn't a replay.
func interrupted(row, content *t.Value) bool {
	switch onlyText(content) {
	case "[Request interrupted by user]", "[Request interrupted by user for tool use]":
	default:
		return false
	}
	return row.Get("rowSource").String() == "harness" || row.Has("interruptedMessageId") ||
		row.Has("parent_tool_use_id") && !row.Has("isReplay")
}

// userBlocks maps a row's content blocks: consecutive text and image blocks
// share a user message, and tool results end the group.
func userBlocks(row *t.Value, blocks []*t.Value, source string, ctx t.Context) []t.Event {
	var out []t.Event
	var pending *t.UserMsg
	var texts []string
	flush := func() {
		if pending != nil {
			pending.Text = unwrapPastes(t.StripANSI(strings.Join(texts, "\n")), ctx.PromptHash)
			if notice := t.Doorbell(pending.Text); notice != nil && len(pending.Images) == 0 {
				out = append(out, t.Event{Kind: "notice", Notice: notice})
			} else {
				out = append(out, t.Event{Kind: "user", User: pending})
			}
			pending = nil
			texts = nil
		}
	}
	// A row's toolUseResult tells of one call. Beside several results nothing
	// says which, and copying it to each would grow with their product.
	raw := row.Get("toolUseResult")
	if raw == nil { // as Claude Code prints it
		raw = row.Get("tool_use_result")
	}
	results := 0
	for _, b := range blocks {
		if b.Get("type").String() == "tool_result" {
			results++
		}
	}
	// How a newer Claude Code says that a call ended: beside each result as it prints
	// them, and for the row in the file.
	ended := map[string]string{}
	for _, m := range row.Get("tool_result_meta").List() {
		ended[m.Get("id").String()] = m.Get("call_ended").String()
	}
	filed := row.Get("toolCallEnded").String()
	if results > 1 {
		raw, filed = nil, ""
	}
	for _, b := range blocks {
		switch b.Get("type").String() {
		case "text":
			if pending == nil {
				pending = &t.UserMsg{Source: source}
			}
			texts = append(texts, b.Get("text").String())
		case "image":
			if pending == nil {
				pending = &t.UserMsg{Source: source}
			}
			pending.Images = append(pending.Images, t.ImageBlock(b))
		case "tool_result":
			flush()
			how := cmp.Or(ended[b.Get("tool_use_id").String()], filed)
			out = append(out, result(raw, b, strings.HasPrefix(how, "stopped_")))
		default:
			flush()
		}
	}
	flush()
	return out
}

// What Claude Code's summary of a subagent says after its description.
// The description has its quotes as they are, so what follows is matched whole
// where it ends the summary.
var subagentDid = regexp.MustCompile(`" (?:finished$|is waiting on its own background work$|was stopped\b|failed: |is working again: )`)

// subagentDesc is the description in `Agent "…" finished`, or "" where the
// summary isn't worded so.
func subagentDesc(summary string) string {
	rest, ok := strings.CutPrefix(summary, `Agent "`)
	at := subagentDid.FindStringIndex(rest)
	if !ok || at == nil {
		return ""
	}
	return t.OneLine(rest[:at[0]])
}

func originNotice(kind string, content *t.Value) t.Event {
	text := t.StripANSI(t.Flatten(content))
	if notice := t.Doorbell(text); notice != nil {
		return t.Event{Kind: "notice", Notice: notice}
	}
	// Claude Code files a subagent's or a command's report this way where it
	// begins a turn, and as an attachment within one: it is the same event.
	// userText strips the codes once more, which can leave less than there was here.
	if kind == "task-notification" && envelope(text, kind) &&
		(inner(text, "tool-use-id") != "" || agentID.MatchString(inner(text, "task-id"))) {
		if events := userText(text, "prompt", false); len(events) > 0 {
			return events[0]
		}
	}
	notice := &t.Notice{Code: "non-human-origin", Target: t.Chars(t.StripANSI(kind), 200), Clip: t.Clip{Text: text}}
	if kind == "task-notification" {
		notice.Code, notice.Target = kind, ""
		if envelope(text, kind) {
			if report := unescaped(inner(text, "result")); report != "" {
				notice.Text = report
			} else if summary := unescaped(inner(text, "summary")); summary != "" {
				notice.Text = summary
			}
		}
	}
	return t.Event{Kind: "notice", Notice: notice}
}

func scalarString(v *t.Value) (string, bool) {
	if v == nil {
		return "", false
	}
	s, ok := v.Scalar.(string)
	return s, ok
}

// result maps a tool_result block. raw is the row's toolUseResult, if it is this
// block's, and stopped is whether the row says that an Interrupt ended the call.
func result(raw, b *t.Value, stopped bool) t.Event {
	text := t.StripANSI(t.Flatten(b.Get("content")))
	r := &t.ToolResult{Channel: t.ParseChannelResult(text), CallID: b.Get("tool_use_id").String(), Status: "ok", Clip: t.Clip{Text: text}, Lines: t.Lines(text)}
	words, back := strings.CutPrefix(text, PlanSaid)
	switch {
	case raw.Get("status").String() == "async_launched" || raw.Get("isAsync").Bool() || b.Get("isAsync").Bool():
		r.Status = "running"
		r.Text = ""
		r.Lines = 0
	case b.Get("is_error").Bool() && back: // before the user's words are taken for the harness's
		r.Status, r.Said = "denied", &t.Clip{Text: words}
	case b.Get("is_error").Bool() && (stopped || stoppedRunning.MatchString(text)):
		r.Status = "stopped"
	case b.Get("is_error").Bool() && refused.MatchString(text):
		r.Status = "denied"
	case b.Get("is_error").Bool():
		r.Status = "error"
	}
	if plan := raw.Get("plan").String(); plan != "" && r.Status == "ok" && strings.HasPrefix(text, "User has approved") {
		r.Approved, r.Text, r.Lines = t.NewProposal(plan), "", 0
	}
	for _, x := range b.Get("content").List() {
		if x.Get("type").String() == "image" {
			r.Images = append(r.Images, t.ImageBlock(x))
		}
	}
	for _, k := range []string{"exitCode", "exit_code", "returnCode"} {
		if raw.Has(k) {
			n := raw.Get(k).Int()
			r.Exit = &n
			break
		}
	}
	aid := raw.Get("agentId").String()
	if agentID.MatchString(aid) {
		r.AgentID = aid
	}
	for _, p := range raw.Get("answers").Pairs() {
		r.Answers = append(r.Answers, t.QA{Question: p.Key, Answer: p.Value.String()})
	}
	// A reply typed to a whole card is filed apart. It answers the card's one
	// question, and of several none in particular.
	if asked, reply := raw.Get("questions").List(), raw.Get("response").String(); len(asked) > 0 && reply != "" {
		qa := t.QA{Answer: reply}
		if len(asked) == 1 {
			qa.Question = asked[0].Get("question").String()
		}
		r.Answers = append(r.Answers, qa)
	}
	if patch := raw.Get("structuredPatch").List(); len(patch) > 0 {
		f := t.FileDiff{Path: t.Pick(raw, "filePath", "file_path", "path"), Op: "modify"}
		for _, h := range patch {
			hu := t.Hunk{Old: [2]int{h.Get("oldStart").Int(), h.Get("oldLines").Int()}, New: [2]int{h.Get("newStart").Int(), h.Get("newLines").Int()}, Lines: []string{}}
			for _, line := range h.Get("lines").List() {
				s := line.String()
				if s == "" || (s[0] != ' ' && s[0] != '+' && s[0] != '-') {
					continue
				}
				hu.Lines = append(hu.Lines, s)
				if s[0] == '+' {
					f.Added++
				}
				if s[0] == '-' {
					f.Removed++
				}
			}
			f.Hunks = append(f.Hunks, hu)
		}
		r.Diff = &t.Diff{Files: []t.FileDiff{f}}
	}
	if raw.Has("structuredPatch") || raw.Has("originalFile") || t.Pick(raw, "filePath", "file_path", "path") != "" {
		r.Created = raw.Get("originalFile").String() == ""
	}
	return t.Event{Kind: "result", Result: r}
}
