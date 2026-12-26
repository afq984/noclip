// Package profile contains pure, conservative screen profiles for captured TUIs.
package profile

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
)

type agent string

func For(kind string) screen.Profile {
	if kind != "claude" && kind != "codex" {
		return agent("generic")
	}
	return agent(kind)
}
func (p agent) Name() string { return string(p) }
func (p agent) PasteMode() (bool, int) {
	if p == "claude" {
		return true, 800
	}
	if p == "codex" {
		return true, 1000
	}
	return false, 0
}
func (p agent) PasteMatches(text string, v screen.Paste) bool {
	if v.Fragment != "" && !strings.Contains(text, v.Fragment) {
		return false
	}
	if p == "claude" {
		return v.Lines == strings.Count(text, "\n")
	}
	return p == "codex" && v.Chars == utf8.RuneCountInString(text)
}

var option = regexp.MustCompile(`^(\s*)([❯›]?)(\s*)([1-9])\.\s+(.+)$`)
var shortcut = regexp.MustCompile(`\s+\(([a-z]|esc)\)$`)
var spinner = regexp.MustCompile(`^[✻✶✳✢·*] \S+.*(?:…|\.\.\.).*\(`)
var questionHeader = regexp.MustCompile(`^Question ([0-9]+)/([0-9]+) \([0-9]+ unanswered\)$`)
var doubleSpace = regexp.MustCompile(`\s{2,}`)
var working = regexp.MustCompile(`^.*Working \(.*(?:esc to interrupt|•).*$`)
var cpaste = regexp.MustCompile(`\[Pasted text #[0-9]+(?: \+([0-9]+) lines)?\]`)
var xpaste = regexp.MustCompile(`\[Pasted Content ([0-9]+) chars\](?: #[0-9]+)?`)

func rule(s string) bool {
	s = strings.TrimSpace(s)
	return utf8.RuneCountInString(s) >= 8 && strings.Trim(s, "─━╌-_") == ""
}
func (p agent) Analyze(g screen.Grid) screen.Analysis {
	t := g.Text()
	a := screen.Analysis{}
	if p != "generic" {
		a.Dialog = dialog(g, p)
		if d := a.Dialog; d != nil && d.Parsed {
			a.DialogReceipt = receipt(t, d)
			if p == "claude" && d.Kind == "question" {
				for i, o := range d.Options {
					if o.NeedsText && i+1 < len(d.Options) && strings.HasPrefix(strings.ToLower(d.Options[i+1].Label), "chat about this") {
						text := strings.TrimSpace(o.Label + " " + o.Hint)
						marked := strings.HasSuffix(text, "✔")
						text = strings.TrimSpace(strings.TrimSuffix(text, "✔"))
						if text == "Type something." || text == "Type something" {
							text = ""
						}
						a.AnswerField = &screen.AnswerField{N: o.N, Text: text, Focused: o.Pointer, Marked: marked}
					}
				}
			}
			if p == "codex" && d.Kind == "question" {
				a.DialogReceipt, a.FieldFocused, a.AnswerField = codexNotes(g, t, d)
			} else {
				for _, o := range d.Options {
					if o.Pointer && o.NeedsText {
						a.FieldFocused = true
					}
				}
			}
			for _, row := range t[d.Rows[0]:d.Rows[1]] {
				if strings.Contains(strings.ToLower(row), "ctrl+g to edit") {
					a.FieldFocused = true
				}
			}
		}
	}
	if a.Dialog == nil && p != "generic" {
		a.Input = input(g, p)
	}
	for i, row := range t {
		if a.Dialog != nil && i >= a.Dialog.Rows[0] && i < a.Dialog.Rows[1] {
			continue
		}
		s := strings.TrimSpace(row)
		if p == "claude" && spinner.MatchString(s) || p == "codex" && working.MatchString(s) || a.Input.Found && i >= a.Input.Rows[0] && i < a.Input.Rows[1] {
			a.Volatile = append(a.Volatile, i)
		}
	}
	a.Stable = screen.Stable(t, a.Volatile)
	return a
}

// Codex 0.177.3 frames both editors. Drop only the matching lower
// border immediately above the footer. A draft can itself contain rules.
func codexEnd(t screen.Text, prompt, footer int) int {
	if prompt > 0 && footer > prompt+1 && t[prompt-1] == t[footer-1] &&
		rule(t[prompt-1]) && strings.Contains(t[prompt-1], "─") {
		return footer - 1
	}
	return footer
}

func input(g screen.Grid, p agent) screen.Input {
	t := g.Text()
	for i := len(t) - 1; i >= 0; i-- {
		s := strings.TrimSpace(t[i])
		glyph := "❯"
		if p == "codex" {
			glyph = "›"
			if strings.HasPrefix(s, "»") {
				glyph = "»"
			}
		}
		if !strings.HasPrefix(s, glyph) {
			continue
		}
		end := -1
		if p == "claude" {
			if i == 0 || !rule(t[i-1]) {
				return screen.Input{}
			}
			for j := i + 1; j < len(t); j++ {
				if rule(t[j]) {
					end = j
					break
				}
			}
			if end < 0 {
				return screen.Input{}
			}
		} else { // A Codex composer has a model/shortcut footer, never a numbered row.
			if option.MatchString(t[i]) {
				return screen.Input{}
			}
			for j := i + 1; j < len(t); j++ {
				v := strings.TrimSpace(t[j])
				if strings.HasPrefix(v, "? for shortcuts") || strings.Contains(v, " · ") && (strings.Contains(v, "gpt-") || strings.Contains(v, "GPT-") || strings.Contains(v, "context left") || strings.Contains(v, "/tmp/") || strings.Contains(v, "/home/")) {
					end = codexEnd(t, i, j)
					break
				}
			}
			if end < 0 {
				return screen.Input{}
			}
		}
		// Slice by rune cells before filtering so even a dim prompt glyph is excluded.
		start := utf8.RuneCountInString(t[i]) - utf8.RuneCountInString(strings.TrimLeftFunc(t[i], unicode.IsSpace)) + utf8.RuneCountInString(glyph)
		region := append(screen.Grid{}, g[i:end]...)
		region[0] = region[0][start:]
		join := func(rows screen.Text) string {
			for j := range rows {
				rows[j] = strings.TrimSpace(rows[j])
			}
			return strings.TrimSpace(strings.Join(rows, "\n"))
		}
		text := join(region.InputText())
		// Paste markers are evidence even when dim. Fragments use only typed text.
		raw := join(region.Text())
		v := screen.Input{Found: true, Empty: text == "", Text: text, Rows: [2]int{i, end}}
		if p == "claude" {
			if m := cpaste.FindStringSubmatch(raw); m != nil {
				n, _ := strconv.Atoi(m[1])
				v.Paste = &screen.Paste{Lines: n, Fragment: strings.TrimSpace(cpaste.ReplaceAllString(text, ""))}
			}
		} else {
			if m := xpaste.FindStringSubmatch(raw); m != nil {
				n, _ := strconv.Atoi(m[1])
				v.Paste = &screen.Paste{Chars: n, Fragment: strings.TrimSpace(xpaste.ReplaceAllString(text, ""))}
			}
		}
		v.Empty = v.Empty && v.Paste == nil
		return v
	}
	return screen.Input{}
}
func dialog(g screen.Grid, p agent) *screen.Dialog {
	t := g.Text()
	end := len(t)
	for end > 0 && strings.TrimSpace(t[end-1]) == "" {
		end--
	}
	if end == 0 {
		return nil
	}
	// A composer below old output makes that output ineligible as a live dialog.
	if input(g, p).Found {
		return nil
	}
	footer := strings.ToLower(strings.TrimSpace(t[end-1]))
	tail := strings.Join(t[max(0, end-8):end], "\n")
	hasFooter := strings.Contains(footer, "esc to cancel") || strings.Contains(footer, "enter to select") || strings.Contains(footer, "esc to interrupt")
	// Find the terminal-ordered menu suffix. Body lists cannot join a menu that
	// restarts at 1. Wrapped labels/descriptions belong to the preceding option.
	first, last := -1, -1
	var opts []screen.Option
	var optionRows []int
	for i := max(0, end-45); i < end; i++ {
		m := option.FindStringSubmatch(t[i])
		if m == nil {
			continue
		}
		if m[4] == "1" {
			opts = nil
			optionRows = nil
			first = i
		}
		if first < 0 {
			continue
		}
		if m[4] != fmt.Sprint(len(opts)+1) {
			return nil
		}
		opts = append(opts, screen.Option{N: m[4], Key: m[4], Label: strings.TrimSpace(m[5]), Pointer: m[2] != "", Def: m[2] != ""})
		optionRows = append(optionRows, i)
		last = i
	}
	// Unnumbered folder trust list is the only supported walk widget.
	if len(opts) == 0 && p == "claude" && hasFooter {
		for i := max(0, end-12); i < end; i++ {
			s := strings.TrimSpace(t[i])
			pointer := strings.HasPrefix(s, "❯")
			s = strings.TrimSpace(strings.TrimPrefix(s, "❯"))
			if s == "No, exit" || s == "Yes, I trust this folder" {
				if first < 0 {
					first = i
				}
				opts = append(opts, screen.Option{N: fmt.Sprint(len(opts) + 1), Label: s, Pointer: pointer, Def: pointer})
				optionRows = append(optionRows, i)
				last = i
			}
		}
	}
	if len(opts) < 2 || first < 0 {
		return nil
	}
	// Anchor on the boundary above this menu, including its subject and command.
	start := max(0, first-40)
	for i := first - 1; i >= start; i-- {
		s := strings.TrimSpace(t[i])
		if rule(s) && strings.Contains(s, "─") {
			start = i
			break
		}
		if p == "codex" && (s == "Would you like to run the following command?" || s == "Would you like to make the following edits?" || questionHeader.MatchString(s)) {
			start = i
			break
		}
	}
	body := strings.Join(t[start:first], "\n")
	lower := strings.ToLower(body)
	kind := "question"
	if p == "claude" && hasFooter && strings.Contains(footer, "enter to select") {
		kind = "question"
	} else if p == "codex" && questionHeader.MatchString(strings.TrimSpace(t[start])) &&
		(strings.HasPrefix(footer, "tab to add notes | enter to submit") || codexNotesFocus(footer)) {
		kind = "question"
	} else if p == "codex" {
		if !hasFooter || (!strings.Contains(lower, "would you like to run the following command?") && !strings.Contains(lower, "would you like to make the following edits?")) {
			return nil
		}
		kind = "permission"
	} else if strings.Contains(lower, "accessing workspace:") || strings.Contains(lower, "trust this folder") {
		kind = "trust"
	} else if strings.Contains(lower, "ready to code?") || strings.Contains(lower, "written up a plan") {
		kind = "plan"
	} else if strings.Contains(lower, "do you want to") || strings.Contains(lower, "allow claude") {
		kind = "permission"
	} else if p == "claude" && strings.Contains(lower, "ready to submit your answers?") && opts[0].Label == "Submit answers" {
		kind = "question"
	} else if p == "codex" {
		if !strings.HasPrefix(footer, "tab to add notes | enter to submit") {
			return nil
		}
	} else if !hasFooter || !strings.Contains(strings.ToLower(tail), "enter to select") {
		return nil
	}
	for i := range opts {
		stop := end
		if i+1 < len(opts) {
			stop = optionRows[i+1]
		}
		for j := optionRows[i] + 1; j < stop; j++ {
			s := strings.TrimSpace(t[j])
			if s == "" || rule(s) || strings.HasPrefix(strings.ToLower(s), "esc to") || strings.HasPrefix(s, "Enter to") || strings.HasPrefix(s, "Press enter") || strings.HasPrefix(s, "tab to add notes") || strings.HasPrefix(s, "ctrl+g") || strings.HasPrefix(s, "shift+tab") {
				break
			}
			if kind == "question" {
				opts[i].Hint = strings.TrimSpace(opts[i].Hint + " " + s)
			} else {
				opts[i].Label += " " + s
			}
		}
		if p == "codex" && kind == "question" {
			parts := doubleSpace.Split(opts[i].Label, 2)
			opts[i].Label = parts[0]
			if len(parts) > 1 {
				opts[i].Hint = strings.TrimSpace(parts[1] + " " + opts[i].Hint)
			}
		}
		label := strings.ToLower(opts[i].Label)
		opts[i].Role = "choose"
		if kind != "question" {
			// Unknown approval wording may change permission scope. Only measured one-shot
			// labels earn a one-tap role; everything else requires the widening gesture.
			once := strings.TrimSpace(shortcut.ReplaceAllString(label, ""))
			opts[i].Role = "approve_always"
			switch once {
			case "yes", "yes, proceed", "yes, manually approve edits":
				opts[i].Role = "approve_once"
			}
			if label == "no" || strings.HasPrefix(label, "no,") || label == "cancel" {
				opts[i].Role = "reject"
			}
		}
		if p == "codex" {
			opts[i].NeedsText = kind == "question" && label == "none of the above" &&
				strings.EqualFold(strings.TrimSuffix(opts[i].Hint, "."), "Optionally, add details in notes (tab)")
		} else {
			opts[i].NeedsText = strings.HasPrefix(label, "type something") || strings.HasPrefix(label, "tell claude what to change")
		}
		if p == "codex" && kind != "question" {
			if m := shortcut.FindStringSubmatch(opts[i].Label); m != nil {
				opts[i].Key = m[1]
				if m[1] == "esc" {
					opts[i].Key = "Escape"
				}
			}
		}
	}
	// Claude fields keep their position after the placeholder becomes desk text.
	if p == "claude" {
		field := -1
		if kind == "plan" {
			field = len(opts) - 1
		}
		if kind == "question" && opts[0].Label != "Submit answers" {
			field = len(opts) - 1
			for i, o := range opts {
				if strings.HasPrefix(strings.ToLower(o.Label), "chat about this") && i > 0 {
					separated := false
					for j := optionRows[i-1] + 1; j < optionRows[i]; j++ {
						if rule(t[j]) {
							separated = true
							break
						}
					}
					if separated {
						field = i - 1
						break
					}
				}
			}
		}
		if field >= 0 {
			opts[field].NeedsText = true
			opts[field].Role = "choose"
		}
	}
	// Multi-select and preview/notes widgets deliberately stay on the keypad path.
	if strings.Contains(strings.Join(t[first:last+1], "\n"), "[✔]") || strings.Contains(strings.Join(t[first:last+1], "\n"), "[ ]") || strings.Contains(footer, "space to select") {
		return fallback(t, start, end)
	}
	if kind == "question" {
		for _, o := range opts {
			if strings.Contains(o.Label, "[ ]") {
				return fallback(t, start, end)
			}
		}
	}
	d := &screen.Dialog{Parsed: true, Kind: kind, Title: string(p), Subject: strings.TrimSpace(body), Options: opts, Rows: [2]int{start, end}, Walk: opts[0].Key == "", Enter: false}
	for _, row := range t[start:first] {
		v := strings.TrimSpace(row)
		if v != "" && !rule(v) {
			d.Title = v
			break
		}
	}

	for i := first - 1; i >= start; i-- {
		s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t[i]), "│"))
		if s != "" && !rule(s) && !strings.Contains(s, "☐") && !strings.Contains(s, "✔ Submit") {
			d.Question = s
			break
		}
	}
	if p == "codex" && kind == "question" {
		m := questionHeader.FindStringSubmatch(strings.TrimSpace(t[start]))
		if m != nil {
			n, _ := strconv.Atoi(m[1])
			total, _ := strconv.Atoi(m[2])
			if total > 1 {
				d.Multi = &[2]int{n, total}
			}
		}
		d.Question = strings.TrimSpace(strings.Join(t[start+1:first], " "))
	} else if kind == "question" {
		var qs []string
		for _, row := range t[start:first] {
			s := strings.TrimSpace(row)
			if strings.HasPrefix(s, "│") {
				qs = append(qs, strings.TrimSpace(strings.TrimPrefix(s, "│")))
			}
		}
		if len(qs) > 0 {
			d.Question = strings.Join(qs, "\n")
		}
	}
	if strings.Contains(strings.ToLower(tail), "esc to cancel") || strings.Contains(footer, "esc to cancel") {
		d.FooterKeys = []string{"Escape"}
	}
	if kind == "question" {
		for _, s := range t[start:first] {
			if strings.Contains(s, "✔ Submit") {
				n := strings.Count(s, "☐") + strings.Count(s, "☒")
				if n > 0 && strings.Count(s, "☐") > 0 {
					d.Multi = &[2]int{strings.Count(strings.Split(s, "☐")[0], "☒") + 1, n}
				}
			}
		}
	}
	if d.Kind == "permission" {
		d.ApprovalMatch = approvalMatch(d.Title, t[start:first])
	}
	hashes(d, t, optionRows)
	return d
}

var omittedCommandLines = regexp.MustCompile(`^… \+[1-9][0-9]* lines?(?: \(ctrl\+o to expand\))?$`)

func approvalCommand(family string, lines []string) *coordapi.ApprovalMatch {
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}
	cut := omittedCommandLines.MatchString(lines[len(lines)-1])
	if cut {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}
	return &coordapi.ApprovalMatch{Family: family, Lines: lines, Truncated: cut}
}

// Extract only the content fields identified by the approval layout. Leave
// unrecognized layouts eligible for the existing screen-only card.
func approvalMatch(title string, rows []string) *coordapi.ApprovalMatch {
	content := make([]string, 0, len(rows))
	for _, row := range rows {
		if trimmed := strings.TrimSpace(row); trimmed != "" && !strings.HasPrefix(trimmed, "─") {
			content = append(content, trimmed)
		}
	}
	if len(content) < 2 || content[0] != title {
		return nil
	}
	row := content[1]
	switch title {
	case "Bash command":
		first := -1
		for i, line := range rows {
			if !rule(line) || !strings.ContainsRune(line, '╌') {
				continue
			}
			if first < 0 {
				first = i + 1
				continue
			}
			lines := make([]string, 0, i-first)
			for _, command := range rows[first:i] {
				lines = append(lines, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(command), "│")))
			}
			return approvalCommand("bash", lines)
		}
	case "Would you like to run the following command?":
		for i, line := range rows {
			if command, ok := strings.CutPrefix(strings.TrimSpace(line), "$ "); ok {
				lines := []string{command}
				for _, continuation := range rows[i+1:] {
					lines = append(lines, strings.TrimSpace(continuation))
				}
				return approvalCommand("codex_exec", lines)
			}
		}
	case "Edit file", "Create file", "Overwrite file", "Edit notebook":
		if !rule(row) && !strings.HasPrefix(row, "Do you want to ") {
			return &coordapi.ApprovalMatch{Family: "file", Lines: []string{row}}
		}
	case "Would you like to make the following edits?":
		for _, line := range content[1:] {
			if path, ok := strings.CutPrefix(line, "Destination: "); ok {
				return &coordapi.ApprovalMatch{Family: "codex_patch", Lines: []string{path}}
			}
		}
	case "Fetch":
		if host, ok := strings.CutPrefix(row, "Claude wants to fetch content from "); ok {
			return &coordapi.ApprovalMatch{Family: "webfetch", Lines: []string{host}}
		}
	case "Tool use", "MCP tool":
		if label, ok := strings.CutSuffix(row, ": (MCP)"); ok {
			if server, tool, ok := strings.Cut(label, " — "); ok {
				return &coordapi.ApprovalMatch{Family: "mcp", Lines: []string{server, strings.TrimSuffix(tool, " Tool")}}
			}
		}
	}
	return nil
}

func codexNotesFocus(footer string) bool {
	return strings.HasPrefix(footer, "tab or esc to clear notes | enter to submit")
}

// The notes editor is a separate unnumbered composer below the choices.
func codexNotes(g screen.Grid, t screen.Text, d *screen.Dialog) (string, bool, *screen.AnswerField) {
	footer := d.Rows[1] - 1
	focused := codexNotesFocus(strings.ToLower(strings.TrimSpace(t[footer])))
	lastOption := d.Rows[0]
	for i := d.Rows[0]; i < footer; i++ {
		if option.MatchString(t[i]) {
			lastOption = i
		}
	}
	identity := []string{d.Title, d.Question}
	var target string
	for _, o := range d.Options {
		identity = append(identity, o.N, o.Label, o.Hint, strconv.FormatBool(o.NeedsText))
		if o.NeedsText && o.Pointer {
			target = o.N
		}
	}
	receipt := screen.Hash(strings.Join(identity, "\n"))
	if !focused || target == "" {
		return receipt, focused, nil
	}
	for i := lastOption + 1; i < footer; i++ {
		row := strings.TrimLeftFunc(t[i], unicode.IsSpace)
		if !strings.HasPrefix(row, "›") {
			continue
		}
		start := utf8.RuneCountInString(t[i]) - utf8.RuneCountInString(row) + 1
		region := append(screen.Grid{}, g[i:codexEnd(t, i, footer)]...)
		region[0] = region[0][start:]
		rows := region.InputText()
		for j := range rows {
			rows[j] = strings.TrimSpace(rows[j])
		}
		field := &screen.AnswerField{N: target, Text: strings.TrimSpace(strings.Join(rows, "\n")), Focused: true}
		return receipt, true, field
	}
	return receipt, true, nil
}

func fallback(t screen.Text, start, end int) *screen.Dialog {
	d := &screen.Dialog{Parsed: false, Rows: [2]int{start, end}}
	hashes(d, t, nil)
	return d
}
func hashes(d *screen.Dialog, t screen.Text, rows []int) {
	region := append([]string{}, t[d.Rows[0]:d.Rows[1]]...)
	d.Exact = screen.Hash(strings.Join(region, "\n"))
	for _, i := range rows {
		j := i - d.Rows[0]
		region[j] = strings.Map(func(r rune) rune {
			if r == '❯' || r == '›' {
				return ' '
			}
			return r
		}, region[j])
	}
	d.Hash = screen.Hash(strings.Join(region, "\n"))
}

// receipt retains the subject, question and ordinary choices, but collapses each
// editable row and its wrapped contents. Pointer/focus changes are not receipts.
func receipt(t screen.Text, d *screen.Dialog) string {
	fields := map[string]bool{}
	for _, o := range d.Options {
		if o.NeedsText {
			fields[o.N] = true
		}
	}
	var rows []string
	skip := false
	for _, row := range t[d.Rows[0]:d.Rows[1]] {
		if m := option.FindStringSubmatch(row); m != nil {
			skip = false
			if fields[m[4]] {
				rows = append(rows, "field:"+m[4])
				skip = true
				continue
			}
		}
		lower := strings.ToLower(strings.TrimSpace(row))
		if skip {
			if rule(row) || strings.HasPrefix(lower, "ctrl+g to edit") || strings.HasPrefix(lower, "esc to") || strings.HasPrefix(lower, "enter to") {
				skip = false
			} else {
				continue
			}
		}
		row = editorHint.ReplaceAllString(row, "")
		row = strings.Map(func(r rune) rune {
			if r == '❯' || r == '›' {
				return ' '
			}
			return r
		}, row)
		rows = append(rows, strings.TrimRight(row, " ·"))
	}
	return screen.Hash(strings.Join(rows, "\n"))
}

var editorHint = regexp.MustCompile(`(?i)ctrl\+g to edit in [^·]+(?:·\s*)?`)
