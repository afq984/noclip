package boxes

// Runs that go on in another session, as Claude Code does on /clear.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

// moveSession saves that a run went on in the session to. The one it had is over:
// another agent may take it, and the run's next one goes on from the new one. said is
// the payload of the event that tells of it, with the time of the /clear. Without one,
// or with one to come, it's now.
func moveSession(ctx context.Context, c *sql.Conn, k child, from, to string, said []byte) error {
	var p struct{ At int64 }
	json.Unmarshal(said, &p)
	at := time.Now().UnixMilli()
	if p.At > 0 {
		at = min(at, p.At)
	}
	if err := changeOne(ctx, c, `UPDATE box_starts SET session=?4 WHERE box=?1 AND job=?2 AND session=?3`,
		k.Box, k.Job, from, to); err != nil {
		return err
	}
	if err := changeOne(ctx, c, `UPDATE box_drivers SET session=?4 WHERE box=?1 AND job=?2 AND session=?3 AND disposition='live'`,
		k.Box, k.Job, from, to); err != nil {
		return err
	}
	return changeOne(ctx, c, `INSERT INTO agent_moves(box,job,n,session,before,at)
		SELECT ?1,?2,count(*),?4,?3,?5 FROM agent_moves WHERE box=?1 AND job=?2`, k.Box, k.Job, from, to, at)
}

// Before is the session that an agent had before it went on in this one, and when it
// did in ms, or "" if it began there.
func Before(ctx context.Context, db *store.Store, box, session string) (before string, at int64, err error) {
	err = db.DB.QueryRowContext(ctx, "SELECT before,at FROM agent_moves WHERE box=? AND session=? ORDER BY at DESC LIMIT 1",
		box, session).Scan(&before, &at)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return before, at, err
}

// clears says whether a message is a /clear. Only Claude Code has one: to Codex it's text.
func (w input) clears() bool {
	return w.LineVersion == claude.LineVersion && claude.Clears(claude.LineText(w.Body))
}

// clearOrName saves of a message, as it goes to the agent, that it is a /clear: those
// after it wait until its turn is over. The first other one with words of the user's own after
// a move gives the agent its name, as the app names an agent after its first message, and
// stays with the move as that conversation's words. An agent that another one started keeps
// the name it was given.
func clearOrName(ctx context.Context, c *sql.Conn, w input) error {
	if w.clears() { // it may go again, if the box didn't take it
		_, err := c.ExecContext(ctx, "INSERT OR IGNORE INTO agent_clears(box,hub_id) VALUES(?,?)", w.Box, w.HubID)
		return err
	}
	words := withoutNote(w.heldText())
	err := c.QueryRowContext(ctx, "SELECT words FROM send_comments WHERE box=? AND source=? AND request_key=?", w.Box, w.Source, w.Key).Scan(&words)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	name := agentwire.FirstWords(words)
	// "/model big" says nothing of the work, and the next message can. "/tmp/x is full" does.
	first, _, _ := strings.Cut(name, " ")
	if !strings.HasPrefix(w.Key, "send/") || strings.Contains(w.Source, ":") || name == "" || strings.LastIndex(first, "/") == 0 {
		return nil
	}
	moved, err := c.ExecContext(ctx, `UPDATE agent_moves AS m SET named=1,words=?3 FROM box_drivers d JOIN box_starts s USING(box,agent,harness)
		WHERE d.box=?1 AND d.job=?2 AND m.box=?1 AND m.job=s.job AND m.session=d.session AND m.named=0`, w.Box, w.Job, name)
	if err != nil {
		return err
	}
	if n, err := moved.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = c.ExecContext(ctx, `UPDATE box_drivers SET name=?3 WHERE box=?1 AND job=?2
		AND EXISTS (SELECT 1 FROM `+starts+` WHERE box=?1 AND job=?2 AND starter='owner')`, w.Box, w.Job, name)
	return err
}
