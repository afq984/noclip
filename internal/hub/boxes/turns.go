package boxes

// What the pushes about a box's agent ask of the records (docs/design/api.md §4.3).

import (
	"context"
	"database/sql"
	"errors"

	"github.com/afq984/noclip/internal/hub/store"
)

// Turns is what the records say of how an agent's turns went.
type Turns struct {
	// UserResults counts the results of turns that took in a message of the
	// user's, over all the agent's runs.
	UserResults int
	// Last is how the run's latest ended turn did: "done", "failed", or
	// "interrupted" when the user's Interrupt or Stop ended it. "done" if it has none.
	Last string
	// Stopped says that the run was asked to stop, or to interrupt a turn that
	// has no result.
	Stopped bool
	// EndedWithBox says that the run's box stopped, or its program was
	// replaced, which is no news about this agent in particular.
	EndedWithBox bool
}

// fromUser picks the box_requests r that are a message of the user's: neither an
// agent's nor noclip's own.
const fromUser = `r.kind='message' AND r.source NOT LIKE 'agent:%' AND r.source NOT LIKE 'noclip:%'`

// ReadTurns reads how the turns of box's agent went, whose latest run is job.
func ReadTurns(ctx context.Context, db *store.Store, box, agent, job string) (t Turns, err error) {
	// A turn takes a message in by opening with it, or later, as a receipt or
	// the harness's list of the turn's messages says.
	err = db.DB.QueryRowContext(ctx, `SELECT count(*) FROM box_starts s
		JOIN box_events e INDEXED BY box_event_turn ON e.box=s.box AND e.instance=s.instance AND e.process=s.process AND e.kind='result' AND e.decision='applied'
		WHERE s.box=?1 AND s.agent=?2 AND (EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.line_id=e.turn AND `+fromUser+`)
			OR EXISTS (SELECT 1 FROM box_requests r JOIN box_events v INDEXED BY box_event_match ON v.box=r.box AND v.matched_hub_id=r.hub_id
				WHERE r.box=s.box AND r.job=s.job AND `+fromUser+` AND v.instance=e.instance AND v.process=e.process AND v.turn=e.turn
				AND (v.kind='listed' OR v.kind='receipt' AND CAST(v.payload AS TEXT)->>'state'='started')))`,
		box, agent).Scan(&t.UserResults)
	if err != nil {
		return t, err
	}
	// An Interrupt of a turn that ended since says nothing of the run's end.
	if err = db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests r WHERE r.box=? AND r.job=? AND (r.kind IN ('stop','drain')
		OR r.kind='interrupt' AND NOT EXISTS (SELECT 1 FROM box_starts s JOIN box_events e INDEXED BY box_event_turn
			ON e.box=s.box AND e.instance=s.instance AND e.process=s.process AND e.kind='result' AND e.turn=r.turn AND e.decision='applied'
			WHERE s.box=r.box AND s.job=r.job)))`, box, job).Scan(&t.Stopped); err != nil {
		return t, err
	}
	if err = db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_starts s JOIN box_instances i USING(box,instance)
		WHERE s.box=? AND s.job=? AND i.retired_at IS NOT NULL)`, box, job).Scan(&t.EndedWithBox); err != nil {
		return t, err
	}
	var ok, interrupted bool
	err = db.DB.QueryRowContext(ctx, `SELECT
			coalesce(CAST(e.payload AS TEXT)->>'subtype'='success' AND NOT CAST(e.payload AS TEXT)->>'error',0),
			EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.kind='interrupt' AND r.turn=e.turn)
		FROM box_starts s
		JOIN box_events e INDEXED BY box_event_turn ON e.box=s.box AND e.instance=s.instance AND e.process=s.process AND e.kind='result' AND e.decision='applied'
		WHERE s.box=? AND s.job=? ORDER BY e.end_offset DESC LIMIT 1`, box, job).Scan(&ok, &interrupted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		t.Last, err = "done", nil
	case err != nil:
	case interrupted || !ok && t.Stopped:
		t.Last = "interrupted"
	case !ok:
		t.Last = "failed"
	default:
		t.Last = "done"
	}
	return t, err
}
