package boxes

import (
	"context"
	"database/sql"
	"errors"

	"github.com/afq984/noclip/internal/agentwire"
)

// ShownName is, in SQL, what the agent of the box_drivers row d is called: the
// name it was given since its start, else the one it has from its start.
const ShownName = "coalesce((SELECT n.name FROM agent_names n WHERE n.box=d.box AND n.agent=d.agent),d.name)"

// Who gave an agent its name.
const (
	ByUser  = "user"
	ByAgent = "agent"
)

var (
	// ErrBadName refuses a name that isn't a line of at most agentwire.MaxName.
	ErrBadName = errors.New("that can't be an agent's name")
	// ErrUsersName refuses an agent's name for one that the user has named.
	ErrUsersName = errors.New("the user chose this agent's name")
)

// Rename names an agent, running or not. An empty name, which only the user
// gives, takes the given one away: the agent has the name from its start again.
// An agent can't change a name that the user gave. Whatever shows the name
// reads it anew, and saying the same again changes nothing.
func (m *Manager) Rename(ctx context.Context, box, agent, name, by string) error {
	if name == "" && by != ByUser || name != "" && !agentwire.ValidName(name) {
		return ErrBadName
	}
	changed := false
	err := m.store.Tx(ctx, func(c *sql.Conn) error {
		var was, who string
		err := c.QueryRowContext(ctx, `SELECT coalesce(n.name,''),coalesce(n.by,'') FROM box_drivers d
			LEFT JOIN agent_names n USING(box,agent) WHERE d.box=? AND d.agent=?`, box, agent).Scan(&was, &who)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNoAgent
		case err != nil:
			return err
		case who == ByUser && by != ByUser:
			return ErrUsersName
		case name == was && (name == "" || by == who):
			return nil
		}
		changed = true
		if name == "" {
			_, err = c.ExecContext(ctx, "DELETE FROM agent_names WHERE box=? AND agent=?", box, agent)
			return err
		}
		_, err = c.ExecContext(ctx, `INSERT INTO agent_names(box,agent,name,by) VALUES(?,?,?,?)
			ON CONFLICT(box,agent) DO UPDATE SET name=excluded.name,by=excluded.by`, box, agent, name, by)
		return err
	})
	if err == nil && changed && m.agents.Changed != nil {
		m.agents.Changed(AgentRun{Box: box, Agent: agent})
	}
	return err
}
