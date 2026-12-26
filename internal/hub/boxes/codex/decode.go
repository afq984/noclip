package codex

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

const (
	StateVersion   = 1
	PayloadVersion = 1
	tail           = 4096
)

type state struct {
	Thread string
	Tail   []byte
}

func Stderr(saved []byte) []byte {
	var s state
	json.Unmarshal(saved, &s)
	return s.Tail
}

func Suspends(o adapter.Observation) (string, bool) {
	var p struct{ Code string }
	if o.Kind != "fault" {
		return "", false
	}
	json.Unmarshal(o.Payload, &p)
	return p.Code, true
}

// DecodeRead consumes only whole frames unless EOF cuts off the last one.
// A damaged line with a known boundary doesn't hide the next reply.
func DecodeRead(in adapter.Input) (adapter.Output, error) {
	c := in.Checkpoint
	if c.Stdout < 0 || c.Stderr < 0 || (c.Version == 0) != (len(c.State) == 0) {
		return adapter.Output{}, ErrInput
	}
	s := &state{}
	out := adapter.Output{Version: c.Version, State: c.State}
	if c.Version == 0 {
		if in.Session != "" && !uuid.MatchString(in.Session) {
			return adapter.Output{}, ErrInput
		}
		s.Thread = in.Session
	} else if c.Version != StateVersion || len(c.State) > adapter.MaxState || json.Unmarshal(c.State, &s) != nil || s == nil ||
		len(s.Tail) > tail || s.Thread != "" && !uuid.MatchString(s.Thread) {
		out.Faults = []adapter.Fault{{Stream: "stdout", Offset: c.Stdout, Code: "state"}}
		return out, nil
	}
	for b := in.Stdout; len(b) > 0; {
		start := c.Stdout + out.Stdout
		n := bytes.IndexByte(b, '\n') + 1
		if n > adapter.MaxLine || n == 0 && len(b) >= adapter.MaxLine {
			out.Faults = append(out.Faults, adapter.Fault{Stream: "stdout", Offset: start, Code: "oversized"})
			break
		}
		code := "malformed"
		if n == 0 {
			if !in.StdoutEOF {
				break
			}
			n, code = len(b), "truncated"
		}
		end := start + int64(n)
		if code == "truncated" || !s.frame(&out, b[:n], end) {
			out.Observations = append(out.Observations, adapter.Observation{Kind: "fault", End: end, Payload: payload(object{"code": code, "start": start})})
		}
		out.Stdout += int64(n)
		b = b[n:]
	}
	out.Stderr = int64(len(in.Stderr))
	if out.Stdout+out.Stderr != 0 {
		s.Tail = append(s.Tail, in.Stderr[max(0, len(in.Stderr)-tail):]...)
		s.Tail = s.Tail[max(0, len(s.Tail)-tail):]
		out.Version = StateVersion
		out.State, _ = json.Marshal(s)
	}
	return out, nil
}

func payload(v object) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func clip(s string) string {
	return strings.ToValidUTF8(s[:min(len(s), 4096)], "")
}

type turn struct {
	ID, Status string
	Error      struct{ Message string }
}

type frame struct {
	ID, Params json.RawMessage
	Method     string
	Result     *struct {
		Thread struct{ ID string }
		Turn   turn
	}
	Error *struct {
		Code    *int
		Message string
	}
}

// Requests and replies have separate ID spaces. Check for a method
// before trying to interpret a client correlation ID.
func (s *state) frame(out *adapter.Output, raw []byte, end int64) bool {
	var f frame
	if !utf8.Valid(raw) || json.Unmarshal(raw, &f) != nil {
		return false
	}
	o := adapter.Observation{End: end, Payload: json.RawMessage("{}")}
	if f.Method == "" {
		return s.reply(out, f, o)
	}
	if f.Result != nil || f.Error != nil {
		return false
	}
	var p struct {
		ThreadID, TurnID string
		Turn             turn
		RequestID        json.RawMessage
	}
	err := json.Unmarshal(f.Params, &p)
	live := adapter.Live{End: end, Type: f.Method, Frame: raw}
	switch {
	case f.ID != nil:
		o.Kind, o.Question, o.Turn = "permission", serverID(f.ID), p.TurnID
		o.Payload = payload(object{"method": clip(f.Method)})
		live.Unrecognized = f.Method != "item/commandExecution/requestApproval"
	case f.Method == "serverRequest/resolved":
		o.Kind, o.Question, o.Turn = "withdrawn", serverID(p.RequestID), p.TurnID
	case f.Method == "turn/started" || f.Method == "turn/completed":
		if err != nil || p.ThreadID == "" || p.Turn.ID == "" {
			return false
		}
		if p.ThreadID != s.Thread {
			return true
		}
		o.Kind, o.Turn = "turn", p.Turn.ID
		if f.Method == "turn/completed" {
			if p.Turn.Status != "completed" && p.Turn.Status != "interrupted" && p.Turn.Status != "failed" {
				return false
			}
			o.Kind = "result"
			o.Payload = payload(object{"status": p.Turn.Status, "error": clip(p.Turn.Error.Message)})
		}
	case f.Method == "item/started", f.Method == "item/completed", f.Method == "item/agentMessage/delta",
		f.Method == "item/commandExecution/outputDelta", f.Method == "error":
		if p.ThreadID != s.Thread {
			return true
		}
	default:
		live.Unrecognized = true
	}
	if (o.Kind == "permission" || o.Kind == "withdrawn") && o.Question == "" {
		return false
	}
	out.Live = append(out.Live, live)
	if o.Kind != "" {
		out.Observations = append(out.Observations, o)
	}
	return true
}

func (s *state) reply(out *adapter.Output, f frame, o adapter.Observation) bool {
	var id string
	if json.Unmarshal(f.ID, &id) != nil || (f.Result == nil) == (f.Error == nil) {
		return false
	}
	method, key, _ := strings.Cut(id, ":")
	if !uuid.MatchString(key) {
		return false
	}
	o.Kind, o.Correlation = "control", key
	o.Payload = payload(object{"subtype": "success"})
	if f.Error != nil {
		if f.Error.Code == nil {
			return false
		}
		o.Payload = payload(object{"subtype": "error", "code": *f.Error.Code, "message": clip(f.Error.Message)})
	}
	switch method {
	case "initialize", "turn/interrupt":
	case "thread/start", "thread/resume":
		if f.Result != nil {
			thread := f.Result.Thread.ID
			if !uuid.MatchString(thread) {
				return false
			}
			if s.Thread == "" {
				s.Thread = thread
			}
			out.Observations = append(out.Observations, adapter.Observation{Kind: "session", Correlation: thread, End: o.End, Payload: json.RawMessage("{}")})
			o.Ordinal++
		}
	case "turn/start":
		o.Kind = "declined"
		if f.Result != nil {
			o.Kind, o.Turn = "receipt", f.Result.Turn.ID
			if o.Turn == "" {
				return false
			}
		}
	default:
		return false
	}
	out.Observations = append(out.Observations, o)
	return true
}
