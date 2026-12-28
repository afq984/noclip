package agy

import (
	"bytes"
	"encoding/json"
	"slices"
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
	Session   string
	Questions []string `json:",omitempty"` // calls of ask_question that no prompt has answered
	Tail      []byte
}

// maxQuestions bounds what the state keeps. One question ends the turn already.
const maxQuestions = 16

// asks notes where a question stands. The turn ends with it open, and the next prompt is the
// answer, whatever it says.
func (s *state) asks(u SessionUpdate) {
	id := strings.ToValidUTF8(u.Update.ToolCallID[:min(len(u.Update.ToolCallID), 256)], "")
	open := slices.Contains(s.Questions, id)
	if !open && u.Update.Name != "ask_question" {
		return
	}
	switch done := u.Update.Status == "completed" || u.Update.Status == "failed"; {
	case done:
		s.Questions = slices.DeleteFunc(s.Questions, func(q string) bool { return q == id })
	case !open && len(s.Questions) < maxQuestions:
		s.Questions = append(s.Questions, id)
	}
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

func payload(v object) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// DecodeRead leaves incomplete lines in the journal. Neither EOF nor a
// session update ends a prompt. Keep draining after a bounded bad frame.
func DecodeRead(in adapter.Input) (adapter.Output, error) {
	c := in.Checkpoint
	if c.Stdout < 0 || c.Stderr < 0 || (c.Version == 0) != (len(c.State) == 0) {
		return adapter.Output{}, ErrInput
	}
	out := adapter.Output{Version: c.Version, State: c.State}
	var s *state
	if c.Version == 0 {
		if in.Session != "" && !uuid.MatchString(in.Session) {
			return adapter.Output{}, ErrInput
		}
		s = &state{Session: in.Session}
	} else if c.Version != StateVersion || len(c.State) > adapter.MaxState || json.Unmarshal(c.State, &s) != nil || s == nil ||
		len(s.Tail) > tail || s.Session != "" && !uuid.MatchString(s.Session) {
		out.Faults = []adapter.Fault{{Stream: "stdout", Offset: c.Stdout, Code: "state"}}
		return out, nil
	}
	for b := in.Stdout; len(b) > 0; {
		start := c.Stdout + out.Stdout
		n := bytes.IndexByte(b[:min(len(b), adapter.MaxLine)], '\n') + 1
		if n == 0 && len(b) >= adapter.MaxLine {
			out.Faults = []adapter.Fault{{Stream: "stdout", Offset: start, Code: "oversized"}}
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
			out.Observations = append(out.Observations, adapter.Observation{End: end, Kind: "fault", Payload: payload(object{"code": code, "start": start})})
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

type frame struct {
	JSONRPC                   string
	Method                    json.RawMessage
	ID, Params, Result, Error json.RawMessage
}

func clip(v string) string {
	return strings.ToValidUTF8(v[:min(len(v), 4096)], "")
}

// preview bounds a JSON string including quotes and escape sequences.
func preview(raw []byte, limit int) string {
	for n := min(len(raw), limit-2); ; n /= 2 {
		s := strings.ToValidUTF8(string(raw[:n]), "")
		if b, _ := json.Marshal(s); len(b) <= limit {
			return s
		}
	}
}

// Keep the original JSON type when it fits. Never pass a clipped prefix
// off as complete params or error data.
func detail(p object, key string, raw json.RawMessage, limit int) {
	if len(raw) <= limit {
		if b, err := json.Marshal(raw); err == nil && len(b) <= limit {
			p[key] = raw
			return
		}
	}
	p[key+"Preview"] = preview(raw, limit)
}

// SessionUpdate is the params of a session/update. Key chunks by session,
// kind and message ID. An absent ID denotes standalone text (e.g. choices).
// Tool fields, including rawInput and rawOutput, remain in Live.Frame.
type SessionUpdate struct {
	SessionID string
	Update    struct {
		SessionUpdate, MessageID, ToolCallID, Status, Name string
		Content                                            json.RawMessage
	}
}

func (s *state) frame(out *adapter.Output, raw []byte, end int64) bool {
	var f frame
	if !utf8.Valid(raw) || json.Unmarshal(raw, &f) != nil || f.JSONRPC != "2.0" {
		return false
	}
	o := adapter.Observation{End: end}
	if f.Method == nil {
		return s.reply(out, f, o)
	}
	var method string
	if json.Unmarshal(f.Method, &method) != nil || method == "" || f.Result != nil || f.Error != nil {
		return false
	}
	live := adapter.Live{End: end, Frame: raw, Type: clip(method), Unrecognized: true}
	var p SessionUpdate
	err := json.Unmarshal(f.Params, &p)
	foreign := p.SessionID != "" && p.SessionID != s.Session
	if f.ID != nil {
		// The server can reuse a client ID, including a prompt ID.
		o.Kind, o.Question = "permission", serverID(f.ID)
		if o.Question == "" {
			return false
		}
		saved := object{"method": preview([]byte(live.Type), 4096)}
		if foreign {
			saved["foreign"] = true
		}
		detail(saved, "params", f.Params, (16<<10)-len(payload(saved))-len(`,"paramsPreview":`))
		o.Payload = payload(saved)
		out.Observations = append(out.Observations, o)
		live.Unrecognized = method != "session/request_permission"
	} else if method == "session/update" {
		// A display update can neither open a session nor end a turn.
		if foreign || p.SessionID == "" {
			return true
		}
		u := p.Update
		if u.SessionUpdate != "" {
			live.Type = clip(u.SessionUpdate)
		}
		switch u.SessionUpdate {
		case "usage_update", "available_commands_update", "config_option_update":
			live.Unrecognized = err != nil
		case "agent_message_chunk", "agent_thought_chunk", "user_message_chunk":
			var content struct {
				Type string
				Text *string
			}
			live.Unrecognized = err != nil || json.Unmarshal(u.Content, &content) != nil ||
				content.Type != "text" || content.Text == nil
		case "tool_call", "tool_call_update":
			live.Unrecognized = err != nil || u.ToolCallID == ""
			if !live.Unrecognized {
				s.asks(p)
			}
		}
	}
	// Refuse foreign requests too, without displaying another session as ours.
	if !foreign {
		out.Live = append(out.Live, live)
	}
	return true
}

func (s *state) reply(out *adapter.Output, f frame, o adapter.Observation) bool {
	var id string
	if json.Unmarshal(f.ID, &id) != nil || (f.Result == nil) == (f.Error == nil) {
		return false
	}
	method, key, _ := strings.Cut(id, ":")
	if method == "" || !uuid.MatchString(key) {
		return false
	}
	o.Kind, o.Correlation = "control", strings.Clone(key)
	p := object{"subtype": "success"}
	if f.Error != nil {
		var e struct {
			Code    *int
			Message *string
			Data    json.RawMessage
		}
		if json.Unmarshal(f.Error, &e) != nil || e.Code == nil || e.Message == nil {
			return false
		}
		p = object{"subtype": "error", "code": *e.Code, "message": clip(*e.Message)}
		if e.Data != nil {
			detail(p, "data", e.Data, 4096)
		}
		if method == "session/prompt" {
			p["status"] = "failed"
		}
	} else {
		switch method {
		case "initialize":
			var r struct {
				ProtocolVersion   int
				AgentCapabilities struct {
					SessionCapabilities struct{ Resume *struct{} }
					Meta                struct {
						Antigravity struct{ SystemPrompt struct{ Append bool } }
					} `json:"_meta"`
				}
			}
			if json.Unmarshal(f.Result, &r) != nil || r.ProtocolVersion != 1 {
				return false
			}
			c := r.AgentCapabilities
			p["append"], p["resume"] = c.Meta.Antigravity.SystemPrompt.Append, c.SessionCapabilities.Resume != nil
		case "session/new", "session/resume":
			var r struct{ SessionID string }
			if json.Unmarshal(f.Result, &r) != nil || !uuid.MatchString(r.SessionID) || s.Session != "" && s.Session != r.SessionID {
				return false
			}
			s.Session = r.SessionID
			out.Observations = append(out.Observations, adapter.Observation{End: o.End, Kind: "session", Correlation: s.Session, Payload: json.RawMessage("{}")})
			o.Ordinal++
		case "session/prompt":
			var r struct{ StopReason string }
			if json.Unmarshal(f.Result, &r) != nil || r.StopReason == "" {
				return false
			}
			switch r.StopReason {
			case "end_turn":
				p["status"] = "completed"
			case "cancelled":
				p["status"] = "interrupted"
			case "max_tokens", "max_turn_requests", "refusal":
				p["status"] = "failed"
			default:
				o.Kind = "fault"
				p = object{"code": "stop_reason"}
			}
			p["stopReason"] = clip(r.StopReason)
		}
	}
	if method == "session/prompt" && o.Kind != "fault" {
		o.Kind, o.Turn = "result", o.Correlation
		if len(s.Questions) > 0 {
			p["question"] = s.Questions[0]
		}
	}
	if o.Kind == "control" {
		// A matching UUID alone does not identify which step was answered.
		p["method"] = clip(method)
	}
	o.Payload = payload(p)
	out.Observations = append(out.Observations, o)
	return true
}
