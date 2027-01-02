package agy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Link is the reader's input for a prompt, indexed by the user step.
// Only the hub knows who sent Line. A different row loses the link.
type Link struct {
	Idx                         int64
	Trajectory, Turn, Key, Line string
	Words                       [sha256.Size]byte // digest of the user text found by Resolve
}

// Sent is a message that the hub wrote and has no Link for yet: its row is above the step Above and
// has the words with this SHA-256.
type Sent struct {
	Line  string
	Above int64
	Words [sha256.Size]byte
}

// guess takes the first such row for the message's. A terminal may have written the same words, so
// that holds only until the hub has a Link.
func (r *Reader) guess(b batch) {
	for _, m := range r.Sent {
		for _, raw := range slices.Backward(b.Rows) {
			if raw.Kind != 14 || raw.Idx <= m.Above {
				continue
			}
			u := raw.decode(r.source.Running).Events[0].User
			if u == nil || sha256.Sum256([]byte(u.Text)) != m.Words {
				continue
			}
			row := [2]string{b.Trajectory, m.Line}
			if at, ok := r.guessed[row]; !ok || raw.Idx < at {
				r.guessed[row] = raw.Idx
			}
			break
		}
	}
}

// lineOf is the line that wrote a prompt, or "".
func (r *Reader) lineOf(idx int64, s step, trajectory string) string {
	l := r.Links[idx]
	if l.Idx == idx && l.Trajectory == trajectory && s.key != "" && l.Key == s.key && l.Turn == s.turn && s.turn != "" && uuid.MatchString(l.Line) {
		return l.Line
	}
	for i, m := range slices.Backward(r.Sent) {
		if at, ok := r.guessed[[2]string{trajectory, m.Line}]; ok && at == idx {
			// With identical steers at the same position only the ordered
			// group can say which sender owns this row.
			if i > 0 && r.Sent[i-1].Above == m.Above && r.Sent[i-1].Words == m.Words {
				return ""
			}
			return m.Line
		}
	}
	return ""
}

// Evidence is what a process told of its work: the ID of a message or of a call, for Resolve, and
// a question that took its answer.
type Evidence struct{ Message, Call, Answered string }

// Began takes the first of each from a process's frames. A step up to above was in the file before
// the prompt, and of a call only the start counts, as an update can be of an earlier turn's.
func Began(live []adapter.Live, above int64) (e Evidence) {
	for _, l := range live {
		var f struct{ Params SessionUpdate }
		switch l.Type {
		case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update":
			if l.Unrecognized || json.Unmarshal(l.Frame, &f) != nil {
				continue
			}
		}
		u := f.Params.Update
		n, step := stepNumber(u.MessageID)
		none := e.Message == "" && e.Call == ""
		switch {
		case l.Type == "tool_call_update":
			if e.Answered == "" && u.Name == "ask_question" && u.Status == "completed" {
				e.Answered = short(u.ToolCallID)
			}
		case l.Type == "tool_call" && none && len(u.ToolCallID) <= 256:
			e.Call = u.ToolCallID
		case step && n > above && none:
			e.Message = u.MessageID
		}
	}
	return e
}

func stepNumber(message string) (int64, bool) {
	s, ok := strings.CutPrefix(message, "step-")
	n, err := strconv.ParseUint(s, 10, 40)
	return int64(n), ok && err == nil && strconv.FormatUint(n, 10) == s
}

// Resolve takes evidence from the process that received line. Give one
// message ID or tool call ID from its output. A zero Link means no match.
// Resolve on first output and again at the result, outside the paging path.
func (s Source) Resolve(ctx context.Context, line, message, call string) (Link, error) {
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	if !uuid.MatchString(line) || message != "" && call != "" {
		return Link{}, ErrInput
	}
	n, keyed := stepNumber(message)
	hi := int64(endStep)
	if keyed {
		// Include the following steps too: overlapping prompts can
		// share a turn, even with a reply between the two user rows.
		hi = min(n+64, endStep)
	} else if call == "" || len(call) > 256 {
		return Link{}, nil
	}
	var link Link
	later := map[string]bool{}
	// Usually the output and its prompt are in one batch. Bound the
	// walk even when a tool ID never arrives in the file.
	for range 32 {
		b, err := s.copy(ctx, 0, hi)
		if err != nil {
			return Link{}, err
		}
		if link.Trajectory != "" && link.Trajectory != b.Trajectory {
			return Link{}, ErrReplaced
		}
		link.Trajectory = b.Trajectory
		boundary := false
		for _, raw := range b.Rows {
			hi = raw.Idx
			row := raw.decode(s.Running)
			switch {
			case row.matchesOutput(n, keyed, call):
				if link.Turn != "" || row.turn == "" || later[row.turn] {
					return Link{}, nil
				}
				link.Turn = row.turn
			case link.Turn == "":
				if keyed && hi <= n {
					return Link{}, nil
				}
				if raw.Kind == 14 {
					later[row.turn] = true
				}
			// Another turn can write between our prompt and its output.
			// Finish the batch at the first earlier turn after the prompt.
			case row.turn != link.Turn:
				if link.Line != "" && row.turn != "" {
					boundary = true
				}
			case raw.Kind == 14:
				if link.Line != "" || row.key == "" || row.Events[0].User == nil {
					return Link{}, nil
				}
				link.Idx, link.Key, link.Line = raw.Idx, row.key, line
				link.Words = sha256.Sum256([]byte(row.Events[0].User.Text))
			}
		}
		if b.Top || boundary {
			if link.Line != "" {
				return link, nil
			}
			break
		}
	}
	return Link{}, nil
}

// Prompt is a message in the file, which noclip or a terminal wrote. Its Link has no Line.
type Prompt struct {
	Link
	Text string // "" if it can't be read
}

// Prompts are the messages above a step, or none if too much came since.
func (s Source) Prompts(ctx context.Context, above int64) (all []Prompt, err error) {
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	b, err := s.copy(ctx, above+1, endStep)
	if errors.Is(err, ErrNotReady) || err == nil && !b.Top {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	for _, raw := range b.Rows {
		if raw.Kind != 14 {
			continue
		}
		row := raw.decode(s.Running)
		p := Prompt{Link: Link{Idx: raw.Idx, Trajectory: b.Trajectory, Turn: row.turn, Key: row.key}}
		if u := row.Events[0].User; u != nil {
			p.Text = u.Text
		}
		all = append(all, p)
	}
	return all, nil
}

func (s step) matchesOutput(n int64, keyed bool, call string) bool {
	if len(s.Events) == 0 {
		return false
	}
	e := s.Events[0]
	if keyed {
		return s.ID == (n+1)*spacing && (e.Text != nil || e.Thinking != nil)
	}
	return e.Call != nil && e.Call.CallID == call
}

// Refused is what a call asked for and noclip refused.
type Refused struct{ What, Text string }

// ReadRefused reads the call and what it asked for from a saved request. The call is "" for what
// isn't a call of this conversation.
func ReadRefused(payload []byte) (call string, r Refused) {
	var p struct {
		Foreign bool
		Params  struct {
			ToolCall struct{ ToolCallID, Kind, Title string }
		}
	}
	if json.Unmarshal(payload, &p) != nil || p.Foreign {
		return "", r
	}
	c := p.Params.ToolCall
	r = Refused{"access", transcript.Head(c.Title, 1024)}
	switch c.Kind {
	case "execute":
		r.What = "command"
	case "edit", "delete", "move":
		r.What = "files"
	}
	return c.ToolCallID, r
}

// shown gives each reader an independent copy, with the same UID scheme
// as the hub's promptUID. Only a prompt of the hub's has a send ID. A call that noclip refused says so:
// its own words are that the user did.
func (r *Reader) shown(s step, trajectory string) conv.Entry {
	e := s.Entry
	e.Events = transcript.Copy(e.Events)
	name := s.key
	if len(e.Events) == 2 && e.Events[1].Result != nil && e.Events[1].Result.Status == "error" {
		if asked, ok := r.Refused[e.Events[1].Result.CallID]; ok {
			e.Events[1].Result.Clip, e.Events[1].Result.Lines = transcript.Clip{}, 0
			e.Events = append(e.Events, transcript.Event{TS: e.Events[1].TS, Kind: "notice",
				Notice: &transcript.Notice{Code: "refused", Clip: transcript.Clip{Text: asked.Text}, Asked: &transcript.Asked{What: asked.What}}})
		}
	}
	if u := e.Events[0].User; u != nil {
		if line := r.lineOf(e.ID/spacing-1, s, trajectory); line != "" {
			u.From, u.Sends, name = nil, []string{line}, line
		} else {
			u.From = &transcript.From{}
		}
	}
	sum := sha256.Sum256([]byte(name))
	for i := range e.Events {
		e.Events[i].ID = transcript.EventID{Off: e.ID, N: i}
		if name != "" {
			e.Events[i].UID = fmt.Sprintf("%x:%d", sum[:8], i)
		}
	}
	return e
}
