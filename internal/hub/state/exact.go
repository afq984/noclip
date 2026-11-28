package state

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
)

const observeWindow = 5 * time.Second

type exactEpisode struct {
	hookEpisode  bool
	claimed      *hub.Dialog
	conflicted   bool
	recovered    bool
	open         agentwire.AskOpen
	id           string
	at           int64
	until        int64
	releaseUntil int64
	state        string
	screen       *hub.Dialog
}

func (ep *exactEpisode) released() bool {
	return ep.state == "released" || ep.state == "interrupted" || ep.state == "disconnected"
}

type AskDetail struct {
	Dialog    string               `json:"dialog"`
	InputSHA  string               `json:"inputSha"`
	Input     json.RawMessage      `json:"input"`
	Questions []agentwire.Question `json:"questions,omitempty"`
	Truncated *askTruncation       `json:"truncated,omitempty"`
}

type askTruncation struct {
	Bytes      int `json:"bytes"`
	ShownBytes int `json:"shownBytes"`
	Lines      int `json:"lines"`
}

func (r *Registry) AskDetail(dialog string) (AskDetail, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ep := range r.exact {
		if ep.id != dialog || ep.conflicted || ep.recovered || ep.open.Clipped ||
			(ep.released() && ep.state != "disconnected") || ep.state == "answered" || ep.state == "answered_elsewhere" {
			continue
		}
		d := AskDetail{Dialog: ep.id, InputSHA: ep.open.InputSHA, Input: ep.open.Input, Questions: displayQuestions(ep.open.Questions)}
		b, _ := json.Marshal(d)
		if len(b) > (64<<10)-256 {
			d.Truncated = &askTruncation{Bytes: len(b), Lines: contentLines(ep.open.Input)}
			for limit := 48 << 10; limit > 0; limit /= 2 {
				d.Input, d.Questions = clipExact(ep.open, limit, true)
				d.Truncated.ShownBytes = detailSize(d)
				if b, _ = json.Marshal(d); len(b) <= (64<<10)-256 {
					break
				}
			}
			if len(b) > (64<<10)-256 {
				d.Input, d.Questions = json.RawMessage(`{}`), nil
				d.Truncated.ShownBytes = detailSize(d)
			}
		}
		return d, true
	}
	return AskDetail{}, false
}

func detailSize(d AskDetail) int {
	d.Truncated = nil
	b, _ := json.Marshal(d)
	return len(b)
}

func (r *Registry) SetApprovalHold(m, term string, hold bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(m, term)
	a, ok := r.agents[k]
	if !ok || a.Approvals.Hold == hold {
		return
	}
	a.Approvals.Hold = hold
	r.agents[k] = a
	r.publish(Delta{Upsert: []hub.Agent{a}})
}

func (r *Registry) OpenExact(ctx context.Context, ref hub.AgentRef, open agentwire.AskOpen, until time.Time) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(ref.M, ref.Term)
	a, ok := r.agents[k]
	if !ok || a.Stale {
		return "", nil
	}
	if old := r.exact[k]; old != nil {
		if old.until == 0 {
			return "", r.conflictExact(ctx, k, a, old)
		}
		if old.state == "holding" || old.state == "sending" {
			return "", nil
		}
		if old.state == "unknown" && (old.open.SessionID == open.SessionID || a.Conv == nil ||
			a.Conv.Liveness != "live" || !matchesConversation(a, open)) {
			return "", nil
		}
	}
	open.Input = displayInput(open.Input)
	open.Tool.Name = agentwire.AskDisplay(open.Tool.Name)
	open.Targets = append([]string(nil), open.Targets...)
	for i := range open.Targets {
		open.Targets[i] = agentwire.AskDisplay(open.Targets[i])
	}
	now := time.Now().UnixMilli()
	ep := &exactEpisode{open: open, at: now, id: hub.ID("dlg_", 10)}
	if !until.IsZero() {
		ep.until, ep.state = until.UnixMilli(), "holding"
	}
	current := r.screen[k]
	if until.IsZero() && current != nil && current.Parsed {
		ep.claimed = current
	}
	if !open.Clipped && matches(a, current, r.screenSubject[k], open) && now-current.OpenedAt <= observeWindow.Milliseconds() {
		ep.screen = current
		ep.id, ep.at = current.ID, current.OpenedAt
	}
	ep.hookEpisode = ep.until != 0 && ep.screen == nil
	sum, _ := hex.DecodeString(open.InputSHA)
	if len(sum) != 32 {
		return "", errors.New("invalid exact approval input digest")
	}
	err := r.Store.Tx(ctx, func(c *sql.Conn) error {
		if old := r.exact[k]; old != nil && old.id != ep.id && old.screen == nil {
			if _, err := c.ExecContext(ctx, "UPDATE asks SET closed_at=? WHERE id=? AND closed_at IS NULL", now, old.id); err != nil {
				return err
			}
		}
		if ep.screen != nil {
			result, err := c.ExecContext(ctx, "UPDATE asks SET source='hook',input_sha=?,call_id=COALESCE(NULLIF(?,''),call_id) WHERE id=? AND closed_at IS NULL AND spent_by IS NULL", sum, open.CallID, ep.id)
			if err != nil {
				return err
			}
			if count, _ := result.RowsAffected(); count != 0 {
				return nil
			}
			ep.screen, ep.id, ep.at = nil, hub.ID("dlg_", 10), now
			ep.hookEpisode = ep.until != 0
		}
		_, err := c.ExecContext(ctx, "INSERT INTO asks(id,machine,terminal,conv_key,block_seq,dialog_hash,kind,opened_at,call_id,source,input_sha) VALUES(?,?,?,?,?,?,?,?,?,'hook',?)",
			ep.id, ref.M, ref.Term, conversation(open, a.Kind), a.StateSeq, hookHash(open), askKind(open), now, open.CallID, sum)
		return err
	})
	if err != nil {
		return "", err
	}
	r.exact[k] = ep
	if ep.screen != nil || ep.state == "holding" {
		r.projectExact(k, a, ep, now)
	}
	if ep.state == "" && ep.claimed == nil {
		time.AfterFunc(observeWindow, func() { r.expireExact(k, ep) })
	}
	return ep.id, nil
}

func pendingExactID(ep *exactEpisode) string {
	if ep != nil && ep.state == "" && ep.screen == nil {
		return ep.id
	}
	return ""
}

func hookHash(open agentwire.AskOpen) string { return "h" + open.InputSHA[:31] }

func askKind(open agentwire.AskOpen) string {
	if open.Tool.Name == "AskUserQuestion" {
		return "question"
	}
	return "permission"
}

func conversation(open agentwire.AskOpen, kind string) string { return kind + "/" + open.SessionID }

func normalizeSubject(subject string) string {
	return strings.Join(strings.Fields(coordapi.Normalize(subject)), " ")
}

func sameDialog(a, b *hub.Dialog) bool {
	return a != nil && b != nil && a.Hash == b.Hash && a.Kind == b.Kind
}

func matchesConversation(a hub.Agent, open agentwire.AskOpen) bool {
	wanted := conversation(open, a.Kind)
	return a.Conv != nil && (a.Conv.Key == wanted || a.Kind == "codex" && strings.HasPrefix(a.Conv.Key, wanted+"_"))
}

func matches(a hub.Agent, screen *hub.Dialog, content *coordapi.ApprovalMatch, open agentwire.AskOpen) bool {
	if screen == nil || !screen.Parsed || screen.Kind != askKind(open) || open.Clipped || !matchesConversation(a, open) {
		return false
	}
	if open.CallID != "" && screen.CallID != "" && open.CallID != screen.CallID {
		return false
	}
	if screen.Kind == "question" {
		return len(open.Targets) == 1 && normalizeSubject(agentwire.AskDisplay(screen.Question)) == normalizeSubject(open.Targets[0])
	}
	if content == nil || len(content.Lines) == 0 {
		return false
	}
	switch content.Family {
	case "bash", "codex_exec":
		var input struct{ Command string }
		return open.Tool.Kind == content.Family && json.Unmarshal(open.Input, &input) == nil && commandMatches(content, input.Command)
	case "file", "codex_patch":
		switch open.Tool.Kind {
		case "edit", "multiedit", "write", "notebookedit":
			if content.Family != "file" {
				return false
			}
		case "codex_patch":
			if content.Family != "codex_patch" {
				return false
			}
		default:
			return false
		}
		if len(content.Lines) != 1 || len(open.Targets) != 1 {
			return false
		}
		path, target := agentwire.AskDisplay(content.Lines[0]), open.Targets[0]
		return path != "" && (path == target || !strings.HasPrefix(path, "/") && strings.HasSuffix(target, "/"+path))
	case "webfetch":
		return open.Tool.Kind == "webfetch" && len(open.Targets) == 1 && len(content.Lines) == 1 && strings.EqualFold(content.Lines[0], open.Targets[0])
	case "mcp":
		if open.Tool.Kind != "mcp" || len(open.Targets) != 2 || len(content.Lines) != 2 {
			return false
		}
		return strings.EqualFold(content.Lines[0], open.Targets[0]) &&
			strings.EqualFold(content.Lines[1], strings.ReplaceAll(open.Targets[1], "_", " "))
	}
	return false
}

func commandMatches(content *coordapi.ApprovalMatch, command string) bool {
	shown := content.Lines
	lines := strings.Split(strings.TrimSuffix(command, "\n"), "\n")
	if len(shown) > len(lines) {
		return false
	}
	for i, line := range shown {
		got := strings.TrimSpace(coordapi.Normalize(agentwire.AskDisplay(line)))
		want := strings.TrimSpace(coordapi.Normalize(lines[i]))
		if got == want {
			continue
		}
		prefix, cut := strings.CutSuffix(got, "…")
		if !content.Truncated || !cut || prefix == "" || !strings.HasPrefix(want, prefix) {
			return false
		}
		if i == len(shown)-1 {
			return true
		}
	}
	return len(shown) == len(lines) || content.Truncated
}

func (r *Registry) conflictExact(ctx context.Context, k string, a hub.Agent, ep *exactEpisode) error {
	if ep.conflicted {
		return nil
	}
	if ep.screen != nil {
		if _, err := r.Store.DB.ExecContext(ctx, "UPDATE asks SET source='screen',input_sha=NULL,call_id=? WHERE id=?", ep.screen.CallID, ep.id); err != nil {
			return err
		}
	}
	ep.conflicted = true
	log.Printf("exact_conflict machine=%s terminal=%s dialog=%s", a.M, a.Term, ep.id)
	if ep.screen != nil {
		a.Ask = ep.screen
		r.agents[k] = a
		r.publish(Delta{Upsert: []hub.Agent{a}})
	}
	return nil
}

func (r *Registry) expireExact(k string, ep *exactEpisode) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.exact[k] != ep || ep.claimed != nil || ep.screen != nil || ep.state != "" {
		return
	}
	delete(r.exact, k)
	_, _ = r.Store.DB.Exec("UPDATE asks SET closed_at=? WHERE id=? AND closed_at IS NULL", time.Now().UnixMilli(), ep.id)
	log.Printf("exact approval did not match a screen episode: dialog=%s", ep.id)
}

func (r *Registry) projectExact(k string, a hub.Agent, ep *exactEpisode, now int64) {
	if a.Status != "blocked" || a.Ask == nil || a.Ask.ID != ep.id {
		a.Since = ep.at
	}
	a.Status = "blocked"
	a.Ask = exactDialog(a, ep, now)
	r.agents[k] = a
	r.publish(Delta{Upsert: []hub.Agent{a}})
}

func exactSummary(open agentwire.AskOpen) string {
	var input struct {
		Command, Description, Path, URL, Server, Tool string
		Edits                                         int
		Exists                                        bool
		Diff                                          struct{ Added, Removed int }
		Files                                         []struct{ Added, Removed int }
	}
	_ = json.Unmarshal(open.Input, &input)
	switch open.Tool.Kind {
	case "bash", "codex_exec":
		if open.Tool.Kind == "bash" && input.Description != "" {
			return input.Description
		}
		for _, line := range strings.Split(input.Command, "\n") {
			if strings.TrimSpace(line) != "" {
				return strings.TrimSpace(line)
			}
		}
	case "edit":
		return fmt.Sprintf("Edit %s · +%d −%d", input.Path, input.Diff.Added, input.Diff.Removed)
	case "multiedit":
		return fmt.Sprintf("%d edits · %s", input.Edits, input.Path)
	case "notebookedit":
		return "Edit " + input.Path
	case "write":
		if input.Exists {
			return "Replace " + input.Path
		}
		return "Create " + input.Path
	case "webfetch":
		if len(open.Targets) != 0 {
			return "Fetch " + open.Targets[0]
		}
		return "Fetch " + input.URL
	case "mcp":
		return input.Server + " › " + input.Tool
	case "codex_patch":
		if len(input.Files) == 0 {
			return "Apply this patch?"
		}
		var added, removed int
		for _, file := range input.Files {
			added += file.Added
			removed += file.Removed
		}
		return fmt.Sprintf("Patch %d files · +%d −%d", len(input.Files), added, removed)
	case "question":
		switch len(open.Questions) {
		case 0:
		case 1:
			return open.Questions[0].Question
		default:
			return fmt.Sprintf("%d questions · %s", len(open.Questions), open.Questions[0].Question)
		}
	}
	return open.Tool.Name
}

func exactDialog(a hub.Agent, ep *exactEpisode, now int64) *hub.Dialog {
	a.Ask = nil
	agentBytes, _ := json.Marshal(a)
	wireBudget := min(6<<10, (13<<9)-len(agentBytes)-160)
	open := ep.open
	d := &hub.Dialog{ID: ep.id, Hash: hookHash(open), Parsed: true, Kind: askKind(open), Source: "hook", InputSHA: open.InputSHA, State: "pending", Tool: &open.Tool, CallID: open.CallID, OpenedAt: ep.at, AsOf: now, Options: []hub.Option{}, HookOnly: ep.hookEpisode}
	if ep.screen != nil {
		d.Hash, d.Exact, d.Title, d.Subject, d.Question = ep.screen.Hash, ep.screen.Exact, ep.screen.Title, ep.screen.Subject, ep.screen.Question
		d.FooterKeys = ep.screen.FooterKeys
		if d.CallID == "" {
			d.CallID = ep.screen.CallID
		}
	} else {
		d.Title = exactSummary(open)
		d.Subject = strings.Join(open.Targets, " · ")
		var input struct{ Command string }
		if json.Unmarshal(open.Input, &input) == nil && input.Command != "" {
			lines := strings.SplitN(input.Command, "\n", 4)
			d.Subject = strings.Join(lines[:min(3, len(lines))], "\n")
		}
		if len(open.Questions) > 0 {
			d.Question = open.Questions[0].Question
		}
	}
	if ep.until != 0 && ep.state != "unknown" && !ep.released() {
		d.Hold = &hub.AskHold{Until: ep.until}
	}
	if ep.state == "sending" || ep.state == "unknown" || ep.state == "answered" {
		d.State = ep.state
	}
	if ep.state == "disconnected" {
		d.State = "unknown"
	}
	if d.Kind != "question" {
		harness := hub.HarnessFor(a.Kind)
		d.Badge = harness.PermissionBadge(d.Tool)
		d.Options = []hub.Option{{N: "allow", Label: harness.Allow, Role: "approve"}, {N: "deny", Label: harness.Deny, Role: "deny", Reason: d.Hold != nil}}
	}
	d.Title = cutText(agentwire.AskDisplay(d.Title), 640)
	if d.Subject == "" && ep.screen == nil {
		d.Subject = d.Title
	}
	d.Subject = cutText(agentwire.AskDisplay(d.Subject), 640)
	d.Question = cutText(agentwire.AskDisplay(d.Question), 480)
	d.Input, d.Questions = clipExact(open, 3000, false)
	var fullInput map[string]any
	_ = json.Unmarshal(open.Input, &fullInput)
	canonical, _ := json.Marshal(fullInput)
	if string(d.Input) != string(canonical) || hasQuestionDetail(displayQuestions(open.Questions), d.Questions) {
		d.More = true
		d.Lines = contentLines(open.Input)
	}
	for budget := 2000; budget >= 125; budget /= 2 {
		if b, _ := json.Marshal(d); len(b) <= wireBudget {
			return d
		}
		d.Input, d.Questions = clipExact(open, budget, false)
		d.More = true
		d.Lines = contentLines(open.Input)
	}
	d.Input, d.Questions = nil, nil
	return d
}

func hasQuestionDetail(full, preview []agentwire.Question) bool {
	a, _ := json.Marshal(full)
	b, _ := json.Marshal(preview)
	return string(a) != string(b)
}

func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func contentLines(input json.RawMessage) int {
	var content struct {
		Command string
		Patch   string
		Prompt  string
		JSON    string
		Content struct{ Text string }
		Diff    struct{ Hunks []struct{ Lines []string } }
		Files   []struct{ Hunks []struct{ Lines []string } }
	}
	_ = json.Unmarshal(input, &content)
	for _, text := range []string{content.Command, content.Patch, content.Prompt, content.JSON, content.Content.Text} {
		if text != "" {
			return strings.Count(strings.TrimSuffix(agentwire.AskDisplay(text), "\n"), "\n") + 1
		}
	}
	lines := 0
	for _, h := range content.Diff.Hunks {
		lines += len(h.Lines)
	}
	for _, file := range content.Files {
		for _, h := range file.Hunks {
			lines += len(h.Lines)
		}
	}
	return lines
}

func clipExact(open agentwire.AskOpen, budget int, detail bool) (json.RawMessage, []agentwire.Question) {
	var input map[string]any
	_ = json.Unmarshal(open.Input, &input)
	for field, value := range input {
		if text, ok := value.(string); ok {
			limit := budget
			if !detail && field == "command" {
				limit = min(limit, 2048)
			}
			input[field] = cutText(text, limit)
		}
	}
	// Keep file and hunk metadata so large subjects still identify the operation.
	remaining := budget
	clipFiles := func(files []any) {
		for _, value := range files {
			file, _ := value.(map[string]any)
			hunks, _ := file["hunks"].([]any)
			for _, value := range hunks {
				hunk, _ := value.(map[string]any)
				lines, _ := hunk["lines"].([]any)
				kept := 0
				for _, value := range lines {
					line, _ := value.(string)
					if remaining <= 0 {
						break
					}
					lines[kept] = cutText(line, remaining)
					kept++
					remaining -= len(line) + 1
				}
				hunk["lines"] = lines[:kept]
			}
		}
	}
	if diff, ok := input["diff"]; ok {
		clipFiles([]any{diff})
	}
	if files, ok := input["files"].([]any); ok {
		clipFiles(files)
	}
	if content, ok := input["content"].(map[string]any); ok {
		text, _ := content["text"].(string)
		content["text"] = cutText(text, budget)
	}
	questions := displayQuestions(open.Questions)
	for j := range questions {
		q := &questions[j]
		q.Header, q.Question = cutText(q.Header, budget), cutText(q.Question, budget)
		for i := range q.Options {
			o := &q.Options[i]
			o.Label = cutText(o.Label, budget)
			o.Description = cutText(o.Description, min(budget, 800))
			if len([]rune(o.Description)) > 200 && !detail {
				o.Description = agentwire.Clip(o.Description, 200)
			}
			if detail {
				o.Preview = cutText(o.Preview, min(budget, 8<<10))
			} else {
				o.Preview = ""
			}
		}
	}
	b, _ := json.Marshal(input)
	return b, questions
}

// Older coordinators can relay display fields before escaping terminal controls.
func displayInput(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return nil
	}
	safe, _ := json.Marshal(displayValue(value))
	return safe
}

func displayValue(value any) any {
	switch item := value.(type) {
	case string:
		return agentwire.AskDisplay(item)
	case []any:
		for i, child := range item {
			item[i] = displayValue(child)
		}
	case map[string]any:
		projected := make(map[string]any, len(item))
		for key, child := range item {
			projected[agentwire.AskDisplay(key)] = displayValue(child)
		}
		return projected
	}
	return value
}

func displayQuestions(full []agentwire.Question) []agentwire.Question {
	questions := append([]agentwire.Question(nil), full...)
	for i := range questions {
		q := &questions[i]
		q.Header, q.Question = agentwire.AskDisplay(q.Header), agentwire.AskDisplay(q.Question)
		q.Options = append([]agentwire.QuestionOption{}, q.Options...)
		for j := range q.Options {
			o := &q.Options[j]
			o.Label = agentwire.AskDisplay(o.Label)
			o.Description = agentwire.AskDisplay(o.Description)
			o.Preview = agentwire.AskDisplay(o.Preview)
		}
	}
	return questions
}

func (r *Registry) ExactState(ref hub.AgentRef, id, status, by, label string) {
	r.mu.Lock()
	check := false
	defer func() {
		r.mu.Unlock()
		if check && r.CheckScreen != nil {
			r.CheckScreen(ref, id)
		}
	}()
	k := key(ref.M, ref.Term)
	ep := r.exact[k]
	a, ok := r.agents[k]
	if ep == nil || ep.id != id || !ok {
		return
	}
	now := time.Now().UnixMilli()
	if (status == "released" || status == "interrupted") && a.Stale {
		status = "disconnected"
	}
	ep.state = status
	if ep.released() {
		r.expireRelease(k, ep, now)
	}
	switch status {
	case "unknown", "disconnected":
		_, _ = r.Store.DB.Exec("UPDATE asks SET closed_at=COALESCE(closed_at,?) WHERE id=?", now, ep.id)
		check = !a.Stale
		r.projectExact(k, a, ep, now)
	case "released", "interrupted", "answered", "answered_elsewhere":
		_, _ = r.Store.DB.Exec("UPDATE asks SET closed_at=COALESCE(closed_at,?) WHERE id=?", now, ep.id)
		if !ep.released() {
			a.Answered = &hub.Answered{Dialog: id, By: by, Label: label, At: now, Elsewhere: status == "answered_elsewhere"}
		}
		a.Ask, a.Status = nil, r.rawStatus[k]
		if a.Status == "blocked" && !ep.released() {
			a.Status = "working"
		}
		if ep.released() {
			check = !a.Stale
			screen := r.screen[k]
			if matches(a, screen, r.screenSubject[k], ep.open) {
				ctx := context.Background()
				err := r.Store.Tx(ctx, func(c *sql.Conn) error { return r.fallback(ctx, c, k, &a, ep, screen, now) })
				if err != nil {
					log.Printf("record approval fallback: %v", err)
				}
			} else if a.Status == "blocked" {
				// The screen is authoritative even when it cannot be bound to this
				// hook or can only be handled through the keypad.
				ctx := context.Background()
				a.Ask = screen
				err := r.Store.Tx(ctx, func(c *sql.Conn) error { return r.recordScreenAsk(ctx, c, k, &a, nil, now) })
				if err != nil {
					log.Printf("record approval screen after hold: %v", err)
				} else {
					delete(r.exact, k)
				}
			} else if ep.screen != nil || screen != nil {
				delete(r.exact, k)
			}
		}
		r.agents[k] = a
		r.publish(Delta{Upsert: []hub.Agent{a}})
	default:
		r.projectExact(k, a, ep, now)
	}
}

func (r *Registry) expireRelease(k string, ep *exactEpisode, now int64) {
	ep.releaseUntil = now + observeWindow.Milliseconds()
	time.AfterFunc(observeWindow, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.exact[k] != ep || !ep.released() {
			return
		}
		delete(r.exact, k)
		a := r.agents[k]
		if ep.state == "disconnected" && a.Ask != nil && a.Ask.ID == ep.id {
			a.Ask, a.Status = nil, "unknown"
			r.agents[k] = a
			r.publish(Delta{Upsert: []hub.Agent{a}})
		}
	})
}

func (r *Registry) fallback(ctx context.Context, c *sql.Conn, k string, a *hub.Agent, ep *exactEpisode, screen *hub.Dialog, now int64) error {
	d := *screen
	d.ID, d.Prev, d.Source, d.State, d.OpenedAt, d.AsOf = hub.ID("dlg_", 10), ep.id, "screen", "fallback", now, now
	if ep.state != "released" {
		d.FallbackCause = ep.state
	}
	if _, err := c.ExecContext(ctx, "UPDATE asks SET closed_at=? WHERE machine=? AND terminal=? AND closed_at IS NULL", now, a.M, a.Term); err != nil {
		return err
	}
	_, err := c.ExecContext(ctx, "INSERT INTO asks(id,machine,terminal,conv_key,block_seq,dialog_hash,kind,opened_at,call_id) VALUES(?,?,?,?,?,?,?,?,?)",
		d.ID, a.M, a.Term, convKey(*a), a.StateSeq, d.Hash, d.Kind, now, d.CallID)
	if err != nil {
		return err
	}
	a.Ask, a.Status, a.Since = &d, "blocked", now
	r.screen[k] = &d
	delete(r.exact, k)
	return nil
}

// observeExact updates the episode under the registry lock and returns whether
// the normal screen episode recorder should run.
func (r *Registry) observeExact(ctx context.Context, c *sql.Conn, k string, a *hub.Agent, now int64) (bool, error) {
	ep := r.exact[k]
	if ep == nil {
		return true, nil
	}
	screen := a.Ask
	if a.Status != "blocked" {
		screen = nil
	}
	r.screen[k] = screen
	if ep.until == 0 {
		if ep.claimed != nil && (screen == nil || !screen.Parsed || !sameDialog(ep.claimed, screen)) {
			if _, err := c.ExecContext(ctx, "UPDATE asks SET closed_at=COALESCE(closed_at,?) WHERE id=?", now, ep.id); err != nil {
				return false, err
			}
			delete(r.exact, k)
			return true, nil
		}
		if screen != nil && screen.Parsed && ep.claimed == nil {
			ep.claimed = screen
		}
		if ep.conflicted || ep.recovered {
			return true, nil
		}
	}
	if ep.state == "unknown" {
		// The watcher can attribute an unchanged prompt to an earlier transcript
		// call. Neither that ID nor a herdr status clears a possible answer.
		// Only a live new session or a clear screen read requested for this lock
		// counts. An older watch event cannot carry this hold's check ID.
		newSession := a.Conv != nil && a.Conv.Liveness == "live" && !matchesConversation(*a, ep.open)
		clearScreen := a.ScreenCheck == ep.id && a.ScreenClear && a.Ask == nil
		if !newSession && !clearScreen {
			a.Status, a.Since, a.Ask = "blocked", ep.at, exactDialog(*a, ep, now)
			return false, nil
		}
		if _, err := c.ExecContext(ctx, "UPDATE asks SET closed_at=COALESCE(closed_at,?) WHERE id=?", now, ep.id); err != nil {
			return false, err
		}
		delete(r.exact, k)
		return true, nil
	}
	if ep.released() {
		if now < ep.releaseUntil && matches(*a, screen, r.screenSubject[k], ep.open) {
			return false, r.fallback(ctx, c, k, a, ep, screen, now)
		}
		if ep.state == "disconnected" && screen == nil && a.ScreenCheck != ep.id && now < ep.releaseUntil {
			a.Status, a.Since, a.Ask = "blocked", ep.at, exactDialog(*a, ep, now)
			return false, nil
		}
		if now >= ep.releaseUntil || screen != nil || ep.screen != nil || ep.state == "disconnected" {
			delete(r.exact, k)
		}
		return true, nil
	}
	if ep.state == "answered" || ep.state == "answered_elsewhere" {
		if matches(*a, screen, r.screenSubject[k], ep.open) {
			a.Ask, a.Status = nil, "working"
			return false, nil
		}
		delete(r.exact, k)
		return true, nil
	}
	if matches(*a, screen, r.screenSubject[k], ep.open) && (ep.until != 0 || ep.screen != nil || now-ep.at <= observeWindow.Milliseconds()) {
		d := *screen
		d.ID, d.OpenedAt, d.AsOf, d.Source = ep.id, ep.at, now, "screen"
		if ep.screen == nil || d.Hash != ep.screen.Hash {
			if _, err := c.ExecContext(ctx, "UPDATE asks SET closed_at=? WHERE machine=? AND terminal=? AND id<>? AND closed_at IS NULL", now, a.M, a.Term, ep.id); err != nil {
				return false, err
			}
			if _, err := c.ExecContext(ctx, "UPDATE asks SET block_seq=?,dialog_hash=?,call_id=COALESCE(NULLIF(?,''),call_id) WHERE id=?", a.StateSeq, d.Hash, d.CallID, ep.id); err != nil {
				return false, err
			}
		}
		ep.screen, r.screen[k] = &d, &d
	}
	if ep.until != 0 {
		a.Status, a.Since, a.Ask = "blocked", ep.at, exactDialog(*a, ep, now)
		return false, nil
	}
	if ep.screen != nil {
		if matches(*a, screen, r.screenSubject[k], ep.open) {
			var spent bool
			var outcome string
			if err := c.QueryRowContext(ctx, `SELECT a.spent_by IS NOT NULL,COALESCE(s.outcome,'')
				FROM asks a LEFT JOIN sends s ON s.id=a.spent_by WHERE a.id=?`, ep.id).Scan(&spent, &outcome); err != nil {
				return false, err
			}
			if spent {
				if outcome == "unconfirmed" || outcome == "unknown" {
					ep.recovered = true
					return true, nil
				}
				a.Ask, a.Status = nil, "working"
				return false, nil
			}
			a.Ask = exactDialog(*a, ep, now)
			return false, nil
		}
		var spent sql.NullInt64
		err := c.QueryRowContext(ctx, "SELECT COALESCE(spent_by,(SELECT id FROM sends WHERE dialog_id=asks.id AND state='sending' LIMIT 1)) FROM asks WHERE id=?", ep.id).Scan(&spent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if !spent.Valid {
			a.Answered = &hub.Answered{Dialog: ep.id, Label: "Answered at the terminal", At: now, Elsewhere: true}
		}
		delete(r.exact, k)
	}
	return true, nil
}

// RecoverObserve keeps a still-visible terminal dialog answerable after its
// exact send became uncertain. Recording a new screen Ask preserves the spent
// binding and prevents a retry from reusing it.
func (r *Registry) RecoverObserve(ctx context.Context, ref hub.AgentRef, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(ref.M, ref.Term)
	ep, a := r.exact[k], r.agents[k]
	if ep == nil || ep.id != id || ep.until != 0 || ep.recovered || a.Stale || a.Ask == nil || a.Ask.ID != id ||
		r.rawStatus[k] != "blocked" || !sameDialog(ep.claimed, r.screen[k]) {
		return nil
	}
	now := time.Now().UnixMilli()
	previous := a.Ask
	a.Ask = r.screen[k]
	if err := r.Store.Tx(ctx, func(c *sql.Conn) error {
		return r.recordScreenAsk(ctx, c, k, &a, previous, now)
	}); err != nil {
		return err
	}
	ep.recovered = true
	a.Since = a.Ask.OpenedAt
	r.agents[k] = a
	r.publish(Delta{Upsert: []hub.Agent{a}})
	return nil
}

func (r *Registry) ObserveOption(ref hub.AgentRef, id, semantic string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(ref.M, ref.Term)
	ep := r.exact[k]
	if ep == nil || ep.id != id || ep.until != 0 || ep.screen == nil || ep.conflicted || ep.recovered {
		return "", errors.New("screen episode missing")
	}
	role := "reject"
	if semantic == "allow" {
		role = "approve_once"
	}
	var result string
	for _, option := range ep.screen.Options {
		if option.ScreenRole != role {
			continue
		}
		if result != "" {
			return "", fmt.Errorf("ambiguous %s option", role)
		}
		result = option.N
	}
	if result == "" {
		return "", fmt.Errorf("missing %s option", role)
	}
	return result, nil
}

func (r *Registry) WasReleased(ref hub.AgentRef, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(ref.M, ref.Term)
	if ep := r.exact[k]; ep != nil && ep.id == id && ep.released() {
		return true
	}
	a := r.agents[k]
	return a.Ask != nil && a.Ask.Prev == id
}
