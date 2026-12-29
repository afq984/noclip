package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// codexView is a Codex agent's conversation on the host, whose files the hub reads itself.
type codexView struct {
	*codex.View
	said func(context.Context) (codex.Said, error)
}

func (v *codexView) Refresh(ctx context.Context, _ rangeReader) (waiting, unfinished bool, err error) {
	said, err := v.said(ctx) // first, so that the file has what asked
	if err == nil {
		waiting, unfinished, err = v.View.Refresh(ctx, said)
	}
	return waiting, unfinished, viewError(err)
}

// saidOf is what a Codex agent said to noclip that its conversation shows.
func (m *Manager) saidOf(ctx context.Context, k viewKey) (said codex.Said, err error) {
	if said.Asked, err = m.askedOf(ctx, k); err != nil {
		return said, err
	}
	if said.Begun, err = m.begunBy(ctx, k); err != nil {
		return said, err
	}
	said.Top, err = m.leftOutOf(ctx, k)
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

// leftOutOf says that Codex didn't use the settings of a new agent's folder, or is nil. A Resume
// says nothing of its own.
func (m *Manager) leftOutOf(ctx context.Context, k viewKey) (n *transcript.Notice, err error) {
	var payload []byte
	var folder string
	err = m.store.DB.QueryRowContext(ctx, `SELECT e.payload,coalesce(s.folder,'') FROM `+starts+` s JOIN box_events e INDEXED BY box_event_turn USING(box,instance,process)
		WHERE s.box=? AND s.agent=? AND s.harness='codex' AND s.operation='create' AND e.kind='leftOut' AND e.decision='applied'
		ORDER BY e.end_offset LIMIT 1`, k.box, k.agent).Scan(&payload, &folder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil || json.Unmarshal(payload, &n) != nil || n == nil || n.LeftOut == nil {
		return nil, err
	}
	// Codex reads the settings of the agent's folder and of those above it. A line break in a
	// folder's name can make its warning seem to name another.
	n.LeftOut.Folders = slices.DeleteFunc(n.LeftOut.Folders, func(named string) bool {
		of, ok := strings.CutSuffix(named, "/.codex")
		return !ok || of != folder && !strings.HasPrefix(folder, of+"/")
	})
	if len(n.LeftOut.Folders) == 0 {
		return nil, nil
	}
	return n, nil
}

func (v *codexView) Older(ctx context.Context, gen string, id int64, _ rangeReader) ([]conv.Entry, bool, error) {
	out, fromStart, err := v.View.Older(ctx, gen, id)
	return out, fromStart, viewError(err)
}

func (v *codexView) OlderEntry(ctx context.Context, gen string, id int64, _ rangeReader) (conv.Entry, error) {
	e, err := v.View.OlderEntry(ctx, gen, id)
	return e, viewError(err)
}

// viewError has the errors that readers know, those of a Claude Code conversation.
func viewError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, agy.ErrNotReady):
		return claude.ErrNoFile
	case errors.Is(err, codex.ErrGone), errors.Is(err, agy.ErrReplaced):
		return claude.ErrReplaced
	case errors.Is(err, codex.ErrReplaced):
		return claude.ErrOtherFile
	}
	return err
}
