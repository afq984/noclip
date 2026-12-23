package claude

import (
	"context"
	"time"

	"github.com/afq984/noclip/internal/transcript"
)

// Last is what the end of a session's file says its agent did last: the tool of
// the last turn, the first line of what it last wrote, when the file's last row
// was written, and when each tool call there was, by its ID. read is as for
// Window.Next, and folder as for ActivityOf.
func Last(ctx context.Context, folder string, read func(off, n int64) (Range, error)) (a Activity, at time.Time, calls map[string]time.Time, err error) {
	w, err := Window{}.Next(ctx, read)
	if err != nil {
		return a, at, nil, err
	}
	calls = map[string]time.Time{}
	for _, row := range w.Rows {
		for _, e := range row.Events {
			if e.TS.After(at) {
				at = e.TS
			}
			switch {
			case e.User != nil && e.User.Source == "prompt":
				a.Step = ""
			case e.Text != nil:
				if line := transcript.FirstLine(e.Text.Text); line != "" {
					a.Reply = line
				}
			case e.Call != nil:
				a.Step = step(e.Call, folder)
				if !e.TS.IsZero() {
					calls[e.Call.CallID] = e.TS
				}
			}
		}
	}
	return a, at, calls, nil
}
