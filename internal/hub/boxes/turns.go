package boxes

// What the pushes about a box's agent ask of the records (docs/design/api.md §4.3).

import (
	"context"

	"github.com/afq984/noclip/internal/hub/store"
)

// Turns is what the records say of how an agent's turns went.
type Turns struct {
	// User says that one of the run's latest n ended turns took in a message of
	// the user's, or an answer.
	User bool
	// Succeeded says that one of those n turns ended well.
	Succeeded bool
	// OpenUser says that the run's open turn has taken in a message of the user's.
	OpenUser bool
	// Last is how the run's latest ended turn did: "done", "failed",
	// "interrupted" when the user's Interrupt or Stop ended it, or "asked" when
	// it ended with a question. "done" if it has none.
	Last string
	// Stopped says that the run was asked to stop, or to interrupt a turn that
	// has no result.
	Stopped bool
	// EndedWithBox says that the run's box stopped, or its program was
	// replaced, which is no news about this agent in particular.
	EndedWithBox bool
}

// fromUser picks the box_requests r that are a message or an answer of the user's:
// neither an agent's nor noclip's own.
const fromUser = `r.kind IN ('message','answer') AND r.source NOT LIKE 'agent:%' AND r.source NOT LIKE 'noclip:%'`

// tookUsers says that the turn named turn, of the start s, took in a message of the
// user's, or an answer. A turn takes a message in by opening with it, or later, as
// a receipt or the harness's list of the turn's messages says. Superseded
// prompts belong to the same turn up to the next applied result.
func tookUsers(turn, end string) string {
	return `(EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.line_id=` + turn + ` AND ` + fromUser + `)
		OR EXISTS (SELECT 1 FROM box_events v INDEXED BY box_event_turn
			CROSS JOIN box_requests r ON r.box=v.box AND r.hub_id=v.matched_hub_id
			WHERE v.box=s.box AND v.instance=s.instance AND v.process=s.process AND v.kind IN ('listed','receipt','answer') AND v.turn=` + turn + ` AND v.decision='applied'
			AND (v.kind<>'receipt' OR CAST(v.payload AS TEXT)->>'state'='started') AND r.job=s.job AND ` + fromUser + `)
		OR EXISTS (SELECT 1 FROM box_events v CROSS JOIN box_requests r ON r.box=v.box AND r.hub_id=v.matched_hub_id
		WHERE (v.box,v.instance,v.process,v.stream)=(s.box,s.instance,s.process,'stdout')
		AND v.end_offset<` + end + ` AND v.end_offset>coalesce((SELECT b.end_offset FROM box_events b
		WHERE (b.box,b.instance,b.process,b.stream)=(s.box,s.instance,s.process,'stdout')
		AND b.end_offset<` + end + ` AND b.kind='result' AND b.decision='applied' ORDER BY b.end_offset DESC LIMIT 1),0)
		AND v.kind='result' AND v.decision='recorded' AND ` + fromUser + `))`
}

// latestResults reads a run's results from the end of its output, so that the
// cost is that of the results asked for, however long the run. An Interrupt that
// the harness took after the turn it names had ended is that of the turn it did
// end, as hitTurn says. Claude Code's results have a subtype, the others' a status.
// One of Antigravity's names the question that the turn ended with.
var latestResults = `SELECT
		coalesce(CAST(e.payload AS TEXT)->>'subtype'='success' AND NOT CAST(e.payload AS TEXT)->>'error',
			CAST(e.payload AS TEXT)->>'status'='completed',0),
		coalesce(CAST(e.payload AS TEXT)->>'stopReason'='cancelled',
		EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.kind='interrupt'
			AND CASE WHEN ` + tookLate + ` THEN ` + hitTurn + `=e.turn ELSE r.turn=e.turn END)),
		` + tookUsers("e.turn", "e.end_offset") + `,
		coalesce(CAST(e.payload AS TEXT)->>'question','')<>''
	FROM box_starts s CROSS JOIN box_events e ON e.box=s.box AND e.instance=s.instance AND e.process=s.process AND e.stream='stdout'
	WHERE s.box=? AND s.job=? AND e.kind='result' AND e.decision='applied'
	ORDER BY e.end_offset DESC, e.ordinal DESC LIMIT ?`

var openTurnOfUser = `SELECT EXISTS (SELECT 1 FROM box_drivers d JOIN box_starts s USING(box,job)
	WHERE d.box=? AND d.job=? AND d.turn IS NOT NULL AND ` + tookUsers("d.turn", "9223372036854775807") + `)`

// ReadTurns reads how the turns of box's run job went, n of them new to the
// caller. Turns of an earlier run are not read.
func ReadTurns(ctx context.Context, db *store.Store, box, job string, n int64) (t Turns, err error) {
	if err = db.DB.QueryRowContext(ctx, openTurnOfUser, box, job).Scan(&t.OpenUser); err != nil {
		return t, err
	}
	// An Interrupt of a turn that ended since says nothing of the run's end.
	if err = db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests r WHERE r.box=? AND r.job=? AND (r.kind IN ('stop','drain')
		OR r.kind='interrupt' AND NOT EXISTS (SELECT 1 FROM box_inputs i WHERE i.box=r.box AND i.source=r.source
			AND i.request_key=r.request_key AND i.outcome='notWritten')
		AND NOT EXISTS (SELECT 1 FROM box_starts s JOIN box_events e INDEXED BY box_event_turn
			ON e.box=s.box AND e.instance=s.instance AND e.process=s.process AND e.kind='result' AND e.turn=r.turn AND e.decision='applied'
			WHERE s.box=r.box AND s.job=r.job)))`, box, job).Scan(&t.Stopped); err != nil {
		return t, err
	}
	if err = db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_starts s JOIN box_instances i USING(box,instance)
		WHERE s.box=? AND s.job=? AND i.retired_at IS NOT NULL)`, box, job).Scan(&t.EndedWithBox); err != nil {
		return t, err
	}
	rows, err := db.DB.QueryContext(ctx, latestResults, box, job, max(n, 1))
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for i := int64(0); rows.Next(); i++ {
		var ok, interrupted, user, asked bool
		if err := rows.Scan(&ok, &interrupted, &user, &asked); err != nil {
			return t, err
		}
		if i == 0 {
			switch {
			case interrupted || !ok && t.Stopped:
				t.Last = "interrupted"
			case !ok:
				t.Last = "failed"
			case asked:
				t.Last = "asked"
			}
		}
		t.User = t.User || user && i < n
		t.Succeeded = t.Succeeded || ok && !interrupted && i < n
	}
	if t.Last == "" {
		t.Last = "done"
	}
	return t, rows.Err()
}
