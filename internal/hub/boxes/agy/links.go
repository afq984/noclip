package agy

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Link is the reader's input for a prompt, indexed by the user step.
// Only the hub knows who sent Line. A different row loses the link.
type Link struct {
	Idx                         int64
	Trajectory, Turn, Key, Line string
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
		if link.Trajectory != "" && link.Trajectory != b.trajectory {
			return Link{}, ErrReplaced
		}
		link.Trajectory = b.trajectory
		boundary := false
		for _, raw := range b.rows {
			hi = raw.idx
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
				if raw.kind == 14 {
					later[row.turn] = true
				}
			// Another turn can write between our prompt and its output.
			// Finish the batch at the first earlier turn after the prompt.
			case row.turn != link.Turn:
				if link.Line != "" && row.turn != "" {
					boundary = true
				}
			case raw.kind == 14:
				if link.Line != "" || row.key == "" || row.Events[0].User == nil {
					return Link{}, nil
				}
				link.Idx, link.Key, link.Line = raw.idx, row.key, line
			}
		}
		if b.top || boundary {
			if link.Line != "" {
				return link, nil
			}
			break
		}
	}
	return Link{}, nil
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

// shown gives each reader an independent copy, with the same UID scheme
// as the hub's promptUID. Only a linked prompt has a send ID.
func (s step) shown(trajectory string, links map[int64]Link) conv.Entry {
	e := s.Entry
	e.Events = transcript.Copy(e.Events)
	name := s.key
	if u := e.Events[0].User; u != nil {
		idx := e.ID/spacing - 1
		l := links[idx]
		if l.Idx == idx && l.Trajectory == trajectory && s.key != "" && l.Key == s.key && l.Turn == s.turn && s.turn != "" && uuid.MatchString(l.Line) {
			u.From, u.Sends, name = nil, []string{l.Line}, l.Line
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
