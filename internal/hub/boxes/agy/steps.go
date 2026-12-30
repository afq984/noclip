package agy

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Only the observed paths in 1.6.4 are messages. Never recurse into
// arbitrary strings, follow a path or expose the model's hidden context.
type field struct {
	number uint64
	data   []byte
}

type fields map[uint64]field

func unpack(b []byte) fields {
	out := fields{}
	for n := 0; len(b) > 0; n++ {
		tag, k := binary.Uvarint(b)
		if k <= 0 || tag < 8 || tag >= 1<<32 || n >= 1024 {
			return nil
		}
		b = b[k:]
		var f field
		var size uint64
		switch tag & 7 {
		case 0, 2:
			v, k := binary.Uvarint(b)
			if k <= 0 {
				return nil
			}
			b = b[k:]
			if tag&7 == 0 {
				f.number = v
			} else {
				size = v
			}
		case 1:
			size = 8
		case 5:
			size = 4
		default:
			return nil
		}
		if size > uint64(len(b)) {
			return nil
		}
		if tag&7 == 2 {
			f.data = b[:size]
		}
		b = b[size:]
		out[tag>>3] = f
	}
	return out
}

func (f fields) at(path ...uint64) []byte {
	for _, n := range path[:len(path)-1] {
		f = unpack(f[n].data)
	}
	return f[path[len(path)-1]].data
}

func (f fields) text(path ...uint64) string {
	if b := f.at(path...); utf8.Valid(b) {
		return string(b)
	}
	return ""
}

const spacing = 4096 // standalone frames go between steps

type step struct {
	conv.Entry
	turn, key string
	active    bool
}

func notice(code, text string) t.Event {
	return t.Event{Kind: "notice", Notice: &t.Notice{Code: code, Clip: t.Clip{Text: text}}}
}

// interrupted is Antigravity's word for what an Interrupt ended.
const interrupted = "context canceled by user"

// answer is what was answered to a call's only question. After a longer wait its output begins with
// how long that was.
func answer(text string) string {
	if first, rest, ok := strings.Cut(text, "\n"); ok && strings.HasPrefix(first, "Duration: ") {
		text = rest
	}
	return strings.TrimPrefix(text, "A1: ")
}

func (r record) decode(running bool) step {
	s := step{Entry: conv.Entry{ID: (r.Idx + 1) * spacing}}
	bad := func(code string) step {
		s.Events = []t.Event{notice(code, fmt.Sprintf("Step %d (type %d) could not be read.", r.Idx, r.Kind))}
		return s
	}
	if r.Large {
		return bad("row-too-large")
	}
	if r.Format != 0 {
		return bad("unknown-format")
	}
	m, p := unpack(r.Metadata), unpack(r.Body)
	s.turn, s.key = m.text(12), m.text(35)
	if m == nil || s.turn != "" && !uuid.MatchString(s.turn) ||
		p[1].number != uint64(r.Kind) || p[4].number != uint64(r.Status) {
		return bad("damaged-row")
	}
	switch r.Status {
	case 1, 2, 8, 9:
		s.active = running
	case 3, 6, 7: // no longer being written
	default:
		return bad("unknown-status")
	}
	// metadata.1 is a protobuf Timestamp. Keep the year within JSON bounds.
	var ts time.Time
	stamp := unpack(m.at(1))
	if sec, ns := stamp[1].number, stamp[2].number; sec > 0 && sec <= 253402300799 && ns < 1e9 {
		ts = time.Unix(int64(sec), int64(ns)).UTC()
	}
	add := func(e t.Event) {
		e.TS = ts
		s.Events = append(s.Events, e)
	}
	var failure string
	if len(r.Detail) > 0 {
		if failure = unpack(r.Detail).text(2); failure == "" {
			return bad("damaged-row")
		}
	}
	switch r.Kind {
	case 14:
		text := p.text(19, 2)
		if text == "" {
			return bad("damaged-row")
		}
		add(t.Event{Kind: "user", User: &t.UserMsg{Clip: t.Clip{Text: text}, Source: "prompt", From: &t.From{}}})
	case 15:
		reply := unpack(p.at(20))
		if reply == nil || !utf8.Valid(reply.at(1)) || !utf8.Valid(reply.at(3)) {
			return bad("damaged-row")
		}
		if thought := reply.text(3); thought != "" {
			add(words(true, thought))
		}
		if text := reply.text(1); text != "" {
			add(words(false, text))
		}
		// Field 8 repeats the answer. Field 7 plans the call shown at its own step.
		if failure != interrupted && (r.Status == 6 || r.Status == 7 || r.Status == 8 && !running) {
			add(notice("cut-off", "Reply cut short."))
		}
		if len(s.Events) == 0 && reply.at(7) == nil && !s.active {
			return bad("damaged-row")
		}
		s.Writing = s.active
	case 17:
		// The first is for people, where Antigravity has words for the error. It says the same live.
		text := p.text(24, 3, 1)
		if text == "" || text == "Agent execution terminated due to error." {
			text = p.text(24, 3, 2)
		}
		if text == "" {
			return bad("damaged-row")
		}
		code := "failed"
		if strings.HasPrefix(text, retry) {
			code = "error" // It tries again.
		}
		add(notice(code, text))
	case 23:
		if p.at(30) == nil {
			return bad("damaged-row")
		}
		add(t.Event{Kind: "boundary", Boundary: &t.Boundary{Type: "compaction"}})
	case 101:
		text := p.text(114, 4, 4)
		if text == "" {
			return bad("damaged-row")
		}
		add(notice("system", t.OneLine(t.Head(text, 1024))))
	case 132:
		asked := unpack(m.at(4))
		call := call(asked.text(1), asked.text(2), asked.at(3))
		output := unpack(p.at(140))
		if call == nil || output == nil || p.at(140) == nil {
			return bad("damaged-row")
		}
		add(t.Event{Kind: "call", Call: call})
		if !s.active {
			text := output.text(2, 1)
			status := "ok"
			if r.Status != 3 {
				status = "error"
			}
			if text == "" && failure != interrupted {
				text, failure = failure, ""
			}
			result := &t.ToolResult{CallID: call.CallID, Status: status, Clip: t.Clip{Text: text}, Lines: t.Lines(text)}
			if len(call.Questions) == 1 && status == "ok" {
				result.Answers = []t.QA{{Question: call.Questions[0].Question, Answer: answer(text)}}
			}
			add(t.Event{Kind: "result", Result: result})
		}
	default:
		return bad("unknown-step")
	}
	if failure == interrupted {
		add(notice("interrupted", "Interrupted"))
	} else if failure != "" {
		add(notice("error", failure))
	}
	return s
}

// ActivityOf is the tool that l says the agent has begun to use. folder is as for Activity.Take.
// What the agent wrote comes in pieces, and with the turn's end whole (Output.Said).
func ActivityOf(l adapter.Live, folder string) (a adapter.Activity) {
	if l.Type != "tool_call" || l.Unrecognized {
		return a
	}
	var f struct {
		Params struct {
			Update struct {
				ToolCallID, Name string
				RawInput         json.RawMessage
			}
		}
	}
	if json.Unmarshal(l.Frame, &f) != nil {
		return a
	}
	u := f.Params.Update
	if c := call(u.ToolCallID, u.Name, u.RawInput); c != nil {
		a.Take(t.Event{Call: c}, folder)
	}
	return a
}

// Recent is the end of a session's file.
var Recent = ops.Func[string, []conv.Entry]{Name: "agy.recent",
	Do: func(ctx context.Context, home, session string) ([]conv.Entry, error) {
		r := NewReader(Stored{Home: home, Session: session}.Source())
		u, err := r.Refresh(ctx)
		return u.Entries, cmp.Or(err, r.Failed())
	}}

// call is one of a tool, or nil for what isn't. The app's symbol for it goes by Tool.
func call(id, name string, args []byte) *t.ToolCall {
	if id == "" || len(id) > 256 || name == "" || len(name) > 256 || !utf8.Valid(args) || !json.Valid(args) {
		return nil
	}
	c := &t.ToolCall{CallID: id, Name: name, Label: t.Word(name), Tool: "other", Title: t.OneLine(t.Head(string(args), 1024))}
	if name == "ask_question" {
		if len(args) <= 64<<10 {
			if v, err := t.Decode(args); err == nil {
				return t.Tool(id, name, v)
			}
		}
		return c
	}
	// What a row says of it. The rest stays in Title, for who opens the row.
	var a struct{ CommandLine, Path, Query, Domain, Prompt, Role, TypeName, Message, Action, TaskID string }
	json.Unmarshal(args, &a) // It's JSON. An argument of another type is as if it weren't there.
	switch name {
	case "run_command":
		if a.CommandLine != "" {
			c.Tool, c.Title, c.Command = "exec", "", &t.Clip{Text: a.CommandLine}
		}
	case "read_file", "write_file", "edit_file":
		c.Path = a.Path
	case "send_message":
		c.Title = cmp.Or(t.OneLine(a.Message), c.Title)
	case "manage_task":
		c.Title = cmp.Or(t.OneLine(a.Action+" "+a.TaskID), c.Title)
	case "search_web":
		if a.Query != "" {
			c.Title, c.Query, c.Where = t.OneLine(a.Query), a.Query, a.Domain
		}
	case "invoke_subagent":
		if a.Prompt != "" {
			c.Title, c.Agent = t.OneLine(cmp.Or(a.Role, a.Prompt)), &t.AgentRef{Type: a.TypeName, Desc: a.Role, Prompt: &t.Clip{Text: a.Prompt}}
		}
	}
	return c
}
