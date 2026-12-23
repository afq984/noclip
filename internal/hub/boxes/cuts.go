package boxes

// A box, the host included, that stopped by itself (docs/design/api.md §4.3).

import (
	"context"

	"github.com/afq984/noclip/internal/hub/store"
)

// Cut is one run of a box that ended without a Stop.
type Cut struct {
	Box, Instance string
	Working       int // agents it cut off in the middle of a turn
}

// ReadCuts is the runs that ended without a Stop between from and to, in unix
// milliseconds, and that nothing has been done about: the user hasn't stopped
// the box since, and hasn't started or resumed an agent there.
func ReadCuts(ctx context.Context, db *store.Store, from, to int64) (out []Cut, err error) {
	if installed, err := hasTables(ctx, db); !installed {
		return nil, err
	}
	// A replaced program's box runs again at once; any other is still stopped.
	// The user's Stop renames the reason (forgetExit).
	rows, err := db.DB.QueryContext(ctx, `SELECT i.box,i.instance,
			(SELECT count(*) FROM box_starts s JOIN box_drivers d ON d.box=s.box AND d.job=s.job
				JOIN box_processes p ON p.box=s.box AND p.instance=s.instance AND p.process=s.process AND p.forget_state='kept'
				WHERE s.box=i.box AND s.instance=i.instance AND d.disposition='ended' AND d.resume_job=d.job AND d.resume_turn IS NOT NULL)
		FROM box_instances i JOIN boxes b ON b.id=i.box
		WHERE i.retired_reason IN ('exited','replacement') AND i.retired_at BETWEEN ?1 AND ?2
			AND (b.phase='stopped' OR b.phase='running' AND i.retired_reason='replacement')
			AND NOT EXISTS (SELECT 1 FROM box_starts s JOIN box_instances n USING(box,instance)
				WHERE s.box=i.box AND n.instance<>i.instance AND n.first_seen_at>=i.retired_at)`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Cut
		if err := rows.Scan(&c.Box, &c.Instance, &c.Working); err != nil {
			return nil, err
		}
		if c.Working > 0 {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}
