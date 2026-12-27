package codex

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/msgwire"
)

const (
	StateVersion   = 1
	PayloadVersion = 1
	tail           = 4096
)

// TurnEnd is in each frame that ends a turn, a subagent's too. Text within a frame has its
// quotes escaped, so it's never taken for this.
const TurnEnd = `"method":"turn/completed"`

// Bytes stay small in JSON, whatever is in them.
type state struct {
	Thread string
	Tail   []byte
	// Said is the start of the open turn's last message, of SaidBytes in all. The
	// turn's end doesn't have it.
	Said      []byte `json:",omitempty"`
	SaidBytes int    `json:",omitempty"`
	// Item is the last thing of the thread that its file has, by its ID there.
	Item string `json:",omitempty"`
}

// Stderr is the end of what the process printed for people, and why it refused a step of
// its start.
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
		s.printed(in.Stderr)
		out.Version = StateVersion
		out.State, _ = json.Marshal(s)
	}
	return out, nil
}

// printed keeps the end of what the process says of itself, for the user if it doesn't start.
func (s *state) printed(b []byte) {
	s.Tail = append(s.Tail, b[max(0, len(b)-tail):]...)
	s.Tail = s.Tail[max(0, len(s.Tail)-tail):]
}

func payload(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func clip(s string) string { return head(s, 4096) }

func head(s string, most int) string { return strings.ToValidUTF8(s[:min(len(s), most)], "") }

type turn struct {
	ID, Status string
	Error      struct{ Message string }
}

type frame struct {
	ID, Params json.RawMessage
	Method     string
	Result     json.RawMessage
	Error      *struct {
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
	foreign := p.ThreadID != "" && p.ThreadID != s.Thread
	live := adapter.Live{End: end, Type: strings.Clone(clip(f.Method)), Frame: raw}
	switch {
	case f.ID != nil:
		o.Kind, o.Question, o.Turn = "permission", serverID(f.ID), p.TurnID
		o.Payload = payload(ask(f.Method, f.Params, foreign, s.Item))
		live.Unrecognized = f.Method != "item/commandExecution/requestApproval"
	case f.Method == "serverRequest/resolved":
		o.Kind, o.Question, o.Turn = "withdrawn", serverID(p.RequestID), p.TurnID
	case foreign:
		return true
	case strings.HasPrefix(f.Method, "turn/") && (len(p.Turn.ID) > maxID || len(p.TurnID) > maxID):
		return false
	case f.Method == "turn/started" || f.Method == "turn/completed":
		if err != nil || p.ThreadID == "" || p.Turn.ID == "" {
			return false
		}
		o.Kind, o.Turn = "turn", p.Turn.ID
		if f.Method == "turn/completed" {
			// Unknown statuses stop the reader. Guessing an end could release held input.
			if p.Turn.Status != "completed" && p.Turn.Status != "interrupted" && p.Turn.Status != "failed" {
				return false
			}
			o.Kind = "result"
			o.Payload = payload(object{"status": p.Turn.Status, "error": clip(p.Turn.Error.Message)})
			if s.SaidBytes > 0 {
				if out.Said == nil {
					out.Said = make(map[int64]adapter.Said)
				}
				out.Said[end] = adapter.Said{Text: string(s.Said), Bytes: s.SaidBytes}
			}
		}
		s.Said, s.SaidBytes = nil, 0
	case f.Method == "item/started", f.Method == "item/completed", f.Method == "item/agentMessage/delta",
		f.Method == "item/commandExecution/outputDelta", f.Method == "error":
		if p.ThreadID != s.Thread {
			return true
		}
		if f.Method == "item/started" || f.Method == "item/completed" {
			s.hear(f.Params, f.Method == "item/completed")
		}
	default:
		live.Unrecognized = true
	}
	if (o.Kind == "permission" || o.Kind == "withdrawn") && o.Question == "" {
		return false
	}
	if len(o.Turn) > maxID {
		o.Turn = "" // An unusable hint must not prevent refusing a request.
	}
	if !foreign { // Still report requests and withdrawals from all threads.
		out.Live = append(out.Live, live)
	}
	if o.Kind != "" {
		out.Observations = append(out.Observations, o)
	}
	return true
}

// hear keeps a finished item if it is a message of the agent's, and each one's ID as soon
// as the file has it: a message or a thought is filed at its end, all else before it begins.
func (s *state) hear(params json.RawMessage, finished bool) {
	var p struct {
		Item struct{ ID, ClientID, Type, Text string }
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	id, said := cmp.Or(p.Item.ClientID, p.Item.ID), p.Item.Type == "agentMessage"
	if (finished || !said && p.Item.Type != "reasoning") && len(id) <= maxID {
		s.Item = strings.Clone(id)
	}
	if !finished || !said || strings.TrimSpace(p.Item.Text) == "" {
		return
	}
	s.Said, s.SaidBytes = []byte(head(p.Item.Text, msgwire.MaxText)), len(p.Item.Text)
}

func (s *state) reply(out *adapter.Output, f frame, o adapter.Observation) bool {
	var id string
	if json.Unmarshal(f.ID, &id) != nil || (f.Result == nil) == (f.Error == nil) {
		return false
	}
	// A reply to a newer hub's method still acknowledges its UUID.
	sep := strings.LastIndexByte(id, ':')
	if sep <= 0 {
		return false
	}
	method, key := id[:sep], id[sep+1:]
	if !uuid.MatchString(key) {
		return false
	}
	o.Kind, o.Correlation = "control", strings.Clone(key)
	o.Payload = payload(object{"subtype": "success"})
	if f.Error != nil {
		if f.Error.Code == nil {
			return false
		}
		o.Payload = payload(object{"subtype": "error", "code": *f.Error.Code, "message": clip(f.Error.Message)})
	}
	// Only known replies have a known result shape.
	var result struct {
		Thread struct{ ID string }
		Turn   turn
	}
	switch method {
	case "initialize", "turn/interrupt", "thread/start", "thread/resume", "turn/start":
		if f.Result != nil && (f.Result[0] != '{' || json.Unmarshal(f.Result, &result) != nil) {
			return false
		}
	}
	switch method {
	case "initialize", "thread/start", "thread/resume":
		if f.Error != nil { // the agent doesn't start: this is why
			s.printed([]byte(f.Error.Message + "\n"))
		} else if method != "initialize" {
			thread := result.Thread.ID
			if !uuid.MatchString(thread) {
				return false
			}
			if s.Thread == "" {
				s.Thread = thread
			}
			out.Observations = append(out.Observations, adapter.Observation{Kind: "session", Correlation: thread, End: o.End, Payload: json.RawMessage("{}")})
			o.Ordinal++
		}
	case "model/list":
		if list := models(f.Result); len(list) > 0 {
			o.Kind, o.Payload = "models", payload(object{"models": list})
		}
	case "turn/start":
		o.Kind = "declined"
		if f.Result != nil {
			o.Kind, o.Turn = "receipt", result.Turn.ID
			if o.Turn == "" || len(o.Turn) > maxID {
				return false
			}
		}
	}
	out.Observations = append(out.Observations, o)
	return true
}
