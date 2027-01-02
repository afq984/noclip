package boxes

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

// Wide has a default that isn't among the levels of the one before it, and Odd none.
const turnList = `[{"value":"vast","name":"Vast 3.0","efforts":["low","high"],"usual":"low"},
	{"value":"wide","name":"Wide 2.0","efforts":["low","medium","max"],"usual":"medium"},
	{"value":"odd","name":"Odd 1.0","efforts":["low","max"]},{"value":"plain","name":"Plain 1.0"}]`

// turnPeer is a Codex agent that takes messages, with the records alone.
type turnPeer struct {
	*codexPeer
	s start
	n int
}

func threadUses(line, model, effort string) string {
	return `{"id":"thread/start:` + line + `","result":{"thread":{"id":"` + thread1 + `"},"model":"` + model + `","reasoningEffort":` + effort + `}}` + "\n"
}

// newTurnPeer is one whose start named an effort, or none.
func newTurnPeer(t *testing.T, effort string) *turnPeer {
	t.Helper()
	p := &turnPeer{codexPeer: newCodexPeer(t, "create", "")}
	p.paired(t, "device")
	p.exec(t, "INSERT INTO harness_lists VALUES('codex',?,0)", turnList)
	if effort != "" {
		p.exec(t, "INSERT INTO agent_choices(box,agent,kind,request,value) VALUES(?,'x','effort',0,?)", p.b.ID, effort)
	}
	p.says(t, "vast", "null")
	return p
}

// says has a process name its thread and what that uses.
func (p *turnPeer) says(t *testing.T, model, effort string) {
	t.Helper()
	w := p.saveStep(t, p.k, "handshake")
	check(t, p.settleInput(t.Context(), w, client.Written))
	p.writes(t, p.k, `{"id":"initialize:`+w.LineID+`","result":{}}`+"\n")
	w = p.saveStep(t, p.k, "thread")
	check(t, p.settleInput(t.Context(), w, client.Written))
	p.writes(t, p.k, threadUses(w.LineID, model, effort))
}

// resumed is the agent in another process.
func (p *turnPeer) resumed(t *testing.T, model, effort string) {
	t.Helper()
	s, err := scanStart(p.db.DB.QueryRow(selectStart+" WHERE job=?", p.k.Job))
	check(t, err)
	p.exit(t, s, p.k.Process)
	next := p.save(t, p.b, resumeIntent(s, fmt.Sprint("resume", p.k.Process), ""), uint64(p.k.Process+1))
	check(t, p.settleStart(t.Context(), next.startKey, "started", p.k.Process+1))
	p.k = child{next.startKey, p.k.Process + 1}
	p.says(t, model, effort)
}

func (p *turnPeer) reopened(t *testing.T) {
	t.Helper()
	p.reopen(t)
	p.l.db = p.db
}

func (p *turnPeer) pick(t *testing.T, model, effort string) error {
	t.Helper()
	m, told := &Manager{store: p.db}, 0
	run := AgentRun{Box: p.b.ID, Agent: "x", Run: p.k.Job}
	m.agents.Changed = func(r AgentRun) {
		if told++; r != run {
			t.Error("told of", r)
		}
	}
	err := m.pickForTurn(t.Context(), AgentChoice{Box: run.Box, Agent: run.Agent, Run: run.Run, Model: model, Effort: effort}, "codex")
	if told > 1 || (told == 1) != (err == nil) {
		t.Errorf("told %d times (%v)", told, err)
	}
	return err
}

// shows is what the agent uses, and after an arrow what waits.
func (p *turnPeer) shows(t *testing.T, want string) {
	t.Helper()
	a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
	check(t, err)
	got := strings.TrimSpace(a.Model + " " + a.Effort)
	if a.NextModel != nil {
		got += " -> " + strings.TrimSpace(a.NextModel.Model+" "+a.NextModel.Effort)
	}
	if got != want {
		t.Errorf("shows %q, want %q", got, want)
	}
}

// goes reserves the write of the message on hold, and checks what its line names.
func (p *turnPeer) goes(t *testing.T, want string) input {
	t.Helper()
	w := p.reserves(t, p.k)
	var line struct{ Params modelUse }
	check(t, json.Unmarshal(w.Body, &line))
	if got := strings.TrimSpace(line.Params.Model + " " + line.Params.Effort); got != want || codex.PromptText(w.Body) != "Go." {
		t.Errorf("names %q, want %q: %s", got, want, w.Body)
	}
	return w
}

func (p *turnPeer) sends(t *testing.T, want string) input {
	t.Helper()
	p.holdFor(t, p.k, "x", "Go.")
	return p.goes(t, want)
}

// begins has Codex begin a turn with a message.
func (p *turnPeer) begins(t *testing.T, w input) (turn string) {
	t.Helper()
	p.n++
	turn = fmt.Sprint("turn", p.n)
	check(t, p.settleInput(t.Context(), w, client.Written))
	p.writes(t, p.k, `{"id":"turn/start:`+w.LineID+`","result":{"turn":{"id":"`+turn+`"}}}`+"\n", codexTurn(thread1, turn, "inProgress"))
	return turn
}

func (p *turnPeer) ends(t *testing.T, turn string) {
	t.Helper()
	p.writes(t, p.k, codexTurn(thread1, turn, "completed"))
}

// passesOn is what an agent that this one starts gets.
func (p *turnPeer) passesOn(t *testing.T, want string) {
	t.Helper()
	model, err := chosen(t.Context(), p.db.DB, p.b.ID, "x", "model")
	check(t, err)
	effort, err := chosen(t.Context(), p.db.DB, p.b.ID, "x", "effort")
	check(t, err)
	if got := strings.TrimSpace(model + " " + effort); got != want {
		t.Errorf("passes on %q, want %q", got, want)
	}
}

// A pick waits for the message that begins the next turn, and holds once the harness has begun it.
func TestTurnModels(t *testing.T) {
	p := newTurnPeer(t, "")
	p.shows(t, "Vast 3.0 low") // its default, as the harness named no effort
	p.ends(t, p.begins(t, p.sends(t, "")))
	p.passesOn(t, "Big 1.0") // as its start names it

	check(t, p.pick(t, "wide", ""))
	p.shows(t, "Vast 3.0 low -> Wide 2.0 medium")
	p.passesOn(t, "Big 1.0")
	p.reopened(t)
	w := p.sends(t, "wide medium")
	p.shows(t, "Vast 3.0 low -> Wide 2.0 medium")
	check(t, p.pick(t, "vast", "high"))          // after the message went, and before its answer
	for _, turn := range []string{"", "other"} { // another message's receipt
		check(t, p.db.Tx(t.Context(), func(c *sql.Conn) error { return turnBegan(t.Context(), c, p.k, int64(w.HubID)+1, turn) }))
	}
	p.shows(t, "Vast 3.0 low -> Vast 3.0 high")
	turn := p.begins(t, w)
	p.shows(t, "Wide 2.0 medium -> Vast 3.0 high")
	p.passesOn(t, "wide medium") // with the default, not an effort picked before

	// What goes into the open turn names nothing, and uses up nothing.
	p.writes(t, p.k, codexWorks(turn))
	w = p.sends(t, "")
	if !codex.Steers(w.Body) {
		t.Fatalf("begins a turn: %s", w.Body)
	}
	check(t, p.settleInput(t.Context(), w, client.Written))
	p.writes(t, p.k, `{"id":"turn/steer:`+w.LineID+`","result":{"turnId":"`+turn+`"}}`+"\n", codexItem("started", turn, `{"type":"userMessage","id":"u","clientId":"`+w.LineID+`"}`))
	p.shows(t, "Wide 2.0 medium -> Vast 3.0 high")
	p.ends(t, turn)

	// One that the box didn't write is made anew.
	check(t, p.settleInput(t.Context(), p.sends(t, "vast high"), client.NotWritten))
	check(t, p.pick(t, "wide", "max"))
	w = p.goes(t, "wide max")
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	check(t, p.pick(t, "", "low"))
	p.ends(t, p.begins(t, p.goes(t, "wide low")))
	p.shows(t, "Wide 2.0 low")
	p.passesOn(t, "wide low")
	p.ends(t, p.begins(t, p.sends(t, "")))

	// One that Codex refused leaves the pick for the next.
	check(t, p.pick(t, "plain", ""))
	w = p.sends(t, "plain low") // the harness would keep the effort, which this model has no use for
	check(t, p.settleInput(t.Context(), w, client.Written))
	p.writes(t, p.k, `{"id":"turn/start:`+w.LineID+`","error":{"code":-32600,"message":"no"}}`+"\n")
	p.shows(t, "Wide 2.0 low -> Plain 1.0")
	p.ends(t, p.begins(t, p.sends(t, "plain low")))
	p.shows(t, "Plain 1.0")
}

// How full the context is stands through a pick that waits, and is gone once a turn uses the
// pick, until the harness counts again.
func TestTurnModelContext(t *testing.T) {
	p := newTurnPeer(t, "")
	shows := func(when, want string) {
		t.Helper()
		a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
		check(t, err)
		got := ""
		if a.Context != nil {
			got = fmt.Sprintf("%d of %d", a.Context.Used, a.Context.Limit)
		}
		if got != want {
			t.Errorf("%s: shows %q, want %q", when, got, want)
		}
	}
	counts := func(used, window int) {
		t.Helper()
		p.writes(t, p.k, fmt.Sprintf(`{"method":"thread/tokenUsage/updated","params":{"threadId":%q,"turnId":"turn","tokenUsage":{"last":{"totalTokens":%d},"modelContextWindow":%d}}}`+"\n",
			thread1, used, window))
	}
	shows("at first", "")
	turn := p.begins(t, p.sends(t, ""))
	counts(30000, 258400)
	shows("counted", "30000 of 258400")
	p.ends(t, turn)
	turn = p.begins(t, p.sends(t, ""))
	shows("the next turn", "30000 of 258400")
	p.ends(t, turn)

	check(t, p.pick(t, "wide", ""))
	w := p.sends(t, "wide medium")
	shows("a pick waits", "30000 of 258400")
	turn = p.begins(t, w)
	shows("it is used", "")
	counts(31000, 475000)
	shows("counted again", "31000 of 475000")
	p.ends(t, turn)
	p.ends(t, p.begins(t, p.sends(t, "")))
	shows("after it", "31000 of 475000")

	p.resumed(t, "wide", `"medium"`)
	shows("resumed", "")
	counts(31000, 475000)
	shows("resumed and counted", "31000 of 475000")

	p.exec(t, "UPDATE box_processes SET bad_move=1 WHERE process=?", p.k.Process)
	shows("no longer followed", "")
}

// To pick what's in use takes the pick back, unless a message with it is on its way.
func TestTurnModelTakenBack(t *testing.T) {
	p := newTurnPeer(t, "")
	check(t, p.pick(t, "wide", "max"))
	check(t, p.pick(t, "vast", "low"))
	p.shows(t, "Vast 3.0 low")
	w := p.sends(t, "")
	p.ends(t, p.begins(t, w))

	check(t, p.pick(t, "wide", "max"))
	w = p.sends(t, "wide max")
	check(t, p.pick(t, "vast", "low"))
	p.ends(t, p.begins(t, w))
	p.shows(t, "Wide 2.0 max -> Vast 3.0 low")
	p.ends(t, p.begins(t, p.sends(t, "vast low")))
	p.shows(t, "Vast 3.0 low")

	// The model in use comes back with the effort in use, which the harness's settings may have set.
	p = newTurnPeer(t, "")
	p.exec(t, "UPDATE turn_models SET effort='high'")
	check(t, p.pick(t, "wide", ""))
	check(t, p.pick(t, "", "low"))
	check(t, p.pick(t, "vast", ""))
	p.shows(t, "Vast 3.0 high")
	check(t, p.pick(t, "wide", "")) // with the effort that was picked for it
	p.shows(t, "Vast 3.0 high -> Wide 2.0 low")

	// Also where the harness doesn't list the model in use, or its effort.
	p.exec(t, "UPDATE turn_models SET model='own'")
	check(t, p.pick(t, "own", ""))
	p.shows(t, "own high")
	p.exec(t, "UPDATE turn_models SET model='wide'")
	check(t, p.pick(t, "vast", ""))
	check(t, p.pick(t, "wide", ""))
	p.shows(t, "Wide 2.0 high")
	check(t, p.pick(t, "vast", ""))
	p = newTurnPeer(t, "")
	p.exec(t, "UPDATE turn_models SET model='own',effort='high'")
	check(t, p.pick(t, "wide", "max"))
	w = p.sends(t, "wide max")
	check(t, p.pick(t, "own", ""))
	p.ends(t, p.begins(t, w))
	p.shows(t, "Wide 2.0 max -> own high")

	// A message that wasn't written named nothing. It can go into a turn that opened meanwhile.
	for _, turn := range []string{"", "own"} {
		p = newTurnPeer(t, "")
		check(t, p.pick(t, "wide", "max"))
		w := p.sends(t, "wide max")
		check(t, p.settleInput(t.Context(), w, client.NotWritten))
		if turn == "" {
			check(t, p.pick(t, "vast", ""))
			p.shows(t, "Vast 3.0 low")
			continue
		}
		p.writes(t, p.k, codexTurn(thread1, turn, "inProgress"), codexWorks(turn))
		if w = p.goes(t, ""); !codex.Steers(w.Body) {
			t.Fatalf("begins a turn: %s", w.Body)
		}
		check(t, p.settleInput(t.Context(), w, client.Written))
		p.writes(t, p.k, `{"id":"turn/steer:`+w.LineID+`","result":{"turnId":"`+turn+`"}}`+"\n")
		p.shows(t, "Vast 3.0 low -> Wide 2.0 max")
	}
}

// The effort that goes with a model where none is picked, and what is refused.
func TestTurnModelEfforts(t *testing.T) {
	p := newTurnPeer(t, "")
	refused := func(model, effort string) {
		t.Helper()
		if err := p.pick(t, model, effort); !errors.Is(err, ErrNoModels) {
			t.Errorf("takes %q %q: %v", model, effort, err)
		}
	}
	refused("huge", "")
	refused("vast", "max")
	refused("plain", "low")
	p.shows(t, "Vast 3.0 low")
	check(t, p.pick(t, "odd", "")) // it has no default, but the effort in use
	p.shows(t, "Vast 3.0 low -> Odd 1.0 low")
	check(t, p.pick(t, "wide", ""))
	p.shows(t, "Vast 3.0 low -> Wide 2.0 medium")
	refused("odd", "")
	p.shows(t, "Vast 3.0 low -> Wide 2.0 medium")
	check(t, p.pick(t, "", "max"))
	check(t, p.pick(t, "odd", "")) // the effort that was picked stays
	p.shows(t, "Vast 3.0 low -> Odd 1.0 max")
	check(t, p.pick(t, "vast", "")) // and comes back with a model that has it
	check(t, p.pick(t, "wide", ""))
	p.shows(t, "Vast 3.0 low -> Wide 2.0 max")

	p = newTurnPeer(t, "max")
	check(t, p.pick(t, "wide", "")) // the effort that its start named
	p.shows(t, "Vast 3.0 low -> Wide 2.0 max")

	// An agent from before this was saved: what it uses isn't known, and only a model can be picked.
	p.exec(t, "DELETE FROM turn_models")
	p.shows(t, "")
	refused("", "low")
	check(t, p.pick(t, "wide", ""))
	p.shows(t, " -> Wide 2.0 medium")
	p.ends(t, p.begins(t, p.sends(t, "wide medium")))
	p.shows(t, "Wide 2.0 medium")
}

// What the harness says at a Resume decides over a pick that waits.
func TestTurnModelResumed(t *testing.T) {
	for _, tc := range []struct {
		name, model, effort, shows, passesOn string
		unknown                              bool // what became of a message with the pick
	}{
		{"nothing newer", "vast", "null", "Vast 3.0 low -> Wide 2.0 max", "Big 1.0", false},
		{"nothing newer, as it wasn't taken", "vast", "null", "Vast 3.0 low -> Wide 2.0 max", "Big 1.0", true},
		{"it had been taken", "wide", `"max"`, "Wide 2.0 max", "wide max", true},
		{"changed elsewhere", "odd", `"low"`, "Odd 1.0 low", "odd low", false},
		{"changed elsewhere since it was taken", "odd", `"low"`, "Odd 1.0 low", "odd low", true},
		{"another effort elsewhere", "vast", `"high"`, "Vast 3.0 high", "vast high", false},
		{"one that isn't listed", "own", "null", "own", "own", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, reopens := range []bool{false, true} {
				p := newTurnPeer(t, "")
				check(t, p.pick(t, "wide", "max"))
				if tc.unknown {
					check(t, p.settleInput(t.Context(), p.sends(t, "wide max"), client.Written))
				}
				if reopens {
					p.reopened(t)
				}
				p.resumed(t, tc.model, tc.effort)
				if reopens {
					p.reopened(t)
				}
				p.shows(t, tc.shows)
				p.passesOn(t, tc.passesOn)
				names := ""
				if strings.Contains(tc.shows, "->") {
					names = "wide max"
				}
				p.sends(t, names)
			}
		})
	}

	p := newTurnPeer(t, "")
	check(t, p.pick(t, "wide", "max"))
	check(t, p.settleInput(t.Context(), p.sends(t, "wide max"), client.Written))
	p.resumed(t, "vast", "null")
	check(t, p.pick(t, "vast", "")) // no answer comes any more, so this takes the pick back
	p.shows(t, "Vast 3.0 low")
	p.resumed(t, "vast", `"high"`)
	p.resumed(t, "odd", `"low"`)
	check(t, p.pick(t, "wide", "")) // with the effort that was set elsewhere
	p.shows(t, "Odd 1.0 low -> Wide 2.0 low")

	// Before an update nobody saved what was in use, so a pick isn't older than what's said.
	p = newTurnPeer(t, "")
	p.exec(t, "DELETE FROM turn_models")
	check(t, p.pick(t, "wide", "max"))
	p.resumed(t, "odd", `"low"`)
	p.shows(t, "Odd 1.0 low -> Wide 2.0 max")
}

// Sending a separate request says nothing about what a new process remembers.
func TestRestartSettings(t *testing.T) {
	before := modelUse{"1", "low"}
	pending := &modelUse{"3", "medium"}
	for _, tc := range []struct {
		name                      string
		forgetModel, forgetEffort bool
		pick                      *modelUse
		said                      modelUse
		want                      *modelUse
		inherited                 string
	}{
		{"both persist", false, false, nil, modelUse{"2", "high"}, nil, "2 high"},
		{"effort persists", true, false, nil, modelUse{"2", "high"}, &modelUse{"1", "high"}, "1 high"},
		{"model persists", false, true, nil, modelUse{"2", "high"}, &modelUse{"2", "low"}, "2 low"},
		{"pending and unchanged effort", true, false, pending, modelUse{"2", "low"}, pending, "1 low"},
		{"pending and newer effort", true, false, pending, modelUse{"2", "high"}, &modelUse{"3", "high"}, "1 high"},
		{"pending already applied", true, false, pending, *pending, nil, "3 medium"},
		{"persistent model without levels", false, false, pending, modelUse{"1", ""}, pending, "1 low"},
		{"same model without levels", true, false, nil, modelUse{"1", ""}, &before, "1 low"},
		{"empty persistent report", false, false, pending, modelUse{}, pending, "1 low"},
		{"no levels on default", true, false, nil, modelUse{"2", ""}, &before, "1 low"},
		{"pending across default without levels", true, false, pending, modelUse{"2", ""}, pending, "1 low"},
		{"both forgotten", true, true, nil, modelUse{}, &before, "1 low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTurnPeer(t, "")
			p.resumed(t, "vast", "null") // leave the resume request unclaimed for the synthetic reply
			h := codec{forgetsModelOnRestart: tc.forgetModel, forgetsEffortOnRestart: tc.forgetEffort,
				setModel: func(string, string, modelUse) (inputLine, error) { panic("unexpected delivery at resume") }}
			ctx := t.Context()
			payload, err := json.Marshal(tc.said)
			check(t, err)
			check(t, p.db.Tx(ctx, func(c *sql.Conn) error {
				if err := chooseUsed(ctx, c, p.k.Box, "x", before); err != nil {
					return err
				}
				was := turnModel{now: before, next: tc.pick, level: before.Effort}
				return was.save(ctx, c, p.k.Box, "x", true)
			}))
			p.reopened(t)
			check(t, p.db.Tx(ctx, func(c *sql.Conn) error {
				return h.resumeModels(ctx, c, p.k, payload)
			}))
			got, found, err := readTurnModel(ctx, p.db.DB, p.k.Box, "x")
			check(t, err)
			wantNow := tc.said
			if !tc.forgetModel && !tc.forgetEffort && tc.said.Effort == "" {
				wantNow = before
			}
			if !found || got.now != wantNow || (got.next == nil) != (tc.want == nil) || got.next != nil && *got.next != *tc.want {
				t.Errorf("now %+v next %+v, want %+v next %+v", got.now, got.next, wantNow, tc.want)
			}
			wantLevel := before.Effort
			if !tc.forgetEffort && tc.said.Effort != "" {
				wantLevel = tc.said.Effort
			}
			if got.level != wantLevel {
				t.Errorf("level %q, want %q", got.level, wantLevel)
			}
			p.passesOn(t, tc.inherited)
		})
	}
}

func TestInitialSettings(t *testing.T) {
	for _, model := range []bool{true, false} {
		for _, effort := range []bool{true, false} {
			t.Run(fmt.Sprintf("forgetModel=%t/forgetEffort=%t", model, effort), func(t *testing.T) {
				p := newTurnPeer(t, "low")
				p.exec(t, "DELETE FROM turn_models")
				p.exec(t, "UPDATE agent_choices SET value='1',took=0 WHERE kind='model' AND request=0")
				p.exec(t, "UPDATE agent_choices SET took=0 WHERE kind='effort' AND request=0")
				h := codec{forgetsModelOnRestart: model, forgetsEffortOnRestart: effort, setModel: func(string, string, modelUse) (inputLine, error) { panic("early delivery") }}
				ctx := t.Context()
				check(t, p.db.Tx(ctx, func(c *sql.Conn) error { return h.resumeModels(ctx, c, p.k, []byte(`{"model":"2","effort":"high"}`)) }))
				got, _, err := readTurnModel(ctx, p.db.DB, p.b.ID, "x")
				check(t, err)
				if got.level != "low" || got.next == nil || *got.next != (modelUse{"1", "low"}) {
					t.Errorf("level %q, next %+v", got.level, got.next)
				}
			})
		}
	}
}

func TestRestartMissingModel(t *testing.T) {
	for _, forgetModel := range []bool{false, true} {
		p := newTurnPeer(t, "")
		p.resumed(t, "1", `"low"`)
		h := codec{forgetsModelOnRestart: forgetModel, forgetsEffortOnRestart: !forgetModel}
		ctx := t.Context()
		check(t, p.db.Tx(ctx, func(c *sql.Conn) error {
			if err := chooseUsed(ctx, c, p.k.Box, "x", modelUse{"1", "low"}); err != nil {
				return err
			}
			if forgetModel {
				if _, err := c.ExecContext(ctx, "UPDATE turn_models SET model=''"); err != nil {
					return err
				}
			}
			return h.resumeModels(ctx, c, p.k, []byte(`{"effort":"high"}`))
		}))
		got, _, err := readTurnModel(ctx, p.db.DB, p.b.ID, "x")
		check(t, err)
		want := "low"
		if forgetModel {
			want = "high"
		}
		if got.next == nil || *got.next != (modelUse{"1", want}) {
			t.Errorf("forget model %t, next %+v", forgetModel, got.next)
		}
	}
}

func TestTellModelEffort(t *testing.T) {
	for _, tc := range []struct{ model, level, want string }{
		{"wide", "high", "wide-medium"}, {"plain", "high", "plain"}, {"odd", "high", "odd-low"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			p := newAgyInterruptPeer(t)
			p.c.writes(t, p.k, p.result("end_turn"))
			p.exec(t, "INSERT INTO harness_lists VALUES('agy',?,0)", turnList)
			p.exec(t, "INSERT INTO turn_models VALUES(?,'x','vast','high',?,?,'high',0,NULL,NULL)", p.b.ID, tc.model, tc.level)
			ctx := t.Context()
			heads, err := p.holdHeads(ctx, p.b)
			check(t, err)
			pick, err := waitingPick(ctx, p.db.DB, heads[0])
			check(t, err)
			h := codecs[pick.harness]
			h.forgetsEffortOnRestart = false
			done := attempt(func() error {
				if tc.model == "plain" {
					_, err := p.r.tellModel(ctx, heads[0])
					return err
				}
				_, err := p.r.tellPick(ctx, heads[0], pick, h)
				return err
			})
			q := receive(t, p.writes)
			p.reply <- "written"
			check(t, receive(t, done))
			if !strings.Contains(string(q.Data), `"modelId":"`+tc.want+`"`) {
				t.Errorf("got %s, want %s", q.Data, tc.want)
			}
			got, _, err := readTurnModel(ctx, p.db.DB, p.b.ID, "x")
			check(t, err)
			if got.level != "high" || got.named == nil || got.next == nil || *got.named != *got.next || tc.model != "plain" && got.named.Model+"-"+got.named.Effort != tc.want {
				t.Errorf("level %q named %+v next %+v", got.level, got.named, got.next)
			}
		})
	}
}

func TestPickUsedSetting(t *testing.T) {
	p := newAgyInterruptPeer(t)
	p.exec(t, "INSERT INTO harness_lists VALUES('agy',?,0)", turnList)
	p.exec(t, "INSERT INTO turn_models VALUES(?,'x','vast','high','wide','medium','medium',0,NULL,NULL)", p.b.ID)
	ctx := t.Context()
	check(t, p.m.pickForTurn(ctx, AgentChoice{Box: p.b.ID, Agent: "x", Run: p.k.Job, Model: "vast", Effort: "high"}, "agy"))
	got, _, err := readTurnModel(ctx, p.db.DB, p.b.ID, "x")
	check(t, err)
	level, err := chosen(ctx, p.db.DB, p.b.ID, "x", "effort")
	check(t, err)
	if got.next != nil || level != "high" || got.level != level {
		t.Errorf("choice %q settings %+v", level, got)
	}
}

func TestRegisterLineVersions(t *testing.T) {
	for _, line := range []string{"", claudeCodec().line} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("registered invalid line version", line)
				}
			}()
			other := agyCodec()
			other.line = line
			register(claudeCodec(), other)
		}()
	}
}

// An empty resume must release a pick that was sent but never acknowledged.
func TestRestartUnansweredSetting(t *testing.T) {
	p := newTurnPeer(t, "")
	p.resumed(t, "vast", "null")
	ctx := t.Context()
	check(t, p.pick(t, "wide", "max"))
	w := p.sends(t, "wide max")
	check(t, p.settleInput(ctx, w, client.Written))
	before, err := waitingPick(ctx, p.db.DB, w)
	check(t, err)
	if before.state != "told" || before.request != int64(w.HubID) {
		t.Fatalf("before resume: %+v", before)
	}
	h := codec{setModel: func(string, string, modelUse) (inputLine, error) { panic("unexpected delivery at resume") }}
	check(t, p.db.Tx(ctx, func(c *sql.Conn) error { return h.resumeModels(ctx, c, p.k, []byte(`{}`)) }))
	got, _, err := readTurnModel(ctx, p.db.DB, p.b.ID, "x")
	check(t, err)
	after, err := waitingPick(ctx, p.db.DB, w)
	check(t, err)
	if got.named != nil || got.next == nil || *got.next != before.use || after.state != "tell" {
		t.Errorf("after resume: named %+v next %+v state %q", got.named, got.next, after.state)
	}
}
