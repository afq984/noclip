package claude

import (
	"encoding/json"
	"errors"
	"slices"
)

const (
	// MaxQueued bounds the bytes of prompts the CLI may hold unstarted, the
	// candidate's included, each line with its LF.
	MaxQueued = 16 << 20
	// PayloadVersion is the form of the observation payloads Decode emits.
	// The router stores it with each event.
	PayloadVersion = 1
)

// ErrQueue reports a dispatch snapshot that can't be judged: a damaged or
// unsupported checkpoint, a session or turn the state disagrees with, or an
// event of another payload version or not a JSON object.
var ErrQueue = errors.New("claude: unusable dispatch snapshot")

// told is what the CLI said of a written line: that it's queued, and that it no
// longer waits. A line that was released once stays so.
func (w WrittenPrompt) told() (acknowledged, released bool, err error) {
	for _, e := range w.Events {
		var f fields
		if e.Version != PayloadVersion || json.Unmarshal(e.Payload, &f) != nil || f == nil {
			return false, false, ErrQueue
		}
		fact := f.str("state")
		if e.Kind == "listed" {
			fact = f.str("list")
		}
		switch e.Kind + " " + fact {
		case "receipt queued":
			acknowledged = true
		case "receipt started", "receipt cancelled", "receipt refused", "receipt discarded", "listed cancelled":
			released = true
		case "listed user_message_uuids":
			released = released || e.Result // only this entry's own turn's result
		}
		if e.Kind != "receipt" && e.Kind != "listed" {
			return false, false, ErrQueue
		}
	}
	if w.LineBytes <= 0 {
		return false, false, ErrQueue
	}
	return acknowledged, released, nil
}

// Released reports whether a written line takes no more room in the queue. Later
// snapshots needn't have it: its records can't change Eligible's answer any more.
func (w WrittenPrompt) Released() bool {
	_, released, err := w.told()
	return err == nil && released
}

// Eligible judges whether the head prompt may be written now, from the
// records' snapshot alone. A written line counts against MaxQueued, once,
// until a receipt says it started, was cancelled, refused or discarded, an
// interrupt reply names it cancelled, or the serial fallback releases it: an
// init's user_message_uuids naming it, with that turn's result. Facts in any
// order and repeated release a line once; a state or list it doesn't know
// confers nothing. With a turn open or any line outstanding, it needs this
// process's latest init to advertise msg_lifecycle_v1, an open turn to have had
// its own init, and every outstanding line to have been queued. Without those
// a prompt goes only when idle with nothing outstanding. So does a /clear in any
// case, and what follows one waits until its own turn is over: Claude Code may
// otherwise take that into the conversation before it. It reads each event once,
// so its cost grows linearly with the job's written lines.
func Eligible(q Queue) (bool, error) {
	var s state
	switch {
	case q.Stdout < 0 || q.Stderr < 0:
		return false, ErrQueue
	case q.Version == 0 && len(q.State) == 0 && validUUID(q.Session):
		s.Session = q.Session
	case q.Version != StateVersion || len(q.State) > MaxState || json.Unmarshal(q.State, &s) != nil ||
		!s.valid(q.Stdout) || s.Session != q.Session:
		return false, ErrQueue
	}
	if open := (&decoder{state: s}).turnKey(); q.Turn != open || q.CandidateBytes <= 0 {
		return false, ErrQueue
	}
	// Room left under MaxQueued; a line past it marks the snapshot over
	// without adding, so no length can wrap the sum.
	room, over, outstanding, queued := max(MaxQueued-q.CandidateBytes, 0), q.CandidateBytes > MaxQueued, false, true
	for _, w := range q.Written {
		acknowledged, released, err := w.told()
		if err != nil {
			return false, err
		}
		if !released {
			over, outstanding, queued = over || w.LineBytes > room, true, queued && acknowledged
			room -= min(w.LineBytes, room)
		}
	}
	if over {
		return false, nil
	}
	if s.Turn == nil && !outstanding {
		return true, nil
	}
	if q.Clears || q.Cleared && (outstanding || s.Turn.Key == q.Written[len(q.Written)-1].LineID) {
		return false, nil
	}
	lifecycle := s.Init != nil && slices.Contains(s.Init.Flags, FlagLifecycle)
	return lifecycle && (s.Turn == nil || s.Turn.Init) && queued, nil
}
