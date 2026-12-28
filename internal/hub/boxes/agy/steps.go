package agy

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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
	s := step{Entry: conv.Entry{ID: (r.idx + 1) * spacing}}
	bad := func(code string) step {
		s.Events = []t.Event{notice(code, fmt.Sprintf("Step %d (type %d) could not be read.", r.idx, r.kind))}
		return s
	}
	if r.large {
		return bad("row-too-large")
	}
	if r.format != 0 {
		return bad("unknown-format")
	}
	m, p := unpack(r.metadata), unpack(r.body)
	s.turn, s.key = m.text(12), m.text(35)
	if m == nil || s.turn != "" && !uuid.MatchString(s.turn) ||
		p[1].number != uint64(r.kind) || p[4].number != uint64(r.status) {
		return bad("damaged-row")
	}
	switch r.status {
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
	if len(r.detail) > 0 {
		if failure = unpack(r.detail).text(2); failure == "" {
			return bad("damaged-row")
		}
	}
	switch r.kind {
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
		if failure != interrupted && (r.status == 6 || r.status == 7 || r.status == 8 && !running) {
			add(notice("cut-off", "Reply cut short."))
		}
		if len(s.Events) == 0 && reply.at(7) == nil && !s.active {
			return bad("damaged-row")
		}
		s.Writing = s.active
	case 17:
		text := p.text(24, 3, 2)
		if text == "" {
			return bad("damaged-row")
		}
		code := "failed"
		if strings.HasPrefix(text, "API error (attempt ") {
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
		call := tool(unpack(m.at(4)))
		output := unpack(p.at(140))
		if call == nil || output == nil || p.at(140) == nil {
			return bad("damaged-row")
		}
		add(t.Event{Kind: "call", Call: call})
		if !s.active {
			text := output.text(2, 1)
			status := "ok"
			if r.status != 3 {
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

func tool(f fields) *t.ToolCall {
	id, name, args := f.text(1), f.text(2), f.at(3)
	if id == "" || len(id) > 256 || name == "" || len(name) > 256 || !utf8.Valid(args) || !json.Valid(args) {
		return nil
	}
	c := &t.ToolCall{CallID: id, Name: name, Tool: "other", Title: t.OneLine(t.Head(string(args), 1024))}
	switch name {
	case "ask_question":
		if len(args) <= 64<<10 {
			if v, err := t.Decode(args); err == nil {
				return t.Tool(id, name, v)
			}
		}
	case "run_command":
		var a struct{ CommandLine string }
		if json.Unmarshal(args, &a) == nil && a.CommandLine != "" {
			c.Tool, c.Title, c.Command = "exec", "", &t.Clip{Text: a.CommandLine}
		}
	}
	return c
}
