package transcript

import (
	"log"
	"runtime/debug"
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

// Guard is deferred by a Parser. A row that panics it becomes one row saying so,
// where the panic would end the hub: a box writes its own session files.
func Guard(events *[]Event, v *Value, off int64) {
	if recover() == nil {
		return
	}
	// The stack and not the panic's value: nothing of a conversation is logged.
	log.Printf("transcript: a row could not be read\n%s", debug.Stack())
	*events = Stamp([]Event{{Kind: "unknown", Unknown: &Unknown{Type: "unreadable-row"}}}, v, off)
}
