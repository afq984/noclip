package agy

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Buffer only until the first comparison, or when the file is unreadable.
// Never concatenate a delta with a row's text. A reconnect can see the
// middle of a message, and the row can already include later deltas.
type sample struct{ thought, answer strings.Builder }

type standalone struct {
	call  string
	event t.Event
}

type stream struct {
	checked, fallback bool
	samples           map[int64]*sample
	extras            map[int64]step
	anchor            int64
	call              string
	waiting           []standalone
	held              int
}

// Held counts live data for the hub's view limit.
func (r *Reader) Held() int { return r.held }

// Live consumes committed frames in stdout order. Result and Ended are
// separate inputs, since ACP has no live frame for a prompt result.
func (r *Reader) Live(l adapter.Live) {
	var f struct{ Params SessionUpdate }
	if json.Unmarshal(l.Frame, &f) != nil && !l.Unrecognized {
		return
	}
	p := f.Params
	if p.SessionID != "" && p.SessionID != r.source.Session {
		return
	}
	switch {
	case l.Unrecognized:
		r.extra(notice("unknown-event", t.OneLine(t.Head(l.Type, 256))))
	case l.Type == "tool_call" || l.Type == "tool_call_update":
		// The tool's ID is in metadata, not the message ID space.
		r.anchor, r.call = 0, p.Update.ToolCallID
		for id, w := range r.watch {
			if w.call != "" && w.call == p.Update.ToolCallID {
				w.until = r.now().Add(lookFor)
				r.watch[id] = w
			}
		}
	case l.Type == "agent_message_chunk" || l.Type == "agent_thought_chunk":
		n, keyed := stepNumber(p.Update.MessageID)
		id := (n + 1) * spacing
		if keyed {
			r.anchor, r.call = id, ""
			r.watch[id] = watch{until: r.now().Add(lookFor)}
			if r.checked && !r.fallback {
				break
			}
		}
		var c struct{ Text string }
		if json.Unmarshal(p.Update.Content, &c) != nil || c.Text == "" {
			return
		}
		thought := l.Type == "agent_thought_chunk"
		if !keyed {
			r.extra(words(thought, c.Text))
			break
		}
		if r.samples == nil {
			r.samples = map[int64]*sample{}
		}
		if r.samples[id] == nil {
			r.samples[id] = &sample{}
		}
		s := r.samples[id]
		if thought {
			s.thought.WriteString(c.Text)
		} else {
			s.answer.WriteString(c.Text)
		}
		r.held += len(c.Text)
	default:
		return
	}
	r.wake(r.now())
}

func words(thought bool, text string) t.Event {
	if thought {
		return t.Event{Kind: "thinking", Thinking: &t.Thinking{Clip: t.Clip{Text: text}}}
	}
	return t.Event{Kind: "text", Text: &t.Text{Clip: t.Clip{Text: text}}}
}

func (r *Reader) extra(ev t.Event) {
	r.held += 256
	if ev.Thinking != nil {
		r.held += len(ev.Thinking.Text)
	}
	if ev.Text != nil {
		r.held += len(ev.Text.Text)
	}
	if r.anchor == 0 {
		r.waiting = append(r.waiting, standalone{r.call, ev})
		return
	}
	r.place(r.anchor, ev)
}

func (r *Reader) place(after int64, ev t.Event) {
	if r.extras == nil {
		r.extras = map[int64]step{}
	}
	id := after + 1
	for r.extras[id].ID != 0 {
		if (id+1)%spacing == 0 {
			s := r.extras[id]
			s.Events = append(s.Events, ev)
			r.extras[id] = s
			return
		}
		id++
	}
	r.extras[id] = step{Entry: conv.Entry{ID: id, Events: []t.Event{ev}}, key: fmt.Sprintf("frame-%s-%d", r.source.Session, id)}
}

func (m *sample) matches(s step) bool {
	var thought, answer string
	for _, ev := range s.Events {
		switch {
		case ev.Thinking != nil:
			thought = ev.Thinking.Text
		case ev.Text != nil:
			answer = ev.Text.Text
		case answer == "" && ev.Notice != nil && ev.Notice.Code == "error":
			answer = "\n⚠ " + ev.Notice.Text + "\n"
		}
	}
	text := m.answer.String()
	return strings.Contains(thought, m.thought.String()) && (strings.Contains(answer, text) ||
		strings.HasPrefix(text, "\n\n") && strings.HasPrefix(answer, text[2:]))
}

func (r *Reader) compare(rows map[int64]step, last int64) {
	for _, pending := range r.waiting {
		after := last
		for id, row := range rows {
			if len(row.Events) != 0 && row.Events[0].Call != nil && row.Events[0].Call.CallID == pending.call {
				after = id
			}
		}
		r.place(after, pending.event)
	}
	r.waiting = nil
	if r.checked || r.fallback {
		return
	}
	for id, m := range r.samples {
		s, ok := rows[id]
		if !ok {
			continue
		}
		if !m.matches(s) {
			r.fallback = true
			return
		}
		r.checked = true
	}
	if r.checked {
		for _, m := range r.samples {
			r.held -= m.answer.Len() + m.thought.Len()
		}
		r.samples = nil
	}
}

// supplement also serves earlier pages and individual text fetches.
func (r *Reader) supplement(s step) step {
	if m := r.samples[s.ID]; r.fallback && m != nil {
		old := s.Events
		s.Events = nil
		for _, e := range old {
			if e.Thinking != nil && m.thought.Len() == 0 || e.User != nil || e.Call != nil || e.Result != nil {
				s.Events = append(s.Events, e)
			}
		}
		if m.thought.Len() > 0 {
			s.Events = append(s.Events, words(true, m.thought.String()))
		}
		if m.answer.Len() > 0 {
			s.Events = append(s.Events, words(false, m.answer.String()))
		}
		for _, e := range old {
			if e.Text != nil && m.answer.Len() == 0 || e.Notice != nil && e.Notice.Code == "cut" {
				s.Events = append(s.Events, e)
			}
		}
		s.Events = append(s.Events, notice("live-text", "The conversation file could not be verified. Showing live text."))
	}
	return s
}
