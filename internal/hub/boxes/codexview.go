package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	threads "github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
)

var threadView = viewHooks{
	newView: func(c *convs, k viewKey, user, session, _ string) view {
		thread := codex.NewView(c.place(k.box, user), session)
		thread.Now = c.clock.Now
		return &codexView{thread, func(ctx context.Context) (codex.Said, error) {
			return c.m.saidOf(ctx, k)
		}}
	},
	find: threads.FindSession,
	hasRecord: func(ctx context.Context, place ops.Place, session string) (bool, error) {
		return filed(ctx, codex.Filed, place, session)
	},
	last: func(ctx context.Context, place ops.Place, folder, session string) (adapter.Activity, time.Time, map[string]time.Time, error) {
		entries, err := codex.Recent(ctx, place, session)
		what, at, calls := lastIn(entries, folder)
		return what, at, calls, codexViewError(err)
	},
	bind: true,
	frame: func(l adapter.Live) frameAction {
		return frameAction{
			added: l.Type == "item/completed",
			read:  l.Type == "item/started" || l.Type == "item/completed",
			over:  l.Type == "turn/completed",
		}
	},
}

// codexView is a Codex agent's conversation.
type codexView struct {
	*codex.View
	said func(context.Context) (codex.Said, error)
}

func (v *codexView) Refresh(ctx context.Context, _ rangeReader) (waiting, unfinished bool, err error) {
	said, err := v.said(ctx) // first, so that the file has what asked
	if err == nil {
		waiting, unfinished, err = v.View.Refresh(ctx, said)
	}
	return waiting, unfinished, codexViewError(err)
}

// saidOf is what a Codex agent said to noclip that its conversation shows.
func (m *Manager) saidOf(ctx context.Context, k viewKey) (said codex.Said, err error) {
	if said.Asked, err = m.askedOf(ctx, k); err != nil {
		return said, err
	}
	said.Begun, err = m.begunBy(ctx, k)
	return said, err
}

// refusedOf are the requests of a box's agent, of one harness, that noclip refused.
const refusedOf = `SELECT e.payload FROM box_starts s JOIN box_events e USING(box,instance,process)
	WHERE s.box=? AND s.agent=? AND s.harness=? AND e.stream='stdout' AND e.kind='permission' AND e.decision<>'refused'
	AND EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.source='hub'
		AND r.request_key>'refuse:'||s.job||':' AND r.request_key<'refuse:'||s.job||':~') -- most agents ask nothing
	ORDER BY s.process,e.end_offset,e.ordinal`

// askedOf is all that a Codex agent asked and noclip refused, in the order asked.
func (m *Manager) askedOf(ctx context.Context, k viewKey) (all []codex.Asked, err error) {
	rows, err := m.store.DB.QueryContext(ctx, refusedOf, k.box, k.agent, "codex")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload []byte
		var a codex.Asked
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		json.Unmarshal(payload, &a) // a damaged one asked nothing
		all = append(all, a)
	}
	return all, rows.Err()
}

func (v *codexView) Older(ctx context.Context, gen string, id int64, _ rangeReader) ([]conv.Entry, bool, error) {
	out, fromStart, err := v.View.Older(ctx, gen, id)
	return out, fromStart, codexViewError(err)
}

func (v *codexView) OlderEntry(ctx context.Context, gen string, id int64, _ rangeReader) (conv.Entry, error) {
	e, err := v.View.OlderEntry(ctx, gen, id)
	return e, codexViewError(err)
}

// codexViewError is err as the shared adapter errors that readers know.
func codexViewError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return adapter.ErrNoFile
	case errors.Is(err, codex.ErrGone):
		return adapter.ErrReplaced
	case errors.Is(err, codex.ErrReplaced):
		return adapter.ErrOtherFile
	}
	return err
}
