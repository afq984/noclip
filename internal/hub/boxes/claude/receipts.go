package claude

import (
	"encoding/json"
	"slices"
	"unicode/utf8"
)

// Bounds on what the control frames keep.
const (
	maxQuestion      = 1 << 20 // an encoded question, whose input the user must see
	maxOpenQuestions = 64      // questions tracked in the state; later ones are unanswerable
	maxToolUse       = 128
	maxName          = 256 // a command's name in an initialize summary
	maxReason        = 1 << 10
)

// exitPlan is the tool that asks the user to approve a plan.
const exitPlan = "ExitPlanMode"

// controlState is what matching an answer or a withdrawal to its question needs:
// the open turn's questions, one per request ID. A tool use ID is saved as bytes,
// which encode in at most 4/3 of their length, so 64 of them leave room in the
// state for the whole advertisement and standard error tail.
type controlState struct {
	Questions []openQuestion `json:"questions,omitempty"`
}

type openQuestion struct {
	Request string `json:"request"`
	ToolUse []byte `json:"toolUse"`
}

func (s controlState) valid(turn *openTurn) bool {
	if len(s.Questions) > maxOpenQuestions || len(s.Questions) > 0 && turn == nil {
		return false
	}
	for i, q := range s.Questions {
		if !validUUID(q.Request) || len(q.ToolUse) == 0 || len(q.ToolUse) > maxToolUse || !utf8.Valid(q.ToolUse) ||
			slices.ContainsFunc(s.Questions[:i], func(p openQuestion) bool { return p.Request == q.Request }) {
			return false
		}
	}
	return true
}

// summary is an observation's payload read from a frame's fields. A field
// the frame doesn't have is left out; one present with an unexpected type is
// named in "invalid", never read as empty, zero or false.
type summary map[string]any

func (p summary) invalid(key string) {
	list, _ := p["invalid"].([]string)
	p["invalid"] = append(list, key)
}

// kind is the JSON type of a present value by its first byte: '"', '[', '{',
// 't' or 'f' for a boolean, 'n' for null, and a digit or '-' for a number.
func kind(raw json.RawMessage) byte {
	if len(raw) == 0 {
		return 0
	}
	return raw[0]
}

// text keeps a string field, clipped to n bytes.
func (p summary) text(f fields, key string, n int) {
	if raw, ok := f[key]; ok && kind(raw) == '"' {
		p[key] = clip(f.str(key), n)
	} else if ok {
		p.invalid(key)
	}
}

// count keeps a list's length, or for cancelled, which a withdrawal's reply
// gives as a boolean, the boolean as it is.
func (p summary) count(f fields, key string) {
	switch raw, ok := f[key]; {
	case !ok:
	case kind(raw) == '[':
		p[key] = len(f.strs(key))
	case key == "cancelled" && (kind(raw) == 't' || kind(raw) == 'f'):
		p[key] = kind(raw) == 't'
	default:
		p.invalid(key)
	}
}

// entries keeps what read makes of each entry of a list, in order, while their
// encoding fits room; the entries not kept are counted in key+"Omitted": those
// it gives nil for, and every one after the first that doesn't fit.
func (p summary) entries(f fields, key string, room *int, read func(fields) any) {
	raw, ok := f[key]
	var entries []json.RawMessage
	if !ok {
		return
	}
	if kind(raw) != '[' || json.Unmarshal(raw, &entries) != nil {
		p.invalid(key)
		return
	}
	list, full := []any{}, false
	for _, e := range entries {
		var entry fields
		json.Unmarshal(e, &entry)
		kept := read(entry)
		if kept == nil {
			continue
		}
		b, _ := json.Marshal(kept)
		if full = full || len(b)+1 > *room; full {
			continue
		}
		*room -= len(b) + 1
		list = append(list, kept)
	}
	if p[key] = list; len(entries) > len(list) {
		p[key+"Omitted"] = len(entries) - len(list)
	}
}

// commandName is a command's name, or nil for a damaged one or one over maxName.
func commandName(f fields) any {
	if name := f.str("name"); name != "" && len(name) <= maxName {
		return name
	}
	return nil
}

// receipt reports a command_lifecycle frame for the prompt it names, by its
// command_uuid; the frame's own uuid names only the frame.
func (d *decoder) receipt(end int64, f fields) {
	p := summary{}
	p.text(f, "state", 32)
	id, session := f.str("command_uuid"), f.str("session_id")
	if _, ok := f["command_uuid"]; ok && !validUUID(id) {
		p.invalid("command_uuid")
	}
	if validUUID(session) {
		p["session"] = session
	} else if _, ok := f["session_id"]; ok {
		p.invalid("session_id")
	}
	if !validUUID(id) {
		id = ""
	}
	d.observe(end, "receipt", d.turnKey(), "", id, p)
}

// permission reports whether a request asks the user to allow a tool. The
// agent's own questions to the user carry requires_user_interaction, and are
// known by name too, in case a version leaves the mark out. One with a damaged
// mark is taken for a request for permission: refused, it can't wait for good.
// A request of another kind, or with a damaged name, is none.
func permission(r fields) bool {
	needs, given := r["requires_user_interaction"]
	switch r.str("tool_name") {
	case "", askUser, exitPlan:
		return false
	}
	return r.str("subtype") == "can_use_tool" && (!given || string(needs) != "true")
}

// controlFrame decodes control responses, requests and their withdrawal.
func (d *decoder) controlFrame(end int64, typ string, f fields) {
	switch typ {
	case "control_response":
		var r, inner, account fields
		json.Unmarshal(f["response"], &r)
		json.Unmarshal(r["response"], &inner)
		// A small summary: the account's kind, counts for lists, whose entries
		// follow one per observation, and the models and commands that fit in the
		// room the rest of the observation leaves.
		p, id := summary{}, clip(r.str("request_id"), 128)
		p.text(r, "subtype", 32)
		p.text(r, "error", 256)
		// Claude Code prints the answer that it took for a question, and nothing for
		// one that it ignored: a later one, or one after the question was withdrawn.
		if i := slices.IndexFunc(d.Questions, func(q openQuestion) bool { return q.Request == id }); i >= 0 && d.Turn != nil {
			d.observe(end, "answer", d.Turn.Key, id, string(d.Questions[i].ToolUse), p)
			d.Questions = slices.Delete(d.Questions, i, i+1)
			return
		}
		p.text(inner, "session_state", 64)
		for _, key := range []string{"cancelled", "still_queued"} {
			p.count(inner, key)
		}
		if model := word(inner.str("model")); model != "" { // which it changed to
			p["model"] = model
		}
		if raw, ok := inner["applied"]; ok {
			p["applied"] = readApplied(raw)
		}
		if raw, ok := inner["account"]; ok && (kind(raw) != '{' || json.Unmarshal(raw, &account) != nil) {
			p.invalid("account")
		} else if ok { // what kind of account, never whose
			kinds := summary{}
			for _, key := range []string{"apiProvider", "apiKeySource", "tokenSource", "subscriptionType"} {
				kinds.text(account, key, 64)
			}
			p["account"] = kinds
		}
		payload, _ := json.Marshal(p)
		rest, _ := json.Marshal(Observation{end, 0, "control", "", "", id, payload})
		room := maxPayload - len(rest) - 128 // the lists' keys, omitted counts and invalid names
		models := min(room, maxModels)
		room -= models
		p.entries(inner, "models", &models, readModel)
		room += models
		p.entries(inner, "commands", &room, commandName)
		d.observe(end, "control", "", "", id, p)
		for _, key := range []string{"cancelled", "still_queued"} {
			for _, id := range inner.strs(key) {
				if validUUID(id) {
					d.observe(end, "listed", "", "", id, map[string]any{"list": key})
				}
			}
		}
	case "control_request":
		var r fields
		json.Unmarshal(f["request"], &r)
		id, toolUse := f.str("request_id"), r.str("tool_use_id")
		p := summary{}
		p.text(r, "tool_name", 256)
		if input, ok := r["input"]; ok {
			p["input"] = input
		}
		// Whether it needs the user is kept only as the frame says it; a
		// request that says it otherwise is damaged, so unanswerable.
		needs, given := r["requires_user_interaction"]
		if given {
			p["needsUser"] = kind(needs) == 't'
		}
		open := slices.ContainsFunc(d.Questions, func(q openQuestion) bool { return q.Request == id })
		// A request for permission is never an open question: noclip refuses it.
		// It can come between turns too, from a subagent in the background.
		if permission(r) && validUUID(id) && !open {
			p := summary{"tool_name": clip(r.str("tool_name"), 256)}
			p.text(r, "decision_reason", maxReason)
			d.observe(end, "permission", d.turnKey(), id, clip(toolUse, maxToolUse), p)
			return
		}
		if r.str("subtype") == "can_use_tool" && d.Turn != nil && validUUID(id) && !open && toolUse != "" &&
			len(toolUse) <= maxToolUse && len(d.Questions) < maxOpenQuestions && (!given || kind(needs) == 't' || kind(needs) == 'f') &&
			d.observeWithin(maxQuestion, end, "question", d.Turn.Key, id, toolUse, p) {
			d.Questions = append(d.Questions, openQuestion{id, []byte(toolUse)})
			return
		}
		q := summary{}
		q.text(r, "subtype", 64)
		if open { // a repeat of an open request leaves the open one as it is
			q["repeat"] = true
		}
		d.observe(end, "request", d.turnKey(), "", clip(id, 128), q)
	case "control_cancel_request":
		id, turn, toolUse := f.str("request_id"), "", ""
		if i := slices.IndexFunc(d.Questions, func(q openQuestion) bool { return q.Request == id }); i >= 0 && d.Turn != nil {
			turn, toolUse = d.Turn.Key, string(d.Questions[i].ToolUse)
			d.Questions = slices.Delete(d.Questions, i, i+1)
		}
		if !validUUID(id) {
			id = ""
		}
		d.observe(end, "withdrawn", turn, id, toolUse, map[string]any{})
	}
}
