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
	// Worked says that the model's latest step used a tool. Between says that such a step is
	// over and the model hasn't begun to write since.
	Worked  bool `json:",omitempty"`
	Between bool `json:",omitempty"`
	// Steered is the message that Codex has accepted for the open turn and not taken yet.
	// Heard is the last that it took, and Ended the last turn that is over.
	Steered string `json:",omitempty"`
	Heard   string `json:",omitempty"`
	Ended   string `json:",omitempty"`
	// Runs is the commands that run. Background is what the app gets of them.
	Runs       []command   `json:",omitempty"`
	Background *background `json:"background,omitempty"`
	// Context is how full the thread's context is, as Codex counted last.
	Context count `json:"context,omitzero"`
	// Compacts is the user's /compact that Codex has accepted and not begun. Its answer doesn't
	// name the turn, which is the one whose first item compacts. First is that of the last turn:
	// its type, once there is one.
	Compacts string `json:",omitempty"`
	First    string `json:",omitempty"`
	Turn     string `json:",omitempty"`
	// Claimed is the last turn that a request of the hub's is known to have begun. No /compact
	// after that one began it, though it can have compacted first.
	Claimed string `json:",omitempty"`
	// Alone is the open turn if that is a compact or a review. It takes no message. Inner is the
	// turn that Codex says it began within a review, and whose end it doesn't tell.
	Alone   string `json:",omitempty"`
	Reviews bool   `json:",omitempty"`
	Inner   string `json:",omitempty"`
	// Listed says that Codex has answered which skills there are, and hasn't said since that they
	// changed, as it did so many times.
	Listed  bool `json:",omitempty"`
	Changes int  `json:",omitempty"`
	// Unsaid is how often it has failed to say them since. Each time counts as a change, so that
	// it's asked again.
	Unsaid int `json:",omitempty"`
	// Open says that Codex didn't go on with the thread, as another Codex had it open.
	Open bool `json:",omitempty"`
}

// count is Codex's count of the context, and where on stdout it was.
type count struct {
	adapter.Context
	At int64 `json:"at"`
}

// BetweenSteps says whether a message put into the open turn now cuts off nothing that the
// model writes.
func BetweenSteps(saved []byte) bool {
	var s state
	return json.Unmarshal(saved, &s) == nil && s.Between && s.Alone == ""
}

// Stderr is the end of what the process printed for people, and why it refused a step of
// its start.
func Stderr(saved []byte) []byte {
	var s state
	json.Unmarshal(saved, &s)
	return s.Tail
}

// Unready says why the agent didn't get ready, where noclip knows more than what Codex says
// of it. A terminal's Codex leaves the thread with a daemon, which lets go of it about a
// minute after the user has left.
func Unready(saved []byte) string {
	var s state
	if json.Unmarshal(saved, &s) != nil || !s.Open {
		return ""
	}
	return "Codex still has this conversation open. If you've closed its terminal, try again in a minute."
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
		if len(bytes.TrimSpace(b[:n])) != 0 && (code == "truncated" || !s.frame(&out, b[:n], end)) {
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
	ID            string
	Status, Error json.RawMessage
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
	if !utf8.Valid(raw) || json.Unmarshal(raw, &f) != nil || bytes.TrimSpace(raw)[0] != '{' {
		return false
	}
	f.ID, f.Result = adapter.Optional(f.ID), adapter.Optional(f.Result)
	o := adapter.Observation{End: end, Payload: json.RawMessage("{}")}
	if f.Method == "" {
		hasAnswer := f.Error != nil || f.Result != nil
		if !hasAnswer && f.ID == nil {
			out.Live = append(out.Live, adapter.Live{End: end, Frame: raw, Unrecognized: true})
			return true
		}
		if hasAnswer != (f.ID != nil) {
			// We cannot match this response safely. Do not acknowledge a request.
			o.Kind, o.Payload = "fault", payload(object{"code": "unmatched_reply"})
			out.Observations = append(out.Observations, o)
			return true
		}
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
	case f.Method == "turn/diff/updated" && len(p.TurnID) > maxID:
		return false
	case f.Method == "turn/started" || f.Method == "turn/completed":
		if err != nil || p.ThreadID == "" || p.Turn.ID == "" || len(p.Turn.ID) > maxID {
			return false
		}
		// Only the first within a review. Any other is a turn that noclip knows nothing of.
		if s.Reviews && p.Turn.ID != s.Alone && (f.Method == "turn/started" && s.Inner == "" || p.Turn.ID == s.Inner) {
			s.Inner = strings.Clone(p.Turn.ID)
			return true
		}
		o.Kind, o.Turn = "turn", p.Turn.ID
		if f.Method == "turn/started" {
			s.Turn, s.First = strings.Clone(o.Turn), ""
		} else if s.Compacts != "" && s.Turn == o.Turn && s.begunBy("") { // ended before it did anything
			out.Observations = append(out.Observations, s.compacts(end))
			o.Ordinal = 1
		}
		if f.Method == "turn/completed" {
			// Unknown statuses stop the reader. Guessing an end could release held input.
			var status string
			if json.Unmarshal(p.Turn.Status, &status) != nil || (status != "completed" && status != "interrupted" && status != "failed") {
				o.Kind, o.Payload = "fault", payload(object{"code": "stop_reason"})
				out.Observations = append(out.Observations, o)
				return true
			}
			o.Kind = "result"
			var detail struct {
				Message        string
				CodexErrorInfo json.RawMessage
			}
			_ = json.Unmarshal(p.Turn.Error, &detail)
			result := object{"status": status, "error": clip(detail.Message)}
			if n := s.outlast(out, s.Reviews && s.Alone == o.Turn); n > 0 {
				result["commands"] = n
			}
			// Codex's word for a login that can't be renewed any more. A bare 401 can be about
			// another provider's key, which no copy of the login mends.
			if status == "failed" && string(detail.CodexErrorInfo) == `"unauthorized"` {
				result["reason"] = "login_rejected"
			}
			o.Payload = payload(result)
			if s.SaidBytes > 0 {
				if out.Said == nil {
					out.Said = make(map[int64]adapter.Said)
				}
				out.Said[end] = adapter.Said{Text: string(s.Said), Bytes: s.SaidBytes}
			}
		}
		s.Said, s.SaidBytes = nil, 0
		s.Worked, s.Between = false, false
		if o.Kind == "result" {
			s.Ended = strings.Clone(o.Turn)
			if s.Alone == o.Turn {
				s.Alone, s.Inner, s.Reviews = "", "", false
			}
			// What a turn hasn't taken by its end it never does.
			if s.Steered != "" {
				out.Observations = append(out.Observations, adapter.Observation{Kind: "untaken", Correlation: s.Steered, Turn: o.Turn, End: end, Payload: json.RawMessage("{}")})
				s.Steered, o.Ordinal = "", o.Ordinal+1
			}
		}
	case f.Method == "item/started", f.Method == "item/completed", f.Method == "item/agentMessage/delta",
		f.Method == "item/commandExecution/outputDelta", f.Method == "error":
		if p.ThreadID != s.Thread {
			return true
		}
		if f.Method == "item/started" || f.Method == "item/completed" {
			s.hear(f.Params, f.Method == "item/completed")
			s.ran(out, f.Params, f.Method == "item/completed")
		}
		if f.Method == "item/started" {
			if taken := s.begin(f.Params); taken != "" {
				o.Kind, o.Correlation, o.Turn = "receipt", taken, p.TurnID
			}
			if s.Compacts != "" && s.Turn == p.TurnID && s.begunBy(compaction) {
				o = s.compacts(end)
			}
		}
	case f.Method == "thread/tokenUsage/updated":
		// Codex counts once a step's tools have ended, and right before it asks the model again.
		s.Worked, s.Between = false, s.Between || s.Worked
		s.Context, out.Recounted = counted(f.Params, end), true
	case f.Method == "skills/changed":
		s.Listed, s.Changes, s.Unsaid = false, s.Changes+1, 0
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

// counted reads such a count, which is of the latest request and its answer. There is none
// without the model's window, which Codex may leave out.
func counted(params json.RawMessage, end int64) count {
	var p struct {
		TokenUsage struct {
			Last               struct{ TotalTokens int64 }
			ModelContextWindow int64
		}
	}
	if u := &p.TokenUsage; json.Unmarshal(params, &p) == nil && u.Last.TotalTokens > 0 && u.ModelContextWindow > 0 {
		return count{adapter.Context{Used: u.Last.TotalTokens, Limit: u.ModelContextWindow}, end}
	}
	return count{}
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
	s.Said, s.SaidBytes = []byte(head(p.Item.Text, msgwire.MaxPreview)), len(p.Item.Text)
}

// begin follows the open turn by the item that begins, and returns the steered message that
// Codex takes with it, if it does.
func (s *state) begin(params json.RawMessage) (taken string) {
	var p struct {
		Item struct{ ClientID, Type string }
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	if s.First == "" {
		s.First = strings.Clone(head(p.Item.Type, 64))
	}
	switch p.Item.Type {
	case "userMessage":
		if len(p.Item.ClientID) > maxID {
			return ""
		}
		if s.Heard = strings.Clone(p.Item.ClientID); s.Heard != "" && s.Heard == s.Steered {
			taken, s.Steered = s.Steered, ""
		}
	case "commandExecution", "fileChange", "mcpToolCall":
		s.Worked, s.Between = true, false
	default:
		s.Between = false
	}
	return taken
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
	changes, asked := strings.CutPrefix(method, skillsList+"/")
	if asked {
		method = skillsList
	}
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
		TurnID string
		// What the thread uses. No start fails because these have a form that isn't known.
		Model, ReasoningEffort any
	}
	switch method {
	case "initialize", "turn/interrupt", "thread/start", "thread/resume", "turn/start", steer, reviewStart:
		if f.Result != nil && (f.Result[0] != '{' || json.Unmarshal(f.Result, &result) != nil) {
			return false
		}
	}
	switch method {
	case "initialize", "thread/start", "thread/resume":
		if f.Error != nil { // the agent doesn't start: this is why
			s.printed([]byte(f.Error.Message + "\n"))
			s.Open = method == "thread/resume" && strings.Contains(f.Error.Message, "already has an active writer")
		} else if method != "initialize" {
			thread := result.Thread.ID
			if !uuid.MatchString(thread) {
				return false
			}
			if s.Thread == "" {
				s.Thread = thread
			}
			out.Observations = append(out.Observations, adapter.Observation{Kind: "session", Correlation: thread, End: o.End, Payload: uses(result.Model, result.ReasoningEffort)})
			o.Ordinal++
		}
	case "model/list":
		if list := models(f.Result); len(list) > 0 {
			o.Kind, o.Payload = "models", payload(object{"models": list})
		}
	case steer:
		switch { // Codex can say what became of the message before it answers
		case s.Heard == key:
			o.Kind, o.Payload = "receipt", json.RawMessage("{}")
			if o.Turn = result.TurnID; len(o.Turn) > maxID {
				return false
			}
		case f.Error != nil || s.Ended != "" && s.Ended == result.TurnID:
			o.Kind = "untaken"
		default:
			s.Steered = strings.Clone(key)
			return true
		}
	case skillsList:
		if list, ok := s.skills(changes, f.Result); ok {
			o.Kind, o.Payload = "commands", payload(object{"commands": list})
		}
	case compactStart:
		if f.Error == nil {
			if s.Compacts = strings.Clone(key); !s.begunBy(compaction) {
				return true
			}
			o = s.compacts(o.End) // it had begun before Codex answered
			break
		}
		o.Kind = "declined"
	case "turn/start", reviewStart:
		o.Kind = "declined"
		if f.Result != nil {
			o.Kind, o.Turn = "receipt", result.Turn.ID
			if o.Turn == "" || len(o.Turn) > maxID {
				return false
			}
			s.Claimed = strings.Clone(o.Turn)
			if method == reviewStart {
				s.Reviews = true
				s.Alone, s.Inner, o.Payload = strings.Clone(o.Turn), "", payload(object{"command": Review})
			}
		}
	}
	out.Observations = append(out.Observations, o)
	return true
}
