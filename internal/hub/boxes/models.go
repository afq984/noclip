package boxes

// Which models an agent's harness offers, and which one and which effort the
// agent uses. Claude Code says all of it: noclip has no list of its own.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

// AgentModels is what an agent's harness offers, and what the agent uses.
type AgentModels struct {
	Models []claude.Model
	Value  string // the entry that stands for the agent's model, the chosen one if several do, or ""
	Name   string // that model's own name, never "Default"
	Effort string // "" for a model without levels
}

// ErrNoModels means that the agent's harness doesn't tell its models.
var ErrNoModels = errors.New("the harness doesn't tell its models")

// answerWait is how long a request of the app's waits for Claude Code's answers.
// It gives them at once, also at work, unless it doesn't read its input.
const answerWait = 5 * time.Second

// ofRun picks an agent's row by its run, ?2, in the box ?1.
const ofRun = ` WHERE box=?1 AND agent=(SELECT agent FROM box_starts WHERE box=?1 AND job=?2) AND job=?2`

// saveModels saves what an agent's harness answered to the request id, of a kind.
func saveModels(ctx context.Context, c *sql.Conn, k child, kind string, id int64, payload []byte) error {
	var said struct {
		Models  []claude.Model
		Applied *claude.Applied
	}
	json.Unmarshal(payload, &said) // what is damaged is as if it weren't said
	switch {
	case (kind == "initialize" || kind == "models") && said.Models != nil:
		list, err := json.Marshal(said.Models)
		if err != nil {
			return err
		}
		result, err := c.ExecContext(ctx, "UPDATE agent_models SET list=?3"+ofRun, k.Box, k.Job, string(list))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); n > 0 || err != nil {
			return err
		}
		return changeOne(ctx, c, `INSERT OR REPLACE INTO agent_models(box,agent,job,list,model,effort,asked,due)
			SELECT box,agent,job,?3,'','',0,1 FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, string(list))
	case kind == "settings" && said.Applied != nil:
		var was claude.Applied
		err := c.QueryRowContext(ctx, "SELECT model,effort FROM agent_models"+ofRun+" AND asked<?3", k.Box, k.Job, id).Scan(&was.Model, &was.Effort)
		if errors.Is(err, sql.ErrNoRows) { // Claude Code may answer an earlier request later
			return nil
		}
		if err != nil {
			return err
		}
		now := *said.Applied
		if _, err := c.ExecContext(ctx, "UPDATE agent_models SET model=?3,effort=?4,asked=?5"+ofRun, k.Box, k.Job, now.Model, now.Effort, id); err != nil {
			return err
		}
		return errors.Join(changedTo(ctx, c, k, "model", id, was.Model, now.Model), changedTo(ctx, c, k, "effort", id, was.Effort, now.Effort))
	case kind == "model" || kind == "effort": // the app may not wait for what holds then
		_, err := c.ExecContext(ctx, "UPDATE agent_models SET due=1"+ofRun, k.Box, k.Job)
		return err
	}
	return nil
}

// modelsDue has the hub ask again what an agent uses, after a turn that was a
// /model or an /effort.
func modelsDue(ctx context.Context, c *sql.Conn, k child, result []byte) error {
	var said struct{ Command string }
	json.Unmarshal(result, &said)
	if said.Command != "model" && said.Command != "effort" {
		return nil
	}
	if _, err := c.ExecContext(ctx, "UPDATE agent_models SET due=1"+ofRun, k.Box, k.Job); err != nil {
		return err
	}
	return changedBy(ctx, c, k, said.Command)
}

// readModels is what the harness said last in an agent's run, empty if it hasn't.
func readModels(ctx context.Context, db *store.Store, box, job string) (AgentModels, error) {
	var a AgentModels
	var agent, list, model string
	err := db.DB.QueryRowContext(ctx, "SELECT agent,list,model,effort FROM agent_models"+ofRun, box, job).Scan(&agent, &list, &model, &a.Effort)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(list), &a.Models)
	}
	if err != nil {
		return a, err
	}
	choice, err := chosen(ctx, db, box, agent, "model")
	for _, m := range a.Models {
		if !m.Is(model) {
			continue
		}
		if a.Value == "" || m.Value == choice {
			a.Value = m.Value
		}
		if a.Name == "" && m.Value != "default" {
			a.Name = m.Name
		}
		if len(m.Efforts) == 0 {
			a.Effort = ""
		}
	}
	a.Name = cmp.Or(a.Name, model)
	return a, err
}

// AgentModels asks the harness of an agent that runs, and returns what it says.
func (m *Manager) AgentModels(ctx context.Context, box, agent string) (AgentModels, error) {
	open, k, err := m.asks(ctx, box, agent)
	if err != nil {
		return AgentModels{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	for _, kind := range []string{"models", "settings"} {
		err := open.put(ctx, k, ofHub(kind), "")
		if why, ok := errors.AsType[NotTaken](err); ok {
			err = fmt.Errorf("%w: %w", ErrNoModels, why)
		}
		if err != nil {
			return AgentModels{}, err
		}
	}
	got, err := readModels(ctx, m.store, box, k.Job)
	if err == nil && len(got.Models) == 0 {
		err = ErrNoModels
	}
	return got, err
}

// ofHub is a new question of the hub's own.
func ofHub(kind string) request {
	return request{Source: "hub", Key: hub.ID(kind+":", 10), Kind: kind}
}

// put sends an agent a request about its models and waits until it has answered.
func (r *router) put(ctx context.Context, k child, q request, to string) error {
	w, err := r.ask(k, q, to)
	if errors.Is(err, errStale) {
		if _, used := loadInput(ctx, r.local.db.DB, k, q); !errors.Is(used, sql.ErrNoRows) {
			return ErrKeyReused // for something else
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%w: another write waits", ErrUnknown)
	case err != nil:
		return fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	return records{r.local.db}.answered(ctx, k.Box, w.HubID)
}

// asks finds the process of an agent that a request about its models is for.
func (m *Manager) asks(ctx context.Context, box, agent string) (*router, child, error) {
	open := m.opened(box)
	if open == nil {
		return nil, child{}, ErrNotOpen
	}
	a, err := readAgent(ctx, m.store, box, agent)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, child{}, ErrNoAgent
	case err != nil:
		return nil, child{}, fmt.Errorf("%w: %w", ErrNotOpen, err)
	case a.Driver.State != "live" || a.Driver.Reason != "":
		return nil, child{}, AgentState(cmp.Or(a.Driver.Reason, a.Driver.State))
	}
	k := child{startKey: startKey{Box: box, Job: a.Driver.Run}}
	if err := m.store.DB.QueryRowContext(ctx, "SELECT instance,start_id,process FROM box_starts WHERE box=? AND job=?",
		box, k.Job).Scan(&k.Instance, &k.ID, &k.Process); err != nil {
		return nil, child{}, fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	return open, k, nil
}

// answered waits for the harness's answer to a request, and fails with its words
// if it refused.
func (r records) answered(ctx context.Context, box string, id uint64) error {
	for {
		var ok bool
		var why string
		err := r.db.DB.QueryRowContext(ctx, `SELECT kind='control_ok',coalesce(CAST(payload AS TEXT)->>'error','')
			FROM box_events INDEXED BY box_event_match
			WHERE box=? AND matched_hub_id=? AND kind IN ('control_ok','control_error')`, box, id).Scan(&ok, &why)
		switch {
		case err == nil && !ok:
			return NotTaken(why)
		case err == nil || !errors.Is(err, sql.ErrNoRows):
			return err
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("%w: no answer", ErrUnknown)
		}
	}
}

// ask sends an agent a request about its models, to being the model or the effort
// chosen, and returns once that is saved. The write goes on by itself, as an agent
// that doesn't read its input could hold it up for good, and one cut off would
// close the box.
func (r *router) ask(k child, q request, to string) (input, error) {
	line, err := claudeLine(claude.ModelLine(claude.LineID(k.Box, q.Source, q.Key), q.Kind, to))
	if err != nil {
		return input{}, err
	}
	sum := sha256.Sum256(line.Body)
	w := input{child: k, request: q, inputLine: line, LineBytes: len(line.Body), digest: sum[:]}
	type result struct {
		input
		error
	}
	results := make(chan result, 2)
	go func() {
		ctx, cancel := context.WithCancel(r.ctx)
		defer cancel()
		late := time.AfterFunc(interruptWait, cancel)
		w, err := r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
			if !late.Stop() { // from here on nothing may cut it off
				return input{}, false, context.Canceled
			}
			w, send, err := db.saveAsk(ctx, w, to)
			results <- result{w, err}
			return w, send, err
		})
		results <- result{w, err}
	}()
	got := <-results
	return got.input, got.error
}

// saveAsk saves the request with its write, and a choice with it.
func (r records) saveAsk(ctx context.Context, w input, to string) (input, bool, error) {
	send := false
	err := r.db.Tx(ctx, func(c *sql.Conn) error {
		err := allocate(ctx, c, &w, &send, false, nil, nil)
		switch {
		case err != nil || !send:
		case w.Kind == "settings":
			_, err = c.ExecContext(ctx, "UPDATE agent_models SET due=0"+ofRun, w.Box, w.Job)
		case to != "":
			err = choose(ctx, c, w, to)
		}
		return err
	})
	if err != nil && send {
		err = errors.Join(errInputCommit, err)
	}
	if err != nil {
		return input{}, false, err
	}
	return w, send, nil
}

// askModels asks an agent what the records lack, beside the loop, since one that
// doesn't read mustn't hold up the others. Of a run that began under a hub that
// didn't ask they have nothing, and only a harness that listed its models in its
// answer to Initialize can be asked for them.
func (x *liveLoop) askModels(ctx context.Context, a *liveAgent) error {
	if x.tended(a.Process) {
		return nil // the next pass
	}
	kind := "settings"
	if a.models == modelsUnknown {
		if x.asked[a.Run] {
			return nil
		}
		x.asked[a.Run] = true
		var lists bool
		if err := x.local.db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests r
			JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id
			WHERE r.box=?1 AND r.source='hub' AND r.request_key='init:'||?2 AND e.kind='control_ok'
			AND json_array_length(CAST(e.payload AS TEXT),'$.models')>0)`, a.child.Box, a.Run).Scan(&lists); err != nil || !lists {
			return err
		}
		kind = "models"
	}
	k, name := a.child, a.Agent
	x.beside.Go(func() {
		_, err := x.ask(k, ofHub(kind), "")
		switch {
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
		case err != nil: // the records changed under it; the next pass looks again
			log.Printf("box %s: agent %s: not asked for its %s: %v", k.Box, name, kind, err)
		default:
			x.m.Wake(k.Box)
		}
	})
	return nil
}

// What a pass finds the records to lack of an agent's models.
const (
	modelsUnknown = -1 // all: nothing is known of its run
	modelsKnown   = 0
)
