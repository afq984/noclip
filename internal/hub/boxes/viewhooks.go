package boxes

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// viewHooks are what the hub does with the conversations of one harness.
type viewHooks struct {
	newView func(c *convs, k viewKey, user, session, run string) view
	find    func(home, session string) (string, error)
	frame   func(adapter.Live) frameAction
	// hasRecord says whether a session has a file with something in it.
	hasRecord func(ctx context.Context, place ops.Place, session string) (bool, error)
	// last is adapter.Last of the end of a session's file.
	last func(ctx context.Context, place ops.Place, folder, session string) (adapter.Activity, time.Time, map[string]time.Time, error)
	// bind says that a view needs the session ID before it can take even its first live frame.
	bind, nameSubagents bool
	// fileFirst says that the file has a text as soon as it comes live, and can change without
	// a frame or a new size. So the view is of one run, and is read often: as its NextRead says,
	// and every two seconds while someone looks. Frames can go, as nothing is lost with them.
	fileFirst bool
}

type frameAction struct {
	added, read, prompt, over, moved bool
}

// unknown is for a conversation until its record says whose it is, and with bind, of which session.
var unknown = viewHooks{
	newView: func(*convs, viewKey, string, string, string) view { return noView{} },
	find:    func(string, string) (string, error) { return "", os.ErrNotExist },
	frame:   func(adapter.Live) frameAction { return frameAction{} },
}

// noView has nothing and keeps nothing. Its file is never read.
type noView struct{}

func (noView) Live(any, adapter.Live) bool { return false }
func (noView) Ended(any)                   {}
func (noView) Held() int                   { return 0 }

func (noView) Since(int64) (conv.Update, int64) {
	return conv.Update{State: conv.Empty, Whole: true}, 0
}

func (noView) Before(string, int64) ([]conv.Entry, bool, bool) { return nil, false, false }
func (noView) Entry(string, int64) (conv.Entry, bool)          { return conv.Entry{}, false }

func (noView) Refresh(context.Context, rangeReader) (waiting, unfinished bool, err error) {
	return false, false, adapter.ErrNoFile
}

func (noView) Older(context.Context, string, int64, rangeReader) ([]conv.Entry, bool, error) {
	return nil, false, adapter.ErrReplaced
}

func (noView) OlderEntry(context.Context, string, int64, rangeReader) (conv.Entry, error) {
	return conv.Entry{}, adapter.ErrReplaced
}

// filed asks f whether a session has a file, where a missing one is an error.
func filed(ctx context.Context, f ops.Func[string, bool], place ops.Place, session string) (bool, error) {
	found, err := f.At(ctx, place, session)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return found, err
}

// lastIn is adapter.Last of entries.
func lastIn(entries []conv.Entry, folder string) (adapter.Activity, time.Time, map[string]time.Time) {
	var events []transcript.Event
	for _, e := range entries {
		events = append(events, e.Events...)
	}
	return adapter.Last(events, folder)
}
