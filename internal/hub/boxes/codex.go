package boxes

import (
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

// startSteps are what the hub writes to a new process before anything else, by kind.
// An agent is ready once it has answered its harness's last one. None is sent twice.
var startSteps = map[string]struct {
	key   string // before the job's ID
	after int64  // the inputs that came before it
}{
	"initialize": {"init:", 0}, // Claude Code's only one
	"handshake":  {"handshake:", 0},
	"thread":     {"thread:", 1}, // makes a Codex agent's thread or goes on with one
}

// In SQL, all of startSteps, and the last one for the harness of a start s.
const (
	isStartStep = `IN ('initialize','handshake','thread')`
	lastStep    = `CASE s.harness WHEN 'claude' THEN 'initialize' ELSE 'thread' END`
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
				// In the same write, as no step waits for the answer: that is there for the next start.
				var list adapter.Line
				list, err = codex.ModelsLine(claude.LineID(w.Box, w.Source, "models:"+k.Job))
				line.Bytes = append(line.Bytes, list.Bytes...)
			}
			return codexLine(line, err)
		})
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
func codexReceipt(o adapter.Observation) json.RawMessage {
	if o.Kind == "receipt" {
		return json.RawMessage(`{"state":"started"}`)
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
// each waits for the one before, only the last is looked at.
func takesNext(ctx context.Context, c *sql.Conn, w input, turn string) (ok bool, err error) {
	var barred bool
	var state []byte
	err = c.QueryRowContext(ctx, `SELECT ?4=(SELECT min(hub_id) FROM box_requests INDEXED BY box_request_held WHERE box=?1 AND job=?5 AND state='held')
		AND NOT EXISTS (SELECT 1 FROM devices WHERE id=?6 AND revoked_at IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=?3 AND outcome='pending')
		AND coalesce((SELECT EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match
				WHERE e.box=r.box AND e.matched_hub_id=r.hub_id AND e.kind='receipt' AND e.decision='applied')
			FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			WHERE i.box=?1 AND i.instance=?2 AND i.process=?3 AND r.kind='message' ORDER BY i.input_id DESC LIMIT 1),1),
		EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match WHERE e.box=?1 AND e.matched_hub_id=?4 AND e.kind='untaken')
			OR ?7<>'' AND EXISTS (SELECT 1 FROM box_requests r INDEXED BY box_request_job JOIN box_inputs i USING(box,source,request_key)
				WHERE r.box=?1 AND r.job=?5 AND r.kind='interrupt' AND r.turn=?7 AND i.outcome<>'notWritten'),
		(SELECT adapter_state FROM box_processes WHERE box=?1 AND instance=?2 AND process=?3)`,
		w.Box, w.Instance, w.Process, w.HubID, w.Job, w.Source, turn).Scan(&ok, &barred, &state)
	return ok && (turn == "" || !barred && codex.BetweenSteps(state)), err
}

// encodeHeld makes a message on hold the line that Codex is sent: one that begins a turn, or
// goes into the open one. One that the box didn't take may be the first already.
func encodeHeld(ctx context.Context, c *sql.Conn, w *input, turn string) error {
	if w.LineVersion != textVersion && turn == "" {
		return nil
	}
	var thread string
	if err := c.QueryRowContext(ctx, "SELECT session FROM box_starts WHERE box=? AND job=?", w.Box, w.Job).Scan(&thread); err != nil {
		return err
	}
	line, err := codexLine(codex.PromptLine(w.LineID, thread, heldText(w.Body)))
	if turn != "" {
		line, err = codexLine(codex.SteerLine(w.LineID, thread, turn, heldText(w.Body)))
	}
	if err != nil {
		return err
	}
	w.inputLine, w.LineBytes = line, len(line.Body)
	return changeOne(ctx, c, "UPDATE box_requests SET body=?,line_version=?,line_bytes=? WHERE box=? AND hub_id=? AND state='held'",
		w.Body, w.LineVersion, w.LineBytes, w.Box, w.HubID)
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

// textVersion marks the body of a held message that is its text, as a JSON string.
const textVersion = "noclip-text/1"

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
	return inputLine{LineID: id, LineVersion: textVersion, Body: append(body, '\n')}, err
}

// heldText is the text of a saved message, whichever its harness. One that Codex's box
// didn't take is held as the line that it was sent.
func heldText(body []byte) (text string) {
	if json.Unmarshal(body, &text) == nil {
		return text
	}
	return cmp.Or(codex.PromptText(body), claude.LineText(body))
}
