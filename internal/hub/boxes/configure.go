package boxes

// The app's agent.configure: another model or effort for an agent that runs. The
// user's choices are kept for its next run, as Claude Code forgets them.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

// AgentChoice is what the app asks: have the run it saw of an agent use a model,
// an effort, or both. An empty one stays as it is.
type AgentChoice struct {
	Device, Key, Box, Agent, Run string
	Model, Effort                string
}

// NotTaken is why an agent's harness refused a request, in its own words.
type NotTaken string

func (e NotTaken) Error() string { return "the harness refused: " + string(e) }

// ConfigureAgent has an agent use what the user chose, and returns what it uses
// then. The same device and key change it once. ErrUnknown means that the harness
// didn't answer, and may still do it.
func (m *Manager) ConfigureAgent(ctx context.Context, q AgentChoice) (AgentModels, error) {
	open, k, harness, err := m.asks(ctx, q.Box, q.Agent)
	if err != nil {
		return AgentModels{}, err
	}
	if k.Job != q.Run {
		return AgentModels{}, AgentState("run_changed")
	}
	if report(harness).ModelNextTurn {
		if err := m.pickForTurn(ctx, q, harness); err != nil {
			return AgentModels{}, err
		}
		return records{m.store}.turnModels(ctx, q.Box, q.Agent, harness)
	}
	had, err := readModels(ctx, m.store, k.Box, k.Job)
	if err != nil {
		return AgentModels{}, fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	if !had.offers(q.Model, q.Effort) {
		return AgentModels{}, fmt.Errorf("%w: model %q, effort %q", ErrNoModels, q.Model, q.Effort)
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	for _, c := range [][2]string{{"model", q.Model}, {"effort", q.Effort}} {
		if c[1] == "" {
			continue
		}
		ask := request{Source: q.Device, Key: "configure/" + q.Key + "/" + c[0], Kind: c[0]}
		if err := open.put(ctx, k, ask, c[1]); err != nil {
			return AgentModels{}, err
		}
	}
	if err := (records{m.store}).settled(ctx, k); err != nil {
		return AgentModels{}, err
	}
	return readModels(ctx, m.store, k.Box, k.Job)
}

// offers says whether the harness listed a model, if one is named, and an effort
// for it, or for the model in use. Claude Code itself takes any word.
func (a AgentModels) offers(model, effort string) bool {
	i := slices.IndexFunc(a.Models, func(m claude.Model) bool { return m.Value == cmp.Or(model, a.Value) })
	return i >= 0 && (effort == "" || slices.Contains(a.Models[i].Efforts, effort))
}

// choose saves what the user asks for with the request w. It's no choice until
// the harness has taken it.
func choose(ctx context.Context, c *sql.Conn, w input, kind, to string) error {
	return changeOne(ctx, c, `INSERT INTO agent_choices(box,agent,kind,request,value)
		SELECT box,agent,?3,?4,?5 FROM box_starts WHERE box=?1 AND job=?2`, w.Box, w.Job, kind, w.HubID, to)
}

// taken saves that a harness has taken a request as its last. value is what it uses
// then, for a message that doesn't say what it chooses.
func taken(ctx context.Context, c *sql.Conn, k child, kind string, request int64, value string) error {
	_, err := c.ExecContext(ctx, `INSERT INTO agent_choices(box,agent,kind,request,value,took)
		SELECT box,agent,?3,?4,?5,(SELECT coalesce(max(took),0)+1 FROM agent_choices c WHERE (c.box,c.agent)=(s.box,s.agent))
		FROM box_starts s WHERE box=?1 AND job=?2 ON CONFLICT DO UPDATE SET took=excluded.took`, k.Box, k.Job, kind, request, value)
	return err
}

// chooseFirst saves what the user chose for a new agent. No request of the agent's
// has the ID 0, so whatever is taken later replaces it.
func chooseFirst(ctx context.Context, c *sql.Conn, s start) error {
	_, err := c.ExecContext(ctx, `INSERT INTO agent_choices(box,agent,kind,request,value,took)
		SELECT ?1,?2,column1,0,column2,0 FROM (VALUES('model',?3),('effort',?4)) WHERE column2<>''`,
		s.Box, s.Agent, s.Requested.Model, s.Requested.Effort)
	return err
}

// chosen is the model or the effort that the user chose last for an agent and its
// harness took, or "".
func chosen(ctx context.Context, db *store.Store, box, agent, kind string) (value string, err error) {
	err = db.DB.QueryRowContext(ctx, `SELECT value FROM agent_choices WHERE box=? AND agent=? AND kind=? AND took IS NOT NULL
		ORDER BY took DESC LIMIT 1`, box, agent, kind).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

var modelMessage = regexp.MustCompile(`^/model\s+(\S+)\s*$`)

// namedModel is the model that a message chooses, if it takes effect, or "". Claude
// Code only tells the ID of the model in use, and "opusplan" is two.
func namedModel(text string) string {
	if m := modelMessage.FindStringSubmatch(text); m != nil && claude.Word(m[1]) {
		return m[1]
	}
	return ""
}
