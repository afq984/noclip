package boxes

// Work that was cut off (api.md, "Cut-off work"): a run that ended with a turn
// open, or whose last turn a Stop ended. The records keep both.

import (
	"context"
	"database/sql"
	"errors"

	"github.com/afq984/noclip/internal/hub/store"
)

// runBefore is what a run says of the ones before it: the run that it was
// resumed from, whether that one ended with a turn open, and whether a turn has
// ended in this one.
const runBefore = `SELECT coalesce(s.origin_job,''),s.origin_turn IS NOT NULL,
	EXISTS (SELECT 1 FROM box_events e WHERE e.box=s.box AND e.instance=s.instance AND e.process=s.process
		AND e.kind='result' AND e.decision='applied')
	FROM ` + starts + ` s WHERE s.box=?1 AND s.job=?2`

// stoppedTurn says that a Stop ended the last turn of run ?2: the run was asked to
// stop, and its last result is of a turn that was aborted and that no Interrupt of
// the user's was for. A Stop that comes while another write is under way sends no
// interrupt of its own, and Claude Code can still abort the turn as its input closes. Claude Code's result then has a
// terminal reason, Codex's a status. A turn that completed as the Stop came isn't
// one, and Codex mostly exits before it says anything, which leaves the turn open.
var stoppedTurn = `SELECT EXISTS (SELECT 1 FROM box_requests r INDEXED BY box_request_job WHERE r.box=?1 AND r.job=?2 AND r.kind='stop')
	AND coalesce((SELECT CASE WHEN json_valid(CAST(e.payload AS TEXT))
			THEN coalesce(CAST(e.payload AS TEXT)->>'terminal','') GLOB 'aborted*' OR CAST(e.payload AS TEXT)->>'status' IS 'interrupted' ELSE 0 END
			AND NOT EXISTS (SELECT 1 FROM box_requests r INDEXED BY box_request_job WHERE r.box=s.box AND r.job=s.job AND r.kind='interrupt'
				AND CASE WHEN ` + tookLate + ` THEN ` + hitTurn + `=e.turn ELSE r.turn=e.turn END)
		FROM box_starts s CROSS JOIN box_events e ON e.box=s.box AND e.instance=s.instance AND e.process=s.process AND e.stream='stdout'
		WHERE s.box=?1 AND s.job=?2 AND e.kind='result' AND e.decision='applied'
		ORDER BY e.end_offset DESC, e.ordinal DESC LIMIT 1),0)`

// cutBy says who ended run ?2, by what userStopped asks of a driver row and what
// makes a driver read as cut off by noclip.
const cutBy = `SELECT CASE
	WHEN EXISTS (SELECT 1 FROM box_starts s JOIN box_stream_ranges f USING(box,instance,process)
		WHERE s.box=d.box AND s.job=d.job AND f.kind='fault' AND f.reason GLOB 'auto:*') THEN 'noclip'
	WHEN ` + userStopped + ` THEN 'user' ELSE 'itself' END
	FROM (SELECT ?1 AS box,?2 AS job,NULL AS resume_job,NULL AS resume_turn,'ended' AS disposition) d`

// interrupted is who cut off the agent's last work, or "" where a turn has ended
// since or none was cut. It goes back past runs in which no turn ended.
func interrupted(ctx context.Context, db *store.Store, box, agent string) (string, error) {
	var job, resumeJob string
	var cut bool // the run that a Resume would go on with ended in a turn
	err := db.DB.QueryRowContext(ctx, `SELECT job,coalesce(resume_job,''),resume_turn IS NOT NULL
		FROM box_drivers WHERE box=? AND agent=?`, box, agent).Scan(&job, &resumeJob, &cut)
	if err != nil {
		return "", err
	}
	if cut {
		return who(ctx, db, box, resumeJob)
	}
	return cutBefore(ctx, db, box, job, false)
}

// cutBefore is who cut off the work before the run job, going back from it to the
// last run in which a turn ended of itself. What job itself did counts unless
// within says that the question is about what was before job's first message.
func cutBefore(ctx context.Context, db *store.Store, box, job string, within bool) (string, error) {
	for runs := 0; job != "" && runs < 100; runs++ {
		var before string
		var cut, ended, stopped bool
		if !within || runs > 0 {
			if err := db.DB.QueryRowContext(ctx, stoppedTurn, box, job).Scan(&stopped); err != nil {
				return "", err
			}
			if stopped {
				return who(ctx, db, box, job)
			}
		}
		switch err := db.DB.QueryRowContext(ctx, runBefore, box, job).Scan(&before, &cut, &ended); {
		case errors.Is(err, sql.ErrNoRows) || err == nil && ended && !(within && runs == 0):
			return "", nil
		case err != nil:
			return "", err
		case cut:
			return who(ctx, db, box, before)
		}
		job = before
	}
	return "", nil
}

// who is who ended the run job.
func who(ctx context.Context, db *store.Store, box, job string) (by string, err error) {
	return by, db.DB.QueryRowContext(ctx, cutBy, box, job).Scan(&by)
}
