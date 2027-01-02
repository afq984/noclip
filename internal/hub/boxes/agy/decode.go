package agy

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
)

const (
	StateVersion   = 1
	PayloadVersion = 1
	tail           = 4096
)

type state struct {
	Session   string
	Questions []string `json:",omitempty"` // calls of ask_question that no prompt has answered
	// Said is the start of the last message since the last result, of SaidBytes in all. Step is its ID.
	Step      string `json:",omitempty"`
	Said      []byte `json:",omitempty"`
	SaidBytes int    `json:",omitempty"`
	Failed    bool   `json:",omitempty"` // that message is Antigravity's own, of an error
	Tail      []byte
}

// short bounds an ID that the state keeps.
func short(id string) string { return strings.ToValidUTF8(id[:min(len(id), 256)], "") }

const (
	warning = "⚠ "
	retry   = "API error (attempt " // how an error begins that Antigravity tries again after
)

// says adds a chunk to the message that it continues, or begins one. Only a question's choices
// come without an ID, all in one chunk.
func (s *state) says(id, text string) {
	if id = short(id); id == "" || id != s.Step {
		s.Step, s.Said, s.SaidBytes = id, nil, 0
		// An error comes whole, in one chunk of this form. The words in it differ by the kind of login.
		// One that it tries again after stops nothing, if it's said at all.
		why, found := strings.CutPrefix(text, "\n"+warning)
		s.Failed = found && strings.HasSuffix(why, "\n") && !strings.HasPrefix(why, retry)
		text = strings.TrimLeft(text, "\n")
	} else {
		s.Failed = false
	}
	if len(s.Said) == s.SaidBytes { // else its start is full
		s.Said = append(s.Said, transcript.Head(text, msgwire.MaxPreview-len(s.Said))...)
	}
	s.SaidBytes += len(text)
}

// maxQuestions bounds what the state keeps. One question ends the turn already.
const maxQuestions = 16

// asks notes where a question stands. The turn ends with it open, and the next prompt is the
// answer, whatever it says.
func (s *state) asks(u SessionUpdate) {
	id := short(u.Update.ToolCallID)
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

// Stderr is the end of what the process printed for people, and why it refused a step of its
// start.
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

// stopWords are noclip's, as the protocol has only the reason.
var stopWords = map[string]string{
	"max_tokens":        "Its answer got too long for the model.",
	"max_turn_requests": "The turn took more requests to the model than Antigravity allows.",
	"refusal":           "The model refused to go on.",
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
		if len(bytes.TrimSpace(b[:n])) != 0 && (code == "truncated" || !s.frame(&out, b[:n], end)) {
			out.Observations = append(out.Observations, adapter.Observation{End: end, Kind: "fault", Payload: payload(object{"code": code, "start": start})})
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

// printed keeps the end of what the process says of itself, for the user if it doesn't start.
func (s *state) printed(b []byte) {
	s.Tail = append(s.Tail, b[max(0, len(b)-tail):]...)
	s.Tail = s.Tail[max(0, len(s.Tail)-tail):]
}

func (s *state) frame(out *adapter.Output, raw []byte, end int64) bool {
	var f frame
	if !utf8.Valid(raw) || json.Unmarshal(raw, &f) != nil || bytes.TrimSpace(raw)[0] != '{' {
		return false
	}
	f.ID, f.Result = adapter.Optional(f.ID), adapter.Optional(f.Result)
	f.Method, f.Error = adapter.Optional(f.Method), adapter.Optional(f.Error)
	hasAnswer := f.Error != nil || f.Result != nil
	if !hasAnswer && f.ID == nil && (f.Method == nil || f.JSONRPC != "2.0") {
		out.Live = append(out.Live, adapter.Live{End: end, Frame: raw, Unrecognized: true})
		return true
	}
	if f.JSONRPC != "2.0" {
		return false
	}
	o := adapter.Observation{End: end}
	if f.Method == nil {
		if hasAnswer != (f.ID != nil) {
			// We cannot match this response safely. Do not acknowledge a request.
			o.Kind, o.Payload = "fault", payload(object{"code": "unmatched_reply"})
			out.Observations = append(out.Observations, o)
			return true
		}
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
		case "usage_update", "available_commands_update", "config_option_update", "session_info_update": // the last has the title
			live.Unrecognized = err != nil
		case "agent_message_chunk", "agent_thought_chunk", "user_message_chunk":
			var content struct {
				Type string
				Text *string
			}
			live.Unrecognized = err != nil || json.Unmarshal(u.Content, &content) != nil ||
				content.Type != "text" || content.Text == nil
			if !live.Unrecognized && u.SessionUpdate == "agent_message_chunk" {
				s.says(u.MessageID, *content.Text)
			}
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
		switch method {
		case "initialize", "session/new", "session/resume": // without a login it refuses the session
			s.printed([]byte(clip(*e.Message) + "\n"))
		case "session/prompt":
			p["status"], p["error"] = "failed", p["message"]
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
			list, uses := models(f.Result)
			if len(list) > 0 {
				out.Observations = append(out.Observations, adapter.Observation{End: o.End, Kind: "models", Payload: payload(object{"models": list})})
				o.Ordinal++
			}
			out.Observations = append(out.Observations, adapter.Observation{End: o.End, Ordinal: o.Ordinal, Kind: "session", Correlation: s.Session, Payload: payload(uses)})
			o.Ordinal++
		case "session/prompt":
			var r struct{ StopReason string }
			if json.Unmarshal(f.Result, &r) != nil {
				return false
			}
			switch r.StopReason {
			case "end_turn":
				p["status"] = "completed"
				// A turn that an error stopped ends so too. Only its last message says that.
				if s.Failed {
					why := strings.TrimPrefix(strings.TrimPrefix(string(s.Said), warning), "agent executor error: ")
					p["subtype"], p["status"], p["error"] = "error", "failed", clip(strings.TrimSpace(why))
					if n, ok := stepNumber(s.Step); ok {
						p["step"] = n // for LoginRefused
					}
				}
			case "cancelled":
				p["status"] = "interrupted"
			case "max_tokens", "max_turn_requests", "refusal":
				p["subtype"], p["status"], p["error"] = "error", "failed", stopWords[r.StopReason]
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
		if len(bytes.TrimSpace(s.Said)) > 0 {
			if out.Said == nil {
				out.Said = make(map[int64]adapter.Said)
			}
			out.Said[o.End] = adapter.Said{Text: string(s.Said), Bytes: s.SaidBytes}
		}
		s.Step, s.Said, s.SaidBytes, s.Failed = "", nil, 0, false
	}
	if o.Kind == "control" {
		// A matching UUID alone does not identify which step was answered.
		p["method"] = clip(method)
	}
	o.Payload = payload(p)
	out.Observations = append(out.Observations, o)
	return true
}
