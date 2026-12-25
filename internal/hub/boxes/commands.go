package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// saveCommands saves which commands an agent's harness takes, as payload says.
func saveCommands(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	return changeOne(ctx, c, `INSERT OR REPLACE INTO agent_commands(box,agent,list)
		SELECT box,agent,coalesce(CAST(?3 AS TEXT)->'commands','[]') FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, payload)
}

// AgentCommands is what an agent's harness said last that it takes as commands, in
// its order. It is empty if the harness has said none.
//
// An agent that began under a hub from before agent_commands has no row until its
// list changes. Its answer to Initialize was saved with the names alone. Once no
// such agent runs any more, this can go, with SlashCommand's UnmarshalJSON.
func (m *Manager) AgentCommands(ctx context.Context, box, agent string) (list []claude.SlashCommand, err error) {
	var said string
	err = m.store.DB.QueryRowContext(ctx, `SELECT coalesce(c.list,
		(SELECT CAST(e.payload AS TEXT)->'commands' FROM box_requests r
			JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id
			WHERE r.box=d.box AND r.source='hub' AND r.request_key='init:'||d.job AND e.kind='control_ok'), '[]')
		FROM box_drivers d LEFT JOIN agent_commands c USING(box,agent) WHERE d.box=? AND d.agent=?`, box, agent).Scan(&said)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoAgent
	}
	if err == nil {
		err = json.Unmarshal([]byte(said), &list)
	}
	return list, err
}
