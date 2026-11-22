package input

import (
	"context"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"regexp"
	"strings"
	"time"
)

// fillAnswer uses the focus, clear, and echo checks for Claude Code’s
// AskUserQuestion text field from Collie (https://github.com/AltanS/collie).
// MIT, Copyright (c) 2026 Altan Sarisin. See testdata/collie/LICENSE.
// The initial hash proves the desk text the phone saw; thereafter every mutation
// is bound to a fresh read. Receipt identity excludes only field text and focus.
// Refused means zero bytes; after a navigation/clear/paste it is unconfirmed.
func (s Service) fillAnswer(ctx context.Context, p coordapi.SendParams, agent herdrsock.AgentInfo, initial screen.Snapshot, target screen.Option, sendKeys func([]string) error, sendText func(string) error, typed *bool) (coordapi.SendResult, bool) {
	stop := func(reason string) (coordapi.SendResult, bool) {
		outcome := "refused"
		if *typed {
			outcome = "unconfirmed"
		}
		return result(outcome, reason), false
	}
	proof := initial
	field := initial.Analysis.AnswerField
	if field == nil || field.N != target.N || initial.Analysis.DialogReceipt == "" {
		return stop("not_supported")
	}
	if initial.Analysis.FieldFocused && !field.Focused {
		return stop("answer_not_focused")
	}
	seen := field.Text
	if seen != "" {
		safe := initial.Frame.Analysis.Dialog
		if safe == nil {
			return stop("answer_field_busy")
		}
		for _, o := range safe.Options {
			if o.N == target.N && (o.Label != target.Label || o.Hint != target.Hint) {
				return stop("answer_field_busy")
			}
		}
	}
	// Byte-based row budgets are conservative for Unicode, too. Reject grammar
	// lookalikes anywhere: wrapping must never create a new option/footer/rule.
	width := 0
	for _, row := range initial.Text {
		trimmed := strings.TrimSpace(row)
		if len([]rune(trimmed)) >= 8 && strings.Trim(trimmed, "─━╌-_") == "" {
			n := len([]rune(trimmed))
			if width == 0 || n < width {
				width = n
			}
		}
	}
	if !answerVisible(p.Text, width) {
		return stop("answer_not_visible")
	}
	pointerOf := func(v screen.Snapshot) int {
		pointer := -1
		for i, o := range v.Analysis.Dialog.Options {
			if o.Pointer {
				if pointer != -1 {
					return -2
				}
				pointer = i
			}
		}
		return pointer
	}
	verify := func() string {
		v := proof
		if v.Analysis.Dialog == nil || !v.Analysis.Dialog.Parsed || v.Analysis.DialogReceipt != initial.Analysis.DialogReceipt {
			return "dialog_changed"
		}
		if v.Analysis.AnswerField == nil || v.Analysis.AnswerField.N != target.N {
			return "dialog_changed"
		}
		if v.Analysis.AnswerField.Marked != field.Marked {
			return "answer_field_busy"
		}
		if pointerOf(v) < 0 {
			return "answer_not_focused"
		}
		return ""
	}
	read := func(settling ...bool) string {
		now, e := s.Backend.Resolve(ctx, p.Terminal)
		if e != nil {
			return "herdr_error"
		}
		if now.Agent != agent.Agent || now.Pane != agent.Pane {
			return "session_changed"
		}
		if now.StateSeq != p.Dialog.BlockSeq {
			return "dialog_changed"
		}
		v, e := screen.Read(ctx, s.Backend, now, profile.For(now.Agent))
		if e != nil {
			return "herdr_error"
		}
		latest, e := s.Backend.Resolve(ctx, p.Terminal)
		if e != nil {
			return "herdr_error"
		}
		if latest.Agent != agent.Agent || latest.Pane != agent.Pane {
			return "session_changed"
		}
		if latest.StateSeq != p.Dialog.BlockSeq {
			return "dialog_changed"
		}
		proof = v
		if len(settling) > 0 {
			return ""
		}
		return verify()
	}
	// A renderer may show a partial paste. Judge only a changed frame seen
	// identically twice, with a bound; pane/session changes still stop at once.
	await := func(before string, check func() string) string {
		deadline := time.Now().Add(1500 * time.Millisecond)
		previous := ""
		for {
			if reason := read(true); reason != "" {
				return reason
			}
			stable := previous == proof.Frame.Hash
			changed := proof.Analysis.Dialog == nil || proof.Analysis.Dialog.Exact != before
			expired := !time.Now().Before(deadline)
			if stable && (changed || expired) {
				if reason := verify(); reason != "" {
					return reason
				}
				reason := check()
				// A stable prefix can still be a paste being drawn. Keep the
				// fixed deadline, but allow the rest of our text to arrive.
				if reason != "answer_not_echoed" || expired || !strings.HasPrefix(p.Text, proof.Analysis.AnswerField.Text) {
					return reason
				}
			}
			if expired {
				return "answer_not_settled"
			}
			previous = proof.Frame.Hash
			if delay(ctx, 25*time.Millisecond) != nil {
				return "herdr_error"
			}
		}
	}
	if reason := read(); reason != "" {
		return stop(reason)
	}
	for step := 0; !proof.Analysis.AnswerField.Focused; step++ {
		f := proof.Analysis.AnswerField
		if f.Text != seen {
			return stop("answer_field_busy")
		}
		if step >= 12 {
			return stop("answer_not_focused")
		}
		key := target.Key
		expectedPointer := -1
		for i, o := range proof.Analysis.Dialog.Options {
			if o.N == target.N {
				expectedPointer = i
			}
		}
		if seen != "" || field.Marked {
			pointer, index := -1, -1
			for i, o := range proof.Analysis.Dialog.Options {
				if o.Pointer {
					if pointer != -1 {
						return stop("answer_not_focused")
					}
					pointer = i
				}
				if o.N == target.N {
					index = i
				}
			}
			if pointer < 0 {
				return stop("answer_not_focused")
			}
			key = "Down"
			if pointer > index {
				key = "Up"
			}
			expectedPointer = pointer + 1
			if key == "Up" {
				expectedPointer = pointer - 1
			}
		} else if step > 0 {
			return stop("answer_not_focused")
		}
		before := proof.Analysis.Dialog.Exact
		if sendKeys([]string{key}) != nil {
			return stop("herdr_error")
		}
		if reason := await(before, func() string {
			if proof.Analysis.AnswerField.Text != seen {
				return "answer_field_busy"
			}
			if pointerOf(proof) != expectedPointer || proof.Analysis.Dialog.Exact == before {
				return "answer_not_focused"
			}
			return ""
		}); reason != "" {
			return stop(reason)
		}
		if reason := read(); reason != "" {
			return stop(reason)
		}
	}
	if proof.Analysis.AnswerField.Text != seen {
		return stop("answer_field_busy")
	}
	for round := 0; ; round++ {
		if reason := read(); reason != "" {
			return stop(reason)
		}
		f := proof.Analysis.AnswerField
		if !f.Focused {
			return stop("answer_not_focused")
		}
		if f.Text != seen {
			return stop("answer_field_busy")
		}
		if seen == "" {
			break
		}
		if round >= 26 {
			return stop("answer_not_cleared")
		}
		before := proof.Analysis.Dialog.Exact
		if sendKeys([]string{"ctrl+u", "ctrl+k"}) != nil {
			return stop("herdr_error")
		}
		if reason := await(before, func() string {
			f := proof.Analysis.AnswerField
			if !f.Focused {
				return "answer_not_focused"
			}
			// Clearing can remove text only, never introduce desk text.
			if f.Text == seen {
				return "answer_not_cleared"
			}
			if !strings.Contains(seen, f.Text) {
				return "answer_field_busy"
			}
			return ""
		}); reason != "" {
			return stop(reason)
		}
		seen = proof.Analysis.AnswerField.Text
	}
	before := proof.Analysis.Dialog.Exact
	if sendText(pasteText(p.Text, profile.For(agent.Agent))) != nil {
		return stop("herdr_error")
	}
	if reason := await(before, func() string {
		if !proof.Analysis.AnswerField.Focused {
			return "answer_not_focused"
		}
		if proof.Analysis.AnswerField.Text != p.Text {
			return "answer_not_echoed"
		}
		return ""
	}); reason != "" {
		return stop(reason)
	}
	if reason := read(); reason != "" {
		return stop(reason)
	}
	if !proof.Analysis.AnswerField.Focused {
		return stop("answer_not_focused")
	}
	if proof.Analysis.AnswerField.Text != p.Text {
		return stop("answer_not_echoed")
	}
	if sendKeys([]string{"Enter"}) != nil {
		return stop("herdr_error")
	}
	return coordapi.SendResult{}, true
}

// answerVisible deliberately rejects grammar-like fragments even when a short
// value would fit: the same text must remain safe at another pane width.
var answerGrammar = regexp.MustCompile(`(?i)(^| )(?:[1-9]\. |enter to|esc to|press enter|tab to add notes|ctrl\+g|shift\+tab)`)

func answerVisible(text string, columns int) bool {
	room := columns - 10
	if room < 1 || text == "" || strings.TrimSpace(text) != text || strings.ContainsAny(text, "\n\t\r") || strings.Contains(text, "  ") || text == "Type something." || text == "Type something" || strings.HasSuffix(text, "✔") || strings.Contains(text, "[ ]") || strings.Contains(text, "[✔]") || answerGrammar.MatchString(text) {
		return false
	}
	rows, used := 1, 0
	for _, word := range strings.Split(text, " ") {
		if len(word) > room || strings.Trim(word, "─━╌-_") == "" && len(word) >= 8 {
			return false
		}
		if used != 0 && used+1+len(word) > room {
			rows++
			used = 0
		}
		if used > 0 {
			used++
		}
		used += len(word)
	}
	return rows <= 20
}

// Codex digits submit the option immediately. Move the highlight with arrows,
// then use Tab to open the separate notes editor.
func (s Service) fillCodexAnswer(ctx context.Context, p coordapi.SendParams, agent herdrsock.AgentInfo, initial screen.Snapshot, target screen.Option, sendKeys func([]string) error, sendText func(string) error, typed *bool) (coordapi.SendResult, bool) {
	stop := func(reason string) (coordapi.SendResult, bool) {
		outcome := "refused"
		if *typed {
			outcome = "unconfirmed"
		}
		return result(outcome, reason), false
	}
	var proof screen.Snapshot
	valid := func(a herdrsock.AgentInfo) bool {
		return a.Agent == agent.Agent && a.Pane == agent.Pane && a.StateSeq == p.Dialog.BlockSeq
	}
	read := func() string {
		now, err := s.Backend.Resolve(ctx, p.Terminal)
		if err != nil {
			return "herdr_error"
		}
		if !valid(now) {
			return "dialog_changed"
		}
		proof, err = screen.Read(ctx, s.Backend, now, profile.For(now.Agent))
		if err != nil {
			return "herdr_error"
		}
		if initial.Analysis.DialogReceipt == "" || proof.Analysis.DialogReceipt != initial.Analysis.DialogReceipt {
			return "dialog_changed"
		}
		latest, err := s.Backend.Resolve(ctx, p.Terminal)
		if err != nil {
			return "herdr_error"
		}
		if !valid(latest) {
			return "dialog_changed"
		}
		return ""
	}
	await := func(check func() bool, missing string) string {
		var reason string
		ok := false
		err := poll(ctx, time.Second, 25*time.Millisecond, func() (bool, error) {
			reason = read()
			ok = reason == "" && check()
			return ok || reason != "", nil
		})
		if err != nil {
			return "herdr_error"
		}
		if reason != "" {
			return reason
		}
		if !ok {
			return missing
		}
		return ""
	}
	pointer := func() int {
		for i, o := range proof.Analysis.Dialog.Options {
			if o.Pointer {
				return i
			}
		}
		return -1
	}
	if reason := read(); reason != "" {
		return stop(reason)
	}
	index := -1
	for i, o := range proof.Analysis.Dialog.Options {
		if o.N == target.N && o.NeedsText {
			index = i
		}
	}
	if index < 0 || pointer() < 0 {
		return stop("answer_not_focused")
	}
	for cursor := pointer(); cursor != index; cursor = pointer() {
		if proof.Analysis.FieldFocused {
			return stop("answer_field_busy")
		}
		key, next := "Down", cursor+1
		if cursor > index {
			key, next = "Up", cursor-1
		}
		if sendKeys([]string{key}) != nil {
			return stop("herdr_error")
		}
		if reason := await(func() bool { return pointer() == next && !proof.Analysis.FieldFocused }, "answer_not_focused"); reason != "" {
			return stop(reason)
		}
	}
	if !proof.Analysis.FieldFocused {
		if sendKeys([]string{"Tab"}) != nil {
			return stop("herdr_error")
		}
		if reason := await(func() bool { return proof.Analysis.FieldFocused }, "answer_not_focused"); reason != "" {
			return stop(reason)
		}
	}
	field := proof.Analysis.AnswerField
	if field == nil || field.N != target.N || !field.Focused {
		return stop("answer_not_focused")
	}
	if field.Text != "" {
		return stop("answer_field_busy")
	}
	if sendText(bracketPaste(p.Text)) != nil {
		return stop("herdr_error")
	}
	echo := func() bool {
		f := proof.Analysis.AnswerField
		return f != nil && f.N == target.N && f.Focused &&
			(strings.ReplaceAll(f.Text, "\n", " ") == p.Text || strings.ReplaceAll(f.Text, "\n", "") == p.Text)
	}
	if reason := await(echo, "answer_not_echoed"); reason != "" {
		return stop(reason)
	}
	if reason := read(); reason != "" {
		return stop(reason)
	}
	if !echo() {
		return stop("answer_not_echoed")
	}
	if sendKeys([]string{"Enter"}) != nil {
		return stop("herdr_error")
	}
	return coordapi.SendResult{}, true
}
