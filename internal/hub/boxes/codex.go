package boxes

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// codexFullAccess is the mode of every Codex agent, by the word it's saved as: it asks for nothing
// (start.codex).
const codexFullAccess = "default"

func codexCodec() codec {
	return codec{
		harness: Harness{
			Kind: "codex", Name: "Codex", Places: []string{"host", "box"}, Models: true, RereadsLogin: new(true),
			ModelNextTurn: true, FolderPrograms: true, AsSet: true, MidTurn: true, Files: true,
			Commands: []string{codex.Compact, codex.Review}, Bare: []string{codex.Compact},
			Alone: []string{codex.Compact, codex.Review}, TerminalOnly: codex.TerminalOnly,
			Terminal: []string{"codex", "resume"},
		},
		line: codex.LineVersion, text: codex.PromptText, decode: codex.DecodeRead, suspends: codex.Suspends, stderr: codex.Stderr, unready: codex.Unready,
		payload: codex.PayloadVersion, turnEnd: codex.TurnEnd, offered: true, inheritsEffort: true,
		view: &threadView, doing: codex.ActivityOf, modes: []string{codexFullAccess}, noAsk: codexFullAccess,
		first: "handshake", last: "thread", step: (*router).codexStep, assigns: true, receipt: codexReceipt, dropsEmptySession: true,
		onIdle: (*liveLoop).askSkills,
		steers: codex.Steers, settleSteer: settleSteer,
		rehold: func(w input) (inputLine, error) {
			// A steer names a turn that ends before the next attempt. Keep
			// the resolved skill or text choice when holding it again.
			version := textVersion
			if codex.PromptSkill(w.Body) != nil {
				version = skillVersion
			}
			return heldTextLine(w.LineID, codex.PromptText(w.Body), version)
		},
		endedTurns: endedTurns, onRelease: (records).steersLeft,
		encodeHeld: func(id, text string) (inputLine, error) {
			if _, _, ok := codex.Slash(text); ok {
				return heldTextLine(id, text, slashVersion)
			}
			return heldTextLine(id, text, textVersion)
		},
		launch: func(r *router, ctx context.Context, i startIntent, _ registryScan, msg messaging, in startIn) (start, error) {
			return r.startCodex(ctx, i, msg, in)
		},
		dispatch: func(ctx context.Context, c *sql.Conn, _ *gate, w *input, turn string) (bool, error) {
			ok, err := takesNext(ctx, c, *w, turn)
			if err != nil || !ok {
				return false, err
			}
			return encodeHeld(ctx, c, w, turn)
		},
		turnsDown: func(ctx context.Context, db *sql.DB, w *input) (string, error) {
			_, _, reason, err := codexSkill(ctx, db, w)
			return reason, err
		},
		interrupt: codexInterrupt, inner: codex.OpenTurn,
		commands: codexCommands, saveCommands: saveCodexCommands, commandsTable: "codex_lists",
		askModels: codexAskModels(),
		stop: func(w input, p adapter.Checkpoint, session, turn string) (inputLine, bool, error) {
			names, told := codex.OpenTurn(p.State, turn)
			line, err := codexInterrupt(w, session, names)
			return line, err == nil && told, nil // without a turn that can be named, just close the input
		},
		refuse: func(id string, p permission) (inputLine, error) {
			return codexLine(codex.RefuseLine(id, p.request, p.method))
		},
	}
}

func codexCommands() []adapter.SlashCommand {
	raw := codex.Commands()
	out := make([]adapter.SlashCommand, len(raw))
	for i, c := range raw {
		out[i] = adapter.SlashCommand{
			Name: c.Name, Hint: c.Hint, Description: c.Description,
			Own: c.Own, Files: c.Files, Bare: c.Bare, Alone: c.Alone, Gone: c.Gone,
		}
	}
	return out
}

func codexAskModels() *question {
	return &question{
		begin: func(home, folder string) (client.Command, []byte, error) {
			cmd, err := codex.Command(home, codex.Start{Folder: folder})
			hello, bad := codex.InitializeLine(askID(0))
			list, worse := codex.ModelsLine(askID(1))
			return cmd, slices.Concat(hello.Bytes, []byte("{\"method\":\"initialized\"}\n"), list.Bytes), errors.Join(err, bad, worse)
		},
		answers: 2,
		heard:   [2]string{".codex/models_cache.json", "models"},
	}
}

func saveCodexCommands(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var had string
	if err := c.QueryRowContext(ctx, `SELECT coalesce(a.list,'[]') FROM box_starts s LEFT JOIN codex_lists a USING(box,agent)
		WHERE s.box=? AND s.job=?`, k.Box, k.Job).Scan(&had); err != nil {
		return err
	}
	var old []codex.SlashCommand
	var now struct {
		Commands []codex.SlashCommand `json:"commands"`
	}
	if err := errors.Join(json.Unmarshal([]byte(had), &old), json.Unmarshal(payload, &now)); err != nil {
		return err
	}
	now.Commands = codex.KeepGone(old, now.Commands)
	payload, _ = json.Marshal(now)
	if err := changeOne(ctx, c, `INSERT OR REPLACE INTO codex_lists(box,agent,list)
		SELECT box,agent,coalesce(CAST(?3 AS TEXT)->'commands','[]') FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, payload); err != nil {
		return err
	}
	return settleHeld(ctx, c, k.Box, k.Job)
}

// commandBegan saves which command of the user's began a turn, if a receipt says so.
func commandBegan(ctx context.Context, c *sql.Conn, k child, e event) error {
	var said struct{ Command string }
	if json.Unmarshal(e.Payload, &said); said.Command == "" || e.Turn == "" {
		return nil
	}
	return changeOne(ctx, c, `INSERT OR REPLACE INTO codex_commands(box,agent,turn,line,command)
		SELECT box,agent,?3,?4,?5 FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, e.Turn, e.Correlation, said.Command)
}

// begunBy has the turns of a Codex agent that commands of the user's began.
func (m *Manager) begunBy(ctx context.Context, k viewKey) (map[string]codex.Begun, error) {
	rows, err := m.store.DB.QueryContext(ctx, "SELECT turn,line,command FROM codex_commands WHERE box=? AND agent=?", k.box, k.agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]codex.Begun{}
	for rows.Next() {
		var turn string
		var b codex.Begun
		if err := rows.Scan(&turn, &b.Line, &b.Command); err != nil {
			return nil, err
		}
		all[turn] = b
	}
	return all, rows.Err()
}

// startCodex starts a Codex agent, as startClaude does. The live loop then takes it
// through its steps. No other program can have its thread open: Codex sees to that.
func (r *router) startCodex(ctx context.Context, i startIntent, msg messaging, in startIn) (start, error) {
	if i.Kind != "agent" || i.Harness != "codex" || i.Requested.Mode != "" && i.Requested.Mode != codexFullAccess {
		return start{}, codex.ErrInput
	}
	return r.issueStart(ctx, i, func(s *start) (client.Command, error) {
		home, state, err := r.enabled(ctx, i.Harness)
		if err != nil {
			return client.Command{}, err
		}
		in.addTo(s)
		if s.Operation != "resume" { // else planStart copied the origin's
			s.begunBy()
			s.Resolved = startChoices{Mode: codexFullAccess, Model: cmp.Or(s.Requested.Model, "default"),
				Folder: cmp.Or(in.folder, inHome(home, s.Requested.Folder))}
		}
		with := s.codex()
		with.Programs = msg.programs(s.Box)
		at := r.place()
		if s.Box != launch.HostID { // the user can log in there at any time
			if there, err := codex.Installed.At(ctx, at, struct{}{}); err != nil {
				return client.Command{}, err
			} else if !there {
				return client.Command{}, r.needsRestart(ctx, i.Harness)
			}
			if out, err := codex.LoggedOut.At(ctx, at, struct{}{}); err != nil {
				return client.Command{}, err
			} else if out {
				return client.Command{}, r.loggedOut(ctx, i.Harness)
			}
		}
		if with.Project, err = codex.Project.At(ctx, at, with.Folder); err != nil {
			return client.Command{}, err
		}
		with.NoSuggest = r.withoutSuggest(ctx, at)
		cmd, err := codex.Command(home, with)
		if err == nil {
			cmd.Env = append(append(cmd.Env, msg.env(s.Box, s.Job, state)...), in.env...)
		}
		return cmd, err
	})
}

const (
	suggestWait = 6 * time.Second // for Codex's answer, its wait for a turn in a box included
	suggestRoom = 3 * time.Second // a start with less time left doesn't ask
)

// withoutSuggest says whether a Codex agent starts with its suggestions off. Codex ends at once if it's
// told to turn off what it doesn't know, so one that can't be asked starts as it always did. Asking
// takes at most half of the time that the start has left.
func (r *router) withoutSuggest(ctx context.Context, at ops.Place) bool {
	wait := suggestWait
	if end, ok := ctx.Deadline(); ok {
		left := time.Until(end)
		if left < suggestRoom {
			return false
		}
		wait = min(wait, left/2)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	last, _ := r.probed.Load(codex.WithoutSuggest.Name)
	had, _ := last.(codex.Suggest)
	now, err := codex.WithoutSuggest.At(ctx, at, had)
	if err != nil {
		log.Printf("box %s: Codex starts with its suggestions on: %v", r.local.id, err)
		return false
	}
	r.probed.Store(codex.WithoutSuggest.Name, now)
	return now.File != "" && !now.NoOff
}

// codex is what Codex is told of a start. It has the user's whole access and doesn't ask first, as
// Claude Code: on the host by the owner's decision for it, and in a box because that is the boundary.
func (s *start) codex() codex.Start {
	c := codex.Start{Folder: s.Resolved.Folder, Instructions: stockText(s), FullAccess: true}
	if s.Operation != "create" {
		c.Thread = s.Session
	}
	// A thread keeps the model and the effort that it used last, also in a terminal.
	if s.Operation == "create" && s.Resolved.Model != "default" {
		c.Model, c.Effort = s.Resolved.Model, s.Requested.Effort
	}
	return c
}

// codexStep sends a Codex agent a step of its start, made from what is saved of it, so
// that any hub can go on with a start.
func (r *router) codexStep(ctx context.Context, k child, kind string) (input, error) {
	w := input{child: k, request: request{Source: "hub", Key: startSteps[kind].key + k.Job, Kind: kind}}
	return r.startStep(ctx, w, func(ctx context.Context, db records) (input, bool, error) {
		return db.saveLine(ctx, k, w.request, nil, func() (inputLine, error) {
			id := adapter.LineID(w.Box, w.Source, w.Key)
			line, err := codex.InitializeLine(id)
			if kind == "thread" {
				var s start
				if s, err = scanStart(db.db.DB.QueryRowContext(ctx, selectStart+" WHERE box=? AND job=?", k.Box, k.Job)); err != nil {
					return inputLine{}, err
				}
				if err := r.describe(ctx, &s); err != nil {
					return inputLine{}, err
				}
				with := s.codex()
				if with.Model != "" && with.Effort == "" {
					if with.Effort, err = db.usualEffort(ctx, s.Harness, with.Model); err != nil {
						return inputLine{}, err
					}
				}
				if line, err = codex.ThreadLine(id, with); err != nil {
					return inputLine{}, err
				}
				// In the same write, as no step waits for the answers. The models are there for the
				// next start. The skills are asked for first: the first message may name one.
				var skills, list adapter.Line
				if skills, err = codex.SkillsLine(adapter.LineID(w.Box, w.Source, "skills:"+k.Job), with.Folder, 0); err != nil {
					return inputLine{}, err
				}
				list, err = codex.ModelsLine(adapter.LineID(w.Box, w.Source, "models:"+k.Job))
				ready, thread, _ := bytes.Cut(line.Bytes, []byte("\n"))
				line.Bytes = slices.Concat(ready, []byte("\n"), skills.Bytes, thread, list.Bytes)
			}
			return codexLine(line, err)
		})
	})
}

// askSkills asks a Codex agent again for its skills, beside the loop, once Codex has said that they
// changed, and one that began under a hub from before they were asked for.
func (x *liveLoop) askSkills(a *liveAgent) {
	listed, changes := codex.Lists(a.state)
	// The first time they are asked for with the thread.
	if had, seen := x.skills.Load(a.Run); x.tended(a.Process) || listed || seen && had == changes {
		return
	}
	x.skills.Store(a.Run, changes)
	k, name, folder := a.child, a.Agent, a.folder
	x.beside.Go(func() {
		q := ofHub("skills")
		line, err := codexLine(codex.SkillsLine(adapter.LineID(k.Box, q.Source, q.Key), folder, changes))
		if err != nil {
			log.Printf("box %s: agent %s: can't be asked for its skills: %v", k.Box, name, err)
			return
		}
		sum := sha256.Sum256(line.Body)
		w, err := x.issueAlone(input{child: k, request: q, inputLine: line, LineBytes: len(line.Body), digest: sum[:]},
			func(ctx context.Context, db records, begin func() error) (input, bool, error) {
				if err := begin(); err != nil {
					return input{}, false, err
				}
				return db.saveAsk(ctx, input{child: k, request: q, inputLine: line, LineBytes: len(line.Body), digest: sum[:]}, "")
			})
		if err == nil && w.Outcome != client.NotWritten {
			return
		}
		// A message may wait for the answer, so it's asked again, not at once.
		select {
		case <-x.ctx.Done():
		case <-time.After(askAgain):
			log.Printf("box %s: agent %s: not asked for its skills: %v", k.Box, name, err)
			x.skills.CompareAndDelete(a.Run, changes)
			x.m.Wake(k.Box)
		}
	})
}

// askAgain is how long the hub waits after a question that the box didn't take.
const askAgain = time.Second

func codexLine(line adapter.Line, err error) (inputLine, error) {
	return inputLine{LineID: line.ID, LineVersion: codex.LineVersion, Body: line.Bytes}, err
}

// codexInterrupt is the line of a Stop or an Interrupt w that ends this turn.
func codexInterrupt(w input, thread, turn string) (inputLine, error) {
	return codexLine(codex.InterruptLine(adapter.LineID(w.Box, w.Source, w.Key), thread, turn))
}

// codexReceipt is what the answer to a prompt says of it, in the words that the records
// have for Claude Code's.
func codexReceipt(o adapter.Observation) []byte {
	if o.Kind == "receipt" {
		var p struct {
			State   string `json:"state"`
			Command string `json:"command,omitempty"`
		}
		json.Unmarshal(o.Payload, &p)
		p.State = "started"
		b, _ := json.Marshal(p)
		return b
	}
	return slices.Concat([]byte(`{"state":"refused",`), o.Payload[1:])
}

// endedTurns has those of the turns that receipts name which have ended already.
func endedTurns(ctx context.Context, c *sql.Conn, k child, events []event) (map[string]bool, error) {
	ended := make(map[string]bool)
	for _, e := range events {
		if e.Kind != "receipt" {
			continue
		}
		var over bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_events INDEXED BY box_event_turn WHERE box=? AND instance=?
			AND process=? AND turn=? AND kind='result' AND decision='applied')`, k.Box, k.Instance, k.Process, e.Turn).Scan(&over); err != nil {
			return nil, err
		}
		ended[e.Turn] = over
	}
	return ended, nil
}

// takesNext says whether a Codex agent can be sent w now: if it's the oldest on hold, and no
// turn is open or the open one is between two steps. A message that a turn didn't take waits
// for a turn of its own, and so does any once the open turn was interrupted. While Codex
// hasn't taken the message before w, that may still begin a turn or go into the open one. As
// each waits for the one before, only the last is looked at. A command that begins a turn of its own
// would end the open one, so it waits for that to end.
func takesNext(ctx context.Context, c *sql.Conn, w input, turn string) (ok bool, err error) {
	var barred bool
	var state []byte
	err = c.QueryRowContext(ctx, `SELECT `+isNext+` AND coalesce((SELECT EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match
				WHERE e.box=r.box AND e.matched_hub_id=r.hub_id AND e.kind='receipt' AND e.decision='applied')
			FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			WHERE i.box=?1 AND i.instance=?2 AND i.process=?3 AND r.kind='message' ORDER BY i.input_id DESC LIMIT 1),1),
		EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match WHERE e.box=?1 AND e.matched_hub_id=?4 AND e.kind='untaken')
			OR ?7<>'' AND EXISTS (SELECT 1 FROM box_requests r INDEXED BY box_request_job JOIN box_inputs i USING(box,source,request_key)
				WHERE r.box=?1 AND r.job=?5 AND r.kind='interrupt' AND r.turn=?7 AND i.outcome<>'notWritten'),
		(SELECT adapter_state FROM box_processes WHERE box=?1 AND instance=?2 AND process=?3)`,
		w.Box, w.Instance, w.Process, w.HubID, w.Job, w.Source, turn).Scan(&ok, &barred, &state)
	run, _ := w.asks()
	return ok && (turn == "" || !barred && run == "" && codex.BetweenSteps(state)), err
}

// encodeHeld makes a message on hold the line that Codex is sent: one that begins a turn, or
// goes into the open one. One that the box didn't take may be the first already, and is made anew:
// the user may have picked another model since. It isn't ok while the message waits for Codex's
// skills or is about to be turned down.
func encodeHeld(ctx context.Context, c *sql.Conn, w *input, turn string) (ok bool, err error) {
	skill, wait, reason, err := codexSkill(ctx, c, w)
	if err != nil || wait || reason != "" {
		return false, err
	}
	var thread string
	if err := c.QueryRowContext(ctx, "SELECT session FROM box_starts WHERE box=? AND job=?", w.Box, w.Job).Scan(&thread); err != nil {
		return false, err
	}
	var line inputLine
	text := w.heldText()
	if run, _ := w.asks(); run != "" && turn != "" {
		return false, errStale // it would end that turn
	} else if run == codex.Compact {
		line, err = codexLine(codex.CompactLine(w.LineID, thread))
	} else if run == codex.Review {
		_, of, _ := codex.Slash(text)
		line, err = codexLine(codex.ReviewLine(w.LineID, thread, of))
	} else if turn != "" {
		line, err = codexLine(codex.SteerLine(w.LineID, thread, turn, text, skill))
	} else {
		var use modelUse
		if use, err = forTurn(ctx, c, *w); err != nil {
			return false, err
		}
		line, err = codexLine(codex.PromptLine(w.LineID, thread, text, skill, use.Model, use.Effort))
	}
	if err != nil {
		return false, err
	}
	return true, sendAs(ctx, c, w, line)
}

// settleSteer does what Codex said of a message put into its open turn, once that and the
// outcome of the write are both saved. Until then the message keeps its line. Taken, it needs
// that no more. Not taken, it goes back on hold in its place.
func settleSteer(ctx context.Context, c *sql.Conn, k child, hubID uint64) error {
	var key, source, said string
	err := c.QueryRowContext(ctx, `SELECT r.source,r.request_key,(SELECT e.kind FROM box_events e INDEXED BY box_event_match
			WHERE e.box=r.box AND e.matched_hub_id=r.hub_id AND e.kind IN ('receipt','untaken') AND e.decision='applied'
			ORDER BY e.end_offset DESC LIMIT 1) AS said
		FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
		WHERE r.box=? AND r.hub_id=? AND r.state='dispatched' AND r.body IS NOT NULL AND i.outcome='written' AND said IS NOT NULL`,
		k.Box, hubID).Scan(&source, &key, &said)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if said == "receipt" {
		return changeOne(ctx, c, "UPDATE box_requests SET body=NULL WHERE box=? AND hub_id=?", k.Box, hubID)
	}
	w, err := loadInput(ctx, c, k, request{Source: source, Key: key, Kind: "message"})
	if err != nil {
		return err
	}
	return takeBack(ctx, c, w, false)
}

// steersLeft settles the messages that Codex accepted for a turn and whose fate it hadn't said
// when its process ended, as at a Stop: of the run of a job, or with "" of all that an instance
// had. The thread is what its file has from then on, so that says whether the turn took one
// (measured). Where the file can't say it, nobody knows.
//
// ask runs noclip-ops in the box, or is nil once that has ended.
func (r records) steersLeft(ctx context.Context, box, instance, job string, ask ops.Runner) error {
	type left struct {
		child
		home, id, source, key string
		line                  []byte
		hubID                 uint64
	}
	rows, err := r.db.DB.QueryContext(ctx, `SELECT s.job,s.start_id,s.process,b.home,
			r.line_id,r.body,r.source,r.request_key,r.hub_id
		FROM box_starts s JOIN box_processes p USING(box,instance,process) JOIN boxes b ON b.id=s.box
		CROSS JOIN box_requests r INDEXED BY box_request_job ON r.box=s.box AND r.job=s.job
		JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
		WHERE s.box=?1 AND s.instance=?2 AND s.harness='codex' AND (?3='' OR s.job=?3 AND (p.exit_code IS NOT NULL OR p.exit_unknown))
		AND r.state='dispatched' AND r.body IS NOT NULL AND i.outcome='written'`, box, instance, job)
	if err != nil {
		return err
	}
	defer rows.Close()
	var all []left
	for rows.Next() {
		w := left{child: child{startKey: startKey{Box: box, Pending: client.Pending{Instance: instance}}}}
		if err := rows.Scan(&w.Job, &w.ID, &w.Process, &w.home, &w.id, &w.line, &w.source, &w.key, &w.hubID); err != nil {
			return err
		}
		all = append(all, w)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range all {
		kind, payload := "untaken", "{}"
		taken, unread := codex.Took.At(ctx, placeOf(box, w.home, ask), w.line)
		if ctx.Err() != nil {
			return ctx.Err()
		} else if unread != nil {
			log.Printf("box %s: whether message %d to %s was taken can't be told: %v", box, w.hubID, w.Job, unread)
		} else if taken {
			kind, payload = "receipt", `{"state":"started"}`
		}
		if err := r.db.Tx(ctx, func(c *sql.Conn) error {
			if unread != nil {
				return changeOne(ctx, c, "UPDATE box_requests SET body=NULL WHERE box=? AND hub_id=?", box, w.hubID)
			}
			if err := changeOne(ctx, c, `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,correlation,version,payload,decision,matched_hub_id)
				SELECT p.box,p.instance,p.process,'stdout',p.stdout_consumed,(SELECT coalesce(max(ordinal)+1,0) FROM box_events e
					WHERE (e.box,e.instance,e.process,e.stream,e.end_offset)=(p.box,p.instance,p.process,'stdout',p.stdout_consumed)),
					?4,(SELECT turn FROM box_drivers WHERE box=?1 AND job=?5),?6,?7,CAST(?8 AS BLOB),'applied',?9
				FROM box_processes p WHERE p.box=?1 AND p.instance=?2 AND p.process=?3`,
				box, instance, w.Process, kind, w.Job, w.id, codex.PayloadVersion, payload, w.hubID); err != nil {
				return err
			}
			if err := sendChanged(ctx, c, input{child: w.child, request: request{Source: w.source, Key: w.key}, HubID: w.hubID}, ""); err != nil {
				return err
			}
			return settleSteer(ctx, c, w.child, w.hubID)
		}); err != nil {
			return err
		}
	}
	return nil
}

// harnessOf is an agent's, or "" if there is no such agent.
func (r records) harnessOf(ctx context.Context, box, agent string) (harness string, err error) {
	err = r.db.DB.QueryRowContext(ctx, "SELECT coalesce(max(harness),'') FROM box_drivers WHERE box=? AND agent=?", box, agent).Scan(&harness)
	return harness, err
}

// slashVersion marks a held message for Codex that begins as a command does, and so may be one. skillVersion marks one that
// names a skill of Codex's: it goes with that or not at all. A hub from before these doesn't know
// them, and never sends the command as a message.
const (
	slashVersion = "noclip-codex-slash/1"
	skillVersion = "noclip-codex-skill/1"
)

// asks says what a held message is besides its text: a command of Codex's that begins a turn of its
// own, or the skill or whatever else its first word may name. One that went already and came back
// stays what it was.
func (w *input) asks() (run, word string) {
	switch w.LineVersion {
	case codex.LineVersion:
		if s := codex.PromptSkill(w.Body); s != nil {
			return "", s.Name
		}
		return codex.LineRuns(w.Body), ""
	case slashVersion:
		if run = codex.TurnOf(w.heldText()); run == "" {
			word, _, _ = codex.Slash(w.heldText())
		}
	case skillVersion:
		word, _, _ = codex.Slash(w.heldText())
	}
	return run, word
}

// Why a held message is turned down: its /compact has words, which Codex doesn't take, or Codex no
// longer has its skill, and would leave that out without a word.
const (
	noWords = "takes_no_words"
	noSkill = "skill_gone"
)

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// skillOf is what noclip has of a run's skill of this name: where it is, or that it has gone. It
// is neither if Codex never listed one. listed says that this is how things are now.
func skillOf(ctx context.Context, c rowReader, box, job, name string) (path string, gone, listed bool, err error) {
	var state []byte
	err = c.QueryRowContext(ctx, `SELECT p.adapter_state,coalesce(e.value->>'path',''),coalesce(e.value->>'gone',0)
		FROM box_starts s LEFT JOIN box_processes p USING(box,instance,process)
		LEFT JOIN codex_lists a ON a.box=s.box AND a.agent=s.agent
		LEFT JOIN json_each(a.list) e ON e.value->>'name'=?3 AND e.value->>'path'<>''
		WHERE s.box=?1 AND s.job=?2`, box, job, name).Scan(&state, &path, &gone)
	listed, _ = codex.Lists(state)
	return path, gone, listed, err
}

// codexSkill is the skill that a held message names. Until Codex has said which there are, the
// message waits. The name decides, also if its file is another by now.
func codexSkill(ctx context.Context, c rowReader, w *input) (skill *codex.Skill, wait bool, reason string, err error) {
	_, name := w.asks()
	switch name {
	case "":
		return nil, false, "", nil
	case codex.Compact:
		return nil, false, noWords, nil
	}
	path, gone, listed, err := skillOf(ctx, c, w.Box, w.Job, name)
	switch {
	case err != nil:
		return nil, false, "", err
	case !listed:
		return nil, true, "", nil
	case gone, path == "" && w.LineVersion != slashVersion:
		return nil, false, noSkill, nil
	case path == "":
		return nil, false, "", nil
	}
	return &codex.Skill{Name: name, Path: path}, false, "", nil
}

// settled says what a message is whose first word may name a skill, if that's known by now. It
// stays that while the message waits, whatever becomes of the skills. listed says that Codex has
// just listed them.
func settled(ctx context.Context, c rowReader, box, job string, line inputLine, listed bool) (version string, err error) {
	_, name := (&input{inputLine: line}).asks()
	if line.LineVersion != slashVersion || name == "" || name == codex.Compact {
		return line.LineVersion, nil
	}
	path, _, had, err := skillOf(ctx, c, box, job, name)
	switch {
	case path != "":
		return skillVersion, err
	case listed || had:
		return textVersion, err
	}
	return slashVersion, err
}

// settleHeld settles the messages that wait for a run, once its skills are listed.
func settleHeld(ctx context.Context, c *sql.Conn, box, job string) error {
	rows, err := c.QueryContext(ctx, `SELECT hub_id,body FROM box_requests INDEXED BY box_request_held
		WHERE box=? AND job=? AND state='held' AND line_version=?`, box, job, slashVersion)
	if err != nil {
		return err
	}
	defer rows.Close()
	held := map[uint64][]byte{}
	for rows.Next() {
		var id uint64
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return err
		}
		held[id] = body
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for id, body := range held {
		version, err := settled(ctx, c, box, job, inputLine{LineVersion: slashVersion, Body: body}, true)
		if err != nil {
			return err
		}
		if err := changeOne(ctx, c, "UPDATE box_requests SET line_version=? WHERE box=? AND hub_id=?", version, box, id); err != nil {
			return err
		}
	}
	return nil
}
