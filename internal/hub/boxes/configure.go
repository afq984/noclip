package boxes

// The app's agent.configure: another model or effort for an agent that runs. The
// user's choices are kept for its next run, as Claude Code forgets them.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	open, k, err := m.asks(ctx, q.Box, q.Agent)
	if err != nil {
		return AgentModels{}, err
	}
	if k.Job != q.Run {
		return AgentModels{}, AgentState("run_changed")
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
	// Not before the change is answered: Claude Code may answer a later question first.
	if err := open.put(ctx, k, ofHub("settings"), ""); err != nil {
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

// choose saves what the user chose, with the request w for it.
func choose(ctx context.Context, c *sql.Conn, w input, to string) error {
	return changeOne(ctx, c, `INSERT INTO agent_choices(box,agent,kind,request,value)
		SELECT box,agent,?3,?4,?5 FROM box_starts WHERE box=?1 AND job=?2`, w.Box, w.Job, w.Kind, w.HubID, to)
}

// chosen is the model or the effort that the user chose last for an agent: "" for
// none, or if a message changed it and the harness hasn't said to what. What the
// harness refused, or never got, is no choice.
func chosen(ctx context.Context, db *store.Store, box, agent, kind string) (value string, err error) {
	err = db.DB.QueryRowContext(ctx, `SELECT value FROM agent_choices c WHERE box=? AND agent=? AND kind=?
		AND NOT EXISTS (SELECT 1 FROM box_events INDEXED BY box_event_match
			WHERE box=c.box AND matched_hub_id=c.request AND kind='control_error')
		AND NOT EXISTS (SELECT 1 FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
			WHERE r.box=c.box AND r.hub_id=c.request AND i.outcome='notWritten')
		ORDER BY request DESC LIMIT 1`, box, agent, kind).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// changedBy keeps that a message was a /model or an /effort, which is a choice of
// the user's too.
func changedBy(ctx context.Context, c *sql.Conn, k child, command string) error {
	_, err := c.ExecContext(ctx, `INSERT OR IGNORE INTO agent_choices(box,agent,kind,request,value)
		SELECT box,agent,?3,(SELECT coalesce(max(hub_id),0) FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.kind='message'),''
		FROM box_starts s WHERE box=?1 AND job=?2`, k.Box, k.Job, command)
	return err
}

// changedTo completes that with what the answer to a later question, id, says. A
// message that changed nothing, as "/model" alone, was no choice.
func changedTo(ctx context.Context, c *sql.Conn, k child, kind string, id int64, was, now string) error {
	do := "UPDATE agent_choices SET value=?5"
	if was == now {
		do = "DELETE FROM agent_choices"
	}
	_, err := c.ExecContext(ctx, do+` WHERE box=?1 AND agent=(SELECT agent FROM box_starts WHERE box=?1 AND job=?2)
		AND kind=?3 AND request<?4 AND value='' AND ?5<>''`, k.Box, k.Job, kind, id, now)
	return err
}
