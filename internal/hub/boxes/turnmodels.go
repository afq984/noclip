package boxes

// The model and the effort of an agent whose harness changes them only with a turn, as Codex. What
// the user picks waits in turn_models, and the next message that begins a turn names it.

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// modelUse is a model and an effort, which is empty where the harness named none.
type modelUse struct{ Model, Effort string }

// turnModel is a row of turn_models.
type turnModel struct {
	now         modelUse
	next, named *modelUse
	level       string
}

func readTurnModel(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, box, agent string) (t turnModel, found bool, err error) {
	var next, named [2]sql.NullString
	err = db.QueryRowContext(ctx, "SELECT model,effort,next_model,next_effort,named_model,named_effort,level FROM turn_models WHERE box=? AND agent=?", box, agent).
		Scan(&t.now.Model, &t.now.Effort, &next[0], &next[1], &named[0], &named[1], &t.level)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	if next[0].Valid {
		t.next = &modelUse{next[0].String, next[1].String}
	}
	if named[0].Valid {
		t.named = &modelUse{named[0].String, named[1].String}
	}
	return t, err == nil, err
}

// save leaves alone what a message named, unless forget says that no answer to it can come any more.
func (t turnModel) save(ctx context.Context, c *sql.Conn, box, agent string, forget bool) error {
	var model, effort any
	if t.next != nil {
		model, effort = t.next.Model, t.next.Effort
	}
	return changeOne(ctx, c, `INSERT INTO turn_models(box,agent,model,effort,next_model,next_effort,level,request) VALUES(?1,?2,?3,?4,?5,?6,?7,0)
		ON CONFLICT DO UPDATE SET model=?3,effort=?4,next_model=?5,next_effort=?6,level=?7,
			named_model=iif(?8,NULL,named_model),named_effort=iif(?8,NULL,named_effort)`,
		box, agent, t.now.Model, t.now.Effort, model, effort, t.level, forget)
}

// sessionUses saves what the harness said that the agent uses, in its answer to a start or a
// Resume. What it says at a Resume and wasn't in use before is either what the user picked, which it
// had taken although the hub never heard so, or was set elsewhere since, as in a terminal. Then
// that is newer than a pick that waits.
func sessionUses(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var said modelUse
	if json.Unmarshal(payload, &said); said.Model == "" {
		return nil
	}
	var agent, level string
	var request int64
	if err := c.QueryRowContext(ctx, `SELECT agent,coalesce((SELECT value FROM agent_choices c WHERE (c.box,c.agent,c.kind,c.request)=(s.box,s.agent,'effort',0)),''),
		(SELECT max(hub_id) FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.source='hub') FROM box_starts s WHERE box=? AND job=?`,
		k.Box, k.Job).Scan(&agent, &level, &request); err != nil {
		return err
	}
	t, found, err := readTurnModel(ctx, c, k.Box, agent)
	if err != nil {
		return err
	}
	had := t.next != nil && *t.next == said
	switch {
	case !found:
		t.level = level
	case t.now == said, t.now.Model == "" && !had: // nothing newer, as far as anyone can tell
	default:
		if !had {
			t.level = said.Effort
		}
		t.next = nil
		if err := tookBoth(ctx, c, k, request, said); err != nil {
			return err
		}
	}
	t.now = said
	return t.save(ctx, c, k.Box, agent, true)
}

// tookBoth saves a model and its effort as the user's choice, together: an agent that this one
// starts gets the two.
func tookBoth(ctx context.Context, c *sql.Conn, k child, request int64, use modelUse) error {
	if err := taken(ctx, c, k, "model", request, use.Model); err != nil {
		return err
	}
	return taken(ctx, c, k, "effort", request, use.Effort)
}

// ofAgent picks an agent's row by its run, ?2, in the box ?1.
const ofAgent = ` WHERE box=?1 AND agent=(SELECT agent FROM box_starts WHERE box=?1 AND job=?2)`

// forTurn is what the message w, which begins a turn, has to name: the pick that waits, or nothing.
func forTurn(ctx context.Context, c *sql.Conn, w input) (use modelUse, err error) {
	err = c.QueryRowContext(ctx, `UPDATE turn_models SET request=?3,named_model=next_model,named_effort=next_effort`+ofAgent+`
		RETURNING coalesce(named_model,''),coalesce(named_effort,'')`, w.Box, w.Job, w.HubID).Scan(&use.Model, &use.Effort)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return use, err
}

// namedNothing forgets what a message named that wasn't written, or that the harness declined.
func namedNothing(ctx context.Context, c *sql.Conn, box, job string, request int64) error {
	_, err := c.ExecContext(ctx, "UPDATE turn_models SET named_model=NULL,named_effort=NULL"+ofAgent+" AND request=?3", box, job, request)
	return err
}

// turnBegan saves that the agent uses what a message named, as the harness began a turn with it, or
// with no turn, that it didn't. A pick made since the message went waits on.
func turnBegan(ctx context.Context, c *sql.Conn, k child, request int64, turn string) error {
	if turn == "" {
		return namedNothing(ctx, c, k.Box, k.Job, request)
	}
	const isNamed = "(next_model,next_effort)=(named_model,named_effort)"
	var use modelUse
	err := c.QueryRowContext(ctx, `UPDATE turn_models SET model=named_model,effort=named_effort,named_model=NULL,named_effort=NULL,
		next_model=iif(`+isNamed+`,NULL,next_model),next_effort=iif(`+isNamed+`,NULL,next_effort)`+ofAgent+`
		AND request=?3 AND named_model IS NOT NULL RETURNING model,effort`, k.Box, k.Job, request).Scan(&use.Model, &use.Effort)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return tookBoth(ctx, c, k, request, use)
}

// pickedSince says whether an agent's process has begun to use a pick after a place in its
// output. What it said before of its context was of another model, or maybe only of another
// effort.
const pickedSince = `SELECT count(*)>0 FROM box_events e INDEXED BY box_event_match JOIN box_starts s USING(box,instance,process)
	WHERE e.box=?1 AND e.matched_hub_id=(SELECT c.request FROM agent_choices c WHERE c.box=?1 AND c.agent=?2 AND c.kind='model' ORDER BY c.took DESC LIMIT 1)
	AND s.job=?3 AND e.kind='receipt' AND e.end_offset>?4`

// goesWith is the effort that another model gets where only that is picked: the one that the user
// picked last, if it has that, or its own default. One without a default goes on with the effort in
// use. "" says that the user has to pick one.
func goesWith(m claude.Model, level, inUse string) string {
	switch {
	case slices.Contains(m.Efforts, level):
		return level
	case m.Usual != "":
		return m.Usual
	case slices.Contains(m.Efforts, inUse):
		return inUse
	}
	return ""
}

func listedModel(list []claude.Model, value string) (claude.Model, bool) {
	i := slices.IndexFunc(list, func(m claude.Model) bool { return m.Value == value })
	if i < 0 {
		return claude.Model{}, false
	}
	return list[i], true
}

// pickForTurn has the next turn of an agent begin with what the user picks. Picking what is in use
// takes back a pick that waits.
func (m *Manager) pickForTurn(ctx context.Context, q AgentChoice, harness string) error {
	list, err := records{m.store}.offered(ctx, q.Box, harness)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	err = m.store.Tx(ctx, func(c *sql.Conn) error {
		t, _, err := readTurnModel(ctx, c, q.Box, q.Agent)
		if err != nil {
			return err
		}
		from := t.now
		if t.next != nil {
			from = *t.next
		}
		to := modelUse{cmp.Or(q.Model, from.Model), q.Effort}
		m, ok := listedModel(list, to.Model)
		levels := len(m.Efforts) > 0
		switch {
		case q.Effort != "":
			t.level = q.Effort
		case to.Model == t.now.Model: // as it's in use, whatever was picked with another
			to.Effort = cmp.Or(t.now.Effort, m.Usual)
		case levels:
			was, _ := listedModel(list, from.Model)
			to.Effort = goesWith(m, t.level, cmp.Or(from.Effort, was.Usual))
		default: // the harness keeps the one it has
			to.Effort = from.Effort
		}
		t.next = &to
		// What a message on its way named may be in use by now.
		if t.named == nil && to.Model == t.now.Model && to.Effort == cmp.Or(t.now.Effort, m.Usual) {
			t.next = nil
		} else if !ok || (levels || q.Effort != "") && !slices.Contains(m.Efforts, to.Effort) {
			return fmt.Errorf("%w: model %q, effort %q", ErrNoModels, to.Model, to.Effort)
		}
		return t.save(ctx, c, q.Box, q.Agent, false)
	})
	if err != nil && !errors.Is(err, ErrNoModels) {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	if err == nil && m.agents.Changed != nil {
		m.agents.Changed(AgentRun{Box: q.Box, Agent: q.Agent, Run: q.Run})
	}
	return err
}

// turnModels is what such an agent uses and what waits, in the words of its harness's list.
func (r records) turnModels(ctx context.Context, box, agent, harness string) (AgentModels, error) {
	list, err := r.offered(ctx, box, harness)
	if err != nil {
		return AgentModels{}, err
	}
	t, _, err := readTurnModel(ctx, r.db.DB, box, agent)
	if err != nil {
		return AgentModels{}, err
	}
	words := func(use modelUse) (value string, said hub.ModelUse) {
		switch m, ok := listedModel(list, use.Model); {
		case !ok:
			return "", hub.ModelUse(use)
		case len(m.Efforts) == 0:
			return m.Value, hub.ModelUse{Model: m.Name}
		default:
			return m.Value, hub.ModelUse{Model: m.Name, Effort: cmp.Or(use.Effort, m.Usual)}
		}
	}
	a := AgentModels{Models: list}
	value, now := words(t.now)
	a.Value, a.Name, a.Effort = value, now.Model, now.Effort
	if t.next != nil {
		value, next := words(*t.next)
		a.Value, a.Next = value, &next
	}
	return a, nil
}
