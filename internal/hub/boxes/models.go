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
	Value  string // the entry that stands for the agent's model, or ""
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
		// Claude Code may answer an earlier request later.
		_, err := c.ExecContext(ctx, "UPDATE agent_models SET model=?3,effort=?4,asked=?5"+ofRun+" AND asked<?5",
			k.Box, k.Job, said.Applied.Model, said.Applied.Effort, id)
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
	_, err := c.ExecContext(ctx, "UPDATE agent_models SET due=1"+ofRun, k.Box, k.Job)
	return err
}

// readModels is what the harness said last in an agent's run, empty if it hasn't.
func readModels(ctx context.Context, db *store.Store, box, job string) (AgentModels, error) {
	var a AgentModels
	var list, model string
	err := db.DB.QueryRowContext(ctx, "SELECT list,model,effort FROM agent_models"+ofRun, box, job).Scan(&list, &model, &a.Effort)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(list), &a.Models)
	}
	for _, m := range a.Models {
		if !m.Is(model) {
			continue
		}
		if a.Value == "" {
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
	var asked []uint64
	for _, kind := range []string{"models", "settings"} {
		w, err := open.ask(k, kind)
		if errors.Is(err, context.Canceled) {
			return AgentModels{}, fmt.Errorf("%w: another write waits", ErrUnknown)
		}
		if err != nil {
			return AgentModels{}, fmt.Errorf("%w: %w", ErrNotOpen, err)
		}
		asked = append(asked, w.HubID)
	}
	for _, id := range asked {
		if err := (records{m.store}).answered(ctx, box, id); err != nil {
			return AgentModels{}, err
		}
	}
	got, err := readModels(ctx, m.store, box, k.Job)
	if err == nil && len(got.Models) == 0 {
		err = ErrNoModels
	}
	return got, err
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
			return fmt.Errorf("%w: %s", ErrNoModels, why)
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

// ask sends an agent a question of the hub's about its models, and returns once
// that is saved. The write goes on by itself, as an agent that doesn't read its
// input could hold it up for good, and one cut off would close the box.
func (r *router) ask(k child, kind string) (input, error) {
	q := request{Source: "hub", Key: hub.ID(kind+":", 10), Kind: kind}
	line, err := claudeLine(claude.ModelLine(claude.LineID(k.Box, q.Source, q.Key), kind))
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
			w, send, err := db.saveAsk(ctx, w)
			results <- result{w, err}
			return w, send, err
		})
		results <- result{w, err}
	}()
	got := <-results
	return got.input, got.error
}

// saveAsk saves the question with its write.
func (r records) saveAsk(ctx context.Context, w input) (input, bool, error) {
	send := false
	err := r.db.Tx(ctx, func(c *sql.Conn) error {
		if err := allocate(ctx, c, &w, &send, false, nil, nil); err != nil || w.Kind != "settings" {
			return err
		}
		_, err := c.ExecContext(ctx, "UPDATE agent_models SET due=0"+ofRun, w.Box, w.Job)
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
		_, err := x.ask(k, kind)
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
