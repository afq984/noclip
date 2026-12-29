package boxes

import (
	"context"
	"database/sql"
	"errors"
)

// isRemoved is, in SQL, whether the user removed the agent of the box_drivers row d from the list
// since its latest run began.
const isRemoved = "EXISTS (SELECT 1 FROM agent_removals v WHERE (v.box,v.agent,v.job)=(d.box,d.agent,d.job))"

// SetRemoved takes an agent that has ended from the app's list, or puts it back. Nothing of it is
// deleted: it's in History and works as before. run is the one that the user saw, so that an agent
// that runs again meanwhile stays. Saying the same again changes nothing.
func (m *Manager) SetRemoved(ctx context.Context, box, agent, run string, removed bool) error {
	changed, running := false, false
	err := m.store.Tx(ctx, func(c *sql.Conn) error {
		var latest string
		var ended, was bool
		err := c.QueryRowContext(ctx, "SELECT d.job,d.disposition='ended',"+isRemoved+" FROM box_drivers d WHERE d.box=? AND d.agent=?", box, agent).
			Scan(&latest, &ended, &was)
		switch running = !ended; {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNoAgent
		case err != nil:
			return err
		case latest != run:
			return AgentState("run_changed")
		case running || was == removed:
			return nil
		}
		changed = true
		if !removed {
			_, err = c.ExecContext(ctx, "DELETE FROM agent_removals WHERE box=? AND agent=?", box, agent)
			return err
		}
		_, err = c.ExecContext(ctx, `INSERT INTO agent_removals(box,agent,job) VALUES(?,?,?)
			ON CONFLICT(box,agent) DO UPDATE SET job=excluded.job`, box, agent, run)
		return err
	})
	if err != nil {
		return err
	}
	if running {
		a, err := readAgent(ctx, m.store, box, agent)
		if err != nil {
			return err
		}
		return AgentState(a.Driver.State)
	}
	if changed && m.agents.Changed != nil {
		m.agents.Changed(AgentRun{Box: box, Agent: agent, Run: run})
	}
	return nil
}
