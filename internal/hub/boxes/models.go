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
	// Next is what the user picked for the next turn, where the harness takes it only then. Value
	// stands for that one.
	Next *hub.ModelUse
}

// Choices is a harness's list as the app gets it.
func Choices(list []claude.Model) []hub.ModelChoice {
	var out []hub.ModelChoice
	for _, m := range list {
		out = append(out, hub.ModelChoice{Value: m.Value, Name: m.Name, Description: m.Description, Efforts: m.Efforts, DefaultEffort: m.Usual})
	}
	return out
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
		Model   string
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
		return changeOne(ctx, c, `INSERT OR REPLACE INTO agent_models(box,agent,job,list,model,effort,since,due,message)
			SELECT box,agent,job,?3,'','',?4,1,0 FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, string(list), id)
	case kind == "settings" && said.Applied != nil:
		var was claude.Applied
		var message int64
		err := c.QueryRowContext(ctx, "SELECT model,effort,message FROM agent_models"+ofRun+" AND since<=?3", k.Box, k.Job, id).
			Scan(&was.Model, &was.Effort, &message)
		if errors.Is(err, sql.ErrNoRows) { // asked before the latest change
			return nil
		}
		if err != nil {
			return err
		}
		now := *said.Applied
		if _, err := c.ExecContext(ctx, "UPDATE agent_models SET model=?3,effort=?4,since=?5,due=0,message=0"+ofRun,
			k.Box, k.Job, now.Model, now.Effort, id); err != nil {
			return err
		}
		switch { // an effort can follow from the model, and is no choice then
		case message == 0 || was.Model == "" || now.Model == "":
		case now.Model != was.Model:
			return taken(ctx, c, k, "model", message, now.Model)
		case now.Effort != was.Effort && now.Effort != "":
			return taken(ctx, c, k, "effort", message, now.Effort)
		}
	case kind == "model" || kind == "effort":
		if err := taken(ctx, c, k, kind, id, ""); err != nil {
			return err
		}
		// So that a message's change is told from this one.
		if _, err := c.ExecContext(ctx, `UPDATE agent_models AS m SET model=coalesce(nullif(?3,''),model),
			effort=coalesce((SELECT value FROM agent_choices c WHERE (c.box,c.agent,c.kind,c.request)=(m.box,m.agent,'effort',?4)),effort)`+ofRun,
			k.Box, k.Job, said.Model, id); err != nil {
			return err
		}
		return modelsDue(ctx, c, k, 0)
	}
	return nil
}

// modelsDue has the hub ask again what an agent uses. message is the user's that
// may have changed it, or 0.
func modelsDue(ctx context.Context, c *sql.Conn, k child, message int64) error {
	_, err := c.ExecContext(ctx, `UPDATE agent_models SET since=(SELECT last_request_id+1 FROM boxes WHERE id=?1),
		due=1,message=coalesce(nullif(?3,0),message)`+ofRun, k.Box, k.Job, message)
	return err
}

// commandDone looks at the result e of a turn. If Claude Code did there what a
// message said, as with /model, /effort or /config, it may use another model now.
func commandDone(ctx context.Context, c *sql.Conn, k child, e event) error {
	var said struct{ Command string }
	if json.Unmarshal(e.Payload, &said); said.Command == "" {
		return nil
	}
	var message int64
	if claude.Clears("/" + said.Command) { // it may bring back the default, which the user hasn't chosen
		return modelsDue(ctx, c, k, message)
	}
	if err := c.QueryRowContext(ctx, "SELECT coalesce(max(hub_id),0) FROM box_requests r WHERE box=? AND job=? AND line_id=? AND "+fromUser,
		k.Box, k.Job, e.Turn).Scan(&message); err != nil {
		return err
	}
	return modelsDue(ctx, c, k, message)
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
	choice, err := chosen(ctx, db.DB, box, agent, "model")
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

// offered is what a harness listed last, for a new agent in a box. Of Claude Code that is
// to the box's agent that started latest, or if none was told, to the latest of all. A damaged
// list offers nothing, and the log says so: the box works without one.
func (r records) offered(ctx context.Context, box, harness string) (list []claude.Model, err error) {
	var said string
	if harness == "claude" {
		said, err = r.latestModels(ctx, box)
	} else {
		err = r.db.DB.QueryRowContext(ctx, "SELECT coalesce(max(list),'') FROM harness_models WHERE box=? AND harness=?", box, harness).Scan(&said)
	}
	if err != nil || said == "" {
		return nil, err
	}
	if err := json.Unmarshal([]byte(said), &list); err != nil {
		log.Printf("box %s offers no models of %s, the list saved last can't be read: %v", box, harness, err)
		return nil, nil
	}
	return list, nil
}

// usualEffort is the effort that goes with a model where none is picked, or "" if the harness
// lists none for it. Codex would take the one in config.toml, which is for the model there: with
// another it can turn that model's reasoning off (measured with 0.177.3).
func (r records) usualEffort(ctx context.Context, box, harness, model string) (string, error) {
	list, err := r.offered(ctx, box, harness)
	m, _ := listedModel(list, model)
	return m.Usual, err
}

// saveOffered saves the models that an agent's harness offers, for the next agent.
func saveOffered(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var said struct{ Models json.RawMessage }
	json.Unmarshal(payload, &said) // what is damaged is as if it weren't said
	if len(said.Models) == 0 {
		return nil
	}
	return changeOne(ctx, c, `INSERT INTO harness_models(box,harness,list) SELECT box,harness,?3 FROM box_starts WHERE box=?1 AND job=?2
		ON CONFLICT DO UPDATE SET list=excluded.list`, k.Box, k.Job, string(said.Models))
}

// latestModels is that list as saved, or "", and for the box "" the latest of all.
// One that names no model is passed over.
func (r records) latestModels(ctx context.Context, box string) (list string, err error) {
	err = r.db.DB.QueryRowContext(ctx, `SELECT m.list FROM agent_models m LEFT JOIN run_starts s USING(box,job)
		WHERE m.list<>'[]' ORDER BY m.box=? DESC, s.at DESC LIMIT 1`, box).Scan(&list)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return list, err
}

// AgentModels asks the harness of an agent that runs, and returns what it says.
func (m *Manager) AgentModels(ctx context.Context, box, agent string) (AgentModels, error) {
	open, k, harness, err := m.asks(ctx, box, agent)
	if err != nil {
		return AgentModels{}, err
	}
	if report(harness).ModelNextTurn {
		got, err := records{m.store}.turnModels(ctx, box, agent, harness)
		if err == nil && len(got.Models) == 0 {
			err = ErrNoModels
		}
		return got, err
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

// asks finds the process of an agent that a request about its models is for, and its harness.
func (m *Manager) asks(ctx context.Context, box, agent string) (*router, child, string, error) {
	open := m.opened(box)
	if open == nil {
		return nil, child{}, "", ErrNotOpen
	}
	a, err := readAgent(ctx, m.store, box, agent)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, child{}, "", ErrNoAgent
	case err != nil:
		return nil, child{}, "", fmt.Errorf("%w: %w", ErrNotOpen, err)
	case a.Kind != "claude" && !report(a.Kind).ModelNextTurn:
		return nil, child{}, "", ErrNoModels
	case a.Driver.State != "live" || a.Driver.Reason != "":
		return nil, child{}, "", AgentState(cmp.Or(a.Driver.Reason, a.Driver.State))
	}
	k := child{startKey: startKey{Box: box, Job: a.Driver.Run}}
	if err := m.store.DB.QueryRowContext(ctx, "SELECT instance,start_id,process FROM box_starts WHERE box=? AND job=?",
		box, k.Job).Scan(&k.Instance, &k.ID, &k.Process); err != nil {
		return nil, child{}, "", fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	return open, k, a.Kind, nil
}

// answered waits for the harness's answer to a request, and fails with its words
// if it refused.
func (r records) answered(ctx context.Context, box string, id uint64) error {
	return awaited(ctx, func() (bool, error) {
		var ok bool
		var why string
		err := r.db.DB.QueryRowContext(ctx, `SELECT kind='control_ok',coalesce(CAST(payload AS TEXT)->>'error','')
			FROM box_events INDEXED BY box_event_match
			WHERE box=? AND matched_hub_id=? AND kind IN ('control_ok','control_error')`, box, id).Scan(&ok, &why)
		if err == nil && !ok {
			err = NotTaken(why)
		}
		return err == nil, err
	})
}

// settled waits until the harness has said what an agent uses since its latest
// change, which the live loop asks for.
func (r records) settled(ctx context.Context, k child) error {
	return awaited(ctx, func() (told bool, err error) {
		err = r.db.DB.QueryRowContext(ctx, "SELECT due=0 FROM agent_models"+ofRun, k.Box, k.Job).Scan(&told)
		return told, err
	})
}

// awaited looks again and again until something is there.
func awaited(ctx context.Context, there func() (bool, error)) error {
	for {
		ok, err := there()
		switch {
		case ok:
			return nil
		case ctx.Err() != nil: // also if that is why the look failed
			return fmt.Errorf("%w: no answer", ErrUnknown)
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

// ask sends an agent a request about its models or its context, to being the model or the effort
// chosen, and returns once that is saved. An agent that doesn't read its input
// could hold up the write for good.
func (r *router) ask(k child, q request, to string) (input, error) {
	line, err := claudeLine(claude.ModelLine(claude.LineID(k.Box, q.Source, q.Key), q.Kind, to))
	if err != nil {
		return input{}, err
	}
	return r.askLine(k, q, line, to)
}

func (r *router) askLine(k child, q request, line inputLine, to string) (input, error) {
	sum := sha256.Sum256(line.Body)
	w := input{child: k, request: q, inputLine: line, LineBytes: len(line.Body), digest: sum[:]}
	type result struct {
		input
		error
	}
	results := make(chan result, 2)
	go func() {
		w, err := r.issueAlone(w, func(ctx context.Context, db records, begin func() error) (input, bool, error) {
			if err := begin(); err != nil {
				return input{}, false, err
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
		if err == nil && send && to != "" {
			err = choose(ctx, c, w, w.Kind, to)
		}
		if err == nil && send && w.Kind == "settings" {
			_, err = c.ExecContext(ctx, "UPDATE agent_models SET due=2"+ofRun+" AND due=1", w.Box, w.Job)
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

// askModels asks an agent what the records lack of its models.
func (x *liveLoop) askModels(ctx context.Context, a *liveAgent) error {
	kind := "settings"
	if a.models == modelsUnknown {
		kind = "models"
	}
	if !x.toAsk(a, kind, a.models) {
		return nil
	}
	if kind == "models" {
		if lists, err := x.listed(ctx, a); err != nil || !lists {
			return err
		}
	}
	x.askBeside(ctx, a, kind, a.models)
	return nil
}

// toAsk says whether an agent is to be asked something now: once for each change, and
// again when the box is opened again, as the hub may have ended before it had written.
func (x *liveLoop) toAsk(a *liveAgent, kind string, change int64) bool {
	if x.tended(a.Process) {
		return false // the next pass
	}
	had, _ := x.asked.Swap(a.Run+" "+kind, change)
	return had != change
}

// askBeside asks it beside the loop, since an agent that doesn't read mustn't hold up
// the others.
func (x *liveLoop) askBeside(ctx context.Context, a *liveAgent, kind string, change int64) {
	k, name, asked := a.child, a.Agent, a.Run+" "+kind
	x.beside.Go(func() {
		_, err := x.ask(k, ofHub(kind), "")
		if err == nil {
			x.m.Wake(k.Box)
			return
		}
		x.asked.CompareAndDelete(asked, change) // the next pass asks again
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			log.Printf("box %s: agent %s: not asked for its %s: %v", k.Box, name, kind, err)
		}
	})
}

// listed says whether an agent that began under a hub from before agent_models can
// be asked for its models: its harness listed some in its answer to Initialize.
//
// Once no such agent runs any more, this can go, with modelsUnknown and the
// "models" that askModels sends.
func (x *liveLoop) listed(ctx context.Context, a *liveAgent) (lists bool, err error) {
	err = x.local.db.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests r
		JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id
		WHERE r.box=?1 AND r.source='hub' AND r.request_key='init:'||?2 AND e.kind='control_ok'
		AND json_array_length(CAST(e.payload AS TEXT),'$.models')>0)`, a.child.Box, a.Run).Scan(&lists)
	return lists, err
}

// What a pass finds the records to lack of an agent's models. Any other number is
// the change after which the hub has to ask what the agent uses.
const (
	modelsUnknown = int64(-1) // all: nothing is known of its run
	modelsKnown   = int64(0)
)
