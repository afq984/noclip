package claude

import (
	"context"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
)

// Last is adapter.Last of the end of a session's file. read is as for Window.Next.
func Last(ctx context.Context, folder string, read func(off, n int64) (Range, error)) (a Activity, at time.Time, calls map[string]time.Time, err error) {
	w, err := Window{}.Next(ctx, read)
	if err != nil {
		return a, at, nil, err
	}
	var events []transcript.Event
	for _, row := range w.Rows {
		events = append(events, row.Events...)
	}
	a, at, calls = adapter.Last(events, folder)
	return a, at, calls, nil
}
