package boxes

// Runs that go on in another session, as Claude Code does on /clear.

import (
	"context"
	"database/sql"
)

// moveSession saves that a run went on in the session to. The one it had is over:
// another agent may take it, and the run's next one goes on from the new one.
func moveSession(ctx context.Context, c *sql.Conn, k child, from, to string) error {
	if err := changeOne(ctx, c, `UPDATE box_starts SET session=?4 WHERE box=?1 AND job=?2 AND session=?3`,
		k.Box, k.Job, from, to); err != nil {
		return err
	}
	if err := changeOne(ctx, c, `UPDATE box_drivers SET session=?4 WHERE box=?1 AND job=?2 AND session=?3 AND disposition='live'`,
		k.Box, k.Job, from, to); err != nil {
		return err
	}
	return changeOne(ctx, c, `INSERT INTO agent_moves(box,job,n,session,before)
		SELECT ?1,?2,count(*),?4,?3 FROM agent_moves WHERE box=?1 AND job=?2`, k.Box, k.Job, from, to)
}
