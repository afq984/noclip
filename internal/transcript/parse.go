package transcript

import (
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
