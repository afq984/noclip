package transcript

import (
	"log"
	"runtime/debug"
	"sync/atomic"
	"time"
)

type Context struct {
	Off      int64
	Subagent bool
	// PromptHash preserves payload whitespace while removing paste envelopes.
	PromptHash bool
}
type Parser func(*Value, Context) []Event

func Stamp(events []Event, v *Value, off int64) []Event {
	ts, _ := time.Parse(time.RFC3339Nano, v.Get("timestamp").String())
	for i := range events {
		events[i].ID = EventID{off, i}
		if events[i].TS.IsZero() {
			events[i].TS = ts
		}
	}
	return events
}

// When Guard last logged, as Unix nanoseconds.
var guardLogged atomic.Int64

// Guard is deferred by a Parser. A row that panics it becomes one row saying so,
// where the panic would end the hub: a box writes its own session files.
func Guard(events *[]Event, v *Value, off int64) {
	if recover() == nil {
		return
	}
	// Once a minute: a session file is read again each time it grows, and a box
	// could fill the log with such rows. The stack and not the panic's value:
	// nothing of a conversation is logged.
	if last, now := guardLogged.Load(), time.Now().UnixNano(); now-last >= int64(time.Minute) && guardLogged.CompareAndSwap(last, now) {
		log.Printf("transcript: a row could not be read\n%s", debug.Stack())
	}
	*events = Stamp([]Event{{Kind: "unknown", Unknown: &Unknown{Type: "unreadable-row"}}}, v, off)
}
