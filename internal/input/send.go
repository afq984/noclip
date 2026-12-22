// Package input is the only path that types bytes into a terminal.
package input

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type Backend interface {
	screen.Backend
	Resolve(context.Context, string) (herdrsock.AgentInfo, error)
	SendText(context.Context, string, string) error
	SendKeys(context.Context, string, []string) error
}
type Service struct {
	Backend  Backend
	Socket   string
	Resolver conv.Resolver
	Typed    func(time.Duration)
}

var keys = map[string]bool{"Up": true, "Down": true, "Left": true, "Right": true, "Tab": true, "shift+tab": true, "Enter": true, "Escape": true, "Backspace": true, "ctrl+c": true, "1": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true}

func Validate(p coordapi.SendParams) error {
	bad := func() error { return &proto.Error{Code: "bad_request", Message: "invalid input.send parameters"} }
	if p.Terminal == "" || p.SendID == "" || p.Agent == "" || p.ConfirmMoved && p.Op != "text" {
		return bad()
	}
	if !utf8.ValidString(p.Text) || len(p.Text) > 16384 {
		return bad()
	}
	for _, r := range p.Text {
		if r < 32 && r != '\t' && (r != '\n' || p.Op == "raw") || r == 127 {
			return bad()
		}
	}
	switch p.Op {
	case "text":
		if p.Text == "" || p.Conv == nil || p.Conv.Key == "" {
			return bad()
		}
	case "ask":
		if p.Dialog == nil || p.Dialog.Hash == "" || p.Option == "" || p.Text != strings.TrimSpace(p.Text) || strings.ContainsAny(p.Text, "\r\n") {
			return bad()
		}
	case "keys":
		if (p.Exact == "") == (p.Stable == "") || len(p.Keys) == 0 || p.Count < 0 || p.Count > 20 {
			return bad()
		}
		for _, k := range p.Keys {
			if !keys[k] {
				return bad()
			}
		}
		if p.Count > 1 && (len(p.Keys) != 1 || (p.Keys[0] != "Up" && p.Keys[0] != "Down" && p.Keys[0] != "Left" && p.Keys[0] != "Right")) {
			return bad()
		}
	case "raw":
		if p.Stable == "" || p.Text == "" {
			return bad()
		}
	case "interrupt":
		if p.Key != "Escape" && p.Key != "ctrl+c" {
			return bad()
		}
	default:
		return bad()
	}
	return nil
}
func result(outcome, reason string) coordapi.SendResult {
	return coordapi.SendResult{Outcome: outcome, Reason: reason}
}
func (s Service) Send(ctx context.Context, p coordapi.SendParams) (coordapi.SendResult, error) {
	if e := Validate(p); e != nil {
		return coordapi.SendResult{}, e
	}
	unlock, e := lock(ctx, s.Socket, p.Terminal)
	if e != nil {
		return result("failed", "lock_timeout"), nil
	}
	defer unlock()
	check, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	var redrawUntil time.Time
	var lastEmpty bool
recheck:
	a, e := s.Backend.Resolve(check, p.Terminal)
	if e != nil {
		var api *proto.Error
		if errors.As(e, &api) && api.Code == "terminal_not_found" {
			return result("refused", "agent_gone"), nil
		}
		return beforeError(check), nil
	}
	if a.Agent != p.Agent {
		return result("refused", "session_changed"), nil
	}
	prof := profile.For(a.Agent)
	snap, e := screen.Read(check, s.Backend, a, prof)
	if e != nil {
		return beforeError(check), nil
	}
	started := time.Now()
	loc := conv.Located{}
	if p.Op == "text" || p.Op == "interrupt" && p.Conv != nil && p.Conv.Key != "" {
		loc = s.Resolver.Primary(check, conv.Pane{ID: a.Pane, Agent: a.Agent})
		if check.Err() != nil {
			return beforeError(check), nil
		}
		if p.Conv == nil || p.Conv.Key != loc.Key || loc.Key == "" {
			r := result("refused", "session_changed")
			if loc.Key == "" {
				r.Reason = "no_session"
			}
			r.Detail = map[string]any{"key": loc.Key}
			return r, nil
		}
	}
	d := snap.Analysis.Dialog
	var baseline map[string]bool
	var promptAfter *string
	var target screen.Option
	targetIndex, pointerIndex := -1, -1
	switch p.Op {
	case "text":
		if a.Status == "working" {
			r := result("busy", "")
			r.CompletionSeq = a.CompletionSeq
			return r, nil
		}
		if a.Status == "unknown" || a.Status == "" {
			return result("refused", "status_unknown"), nil
		}
		if d != nil {
			return result("refused", "dialog_open"), nil
		}
		if !snap.Analysis.Input.Found {
			return result("refused", "screen_changed"), nil
		}
		// After Enter the old text can linger, and one blank frame can
		// hide a real draft. Once we see text, require two empty reads
		// 50 ms apart. Two consecutive blank frames can still hide a draft.
		empty := snap.Analysis.Input.Empty
		if !empty || !redrawUntil.IsZero() && !lastEmpty {
			gap := 50 * time.Millisecond
			if !empty {
				if redrawUntil.IsZero() {
					redrawUntil = time.Now().Add(250 * time.Millisecond)
				}
				gap = min(gap, time.Until(redrawUntil))
				if gap <= 0 {
					return result("refused", "input_busy"), nil
				}
			}
			lastEmpty = empty
			if delay(check, gap) != nil {
				return beforeError(check), nil
			}
			goto recheck
		}
		svc := s.Resolver.Service(loc)
		promptAfter = p.Conv.After
		ps, e := svc.PromptShas(check, promptAfter)
		if p.ConfirmMoved && errors.Is(e, conv.ErrPromptAnchor) {
			// An older client may have used an event that is no longer a prompt.
			promptAfter = nil
			ps, e = svc.PromptShas(check, nil)
		}
		if e == nil {
			baseline = make(map[string]bool, len(ps))
			for _, pr := range ps {
				baseline[pr.ID] = true
			}
		}
		if !p.ConfirmMoved {
			if e != nil {
				if check.Err() != nil {
					return beforeError(check), nil
				}
				return result("refused", "conversation_moved"), nil
			}
			if moved := movedPrompts(ps, p.Conv); len(moved) > 0 {
				r := result("refused", "conversation_moved")
				r.Detail = map[string]any{"prompts": moved, "latest": ps[len(ps)-1].ID}
				return r, nil
			}
		}
	case "ask":
		if d == nil {
			return result("refused", "dialog_gone"), nil
		}
		if a.StateSeq != p.Dialog.BlockSeq || d.Hash != p.Dialog.Hash {
			return result("refused", "dialog_changed"), nil
		}
		for i, o := range d.Options {
			if o.N == p.Option {
				target = o
				targetIndex = i
			}
			if o.Pointer {
				pointerIndex = i
			}
		}
		if targetIndex < 0 {
			return result("refused", "dialog_changed"), nil
		}
		if !d.Parsed || target.NeedsText && ((a.Agent != "claude" && a.Agent != "codex") || d.Kind != "question" || p.Text == "") || !target.NeedsText && (snap.Analysis.FieldFocused || p.Text != "") {
			return result("refused", "not_supported"), nil
		}
		if d.Walk && pointerIndex < 0 {
			return result("refused", "not_supported"), nil
		}
	case "keys":
		if snap.Analysis.Input.Found && !snap.Analysis.Input.Empty {
			return result("refused", "input_busy"), nil
		}
		if p.Exact != "" {
			if d == nil || d.Exact != p.Exact {
				return result("refused", "screen_changed"), nil
			}
		} else {
			if d != nil {
				return result("refused", "dialog_open"), nil
			}
			if snap.Analysis.Stable != p.Stable {
				return result("refused", "screen_changed"), nil
			}
		}
	case "raw":
		if snap.Analysis.Input.Found && !snap.Analysis.Input.Empty {
			return result("refused", "input_busy"), nil
		}
		if d != nil {
			return result("refused", "dialog_open"), nil
		}
		if snap.Analysis.Stable != p.Stable {
			return result("refused", "screen_changed"), nil
		}
	}
	if p.Op == "interrupt" && a.Status != "working" {
		if !snap.Analysis.Input.Found {
			return result("refused", "screen_changed"), nil
		}
		if !snap.Analysis.Input.Empty {
			return result("refused", "input_busy"), nil
		}
	}
	if check.Err() != nil {
		return beforeError(check), nil
	}
	// From here a failed mutation may have written bytes. Keep delivery
	// unconfirmed unless the fresh UI proves the outcome.
	act, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if check.Err() != nil {
		return beforeError(check), nil
	}
	typed := false
	sendKeys := func(ks []string) error {
		if !typed && check.Err() != nil {
			return check.Err()
		}
		typed = true
		return s.Backend.SendKeys(act, a.Pane, ks)
	}
	sendText := func(text string) error {
		if !typed && check.Err() != nil {
			return check.Err()
		}
		typed = true
		e := s.Backend.SendText(act, a.Pane, text)
		if e == nil && s.Typed != nil {
			s.Typed(time.Since(started))
		}
		return e
	}
	read := func() (screen.Snapshot, error) {
		now, e := s.Backend.Resolve(act, p.Terminal)
		if e != nil {
			return screen.Snapshot{}, e
		}
		return screen.Read(act, s.Backend, now, profile.For(now.Agent))
	}
	fail := func() coordapi.SendResult {
		if typed {
			return result("unconfirmed", "herdr_error")
		}
		if check.Err() != nil {
			return beforeError(check)
		}
		return result("failed", "herdr_error")
	}
	switch p.Op {
	case "text":
		if e = sendText(pasteText(p.Text, prof)); e != nil {
			return fail(), nil
		}
		if a.Agent == "codex" {
			_, verdict, err := s.submitCodex(act, p, a, loc.Key, sendKeys)
			if err != nil {
				return fail(), nil
			}
			if verdict.Outcome != "" {
				return verdict, nil
			}
		} else {
			echoed := false
			e = poll(act, 1500*time.Millisecond, 50*time.Millisecond, func() (bool, error) {
				v, e := read()
				if e != nil {
					return false, e
				}
				box := v.Analysis.Input
				if v.Analysis.Dialog != nil || !box.Found {
					return false, nil
				}
				echoed = echoMatches(p.Text, box, prof)
				return echoed, nil
			})
			if e != nil {
				return fail(), nil
			}
			if !echoed {
				return result("unconfirmed", "not_echoed"), nil
			}
			// Verify the session again after echo, before committing the draft.
			now, e := s.Backend.Resolve(act, p.Terminal)
			if e != nil {
				return fail(), nil
			}
			if now.Agent != a.Agent || now.Pane != a.Pane || s.Resolver.Primary(act, conv.Pane{ID: now.Pane, Agent: now.Agent}).Key != loc.Key {
				return result("unconfirmed", "not_submitted"), nil
			}
			fresh, e := screen.Read(act, s.Backend, now, prof)
			if e != nil {
				return fail(), nil
			}
			latest, e := s.Backend.Resolve(act, p.Terminal)
			if e != nil {
				return fail(), nil
			}
			if latest.Agent != a.Agent || latest.Pane != a.Pane || latest.Status == "blocked" || now.Status == "blocked" || fresh.Analysis.Dialog != nil || !fresh.Analysis.Input.Found || !echoMatches(p.Text, fresh.Analysis.Input, prof) {
				return result("unconfirmed", "not_submitted"), nil
			}
			if e = sendKeys([]string{"Enter"}); e != nil {
				return fail(), nil
			}
		}
		confirmed := false
		promptID := ""
		e = poll(act, 3*time.Second, 100*time.Millisecond, func() (bool, error) {
			v, e := read()
			if e != nil {
				return false, e
			}
			now, e := s.Backend.Resolve(act, p.Terminal)
			if e != nil {
				return false, e
			}
			if baseline != nil {
				ps, _ := s.Resolver.Service(loc).PromptShas(act, promptAfter)
				for _, pr := range ps {
					if pr.Sha == coordapi.TextSha(p.Text) && !baseline[pr.ID] {
						promptID = pr.ID
					}
				}
			}
			confirmed = v.Analysis.Input.Found && v.Analysis.Input.Empty && (now.Status == "working" || promptID != "")
			return confirmed, nil
		})
		if e != nil {
			return fail(), nil
		}
		if !confirmed {
			return result("unconfirmed", "not_submitted"), nil
		}
		r := result("delivered", "")
		r.PromptID = promptID
		return r, nil
	case "ask":
		if target.NeedsText {
			fill := s.fillAnswer
			if a.Agent == "codex" {
				fill = s.fillCodexAnswer
			}
			r, ok := fill(act, p, a, snap, target, sendKeys, sendText, &typed)
			if !ok {
				return r, nil
			}
		} else if d.Walk {
			delta := targetIndex - pointerIndex
			key := "Down"
			if delta < 0 {
				key = "Up"
				delta = -delta
			}
			if delta > 0 {
				ks := make([]string, delta)
				for i := range ks {
					ks[i] = key
				}
				if e = sendKeys(ks); e != nil {
					return fail(), nil
				}
			}
			// Give the renderer time to apply arrows, but never commit on a guess.
			reached := false
			e = poll(act, 1500*time.Millisecond, 50*time.Millisecond, func() (bool, error) {
				v, e := read()
				if e != nil {
					return false, e
				}
				q := v.Analysis.Dialog
				if q == nil || q.Hash != d.Hash {
					return false, nil
				}
				for _, o := range q.Options {
					if o.N == target.N && o.Pointer {
						reached = true
					}
				}
				return reached, nil
			})
			if e != nil {
				return fail(), nil
			}
			if !reached {
				return result("mismatch", ""), nil
			}
			if e = sendKeys([]string{"Enter"}); e != nil {
				return fail(), nil
			}
		} else {
			ks := []string{target.Key}
			if d.Enter {
				ks = append(ks, "Enter")
			}
			if e = sendKeys(ks); e != nil {
				return fail(), nil
			}
		}
		closed := false
		var next *screen.Dialog
		var seq uint64
		previousReceipt := ""
		e = poll(act, 3*time.Second, 100*time.Millisecond, func() (bool, error) {
			v, e := read()
			if e != nil {
				return false, e
			}
			now, e := s.Backend.Resolve(act, p.Terminal)
			if e != nil {
				return false, e
			}
			seq = now.StateSeq
			rawNext := v.Analysis.Dialog
			next = v.Frame.Analysis.Dialog
			closed = rawNext == nil || rawNext.Hash != d.Hash
			if snap.Analysis.DialogReceipt != "" && v.Analysis.DialogReceipt != "" {
				closed = snap.Analysis.DialogReceipt != v.Analysis.DialogReceipt
			}
			// An editable value can disrupt the grammar (for example by wrapping a
			// numbered line). While still blocked, an unknown widget is not a receipt.
			if rawNext != nil && !rawNext.Parsed && now.Status == "blocked" && !v.Analysis.Input.Found {
				closed = false
			}
			if target.NeedsText {
				same := previousReceipt == v.Frame.Hash
				previousReceipt = v.Frame.Hash
				closed = closed && same
			}
			return closed, nil
		})
		if e != nil {
			return fail(), nil
		}
		r := result("unconfirmed", "")
		if closed {
			r.Outcome = "delivered"
		}
		r.Next = next
		r.StateSeq = seq
		return r, nil
	case "keys":
		count := p.Count
		if count == 0 {
			count = 1
		}
		ks := []string{}
		for i := 0; i < count; i++ {
			ks = append(ks, p.Keys...)
		}
		if e = sendKeys(ks); e != nil {
			return fail(), nil
		}
		if e = delay(act, 150*time.Millisecond); e != nil {
			return fail(), nil
		}
		v, e := read()
		if e != nil {
			return fail(), nil
		}
		r := result("delivered", "")
		r.Frame = &v.Frame
		return r, nil
	case "raw":
		if e = sendText(pasteText(p.Text, prof)); e != nil {
			return fail(), nil
		}
		if p.Submit && a.Agent == "codex" {
			v, verdict, err := s.submitCodex(act, p, a, "", sendKeys)
			if err != nil {
				return fail(), nil
			}
			if verdict.Outcome != "" {
				return verdict, nil
			}
			r := result("delivered", "")
			r.Frame = &v.Frame
			return r, nil
		}
		if p.Submit {
			now, e := s.Backend.Resolve(act, p.Terminal)
			if e != nil {
				return fail(), nil
			}
			fresh, e := screen.Read(act, s.Backend, now, prof)
			if e != nil {
				return fail(), nil
			}
			latest, e := s.Backend.Resolve(act, p.Terminal)
			if e != nil {
				return fail(), nil
			}
			if latest.Agent != a.Agent || latest.Pane != a.Pane || latest.Status == "blocked" || now.Status == "blocked" || now.Agent != a.Agent || now.Pane != a.Pane || fresh.Analysis.Dialog != nil || fresh.Analysis.Input.Found && !fresh.Analysis.Input.Empty && !echoMatches(p.Text, fresh.Analysis.Input, prof) {
				return result("unconfirmed", "not_submitted"), nil
			}
			if e = sendKeys([]string{"Enter"}); e != nil {
				return fail(), nil
			}
		}
		v, e := read()
		if e != nil {
			return fail(), nil
		}
		r := result("delivered", "")
		r.Frame = &v.Frame
		return r, nil
	case "interrupt":
		if e = sendKeys([]string{p.Key}); e != nil {
			return fail(), nil
		}
		return result("delivered", ""), nil
	}
	return coordapi.SendResult{}, fmt.Errorf("unreachable operation")
}

// Codex can absorb Enter into a paste burst for 120 ms. Confirm the draft
// cleared, or retry only when the same draft and pane survived that window.
func (s Service) submitCodex(ctx context.Context, p coordapi.SendParams, agent herdrsock.AgentInfo, key string, sendKeys func([]string) error) (screen.Snapshot, coordapi.SendResult, error) {
	prof := profile.For(agent.Agent)
	var v screen.Snapshot
	var now herdrsock.AgentInfo
	changed := false
	read := func() error {
		var err error
		now, err = s.Backend.Resolve(ctx, p.Terminal)
		if err != nil {
			return err
		}
		if now.Agent != agent.Agent || now.Pane != agent.Pane {
			changed = true
			return nil
		}
		v, err = screen.Read(ctx, s.Backend, now, prof)
		return err
	}
	draft := func() bool {
		input := v.Analysis.Input
		return !changed && v.Analysis.Dialog == nil && input.Found && !input.Empty && echoMatches(p.Text, input, prof)
	}
	// Just after Codex starts it draws a draft with no footer until its status
	// line is ready, and without the footer there is no input box to check.
	// That was over 1 s on a quiet machine and over 1.5 s on a slowed one.
	if err := poll(ctx, 5*time.Second, 25*time.Millisecond, func() (bool, error) {
		err := read()
		return changed || v.Analysis.Dialog != nil || draft(), err
	}); err != nil {
		return v, coordapi.SendResult{}, err
	}
	unconfirmed := result("unconfirmed", "not_submitted")
	if !draft() {
		return v, unconfirmed, nil
	}
	for attempt := 0; attempt < 2; attempt++ {
		before := now
		if key != "" && s.Resolver.Primary(ctx, conv.Pane{ID: before.Pane, Agent: before.Agent}).Key != key {
			return v, unconfirmed, nil
		}
		if err := read(); err != nil {
			return v, coordapi.SendResult{}, err
		}
		if !draft() || now.StateSeq != before.StateSeq || now.Status != before.Status || now.Status == "blocked" {
			return v, unconfirmed, nil
		}
		latest, err := s.Backend.Resolve(ctx, p.Terminal)
		if err != nil {
			return v, coordapi.SendResult{}, err
		}
		if latest.Agent != now.Agent || latest.Pane != now.Pane || latest.StateSeq != now.StateSeq || latest.Status != now.Status {
			return v, unconfirmed, nil
		}
		if err := sendKeys([]string{"Enter"}); err != nil {
			return v, coordapi.SendResult{}, err
		}
		cleared := false
		if err := poll(ctx, 250*time.Millisecond, 25*time.Millisecond, func() (bool, error) {
			err := read()
			cleared = !changed && v.Analysis.Input.Found && v.Analysis.Input.Empty
			return cleared || changed || v.Analysis.Dialog != nil, err
		}); err != nil {
			return v, coordapi.SendResult{}, err
		}
		if cleared {
			return v, coordapi.SendResult{}, nil
		}
		if !draft() || now.StateSeq != before.StateSeq || now.Status != before.Status || now.Status == "working" {
			return v, unconfirmed, nil
		}
	}
	return v, unconfirmed, nil
}

func beforeError(ctx context.Context) coordapi.SendResult {
	if ctx.Err() != nil {
		return result("failed", "timeout_before_typing")
	}
	return result("failed", "herdr_error")
}
func normalizeSpace(s string) string { return strings.Join(strings.Fields(s), " ") }
func delay(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func poll(ctx context.Context, budget, gap time.Duration, fn func() (bool, error)) error {
	end := time.Now().Add(budget)
	for {
		ok, e := fn()
		if e != nil {
			return e
		}
		if ok || !time.Now().Before(end) {
			return nil
		}
		if e = delay(ctx, min(gap, time.Until(end))); e != nil {
			return e
		}
	}
}
func (s Service) Verify(ctx context.Context, p coordapi.VerifyParams) (coordapi.VerifyResult, error) {
	if p.Terminal == "" || p.Conv.Key == "" || len(p.Sha) != 64 {
		return coordapi.VerifyResult{}, &proto.Error{Code: "bad_request", Message: "invalid input.verify parameters"}
	}
	if _, e := transcript.ParseKey(p.Conv.Key); e != nil {
		return coordapi.VerifyResult{}, &proto.Error{Code: "bad_request", Message: "invalid conversation key"}
	}
	if _, e := hex.DecodeString(p.Sha); e != nil {
		return coordapi.VerifyResult{}, &proto.Error{Code: "bad_request", Message: "invalid sha"}
	}
	if e := ctx.Err(); e != nil {
		return coordapi.VerifyResult{}, e
	}
	unlock, e := lockFor(ctx, s.Socket, p.Terminal, 0)
	if e != nil {
		if errors.Is(e, syscall.EWOULDBLOCK) || errors.Is(e, syscall.EAGAIN) {
			return coordapi.VerifyResult{}, &proto.Error{Code: "in_progress", Message: "terminal input is still in progress"}
		}
		return coordapi.VerifyResult{}, e
	}
	defer unlock()
	loc := s.Resolver.ByKey(p.Conv.Key)
	if loc.Path == "" {
		return coordapi.VerifyResult{}, nil
	}
	ps, e := s.Resolver.Service(loc).PromptShas(ctx, p.Conv.After)
	if e != nil {
		return coordapi.VerifyResult{}, e
	}
	exclude := map[string]bool{}
	for _, id := range p.Exclude {
		exclude[id] = true
	}
	for _, pr := range ps {
		if pr.Sha == p.Sha && !exclude[pr.ID] {
			return coordapi.VerifyResult{Found: true, PromptID: pr.ID}, nil
		}
	}
	return coordapi.VerifyResult{}, nil
}

func movedPrompts(ps []coordapi.PromptSha, conv *coordapi.Conversation) []coordapi.PromptSha {
	if len(ps) > 16 {
		return ps
	}
	known := make(map[coordapi.PromptSha]bool, len(conv.Receipts))
	for _, receipt := range conv.Receipts {
		own, exists := known[receipt.PromptSha]
		known[receipt.PromptSha] = receipt.Own && (!exists || own)
	}
	allow := make(map[string][]transcript.EventID)
	for _, entry := range conv.Allow {
		anchor := transcript.EventID{Off: -1}
		if entry.After != nil {
			var err error
			anchor, err = transcript.ParseID(*entry.After)
			if err != nil {
				continue
			}
		}
		allow[entry.Sha] = append(allow[entry.Sha], anchor)
	}
	var moved []coordapi.PromptSha
	for _, pr := range ps {
		if own, exists := known[pr]; exists {
			if !own {
				moved = append(moved, pr)
			}
			continue
		}
		id, _ := transcript.ParseID(pr.ID)
		anchors := allow[pr.Sha]
		matched := false
		for i, anchor := range anchors {
			if id.Compare(anchor) > 0 {
				allow[pr.Sha] = append(anchors[:i], anchors[i+1:]...)
				matched = true
				break
			}
		}
		if !matched {
			moved = append(moved, pr)
		}
	}
	return moved
}

func pasteText(text string, p screen.Profile) string {
	bracketed, threshold := p.PasteMode()
	if bracketed && (strings.ContainsAny(text, "\n\t") || len(text) > threshold) {
		return bracketPaste(text)
	}
	return text
}
func bracketPaste(text string) string {
	return "\x1b[200~" + text + "\x1b[201~"
}
func echoMatches(text string, box screen.Input, p screen.Profile) bool {
	return normalizeSpace(box.Text) == normalizeSpace(text) || normalizeSpace(strings.ReplaceAll(box.Text, "\n", "")) == normalizeSpace(text) || box.Paste != nil && p.PasteMatches(text, *box.Paste)
}
