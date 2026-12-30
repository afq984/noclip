package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// History names a prefix of the thread's rollout, at the place where that is. It keeps no open
// file, text or app-server. A new read of the tail gives a new snapshot.
type History struct {
	place  ops.Place
	thread string
	mark
}

// mark is a prefix of a rollout. The zero one is of none.
type mark struct {
	Gen    string
	End    int64
	Anchor uint32
}

// line is a row of the rollout that shows something, as the hub gets it from where the file is.
// The hub parses it, so what comes from a box is no more than a file's text.
type line struct {
	Off   int64
	Data  []byte
	Large bool   // too large for Data, or to parse
	Send  string // noclip's ID of the prompt in it, which only the next row has
	Open  bool   // that row is still to come
}

// stretch is some of the lines, in order.
type stretch struct {
	Lines     []line
	FromStart bool // there is nothing to show before them
}

var ErrReplaced = errors.New("codex: history changed")

// Only one history page or text fetch may build large JSON trees at a
// time. A caller can still cancel while another scans for a visible row.
var parsing = make(chan struct{}, 1)

func parse(ctx context.Context) (done func(), err error) {
	select {
	case parsing <- struct{}{}:
		return func() { <-parsing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// open opens the thread's file, up to its mark is if it has one.
func open(ctx context.Context, home, thread string, is mark) (*jsonl.Reader, error) {
	if !directory(home) || !uuid.MatchString(thread) {
		return nil, ErrInput
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := rows.FindSession(home, thread)
	if err != nil {
		return nil, err
	}
	r, err := jsonl.Open(path)
	if err != nil {
		return nil, err
	}
	r.Max = adapter.MaxLine
	if is.Gen != "" {
		if !is.of(r) {
			r.Close()
			return nil, ErrReplaced
		}
		// Appends, even completions of earlier calls, belong to the next snapshot.
		r.End = is.End
	}
	return r, nil
}

// of says that r's file still begins with it.
func (m mark) of(r *jsonl.Reader) bool {
	a, err := r.Anchor(m.End)
	return err == nil && r.Gen == m.Gen && r.End >= m.End && a == m.Anchor
}

type sinceOf struct {
	Thread string
	Was    mark
}

type sinceIs struct {
	stretch
	Now  mark
	Same bool // the file still begins with Was
}

// since reads the end of a thread's file, and further back to where Was ended if it isn't too far.
var since = ops.Func[sinceOf, sinceIs]{Name: "codex.since", Errors: fileErrors, Most: pageAnswer,
	Do: func(ctx context.Context, home string, q sinceOf) (is sinceIs, err error) {
		r, err := open(ctx, home, q.Thread, mark{})
		if err != nil {
			return is, err
		}
		defer r.Close()
		if r.End >= maxEnd {
			return is, ErrInput
		}
		is.Same = q.Was.Gen != "" && q.Was.of(r)
		is.Now = mark{Gen: r.Gen, End: r.End}
		if is.Now.Anchor, err = r.Anchor(r.End); err != nil {
			return is, err
		}
		is.stretch, err = older(ctx, r, r.End)
		for n := 0; err == nil && n < joinPages && is.Same && !is.FromStart && len(is.Lines) > 0 && is.Lines[0].Off >= q.Was.End && is.bytes() < joinBytes; n++ {
			var more stretch
			more, err = older(ctx, r, is.Lines[0].Off)
			is.stretch = stretch{append(more.Lines, is.Lines...), more.FromStart}
		}
		return is, err
	}}

type rowsOf struct {
	Thread string
	Of     mark
	ID     int64
	One    bool // the row ID, else what's before it
}

// earlier reads rows of a prefix that was read before.
var earlier = ops.Func[rowsOf, stretch]{Name: "codex.earlier", Errors: fileErrors, Most: pageAnswer,
	Do: func(ctx context.Context, home string, q rowsOf) (stretch, error) {
		if q.Of.Gen == "" || q.ID <= 0 || q.ID > q.Of.End {
			return stretch{}, ErrReplaced
		}
		r, err := open(ctx, home, q.Thread, q.Of)
		if err != nil {
			return stretch{}, err
		}
		defer r.Close()
		if !r.IsBoundary(q.ID - 1) {
			return stretch{}, ErrReplaced
		}
		if !q.One {
			return older(ctx, r, q.ID-1)
		}
		done, err := parse(ctx)
		if err != nil {
			return stretch{}, err
		}
		defer done()
		row, ok, err := r.Next(q.ID - 1)
		if err != nil {
			return stretch{}, err
		}
		l, shows, err := lineOf(ctx, r, row)
		if err == nil && !(ok && shows) {
			err = ErrReplaced
		}
		return stretch{Lines: []line{l}}, err
	}}

var fileErrors = []error{ErrInput, ErrReplaced, os.ErrNotExist}

const (
	maxEnd  = 1 << 53
	maxPage = 64 // lines
	// joinBytes is how much text a read has when it goes no further back.
	joinBytes = 8 << 20
	// pageAnswer has room for joinBytes and a line of the longest, in base64.
	pageAnswer = 64 << 20
)

func (p stretch) bytes() (n int) {
	for _, l := range p.Lines {
		n += len(l.Data)
	}
	return n
}

// entries parses the lines, which end by end. They can be a box's word, so nothing is taken for
// granted about them.
func (p stretch) entries(ctx context.Context, end int64) ([]conv.Entry, error) {
	done, err := parse(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if len(p.Lines) > maxPage*(1+joinPages) || end >= maxEnd {
		return nil, ops.ErrAnswer
	}
	var out []conv.Entry
	from := int64(0)
	for _, l := range p.Lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next := l.Off + max(1, int64(len(l.Data)))
		if l.Off < from || l.Off >= end || next > end || l.Send != "" && !uuid.MatchString(l.Send) {
			return nil, ops.ErrAnswer
		}
		e, _ := l.entry()
		if len(e.Events) == 0 {
			return nil, ops.ErrAnswer
		}
		out, from = append(out, e), next
	}
	return out, nil
}

// Since reads the end of the file again. Same says that it still begins with h, and otherwise
// it's another. A missing rollout can mean that a new thread has not had its first turn yet. Entry
// IDs are byte offsets plus one, as zero means the view holds nothing. The entries are whole rows:
// the wire budget applies after the hub has marked messages and attachments. The UID of an entry's
// first event is Codex's ID of the message or the call, or for a prompt of noclip's its line's. A
// last prompt is still Writing until the row that names it is filed.
func (h History) Since(ctx context.Context) (now History, same bool, entries []conv.Entry, fromStart bool, err error) {
	is, err := since.At(ctx, h.place, sinceOf{h.thread, h.mark})
	if err != nil {
		return h, false, nil, false, err
	}
	if is.Now.End < 0 || len(is.Now.Gen) > 64 || is.Same && (is.Now.Gen != h.Gen || is.Now.End < h.End) {
		return h, false, nil, false, ops.ErrAnswer
	}
	now = History{h.place, h.thread, is.Now}
	entries, err = is.entries(ctx, now.End)
	return now, is.Same, entries, is.FromStart, err
}

// Before supplies conv.Pages.Earlier.
func (h History) Before(ctx context.Context, id int64) ([]conv.Entry, bool, error) {
	p, err := earlier.At(ctx, h.place, rowsOf{Thread: h.thread, Of: h.mark, ID: id})
	if err != nil {
		return nil, false, err
	}
	out, err := p.entries(ctx, id-1)
	return out, p.FromStart, err
}

// Entry re-reads the original row for conv.Pages.Text.
func (h History) Entry(ctx context.Context, id int64) (conv.Entry, error) {
	p, err := earlier.At(ctx, h.place, rowsOf{Thread: h.thread, Of: h.mark, ID: id, One: true})
	if err != nil {
		return conv.Entry{}, err
	}
	out, err := p.entries(ctx, h.End)
	if err == nil && (len(out) != 1 || out[0].ID != id) {
		err = ops.ErrAnswer
	}
	if err != nil {
		return conv.Entry{}, err
	}
	return out[0], nil
}

// Took says whether the turn that this SteerLine was for has its message, by the file of the
// thread, which the process that got the line doesn't write any more. Later turns can be
// another's. A file without that turn proves nothing.
var Took = ops.Func[[]byte, bool]{Name: "codex.took", Errors: fileErrors, Do: took}

func took(ctx context.Context, home string, line []byte) (bool, error) {
	var l struct {
		Params struct{ ThreadID, ExpectedTurnID, ClientUserMessageID string }
	}
	if !Steers(line) || json.Unmarshal(line, &l) != nil || !uuid.MatchString(l.Params.ThreadID) {
		return false, ErrInput
	}
	id, turn := l.Params.ClientUserMessageID, l.Params.ExpectedTurnID
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	r, err := open(ctx, home, l.Params.ThreadID, mark{})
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

// Stop at a small batch even for many tiny rows. Skip invisible stretches
// until there's something to show or we reach the beginning.
func older(ctx context.Context, r *jsonl.Reader, end int64) (stretch, error) {
	done, err := parse(ctx)
	if err != nil {
		return stretch{}, err
	}
	defer done()
	var out []line
	pos := end
	for pos > 0 && len(out) < maxPage && (len(out) == 0 || end-pos < 128<<10) {
		if err := ctx.Err(); err != nil {
			return stretch{}, err
		}
		row, ok, err := r.Prev(pos)
		if err != nil {
			return stretch{}, err
		}
		if !ok || row.Next != pos {
			return stretch{}, ErrReplaced
		}
		pos = row.Off
		l, shows, err := lineOf(ctx, r, row)
		if err != nil {
			return stretch{}, err
		}
		if shows {
			out = append(out, l)
		}
	}
	slices.Reverse(out)
	return stretch{out, pos == 0}, nil
}

// lineOf is row as a line, if it shows something. The caller has the turn to parse.
func lineOf(ctx context.Context, r *jsonl.Reader, row jsonl.Row) (line, bool, error) {
	l := line{Off: row.Off, Large: row.TooLarge || jsonl.Dense(row.Data, valueLimit)}
	if err := ctx.Err(); err != nil {
		return l, false, err
	}
	if !l.Large {
		if again, err := rows.Repeated(ctx, r, row); err != nil || again {
			return l, false, err
		}
		l.Data = row.Data
	}
	e, turn := l.entry()
	for _, ev := range e.Events {
		if ev.User != nil && turn != "" {
			var err error
			if l.Send, l.Open, err = linkPrompt(r, row.Next, turn, ev.User); err != nil {
				return l, false, err
			}
		}
	}
	return l, len(e.Events) > 0, nil
}

// entry is what the line shows, and the turn that it names.
func (l line) entry() (e conv.Entry, turn string) {
	e.ID = l.Off + 1
	tooLarge := func() (conv.Entry, string) {
		e.Events = []transcript.Event{{ID: transcript.EventID{Off: e.ID}, Kind: "notice", Notice: &transcript.Notice{Code: "row-too-large"}}}
		return e, ""
	}
	if l.Large || jsonl.Dense(l.Data, valueLimit) {
		return tooLarge()
	}
	v, err := transcript.Decode(l.Data)
	if err != nil {
		return e, ""
	}
	p := v.Get("payload")
	turn = p.Get("internal_chat_message_metadata_passthrough", "turn_id").String()
	if v.Get("type").String() == "response_item" && denseToolJSON(p) {
		return tooLarge()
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
			e.Writing = l.Open
			if l.Send != "" {
				ev.User.Sends, name = []string{l.Send}, l.Send
			}
		}
	}
	if len(e.Events) > 0 {
		e.Events[0].UID = name
	}
	return e, turn
}

// In 0.177.3 the prompt and its completion have unrelated item IDs.
// Only take a send ID from the immediately following completion in this
// turn, never by searching the history for the same words. It says whether that
// is still to be filed.
func linkPrompt(r *jsonl.Reader, off int64, turn string, u *transcript.UserMsg) (send string, more bool, err error) {
	row, ok, err := r.Next(off)
	if err != nil || !ok {
		return "", !ok && err == nil, err
	}
	if len(u.Images) != 0 || row.TooLarge || jsonl.Dense(row.Data, valueLimit) {
		return "", false, nil
	}
	v, err := transcript.Decode(row.Data)
	if err != nil || v.Get("type").String() != "event_msg" {
		return "", false, nil
	}
	p := v.Get("payload")
	if p.Get("type").String() != "item_completed" || p.Get("turn_id").String() != turn {
		return "", false, nil
	}
	item := p.Get("item")
	client := item.Get("client_id").String()
	content := item.Get("content").List()
	if item.Get("type").String() == "UserMessage" && uuid.MatchString(client) &&
		(len(content) == 1 || len(content) == 2 && content[1].Get("type").String() == "skill") && content[0].Get("type").String() == "text" && content[0].Get("text").String() == u.Text {
		return client, false, nil
	}
	return "", false, nil
}

const valueLimit = 1 << 17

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
