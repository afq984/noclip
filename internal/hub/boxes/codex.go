package boxes

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

// startCodex starts a Codex agent, as startClaude does. The live loop then takes it
// through its steps. No other program can have its thread open: Codex sees to that.
func (r *router) startCodex(ctx context.Context, i startIntent, msg messaging, in startIn) (start, error) {
	if i.Kind != "agent" || i.Harness != "codex" || i.Requested.Mode != "" && i.Requested.Mode != "default" {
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
			s.Resolved = startChoices{Mode: "default", Model: cmp.Or(s.Requested.Model, "default"),
				Folder: cmp.Or(in.folder, inHome(home, s.Requested.Folder))}
		}
		with := s.codex()
		with.Programs = msg.programs(s.Box)
		cmd, err := codex.Command(home, with)
		if err == nil {
			cmd.Env = append(append(cmd.Env, msg.env(s.Box, s.Job, state)...), in.env...)
		}
		return cmd, err
	})
}

// codex is what Codex is told of a start. On the host it has the user's whole access and
// doesn't ask first, as Claude Code there: that is the owner's decision, for the host alone.
func (s *start) codex() codex.Start {
	c := codex.Start{Folder: s.Resolved.Folder, Instructions: stockText(s), FullAccess: s.Box == launch.HostID}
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
			id := claude.LineID(w.Box, w.Source, w.Key)
			line, err := codex.InitializeLine(id)
			if kind == "thread" {
				var s start
				if s, err = scanStart(db.db.DB.QueryRowContext(ctx, selectStart+" WHERE box=? AND job=?", k.Box, k.Job)); err != nil {
					return inputLine{}, err
				}
				with := s.codex()
				if with.Model != "" && with.Effort == "" {
					if with.Effort, err = db.usualEffort(ctx, k.Box, s.Harness, with.Model); err != nil {
						return inputLine{}, err
					}
				}
				if line, err = codex.ThreadLine(id, with); err != nil {
					return inputLine{}, err
				}
				// In the same write, as no step waits for the answers. The models are there for the
				// next start. The skills are asked for first: the first message may name one.
				var skills, list adapter.Line
				if skills, err = codex.SkillsLine(claude.LineID(w.Box, w.Source, "skills:"+k.Job), with.Folder); err != nil {
					return inputLine{}, err
				}
				list, err = codex.ModelsLine(claude.LineID(w.Box, w.Source, "models:"+k.Job))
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
	if had, seen := x.skills[a.Run]; x.tended(a.Process) || seen && had == changes || !seen && listed {
		return
	}
	x.skills[a.Run] = changes
	k, name, folder := a.child, a.Agent, a.folder
	x.beside.Go(func() {
		q := ofHub("skills")
		line, err := codexLine(codex.SkillsLine(claude.LineID(k.Box, q.Source, q.Key), folder))
		if err == nil {
			_, err = x.askLine(k, q, line, "")
		}
		if err != nil && x.ctx.Err() == nil {
			log.Printf("box %s: agent %s: not asked for its skills: %v", k.Box, name, err)
		}
	})
}

func codexLine(line adapter.Line, err error) (inputLine, error) {
	return inputLine{LineID: line.ID, LineVersion: codex.LineVersion, Body: line.Bytes}, err
}

// codexInterrupt is the line of a Stop or an Interrupt w that ends this turn.
func codexInterrupt(w input, thread, turn string) (inputLine, error) {
	return codexLine(codex.InterruptLine(claude.LineID(w.Box, w.Source, w.Key), thread, turn))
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
	err = c.QueryRowContext(ctx, `SELECT `+oldestHeld+` AND coalesce((SELECT EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match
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
func (r records) steersLeft(ctx context.Context, box, instance, job string) error {
	type left struct {
		child
		home, id, source, key string
		line                  []byte
		hubID                 uint64
	}
	rows, err := r.db.DB.QueryContext(ctx, `SELECT s.job,s.start_id,s.process,CASE WHEN s.box='`+launch.HostID+`' THEN b.home ELSE '' END,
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
		taken, unread := codex.Took(ctx, w.home, w.line)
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

// textVersion marks the body of a held message that is its text, as a JSON string. slashVersion
// marks one for Codex that begins as a command does, and so may be one. A hub from before it doesn't
// know that version, and never sends the command as a message.
const (
	textVersion  = "noclip-text/1"
	slashVersion = "noclip-codex-slash/1"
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
	}
	return run, word
}

// Why a held message is turned down: its /compact has words, which Codex doesn't take, or Codex no
// longer has its skill, and would leave that out without a word.
const (
	noWords = "takes_no_words"
	noSkill = "skill_gone"
)

// codexSkill is the skill that a held message names, if Codex has it now. Until Codex has said
// which there are, the message waits. The name decides, also if its file is another by now.
func codexSkill(ctx context.Context, c interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, w *input) (skill *codex.Skill, wait bool, reason string, err error) {
	_, name := w.asks()
	switch name {
	case "":
		return nil, false, "", nil
	case codex.Compact:
		return nil, false, noWords, nil
	}
	var state []byte
	var path string
	var gone bool
	err = c.QueryRowContext(ctx, `SELECT p.adapter_state,coalesce(e.value->>'path',''),coalesce(e.value->>'gone',0)
		FROM box_starts s JOIN box_processes p USING(box,instance,process)
		LEFT JOIN agent_commands a ON a.box=s.box AND a.agent=s.agent
		LEFT JOIN json_each(a.list) e ON e.value->>'name'=?3 AND e.value->>'path'<>''
		WHERE s.box=?1 AND s.job=?2`, w.Box, w.Job, name).Scan(&state, &path, &gone)
	if err != nil {
		return nil, false, "", err
	}
	switch listed, _ := codex.Lists(state); {
	case !listed:
		return nil, true, "", nil
	case gone:
		return nil, false, noSkill, nil
	case path == "":
		return nil, false, "", nil
	}
	return &codex.Skill{Name: name, Path: path}, false, "", nil
}

// lineFor is a message as it is held for an agent of a harness. For Claude Code that
// is the line it is sent. For another it is the text: its line names the thread, which
// the agent may not have yet.
func (s boxSend) lineFor(harness string) (inputLine, error) {
	q := s.request()
	return heldLine(harness, claude.LineID(s.Box, q.Source, q.Key), s.Text)
}

func heldLine(harness, id, text string) (inputLine, error) {
	if harness == "claude" {
		return claudeLine(claude.PromptLine(id, []claude.Block{{Text: text}}))
	}
	body, err := json.Marshal(text)
	version := textVersion
	if _, _, ok := codex.Slash(text); ok && harness == "codex" {
		version = slashVersion
	}
	return inputLine{LineID: id, LineVersion: version, Body: append(body, '\n')}, err
}
