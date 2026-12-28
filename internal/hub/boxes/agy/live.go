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

type stream struct {
	checked, removed bool
	samples          map[int64]*sample
	extras           map[int64]step
	choices          bool
	unknown          map[string]bool
	waiting          []t.Event
	held             int
}

func newStream() stream {
	return stream{samples: map[int64]*sample{}, extras: map[int64]step{}, unknown: map[string]bool{}}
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
	choices := r.choices
	r.choices = false
	switch {
	case l.Unrecognized:
		if r.unknown[l.Type] {
			return
		}
		r.unknown[l.Type] = true
		r.extra(notice("unknown-event", t.OneLine(t.Head(l.Type, 256))))
	case l.Type == "tool_call" || l.Type == "tool_call_update":
		// The tool's ID is in metadata, not the message ID space.
		r.choices = p.Update.Name == "ask_question" && p.Update.Status != "completed" && p.Update.Status != "failed"
		r.recheckCalls(p.Update.ToolCallID)
	case l.Type == "agent_message_chunk" || l.Type == "agent_thought_chunk":
		n, keyed := stepNumber(p.Update.MessageID)
		id := (n + 1) * spacing
		if choices && p.Update.MessageID == "" && l.Type == "agent_message_chunk" {
			return // the question itself already shows the options
		}
		if keyed {
			r.watch[id] = watch{until: r.now().Add(lookFor)}
			if r.checked && len(r.samples) == 0 && r.retryUntil.IsZero() {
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
	r.waiting = append(r.waiting, ev)
}

func (r *Reader) place(after int64, ev t.Event) {
	id := after + 2 // reserve the first slot for differing live text
	for r.extras[id].ID != 0 {
		if (id+1)%spacing == 0 {
			s := r.extras[id]
			s.Events = append(s.Events, ev)
			r.extras[id] = s
			return
		}
		id++
	}
	r.extras[id] = r.frame(id, ev)
}

func (r *Reader) frame(id int64, events ...t.Event) step {
	return step{Entry: conv.Entry{ID: id, Events: events}, key: fmt.Sprintf("frame-%s-%d", r.source.Session, id)}
}

func (m *sample) matches(s step) bool {
	var thought, answer string
	for _, ev := range s.Events {
		switch {
		case ev.Thinking != nil:
			thought = ev.Thinking.Text
		case ev.Text != nil:
			answer = ev.Text.Text
		case answer == "" && ev.Notice != nil && (ev.Notice.Code == "error" || ev.Notice.Code == "failed"):
			answer = "\n⚠ " + ev.Notice.Text + "\n"
		}
	}
	text := m.answer.String()
	return strings.Contains(thought, m.thought.String()) && (strings.Contains(answer, text) ||
		strings.HasPrefix(text, "\n\n") && strings.HasPrefix(answer, text[2:]))
}

// Only defer comparison while the step is being written. An unreadable
// row or a killed writer can leave live text missing from the file.
func (r *Reader) compare(s step) {
	m := r.samples[s.ID]
	if m == nil || s.active {
		return
	}
	if !m.matches(s) {
		r.showLive(s.ID, m)
		return
	}
	r.checked = true
	r.held -= m.answer.Len() + m.thought.Len()
	delete(r.samples, s.ID)
	if _, ok := r.extras[s.ID+1]; ok {
		delete(r.extras, s.ID+1)
		r.removed = true // conv.Update needs a whole page to remove an entry
	}
}

func (r *Reader) showLive(id int64, m *sample) {
	var events []t.Event
	if m.thought.Len() > 0 {
		events = append(events, words(true, m.thought.String()))
	}
	if m.answer.Len() > 0 {
		events = append(events, words(false, m.answer.String()))
	}
	events = append(events, notice("live-text", "The conversation file could not be verified. Showing live text."))
	r.extras[id+1] = r.frame(id+1, events...)
}
