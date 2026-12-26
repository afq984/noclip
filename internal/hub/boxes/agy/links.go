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
	var b batch
	var err error
	if n, ok := stepNumber(message); ok {
		b, err = s.copy(ctx, n, n+1)
	} else if call != "" && len(call) <= 256 {
		b, err = s.match(ctx, 132, call)
	} else {
		return Link{}, nil
	}
	if err != nil || len(b.rows) != 1 {
		return Link{}, err
	}
	r := b.rows[0]
	output := r.decode(s.Running)
	if output.turn == "" || len(output.Events) == 0 {
		return Link{}, nil
	}
	ev := output.Events[0]
	if call != "" {
		if !b.top || ev.Call == nil || ev.Call.CallID != call {
			return Link{}, nil
		}
	} else if ev.Text == nil && ev.Thinking == nil {
		return Link{}, nil
	}
	users, err := s.match(ctx, 14, output.turn)
	if err != nil || users.trajectory != b.trajectory || !users.top || len(users.rows) != 1 {
		return Link{}, err
	}
	user := users.rows[0]
	u := user.decode(s.Running)
	if user.idx >= r.idx || u.turn != output.turn || u.key == "" || u.Events[0].User == nil {
		return Link{}, nil
	}
	return Link{user.idx, b.trajectory, u.turn, u.key, line}, nil
}

// The SQL substring test only narrows candidates. Decode and check the
// exact protobuf field after close. Extra candidates leave the row unnamed.
func (s Source) match(ctx context.Context, kind int, key string) (batch, error) {
	var found batch
	for hi := int64(endStep); hi > 0; {
		b, err := s.selectRows(ctx, 0, hi, kind, key)
		if err != nil {
			return batch{}, err
		}
		if found.trajectory != "" && found.trajectory != b.trajectory {
			return batch{}, ErrReplaced
		}
		if !b.top || len(found.rows)+len(b.rows) > 1 {
			return batch{}, nil
		}
		if len(b.rows) > 0 || found.trajectory == "" {
			found = b
		}
		hi = b.before
	}
	return found, nil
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
