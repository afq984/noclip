package claude

import (
	"bytes"
	"encoding/json"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// fill is how full the agent's context is. Each answer of the model says how
// many tokens its request and the answer had. Where Claude Code compacts by itself
// it says only when asked: the hub asks while there are tokens and no limit.
type fill struct {
	Used   int64  `json:"used,omitempty"`  // 0 if not known
	Limit  int64  `json:"limit,omitempty"` // 0 if not known
	Since  int64  `json:"since,omitempty"` // where on stdout the limit was last given up
	Model  string `json:"model,omitempty"` // the one Limit is for, in Claude Code's words
	By     string `json:"by,omitempty"`    // the one that gave the latest answer, in the API's
	Tokens tokens `json:"tokens,omitzero"` // what Used is made of
}

// tokens is what the API counts for one answer.
type tokens struct {
	Input   int64 `json:"input_tokens,omitempty"`
	Written int64 `json:"cache_creation_input_tokens,omitempty"`
	Read    int64 `json:"cache_read_input_tokens,omitempty"`
	Output  int64 `json:"output_tokens,omitempty"`
}

// take has the counts that n gives replace those of t, as Claude Code does.
func (t *tokens) take(n tokens) {
	for _, c := range []struct {
		to *int64
		n  int64
	}{{&t.Input, n.Input}, {&t.Written, n.Written}, {&t.Read, n.Read}, {&t.Output, n.Output}} {
		if c.n > 0 {
			*c.to = c.n
		}
	}
}

func (t tokens) request() int64 { return t.Input + t.Written + t.Read }

// ask gives the limit up, for the hub to ask again.
func (c *fill) ask(end int64) { c.Limit, c.Since = 0, end }

// shown is what the app gets of it: both numbers, or none.
func (c fill) shown() adapter.Context {
	if c.Used <= 0 || c.Limit <= 0 {
		return adapter.Context{}
	}
	return adapter.Context{Used: c.Used, Limit: c.Limit}
}

// measure takes a frame, and reports whether it changed what the app gets.
func (s *state) measure(end int64, typ string, f fields) bool {
	c, was := &s.Context, s.Context.shown()
	switch subtype := f.str("subtype"); {
	case adapter.Optional(f["parent_tool_use_id"]) != nil: // a subagent's, which has a context of its own
	case typ == "assistant":
		var m struct {
			Model string
			Usage tokens
		}
		if json.Unmarshal(f["message"], &m) != nil || m.Usage.request() <= 0 { // Claude Code's own words have no tokens
			break
		}
		by := word(m.Model)
		if c.By != "" && by != c.By { // another model can have another limit
			c.ask(end)
			c.Model = ""
		}
		c.By, c.Tokens = by, m.Usage
		c.Used = c.Tokens.request() + c.Tokens.Output
	case typ == "stream_event" && c.Used > 0 && bytes.Contains(f["event"], []byte(`"message_delta"`)):
		var e struct {
			Type  string
			Usage tokens
		}
		if json.Unmarshal(f["event"], &e) == nil && e.Type == "message_delta" { // the answer is whole
			c.Tokens.take(e.Usage)
			c.Used = c.Tokens.request() + c.Tokens.Output
		}
	case typ == "system" && subtype == "compact_boundary":
		c.Used = 0
	case typ == "conversation_reset":
		*c = fill{Since: end}
	case typ == "result" && f.str("local_command") != "": // maybe /model or /config
		c.ask(end)
	case typ == "control_response":
		var r, reply fields
		json.Unmarshal(f["response"], &r)
		json.Unmarshal(r["response"], &reply)
		c.reply(end, reply)
	}
	return c.shown() != was
}

// reply takes Claude Code's answer to a control request.
func (c *fill) reply(end int64, reply fields) {
	model := word(reply.str("model"))
	var window, threshold int64
	json.Unmarshal(reply["maxTokens"], &window)
	json.Unmarshal(reply["autoCompactThreshold"], &threshold)
	switch {
	case window > 0:
		if c.Model != "" && model != c.Model { // the tokens are the other model's
			c.Used = 0
		}
		c.Limit, c.Model = window, model
		if string(reply["isAutoCompactEnabled"]) == "true" && threshold > 0 {
			c.Limit = threshold
		}
	case model != "": // it uses another model now
		c.ask(end)
	}
}
