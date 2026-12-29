package boxes

// The pages that the hub reads from a session's file on its own computer: of an
// earlier conversation, or of a subagent. What the records say of a host agent's
// messages is on them as on the agent's own page.

import (
	"context"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

type blobURLs struct{}

// WithBlobURLs has url give the address of each attached file on the pages that
// are read with the context.
func WithBlobURLs(ctx context.Context, url func(blob string) string) context.Context {
	return context.WithValue(ctx, blobURLs{}, url)
}

// MarkFile is what history.Computer.Mark takes. The rows of a page come one at a
// time and share one limit on looking for files. Once the records couldn't be
// read, the page's other rows don't wait for them too.
func (m *Manager) MarkFile(ctx context.Context, f history.File) (mark func([]transcript.Event) []transcript.Event, done func()) {
	link, linked := m.Linker(ctx)
	asking, stop := context.WithCancel(ctx)
	url, _ := ctx.Value(blobURLs{}).(func(string) string)
	known := map[string]promptRecord{}
	return func(events []transcript.Event) []transcript.Event {
		if !f.Subagent { // none of whose messages is the user's, as the app knows
			row := []conv.Entry{{Events: events}}
			if m.markAgentsWithin(asking, viewKey{box: launch.HostID}, row, known) != nil {
				stop()
			}
			if key, err := transcript.ParseKey(f.Key); err == nil {
				m.markPresented(asking, viewKey{box: launch.HostID}, key, row)
			}
			events = row[0].Events
		}
		var texts []*transcript.Text
		for _, e := range events {
			if e.Text != nil {
				texts = append(texts, e.Text)
			}
			if e.User != nil && url != nil {
				for i := range e.User.Files {
					e.User.Files[i].URL = url(e.User.Files[i].Blob)
				}
			}
		}
		if len(texts) > 0 {
			link(f.Folder(), f.Home, texts)
		}
		return events
	}, func() { stop(); linked() }
}
