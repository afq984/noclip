package boxes

// The model and the effort of an agent whose harness changes them only with a turn. What the user
// picks waits in turn_models. Codex's next message that begins a turn names it. Antigravity is told
// on its own, before that message goes (tellModel), and again in each new process.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// modelUse is a model and an effort, which is empty where the harness named none.
type modelUse struct{ Model, Effort string }

// turnModel is a row of turn_models.
type turnModel struct {
	now         modelUse
	next, named *modelUse
	level       string
}

func readTurnModel(ctx context.Context, db rowReader, box, agent string) (t turnModel, found bool, err error) {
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
// that is newer than a pick that waits. Only settings lost on restart need to be restored.
func sessionUses(ctx context.Context, c *sql.Conn, k child, harness string, payload []byte) error {
	return codecs[harness].resumeModels(ctx, c, k, payload)
}

func (h codec) forgetsSettings() bool {
	return h.forgetsModelOnRestart || h.forgetsEffortOnRestart
}

func (h codec) resumeModels(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var said modelUse
	if json.Unmarshal(payload, &said); said.Model == "" && h.setModel == nil && !h.forgetsSettings() {
		return nil
	}
	var create bool
	var agent, level string
	var request int64
	if err := c.QueryRowContext(ctx, `SELECT operation IS 'create',agent,coalesce((SELECT value FROM agent_choices c WHERE (c.box,c.agent,c.kind,c.request)=(s.box,s.agent,'effort',0)),''),
		(SELECT max(hub_id) FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.source='hub') FROM `+starts+` s WHERE box=? AND job=?`,
		k.Box, k.Job).Scan(&create, &agent, &level, &request); err != nil {
		return err
	}
	if !create && !h.forgetsSettings() && said == (modelUse{}) {
		return nil
	}
	t, found, err := readTurnModel(ctx, c, k.Box, agent)
	if err != nil {
		return err
	}
	// A fresh session has no saved settings. A separate setter must deliver
	// both initial choices even if the session will keep them on resume.
	if create && h.setModel != nil {
		h.forgetsModelOnRestart, h.forgetsEffortOnRestart = true, true
	} else if !h.forgetsModelOnRestart && said.Model == "" {
		said.Model = t.now.Model
		if said.Model == "" && h.forgetsEffortOnRestart {
			if said.Model, err = chosen(ctx, c, k.Box, agent, "model"); err != nil {
				return err
			}
		}
	}
	// A setter can retain an effort while using a model without levels.
	if !create && h.setModel != nil && !h.forgetsSettings() && said.Model == t.now.Model && said.Effort == "" {
		said.Effort = t.now.Effort
	}
	had := t.next != nil && *t.next == said
	switch {
	case h.forgetsSettings():
		t.level = cmp.Or(t.level, level)
		if err := h.restoreSettings(ctx, c, k, agent, request, &t, said, found); err != nil {
			return err
		}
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

// restoreSettings keeps an outstanding pick ahead of the last accepted choice.
// A change to a persistent setting supersedes that part of the pick alone.
func (h codec) restoreSettings(ctx context.Context, c *sql.Conn, k child, agent string, request int64, t *turnModel, said modelUse, found bool) error {
	if t.next == nil {
		last := said
		var err error
		if h.forgetsModelOnRestart {
			if last.Model, err = chosen(ctx, c, k.Box, agent, "model"); err != nil {
				return err
			}
		}
		if !h.forgetsEffortOnRestart && said.Effort == "" {
			last.Effort = cmp.Or(t.now.Effort, t.level)
		}
		if h.forgetsEffortOnRestart {
			if last.Effort, err = chosen(ctx, c, k.Box, agent, "effort"); err != nil {
				return err
			}
		}
		if last.Model != "" && (h.forgetsModelOnRestart || last.Effort != "") {
			t.next = &last
		}
	}
	modelChanged := !h.forgetsModelOnRestart && t.now.Model != "" && t.now.Model != said.Model
	effortChanged := !h.forgetsEffortOnRestart && found && t.now.Effort != said.Effort && said.Effort != ""
	if effortChanged {
		t.level = said.Effort
	}
	if t.next != nil {
		if modelChanged {
			t.next.Model = said.Model
		}
		if effortChanged {
			t.next.Effort = said.Effort
		}
		if *t.next == said {
			t.next = nil
			return tookBoth(ctx, c, k, request, said)
		}
	}
	if modelChanged {
		return taken(ctx, c, k, "model", request, said.Model)
	}
	if effortChanged {
		return taken(ctx, c, k, "effort", request, said.Effort)
	}
	return nil
}

// tookBoth saves a model and its effort as the user's choice, together: an agent that this one
// starts gets the two.
func tookBoth(ctx context.Context, c *sql.Conn, k child, request int64, use modelUse) error {
	if err := taken(ctx, c, k, "model", request, use.Model); err != nil {
		return err
	}
	return taken(ctx, c, k, "effort", request, use.Effort)
}

// chooseUsed saves what the agent uses already as the user's last choice. Nobody asks the harness
// for it, and no request has the ID -1.
func chooseUsed(ctx context.Context, c *sql.Conn, box, agent string, use modelUse) error {
	_, err := c.ExecContext(ctx, `INSERT INTO agent_choices(box,agent,kind,request,value,took)
		SELECT ?1,?2,column1,-1,column2,(SELECT coalesce(max(took),0)+1 FROM agent_choices WHERE (box,agent)=(?1,?2))
		FROM (VALUES('model',?3),('effort',?4)) WHERE true ON CONFLICT DO UPDATE SET value=excluded.value,took=excluded.took`,
		box, agent, use.Model, use.Effort)
	return err
}

// ofAgent picks an agent's row by its run, ?2, in the box ?1.
const ofAgent = ` WHERE box=?1 AND agent=(SELECT agent FROM box_starts WHERE box=?1 AND job=?2)`

// forTurn is what w, a message that begins a turn or tellModel's request before one, has to name: the
// pick that waits, or nothing.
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

// noModel is why a message didn't go: the harness refused the model that the user picked for it.
const noModel = "model_gone"

// pick is what the user picked for the turn that a held message begins, where the harness is told
// on its own. state is "" if the message can go, "tell" if the harness is to be told first, "told"
// if it hasn't answered, "turn" if one runs, and "refused" if it said no since the message came.
type pick struct {
	use              modelUse
	state            string
	harness, session string
	request          int64 // that told it last
}

// pickBefore finds that for ?3, a message to ?2 in the box ?1.
const pickBefore = `SELECT s.harness,coalesce(s.session,''),coalesce(t.next_model,''),coalesce(t.next_effort,''),
		(t.next_model,t.next_effort) IS (t.named_model,t.named_effort),t.request,t.request>?3,d.turn IS NOT NULL,
		coalesce(i.outcome,'notWritten'),coalesce(e.kind,'')
	FROM box_starts s JOIN box_drivers d USING(box,job) JOIN turn_models t ON t.box=s.box AND t.agent=s.agent
	LEFT JOIN box_requests r ON r.box=t.box AND r.hub_id=t.request
	LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
	LEFT JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id AND e.kind IN ('control_ok','control_error')
	WHERE s.box=?1 AND s.job=?2`

func waitingPick(ctx context.Context, db rowReader, w input) (p pick, err error) {
	var named, turn, newer bool
	var written, answer string
	err = db.QueryRowContext(ctx, pickBefore, w.Box, w.Job, w.HubID).Scan(&p.harness, &p.session, &p.use.Model, &p.use.Effort,
		&named, &p.request, &newer, &turn, &written, &answer)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return pick{}, nil // it has told no model, and none was picked
	case err != nil || p.use.Model == "":
	case turn:
		p.state = "turn"
	case !named || written == string(client.NotWritten) || answer == "control_error" && !newer:
		p.state = "tell"
	case answer == "":
		p.state = "told"
	case answer == "control_error":
		p.state = "refused"
	}
	return p, err
}

// tellModel tells the harness what the user picked before the held message w begins a turn, and
// says whether w can go now. The harness's answer wakes the loop, which looks at w again.
func (r *router) tellModel(ctx context.Context, w input) (ready bool, err error) {
	p, err := waitingPick(ctx, r.local.db.DB, w)
	if err != nil || p.state != "tell" {
		return p.state == "", err
	}
	return r.tellPick(ctx, w, p, codecs[p.harness])
}

func (r *router) tellPick(ctx context.Context, w input, p pick, h codec) (bool, error) {
	list, err := records{r.local.db}.offered(ctx, p.harness)
	if err != nil {
		return false, err
	}
	use := p.use
	if m, ok := listedModel(list, use.Model); ok {
		switch {
		case len(m.Efforts) == 0:
			use.Effort = ""
		case h.forgetsModelOnRestart == h.forgetsEffortOnRestart:
			// A pair chosen together stays together even if a list refresh
			// dropped that level. The harness judges the explicit choice.
			use.Effort = cmp.Or(use.Effort, m.Usual)
		case !slices.Contains(m.Efforts, use.Effort):
			// Only mixed persistence can combine a retained setting with
			// a restored model that doesn't offer it.
			use.Effort = m.Usual
			if !slices.Contains(m.Efforts, use.Effort) {
				use.Effort = m.Efforts[0]
			}
		}
	}
	q := ofHub("model")
	line, err := h.setModel(adapter.LineID(w.Box, q.Source, q.Key), p.session, use)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(line.Body)
	told := input{child: w.child, request: q, inputLine: line, LineBytes: len(line.Body), digest: sum[:]}
	_, err = r.issueAlone(told, func(ctx context.Context, db records, begin func() error) (input, bool, error) {
		if err := begin(); err != nil {
			return input{}, false, err
		}
		return db.saveTold(ctx, told, w, p, use)
	})
	return false, err
}

// saveTold saves the request that tells it, unless another pass did or the user picked something else.
func (r records) saveTold(ctx context.Context, told, w input, was pick, use modelUse) (input, bool, error) {
	send := false
	err := r.db.Tx(ctx, func(c *sql.Conn) error {
		if now, err := waitingPick(ctx, c, w); err != nil || now != was {
			return err
		}
		if err := allocate(ctx, c, &told, &send, false, nil, nil); err != nil || !send {
			return err
		}
		// Keep the named pair in sync with the supported effort sent. A model
		// without levels retains the user's effort for the next model.
		if was.use.Effort != "" && use.Effort != "" && use.Effort != was.use.Effort {
			if err := changeOne(ctx, c, "UPDATE turn_models SET next_effort=?3"+ofAgent, w.Box, w.Job, use.Effort); err != nil {
				return err
			}
		}
		_, err := forTurn(ctx, c, told)
		return err
	})
	if err != nil && send {
		err = errors.Join(errInputCommit, err)
	}
	if err != nil {
		return input{}, false, err
	}
	return told, send, nil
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
func goesWith(m adapter.Model, level, inUse string) string {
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

func listedModel(list []adapter.Model, value string) (adapter.Model, bool) {
	i := slices.IndexFunc(list, func(m adapter.Model) bool { return m.Value == value })
	if i < 0 {
		return adapter.Model{}, false
	}
	return list[i], true
}

// pickForTurn has the next turn of an agent begin with what the user picks. Picking what is in use
// takes back a pick that waits.
func (m *Manager) pickForTurn(ctx context.Context, q AgentChoice, harness string) error {
	list, err := records{m.store}.offered(ctx, harness)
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
		inUse := to.Model == t.now.Model && to.Effort == cmp.Or(t.now.Effort, m.Usual)
		switch {
		case inUse && t.named != nil: // what a message on its way named may be in use by now
		case inUse:
			t.next = nil
			if codecs[harness].forgetsSettings() {
				err = chooseUsed(ctx, c, q.Box, q.Agent, to)
			}
		case !ok, (levels || q.Effort != "") && !slices.Contains(m.Efforts, to.Effort):
			err = fmt.Errorf("%w: model %q, effort %q", ErrNoModels, to.Model, to.Effort)
		}
		if err != nil {
			return err
		}
		return t.save(ctx, c, q.Box, q.Agent, false)
	})
	if err != nil && !errors.Is(err, ErrNoModels) {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	if err == nil {
		m.Wake(q.Box) // a message may wait for the harness to be told
		if m.agents.Changed != nil {
			m.agents.Changed(AgentRun{Box: q.Box, Agent: q.Agent, Run: q.Run})
		}
	}
	return err
}

// turnModels is what such an agent uses and what waits, in the words of its harness's list.
func (r records) turnModels(ctx context.Context, box, agent, harness string) (AgentModels, error) {
	list, err := r.offered(ctx, harness)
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
