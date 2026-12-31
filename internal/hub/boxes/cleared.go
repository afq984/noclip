package boxes

// The conversations that agents left behind at a /clear (api.md, "After a /clear").

import (
	"context"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

// Past is a conversation that an agent of a box left behind at a /clear, and when.
type Past struct {
	Box, Agent, Session string
	At                  int64
	// Said says that something was written to the conversation. Else it holds only the /clear
	// that began it, which is no more than a step back to the one before.
	Said bool
	// Words are the conversation's own first words, or "" where they aren't known. Of the one
	// an agent began with, they're the name that the user's start gave the agent, which the app
	// makes of the first message: an agent that another one started was given its name. Of a
	// later one, they were kept when the user first wrote in it.
	Words string
}

// clearedQuery reads every /clear of the boxes other than Host, whose conversations are read in
// the box. said says that something was written to the agent since the one before it, or that it
// took the session over. born says that a /clear began the session, and so is in its file: with
// neither, the session has no file.
//
// The k-th move is taken to be the k-th /clear's. That is certain where the counts are equal,
// as each move has its row in agent_clears. A row may have moved nothing: a command of the
// user's own with such a name, or a /clear that a Stop cut off. Then the pairs aren't known,
// and all of the agent's are said: one too many is better than one hidden.
const clearedQuery = `WITH moves AS (
		SELECT m.box,s.agent,m.before,m.at,row_number() OVER (PARTITION BY m.box,s.agent ORDER BY m.at,m.job,m.n) AS k,
			lag(m.words) OVER (PARTITION BY m.box,s.agent ORDER BY m.at,m.job,m.n) AS words,
			count(*) OVER (PARTITION BY m.box,s.agent) AS n
		FROM agent_moves m JOIN box_starts s USING(box,job) WHERE m.box<>?1 AND s.harness='claude'),
	clears AS (
		SELECT c.box,s.agent,c.hub_id,row_number() OVER (PARTITION BY c.box,s.agent ORDER BY c.hub_id) AS k
		FROM agent_clears c JOIN box_requests r USING(box,hub_id) JOIN box_starts s USING(box,job))
	SELECT m.box,m.agent,m.before,m.at,
		m.n<>(SELECT count(*) FROM clears c WHERE c.box=m.box AND c.agent=m.agent)
		OR m.k=1 AND EXISTS (SELECT 1 FROM box_starts a WHERE a.box=m.box AND a.agent=m.agent AND a.operation='attach')
		OR EXISTS (SELECT 1 FROM box_starts s JOIN box_requests r USING(box,job)
			WHERE s.box=m.box AND s.agent=m.agent AND r.kind='message' AND r.state='dispatched'
			AND NOT EXISTS (SELECT 1 FROM clears c WHERE c.box=r.box AND c.hub_id=r.hub_id)
			AND r.hub_id>coalesce((SELECT hub_id FROM clears c WHERE c.box=m.box AND c.agent=m.agent AND c.k=m.k-1),0)
			AND r.hub_id<coalesce((SELECT hub_id FROM clears c WHERE c.box=m.box AND c.agent=m.agent AND c.k=m.k),9223372036854775807)) AS said,
		m.k>1 AS born,
		CASE WHEN m.k=1 THEN coalesce((SELECT requested_name FROM box_starts a WHERE a.box=m.box AND a.agent=m.agent
			AND a.operation='create' AND a.starter='owner'),'') ELSE coalesce(m.words,'') END AS words
	FROM moves m ORDER BY m.at,m.box,m.agent,m.k`

// Cleared lists what agents of boxes, but not of Host, left behind at a /clear and has a
// file to read. Host's are files of this computer.
func Cleared(ctx context.Context, db *store.Store) ([]Past, error) {
	return clearedBut(ctx, db, launch.HostID)
}

func clearedBut(ctx context.Context, db *store.Store, except string) (out []Past, err error) {
	rows, err := db.DB.QueryContext(ctx, clearedQuery, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Past
		var born bool
		if err := rows.Scan(&p.Box, &p.Agent, &p.Session, &p.At, &p.Said, &born, &p.Words); err != nil {
			return nil, err
		}
		if claude.Clears(p.Words) { // a start with a /clear: no conversation begins with it
			p.Words = ""
		}
		if p.Said || born {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}
