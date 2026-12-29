package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// History names a prefix of the thread's rollout. It keeps no open file,
// text or app-server. A new read of the tail gives a new snapshot.
type History struct {
	home, thread, gen string
	end               int64
	anchor            uint32
}

var ErrReplaced = errors.New("codex: history changed")

// Only one history page or text fetch may build large JSON trees at a
// time. A caller can still cancel while another scans for a visible row.
var parsing = make(chan struct{}, 1)

func (h History) open(ctx context.Context) (*jsonl.Reader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := rows.FindSession(h.home, h.thread)
	if err != nil {
		return nil, err
	}
	r, err := jsonl.Open(path)
	if err != nil {
		return nil, err
	}
	r.Max = adapter.MaxLine
	if h.gen != "" {
		a, err := r.Anchor(h.end)
		if err != nil || r.Gen != h.gen || r.End < h.end || a != h.anchor {
			r.Close()
			return nil, ErrReplaced
		}
		// Appends, even completions of earlier calls, belong to the next snapshot.
		r.End = h.end
	}
	return r, nil
}

// ReadHistory gives conv.Pages.Take the last entries. As for Before and
// Entry, these are whole rows. Pages applies the wire budget after the hub
// has marked messages and attachments. A missing rollout can mean that a
// new thread has not had its first turn yet. The UID of an entry's first event is
// Codex's ID of the message or the call, or for a prompt of noclip's its line's. A last
// prompt is still Writing until the row that names it is filed.
func ReadHistory(ctx context.Context, home, thread string) (History, conv.Update, error) {
	if !directory(home) || !uuid.MatchString(thread) {
		return History{}, conv.Update{}, ErrInput
	}
	h := History{home: home, thread: thread}
	r, err := h.open(ctx)
	if err != nil {
		return History{}, conv.Update{}, err
	}
	defer r.Close()
	if r.End >= 1<<53 {
		return History{}, conv.Update{}, ErrInput
	}
	h.gen, h.end = r.Gen, r.End
	h.anchor, err = r.Anchor(h.end)
	if err != nil {
		return History{}, conv.Update{}, err
	}
	u := conv.Update{Gen: h.gen, Whole: true, Session: thread}
	u.Entries, u.FromStart, err = older(ctx, r, r.End)
	if len(u.Entries) == 0 {
		u.State = conv.Empty
	}
	return h, u, err
}

// Took says whether the turn that this SteerLine was for has its message, by the file of the
// thread, which the process that got the line doesn't write any more. Later turns can be
// another's. A file without that turn proves nothing.
func Took(ctx context.Context, home string, line []byte) (bool, error) {
	var l struct {
		Params struct{ ThreadID, ExpectedTurnID, ClientUserMessageID string }
	}
	if !directory(home) || !Steers(line) || json.Unmarshal(line, &l) != nil || !uuid.MatchString(l.Params.ThreadID) {
		return false, ErrInput
	}
	id, turn := l.Params.ClientUserMessageID, l.Params.ExpectedTurnID
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	r, err := History{home: home, thread: l.Params.ThreadID}.open(ctx)
	if err != nil {
		return false, err
	}
	defer r.Close()
	text, named := PromptText(line), false // whether a later row names the next message of the turn
	for at := r.End; ; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		row, ok, err := r.Prev(at)
		if err != nil {
			return false, err
		} else if !ok {
			return false, errors.New("codex: the file doesn't have the turn")
		}
		at = row.Off
		if !slices.ContainsFunc([]string{`"UserMessage"`, `"user"`, `"task_started"`}, func(s string) bool { return bytes.Contains(row.Data, []byte(s)) }) {
			continue
		}
		var v struct {
			Type    string
			Payload struct {
				Type, Role string
				Turn       string `json:"turn_id"`
				Item       struct {
					Type string
					ID   string `json:"client_id"`
				}
				Content []struct{ Text string }
				In      struct {
					Turn string `json:"turn_id"`
				} `json:"internal_chat_message_metadata_passthrough"`
			}
		}
		if json.Unmarshal(row.Data, &v) != nil {
			continue
		}
		switch p := v.Payload; {
		case v.Type == "event_msg" && p.Type == "item_completed" && p.Item.Type == "UserMessage":
			if p.Item.ID == id {
				return true, nil
			}
			named = named || p.Turn == turn
		case v.Type == "event_msg" && p.Type == "task_started" && p.Turn == turn:
			return false, nil
		// Codex files the message first, and can be killed before it names it.
		case v.Type == "response_item" && p.Type == "message" && p.Role == "user" && p.In.Turn == turn:
			if !named && len(p.Content) == 1 && p.Content[0].Text == text {
				return true, nil
			}
			named = false
		}
	}
}

// Before supplies conv.Pages.Earlier. Entry IDs are byte offsets plus
// one, as zero means the view holds nothing.
func (h History) Before(ctx context.Context, id int64) ([]conv.Entry, bool, error) {
	if id <= 0 || id > h.end {
		return nil, false, ErrReplaced
	}
	r, err := h.open(ctx)
	if err != nil {
		return nil, false, err
	}
	defer r.Close()
	if !r.IsBoundary(id - 1) {
		return nil, false, ErrReplaced
	}
	return older(ctx, r, id-1)
}

// Entry re-reads the original row for conv.Pages.Text.
func (h History) Entry(ctx context.Context, id int64) (conv.Entry, error) {
	if id <= 0 || id > h.end {
		return conv.Entry{}, ErrReplaced
	}
	r, err := h.open(ctx)
	if err != nil {
		return conv.Entry{}, err
	}
	defer r.Close()
	select {
	case parsing <- struct{}{}:
		defer func() { <-parsing }()
	case <-ctx.Done():
		return conv.Entry{}, ctx.Err()
	}
	row, ok, err := r.Next(id - 1)
	if err != nil {
		return conv.Entry{}, err
	}
	if !ok || row.Off != id-1 {
		return conv.Entry{}, ErrReplaced
	}
	e, err := entry(ctx, r, row)
	if err == nil && len(e.Events) == 0 {
		err = ErrReplaced
	}
	return e, err
}

// Stop at a small batch even for many tiny rows. Skip invisible stretches
// until there's something to show or we reach the beginning.
func older(ctx context.Context, r *jsonl.Reader, end int64) ([]conv.Entry, bool, error) {
	select {
	case parsing <- struct{}{}:
		defer func() { <-parsing }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	var out []conv.Entry
	pos := end
	for pos > 0 && len(out) < 64 && (len(out) == 0 || end-pos < 128<<10) {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		row, ok, err := r.Prev(pos)
		if err != nil {
			return nil, false, err
		}
		if !ok || row.Next != pos {
			return nil, false, ErrReplaced
		}
		pos = row.Off
		e, err := entry(ctx, r, row)
		if err != nil {
			return nil, false, err
		}
		if len(e.Events) > 0 {
			out = append(out, e)
		}
	}
	slices.Reverse(out)
	return out, pos == 0, nil
}

func entry(ctx context.Context, r *jsonl.Reader, row jsonl.Row) (conv.Entry, error) {
	e := conv.Entry{ID: row.Off + 1}
	if err := ctx.Err(); err != nil {
		return e, err
	}
	tooLarge := func() (conv.Entry, error) {
		e.Events = []transcript.Event{{ID: transcript.EventID{Off: e.ID}, Kind: "notice", Notice: &transcript.Notice{Code: "row-too-large"}}}
		return e, nil
	}
	if row.TooLarge || dense(row.Data) {
		return tooLarge()
	}
	v, err := transcript.Decode(row.Data)
	if err != nil {
		return e, nil
	}
	p := v.Get("payload")
	turn := p.Get("internal_chat_message_metadata_passthrough", "turn_id").String()
	typ := p.Get("type").String()
	if v.Get("type").String() == "response_item" {
		exec := typ == "function_call" && p.Get("name").String() == "exec_command"
		if turn != "" && (exec || typ == "function_call_output") {
			call := p.Get("call_id").String()
			found, err := completedCommand(ctx, r, row, turn, call, exec)
			// A background command files its interim output before completion.
			if !exec && !found && err == nil {
				found, err = completedCommand(ctx, r, row, turn, call, true)
			}
			if err != nil || found {
				return e, err
			}
		}
		if denseToolJSON(p) {
			return tooLarge()
		}
	}
	e.Events = rows.Parse(v, transcript.Context{Off: e.ID})
	name := cmp.Or(turnRow(v, e.ID), p.Get("item", "id").String(), p.Get("id").String())
	for i := range e.Events {
		ev := &e.Events[i]
		if ev.Text != nil {
			ev.Text.Row = e.ID
		}
		if ev.Call != nil {
			name = cmp.Or(ev.Call.CallID, name)
		}
		if ev.User != nil && turn != "" {
			if e.Writing, err = linkPrompt(r, row.Next, turn, ev.User); err != nil {
				return e, err
			}
			if len(ev.User.Sends) > 0 {
				name = ev.User.Sends[0]
			}
		}
	}
	if len(e.Events) > 0 {
		e.Events[0].UID = name
	}
	return e, nil
}

// In 0.177.3 the prompt and its completion have unrelated item IDs.
// Only take a send ID from the immediately following completion in this
// turn, never by searching the history for the same words. It says whether that
// is still to be filed.
func linkPrompt(r *jsonl.Reader, off int64, turn string, u *transcript.UserMsg) (more bool, err error) {
	row, ok, err := r.Next(off)
	if err != nil || !ok {
		return !ok && err == nil, err
	}
	if len(u.Images) != 0 || row.TooLarge || dense(row.Data) {
		return false, nil
	}
	v, err := transcript.Decode(row.Data)
	if err != nil || v.Get("type").String() != "event_msg" {
		return false, nil
	}
	p := v.Get("payload")
	if p.Get("type").String() != "item_completed" || p.Get("turn_id").String() != turn {
		return false, nil
	}
	item := p.Get("item")
	client := item.Get("client_id").String()
	content := item.Get("content").List()
	if item.Get("type").String() == "UserMessage" && uuid.MatchString(client) &&
		(len(content) == 1 || len(content) == 2 && content[1].Get("type").String() == "skill") && content[0].Get("type").String() == "text" && content[0].Get("text").String() == u.Text {
		u.Sends = []string{client}
	}
	return false, nil
}

// The same exec_command occurs as a function call, a structured pair
// and a function output (even an approval failure looks successful there).
// Keep the pair. Check across page boundaries, in either direction, with
// bounded lookaround. Without evidence, preserve the original parser rows.
func completedCommand(ctx context.Context, r *jsonl.Reader, row jsonl.Row, turn, call string, forward bool) (bool, error) {
	step, at := r.Prev, row.Off
	if forward {
		step, at = r.Next, row.Next
	}
	for left, n := 1<<20, 0; call != "" && left > 0 && n < 32; n++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		other, ok, err := step(at)
		if err != nil || !ok || other.TooLarge || dense(other.Data) {
			return false, err
		}
		var v struct {
			Type    string
			Payload struct {
				Type string
				Turn string `json:"turn_id"`
				Item struct{ Type, ID string }
			}
		}
		if json.Unmarshal(other.Data, &v) == nil && v.Type == "event_msg" {
			p := v.Payload
			switch p.Type {
			case "task_started", "task_complete", "turn_aborted":
				return false, nil
			case "item_completed":
				if p.Turn == turn && p.Item.Type == "CommandExecution" && p.Item.ID == call {
					return true, nil
				}
			}
		}
		left -= len(other.Data)
		at = other.Off
		if forward {
			at = other.Next
		}
	}
	return false, nil
}

const valueLimit = 1 << 17

// Bound the tree built by transcript.Decode even for a short row made
// almost entirely of JSON values.
func dense(b []byte) bool {
	if len(b) <= valueLimit {
		return false
	}
	quoted, n := false, 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			quoted = !quoted
		case '[', '{', ',', ':':
			if !quoted {
				n++
				if n >= valueLimit {
					return true
				}
			}
		}
	}
	return false
}

// Parse decodes these strings as JSON again. Code-mode output may even
// wrap another JSON string, so count separators inside it too, including
// possible Unicode escapes. Plain output needn't pay for punctuation.
func denseToolJSON(p *transcript.Value) bool {
	var raw string
	switch p.Get("type").String() {
	case "function_call":
		raw = p.Get("arguments").String()
	case "custom_tool_call":
		raw = p.Get("input").String()
	case "function_call_output", "custom_tool_call_output":
		raw = p.Get("output").String()
	}
	if len(raw) <= valueLimit {
		return false
	}
	raw = strings.TrimLeft(raw, " \t\r\n")
	if !strings.HasPrefix(raw, "{") && !strings.HasPrefix(raw, "[") {
		return false
	}
	n := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '[', '{', ',', ':', '\\':
			n++
			if n >= valueLimit {
				return true
			}
		}
	}
	return false
}
