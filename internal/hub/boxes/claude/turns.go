package claude

import (
	"encoding/json"
	"slices"
	"strconv"
	"time"
)

// The flags the router acts on. Busy prompts go into the CLI's own queue only
// with lifecycle frames; Stop now cancels queued prompts only with the second.
const (
	FlagLifecycle    = "msg_lifecycle_v1"
	FlagCancelQueued = "interrupt_cancel_queued_v1"
)

// maxAdvert bounds the encoded advertisement kept in the state.
const maxAdvert = 16 << 10

// StopFlags reports cancellation support and whether the checkpoint
// is usable for a final interrupt. A damaged state permits close only.
func StopFlags(c Checkpoint, session, turn string) (cancelQueued, usable bool) {
	if c.Version == 0 && len(c.State) == 0 {
		return false, turn == ""
	}
	var d decoder
	if c.Version != StateVersion || len(c.State) > MaxState || json.Unmarshal(c.State, &d.state) != nil ||
		!d.valid(c.Stdout) || d.Session != session || d.turnKey() != turn {
		return false, false
	}
	return d.Init != nil && slices.Contains(d.Init.Flags, FlagCancelQueued), true
}

// turnState is what keying turns and telling startup from later needs.
type turnState struct {
	Opened bool      `json:"opened,omitempty"` // a turn has opened in this process
	Turn   *openTurn `json:"turn,omitempty"`
	Init   *advert   `json:"init,omitempty"` // this process's latest system/init
	// Claude Code reported a /clear, at this time in ms if it said so, and the next
	// system/init says which session it goes on with.
	Cleared   bool  `json:"cleared,omitempty"`
	ClearedAt int64 `json:"clearedAt,omitempty"`
}

type openTurn struct {
	Key   string `json:"key"`
	Start *int64 `json:"start"`          // where its opening frame starts on stdout, always saved
	Init  bool   `json:"init,omitempty"` // the turn has had its own system/init
}

// advert is what the latest system/init advertised, with the supported flags
// it listed, by their exact names.
type advert struct {
	Flags   []string `json:"flags,omitempty"`
	Model   string   `json:"model,omitempty"`
	Mode    string   `json:"mode,omitempty"`
	Version string   `json:"version,omitempty"`
}

// valid checks a saved turn against the stdout position saved with it: its
// opening frame was consumed before that position.
func (s turnState) valid(stdout int64) bool {
	if t := s.Turn; t != nil && (!s.Opened || t.Start == nil || *t.Start < 0 || *t.Start >= stdout ||
		!validUUID(t.Key) && t.Key != at(*t.Start)) || s.Init != nil && !s.Opened { // an init always opens a turn
		return false
	}
	if s.Init != nil {
		b, _ := json.Marshal(s.Init)
		for _, flag := range s.Init.Flags {
			if flag != FlagLifecycle && flag != FlagCancelQueued {
				return false
			}
		}
		return len(b) <= maxAdvert
	}
	return true
}

func at(start int64) string { return "at:" + strconv.FormatInt(start, 10) }

// turnFrame decodes the frames that open and close turns, and those that
// report a session, a reset or a mode, reading only each frame's own fields.
// It reports whether it took the frame. A fault or a session move with
// an oversized advertisement ends the batch with ok set to false.
func (d *decoder) turnFrame(start, end int64, typ string, f fields) (took, ok bool) {
	key := func(id string) string {
		if validUUID(id) {
			return id
		}
		return at(start)
	}
	switch subtype := f.str("subtype"); {
	case typ == "system" && subtype == "init":
		session := f.str("session_id")
		if !validUUID(session) {
			session = ""
		}
		a := &advert{Model: f.str("model"), Mode: f.str("permissionMode"), Version: f.str("claude_code_version")}
		for _, flag := range []string{FlagLifecycle, FlagCancelQueued} {
			if slices.Contains(f.strs("capabilities"), flag) {
				a.Flags = append(a.Flags, flag)
			}
		}
		if session != d.Session && !d.fits(a) {
			// A session move outranks the bound, so the box-wide guard sees it.
			d.observe(end, "session", d.turnKey(), "", session, map[string]any{"own": false})
			return true, false
		}
		about := map[string]any{"own": session == d.Session}
		if d.Cleared && session != "" && session != d.Session {
			about["moved"], about["at"], d.Session, d.out.Moved = true, d.ClearedAt, session, session
		}
		if !d.advertise(start, end, a) {
			return true, false
		}
		d.Cleared, d.ClearedAt = false, 0
		listed := f.strs("user_message_uuids") // "" holds the place of a damaged entry
		if d.Turn == nil {
			d.open(start, end, key(append(listed, "")[0]), "init")
		}
		d.Turn.Init = true
		d.observe(end, "session", d.Turn.Key, "", session, about)
		for _, id := range listed {
			if validUUID(id) {
				d.observe(end, "listed", d.Turn.Key, "", id, map[string]any{"list": "user_message_uuids"})
			}
		}
	case typ == "system" && subtype == "status" && f.str("permissionMode") != "":
		a := advert{}
		if d.Init != nil {
			a = *d.Init
		}
		if a.Mode = f.str("permissionMode"); !d.fits(&a) {
			d.fault(start, end, "advertisement")
			return true, false
		}
		if d.Init != nil { // no advertisement before the first system/init
			d.Init = &a
		}
		d.observe(end, "mode", d.turnKey(), "", "", map[string]any{"mode": f.str("permissionMode")})
	case typ == "command_lifecycle":
		if f.str("state") == "started" && d.Turn == nil {
			d.open(start, end, key(f.str("command_uuid")), "started")
		}
		d.receipt(end, f)
	case typ == "conversation_reset":
		prompt := f.str("user_message_uuid")
		if !validUUID(prompt) {
			prompt = ""
		}
		d.Cleared, d.ClearedAt = f.str("trigger") == "clear", 0
		if at, err := time.Parse(time.RFC3339, f.str("timestamp")); err == nil {
			d.ClearedAt = at.UnixMilli()
		}
		next := f.str("new_conversation_id")
		d.observe(end, "reset", d.turnKey(), "", prompt, map[string]any{"trigger": clip(f.str("trigger"), 64), "changed": validUUID(next) && next != d.Session})
	case typ == "result":
		var isError bool
		if raw, given := f["is_error"]; given && json.Unmarshal(raw, &isError) != nil {
			d.fault(start, end, "malformed")
			return true, false
		}
		fields := map[string]any{"subtype": clip(subtype, 64), "error": isError, "stop": clip(f.str("stop_reason"), 64),
			"terminal": clip(f.str("terminal_reason"), 64)}
		// A retry can succeed. Only the final API error tells the user the login failed.
		if isError == true && fields["terminal"] == "api_error" && string(f["api_error_status"]) == "401" {
			fields["reason"] = "login_rejected"
		}
		// Claude Code tells of work a stopped process left behind with a turn
		// of its own in which the model wasn't asked.
		var origin struct{ Kind string }
		json.Unmarshal(f["origin"], &origin)
		if string(f["num_turns"]) == "0" && origin.Kind == "task-notification" && !isError {
			fields["empty"] = true
		}
		if name := f.str("local_command"); name != "" { // no model was asked: Claude Code did what the message says
			fields["command"] = clip(name, 64)
			if Clears("/" + name) {
				fields["empty"] = true
			}
		}
		if d.Background != nil { // the turn waits for nothing any more, though an end was missed
			b := d.Background.ended(func(Task) bool { return true })
			b.Unlisted = false
			d.setBackground(b)
		}
		if n := d.Background; n != nil { // what goes on beside or after the turn
			fields["agents"], fields["commands"] = n.Agents, n.Commands
		}
		switch {
		case d.Turn != nil:
			d.observe(end, "result", d.Turn.Key, "", "", fields)
			d.Turn, d.Questions = nil, nil // a turn's result closes its questions
		case !d.Opened:
			d.observe(end, "startup", "", "", "", fields)
		default:
			d.observe(end, "orphan", "", "", "", fields)
		}
	default:
		return false, true
	}
	return true, true
}

func (d *decoder) fits(a *advert) bool {
	b, _ := json.Marshal(a)
	return len(b) <= maxAdvert
}

// advertise replaces the latest advertisement or reports a fault if too large.
func (d *decoder) advertise(start, end int64, a *advert) bool {
	if !d.fits(a) {
		d.fault(start, end, "advertisement")
		return false
	}
	d.Init = a
	return true
}

func (d *decoder) open(start, end int64, key, by string) {
	d.Turn, d.Opened = &openTurn{Key: key, Start: &start}, true
	d.observe(end, "turn", key, "", "", map[string]any{"by": by})
}

func (d *decoder) turnKey() string {
	if d.Turn == nil {
		return ""
	}
	return d.Turn.Key
}

// Suspends reports whether an observation is one the hub refuses, with the fault
// code Suspend records for its frame: a session move without a reported /clear,
// or output that can't be decoded. Every observation of that frame is refused.
func Suspends(o Observation) (string, bool) {
	var p struct {
		Own, Moved, Changed bool
		Code, Trigger       string
	}
	json.Unmarshal(o.Payload, &p)
	switch {
	case o.Kind == "reset" && p.Changed && p.Trigger != "clear":
		return "reset", true
	case o.Kind == "session" && o.Correlation == "":
		return "unknown_session", true
	case o.Kind == "session" && !p.Own && !p.Moved:
		return "session_change", true
	case o.Kind == "fault":
		return p.Code, true
	}
	return "", false
}
