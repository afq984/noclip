package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// Bounds on what decoding keeps.
const (
	MaxLine      = adapter.MaxLine
	MaxState     = adapter.MaxState
	maxPayload   = 64 << 10 // an encoded observation
	stderrTail   = 4 << 10
	StateVersion = 1
)

// What Decode reads and gives, as for any harness.
type (
	Checkpoint  = adapter.Checkpoint
	Input       = adapter.Input
	Observation = adapter.Observation
	Fault       = adapter.Fault
	Live        = adapter.Live
	Output      = adapter.Output
	Activity    = adapter.Activity
)

// NowIn is the type of the Live item after which the frames are another session's.
const NowIn = "now_in"

// ErrInput reports a checkpoint no router should hold.
var ErrInput = errors.New("claude: invalid decoder input")

type state struct {
	Session string `json:"session"`
	turnState
	controlState
	Background   *Background `json:"background,omitempty"`
	Context      fill        `json:"context,omitzero"`
	Unrecognized int64       `json:"unrecognized,omitempty"`
	StderrBytes  int64       `json:"stderrBytes,omitempty"`
	StderrTail   []byte      `json:"stderrTail,omitempty"`
}

// Stderr is the end of what a process wrote to stderr, from its saved state.
func Stderr(saved []byte) []byte {
	var s state
	json.Unmarshal(saved, &s)
	return s.StderrTail
}

// valid checks what a saved state must hold before it is used.
func (s state) valid(stdout int64) bool {
	return validUUID(s.Session) && s.Unrecognized >= 0 && s.StderrBytes >= 0 && len(s.StderrTail) <= stderrTail &&
		s.turnState.valid(stdout) && s.controlState.valid(s.Turn)
}

type decoder struct {
	state
	out Output
}

// NoConversation reports that a CLI asked to resume the session answered that
// it has none saved: a line on stderr, among those the state keeps.
func NoConversation(saved []byte, session string) bool {
	var s state
	return json.Unmarshal(saved, &s) == nil &&
		slices.Contains(strings.Split(string(s.StderrTail), "\n"), "No conversation found with session ID: "+session)
}

// fields is a frame's envelope: its top-level fields, each read on its own,
// so a field of an unexpected type affects only that field.
type fields map[string]json.RawMessage

func (f fields) str(key string) string {
	var s string
	json.Unmarshal(f[key], &s)
	return s
}

// strs keeps a list's elements in their places, with "" for any that isn't
// a string.
func (f fields) strs(key string) []string {
	var raw []json.RawMessage
	json.Unmarshal(f[key], &raw)
	out := make([]string, len(raw))
	for i, r := range raw {
		json.Unmarshal(r, &out[i])
	}
	return out
}

// Decode turns the bytes after a checkpoint into observations, live items and
// the next state. Only complete stdout lines are decoded, so the result
// doesn't depend on how the bytes were split. A malformed line, or a cut one
// at the end of the stream, ends the call with a fault observation.
func Decode(in Input) (Output, error) {
	return decode(in, false)
}

// DecodeRead reads ahead across damaged frames with known boundaries.
// The router uses Decode on a shorter prefix if this read suspends the
// child. Once suspended, it can commit the entire prefix in one pass.
func DecodeRead(in Input) (Output, error) {
	return decode(in, true)
}

func decode(in Input, readAhead bool) (Output, error) {
	c := in.Checkpoint
	if c.Stdout < 0 || c.Stderr < 0 || (c.Version == 0) != (len(c.State) == 0) {
		return Output{}, ErrInput
	}
	d := decoder{out: Output{Version: c.Version, State: c.State}}
	stall := func(code string) (Output, error) {
		return Output{Faults: []Fault{{"stdout", c.Stdout, code}}, Version: c.Version, State: c.State}, nil
	}
	switch {
	case c.Version == 0 && validUUID(in.Session):
		d.Session = in.Session
	case c.Version == 0:
		return Output{}, ErrInput
	case c.Version != StateVersion || len(c.State) > MaxState || json.Unmarshal(c.State, &d.state) != nil || !d.valid(c.Stdout):
		return stall("state")
	}
	for pos := 0; pos < len(in.Stdout); {
		start, rest := c.Stdout+int64(pos), in.Stdout[pos:]
		n := bytes.IndexByte(rest, '\n') + 1
		if n == 0 && len(rest) < MaxLine && !in.StdoutEOF {
			break // wait for the rest of the line
		}
		if n == 0 && len(rest) < MaxLine { // cut off where the stream ended
			if len(bytes.TrimSpace(rest)) != 0 {
				d.fault(start, start+int64(len(rest)), "truncated")
			}
			d.out.Stdout = int64(len(in.Stdout))
			break
		}
		if n == 0 || n > MaxLine {
			d.out.Faults = append(d.out.Faults, Fault{"stdout", start, "oversized"})
			break
		}
		pos += n
		d.out.Stdout = int64(pos)
		if len(bytes.TrimSpace(rest[:n])) == 0 {
			continue
		}
		var f fields
		if !utf8.Valid(rest[:n]) || json.Unmarshal(rest[:n], &f) != nil || f == nil {
			d.fault(start, start+int64(n), "malformed")
		} else if d.frame(start, start+int64(n), f, rest[:n]) {
			continue
		}
		if !readAhead || d.out.Moved != "" {
			break
		}
	}
	d.StderrBytes += int64(len(in.Stderr))
	d.StderrTail = append(d.StderrTail, in.Stderr...)
	d.StderrTail = d.StderrTail[max(0, len(d.StderrTail)-stderrTail):]
	d.out.Stderr = int64(len(in.Stderr))
	b, err := json.Marshal(d.state)
	if err != nil || len(b) > MaxState {
		return stall("state")
	}
	d.out.Version, d.out.State = StateVersion, b
	return d.out, nil
}

// frame decodes one complete line. Frames this slice doesn't keep go live.
// It reports false on a frame that ends a single batch.
func (d *decoder) frame(start, end int64, f fields, raw []byte) bool {
	typ := f.str("type")
	if d.measure(end, typ, f) {
		d.out.Recounted = true
	}
	took, ok := d.turnFrame(start, end, typ, f)
	if d.out.Moved != "" {
		d.out.Live = append(d.out.Live, Live{End: end, Type: NowIn, Frame: raw})
		return false
	}
	if !ok || took && typ != "result" {
		return ok
	}
	if typ == "system" && d.tasks(f) {
		d.out.Recounted = true
	}
	if typ == "system" && f.str("subtype") == "commands_changed" {
		d.commands(end, f)
	}
	switch typ {
	case "stream_event", "assistant", "user", "system", "result":
		d.out.Live = append(d.out.Live, Live{End: end, Type: typ, Frame: raw})
	case "control_response", "control_request", "control_cancel_request":
		if typ == "control_response" {
			var response fields
			if json.Unmarshal(f["response"], &response) != nil || response.str("request_id") == "" || response.str("subtype") == "" {
				d.fault(start, end, "unmatched_reply")
				return false
			}
		} else if f.str("request_id") == "" {
			if typ == "control_cancel_request" {
				return true
			}
			d.fault(start, end, "unmatched_reply")
			return false
		}
		d.controlFrame(end, typ, f)
	case "command_lifecycle", "conversation_reset":
	default:
		d.Unrecognized++
		d.out.Live = append(d.out.Live, Live{End: end, Type: clip(typ, 64), Frame: raw, Unrecognized: true})
	}
	return true
}

// fault records a frame that can't be decoded.
func (d *decoder) fault(start, end int64, code string) {
	d.observe(end, "fault", "", "", "", map[string]any{"code": code, "start": start})
}

// observe appends a fact, with its ordinal among this frame's facts.
func (d *decoder) observe(end int64, kind, turn, question, correlation string, payload map[string]any) {
	if !d.observeWithin(maxPayload, end, kind, turn, question, correlation, payload) {
		d.observeWithin(maxPayload, end, kind, turn, question, correlation, map[string]any{"bounded": true})
	}
}

// observeWithin appends a fact if its whole encoding, IDs included, fits limit.
func (d *decoder) observeWithin(limit int, end int64, kind, turn, question, correlation string, payload map[string]any) bool {
	ordinal := 0
	if n := len(d.out.Observations); n > 0 && d.out.Observations[n-1].End == end {
		ordinal = d.out.Observations[n-1].Ordinal + 1
	}
	o := Observation{end, ordinal, kind, turn, question, correlation, nil}
	o.Payload, _ = json.Marshal(payload)
	if all, err := json.Marshal(o); err != nil || len(all) > limit {
		return false
	}
	d.out.Observations = append(d.out.Observations, o)
	return true
}

// clip bounds a string from the box, keeping valid UTF-8.
func clip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
