package boxes

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// The modes that an Antigravity agent can be saved in: with agyAsks it asks for what its settings
// don't allow, and noclip refuses that. With agyFullAccess it asks for nothing.
const agyAsks, agyFullAccess = "default", "fullAccess"

// agyModes are what one can be started in, the default first. One saved with agyAsks keeps it.
var agyModes = []string{agyFullAccess}

func agyCodec() codec {
	return codec{
		harness: Harness{
			Kind: "agy", Name: "Antigravity", Modes: agyModes, Places: []string{"host", "box"},
			Models: true, MidTurn: true, RereadsLogin: new(false), ModelNextTurn: true, AsSet: true,
			TerminalOnly: []string{"clear", "new", "reset"}, FolderPrograms: true, Files: true,
		},
		line: agy.LineVersion, text: agy.PromptText, decode: agy.DecodeRead, suspends: agy.Suspends, stderr: agy.Stderr,
		payload: agy.PayloadVersion, offered: true, inheritsEffort: true, assigns: true, first: "handshake", last: "session",
		askModels: agyAskModels(),
		view:      &stepView, doing: agy.ActivityOf, began: agyBegan, launch: (*router).startAgy, step: (*router).agyStep, match: matchAgy, superseded: agySuperseded,
		earlyRefusal: true, offsetRefusal: true, opens: true, dispatch: agyTakesNext,
		modes: []string{agyAsks, agyFullAccess}, noAsk: agyFullAccess,
		refuse: func(id string, p permission) (inputLine, error) { return agyLine(agy.RefuseLine(id, p.request)) },
		interrupt: func(w input, session, _ string) (inputLine, error) {
			return agyLine(agy.InterruptLine(adapter.LineID(w.Box, w.Source, w.Key), session))
		},
		linkPrompt: (*liveLoop).link, undoOpening: undoOpening,
		singleCancelPerTurn: true, cancelByResult: true,
		onPromptResult:        agyAsked,
		beforeDispatch:        func(r *router, ctx context.Context, g *gate, w input) { g.above = r.agyAbove(ctx, w) },
		forgetsModelOnRestart: true, forgetsEffortOnRestart: true,
		setModel: func(id, session string, use modelUse) (inputLine, error) {
			return agyLine(agy.ModelLine(id, session, use.Model, use.Effort))
		},
		validModel: agy.ValidModel,
		turnsDown: func(ctx context.Context, db *sql.DB, w *input) (string, error) {
			p, err := waitingPick(ctx, db, *w)
			if err != nil || p.state != "refused" {
				return "", err
			}
			return noModel, nil
		},
		loginRefused: func(ctx context.Context, place ops.Place, session string, result []byte) (bool, error) {
			return agy.Source{Place: place, Session: session, Running: true}.LoginRefused(ctx, result)
		},
		// Stop closes stdin. There is no safe second cancel on this protocol.
	}
}

func agyAskModels() *question {
	return &question{
		begin: func(home, folder string) (client.Command, []byte, error) {
			cmd, err := agy.Command(home, agy.Start{Folder: folder})
			hello, bad := agy.InitializeLine(askID(0))
			list, worse := agy.SessionLine(askID(1), agy.Start{Folder: folder}, agy.Capabilities{})
			return cmd, slices.Concat(hello.Bytes, list.Bytes), errors.Join(err, bad, worse)
		},
		answers: 2,
		env:     "AGY_CLI_DISABLE_AUTO_UPDATE=true",
	}
}

// On Resume planStart copies the original run's mode, even after an update.
func (r *router) startAgy(ctx context.Context, i startIntent, _ registryScan, msg messaging, in startIn) (start, error) {
	box := r.local.id != launch.HostID
	if i.Kind != "agent" || i.Harness != "agy" || !box && in.folder == "" ||
		i.Operation != "create" && i.Operation != "resume" || i.Requested.Mode != "" && !slices.Contains(agyModes, i.Requested.Mode) {
		return start{}, agy.ErrInput
	}
	return r.issueStart(ctx, i, func(s *start) (client.Command, error) {
		home, state, err := r.enabled(ctx, i.Harness)
		if err != nil {
			return client.Command{}, err
		}
		in.addTo(s)
		if s.Operation == "create" {
			s.begunBy()
			s.Resolved = startChoices{Folder: cmp.Or(in.folder, inHome(home, i.Requested.Folder)), Mode: cmp.Or(i.Requested.Mode, agyModes[0]), Model: cmp.Or(i.Requested.Model, "default")}
		}
		if !box && s.Resolved.Folder != in.folder {
			return client.Command{}, agy.ErrInput
		}
		with := agy.Start{Folder: s.Resolved.Folder, Session: s.Session, Programs: msg.programs(s.Box)}
		switch s.Resolved.Mode {
		case agyAsks:
		case agyFullAccess:
			with.SkipPermissions = true
		default:
			return client.Command{}, agy.ErrInput
		}
		if box { // the user can log in there at any time
			if out, err := agy.LoggedOut.At(ctx, r.place(), struct{}{}); err != nil {
				return client.Command{}, err
			} else if out {
				return client.Command{}, r.loggedOut(ctx, i.Harness)
			}
		}
		cmd, err := agy.Command(home, with)
		if err == nil {
			if box { // its program is the host's, which updates itself there
				cmd.Env = append(cmd.Env, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
			}
			cmd.Env = append(append(cmd.Env, msg.env(s.Box, s.Job, state)...), in.env...)
		}
		return cmd, err
	})
}

func agyLine(l adapter.Line, err error) (inputLine, error) {
	return inputLine{LineID: l.ID, LineVersion: agy.LineVersion, Body: l.Bytes}, err
}

// agyAsked keeps the question that a turn ended with, or that it has none, as the payload p of its
// result says.
func agyAsked(ctx context.Context, c *sql.Conn, k child, p []byte) error {
	var asked struct{ Question string }
	if err := json.Unmarshal(p, &asked); err != nil {
		return err
	}
	_, err := c.ExecContext(ctx, "DELETE FROM agy_questions WHERE box=? AND job=?", k.Box, k.Job)
	if err != nil || asked.Question == "" {
		return err
	}
	return changeOne(ctx, c, "INSERT INTO agy_questions(box,job,call,since) SELECT id,?,?,last_request_id FROM boxes WHERE id=?",
		k.Job, asked.Question, k.Box)
}

// unseen has a question wait for a later message than w, if whoever wrote w hadn't seen it: they
// had seen that many of the agent's turns end. An answer that still waits then goes on waiting too.
func unseen(ctx context.Context, c *sql.Conn, w input, seen int64) error {
	_, err := c.ExecContext(ctx, `UPDATE agy_questions AS q SET since=? WHERE box=? AND job=?
		AND EXISTS (SELECT 1 FROM box_drivers d WHERE d.box=q.box AND d.job=q.job AND d.completions<>?)`, w.HubID, w.Box, w.Job, seen)
	return err
}

// awaits says that a run waits for the answer to a question, which no open turn took yet, and that
// source may give it, saw it (as in unseen, nil if it doesn't say) and has none on hold. So there's
// room for that one behind a full queue.
func awaits(ctx context.Context, c *sql.Conn, k child, source string, seen *int64) (ok bool, err error) {
	return ok, c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agy_questions q WHERE q.box=?1 AND q.job=?2 AND `+mayAnswer("?3")+`
		AND EXISTS (SELECT 1 FROM box_drivers d WHERE d.box=q.box AND d.job=q.job AND d.turn IS NULL AND d.completions=coalesce(?4,d.completions))
		AND NOT EXISTS (SELECT 1 FROM box_requests h INDEXED BY box_request_held
			WHERE h.box=?1 AND h.job=?2 AND h.state='held' AND h.source=?3 AND h.hub_id>q.since))`, k.Box, k.Job, source, seen).Scan(&ok)
}

// A prompt written during a turn takes over the remainder at the next invocation.
// A pending question can already be visible in the decoder before the result
// saves it. A session-wide cancel must never cross into a new prompt.
func agyTakesNext(ctx context.Context, c *sql.Conn, g *gate, w *input, turn string) (bool, error) {
	var ok bool
	var session string
	var call sql.NullString // of the question that it answers
	if err := c.QueryRowContext(ctx, `SELECT `+isNext+` AND (?7='' OR NOT EXISTS (
		SELECT 1 FROM box_requests r INDEXED BY box_request_job JOIN box_inputs i USING(box,source,request_key)
		WHERE r.box=?1 AND r.job=?5 AND r.kind='interrupt' AND r.turn=?7 AND i.outcome<>'notWritten')
		AND NOT EXISTS (SELECT 1 FROM box_processes p WHERE p.box=?1 AND p.instance=?2 AND p.process=?3
		AND json_array_length(CAST(p.adapter_state AS TEXT),'$.Questions')>0)),(SELECT session FROM box_starts WHERE box=?1 AND job=?5),
		(SELECT call FROM agy_questions WHERE box=?1 AND job=?5)`,
		w.Box, w.Instance, w.Process, w.HubID, w.Job, w.Source, turn).Scan(&ok, &session, &call); err != nil || !ok || turn != "" && call.Valid {
		return false, err
	}
	pick, err := waitingPick(ctx, c, *w)
	if err != nil || pick.state != "" {
		return false, err // it may have been made since w was found to be next
	}
	text := w.heldText()
	line, err := agyLine(agy.PromptLine(w.LineID, session, text))
	if err != nil {
		return false, err
	}
	if err := sendAs(ctx, c, w, line); err != nil {
		return false, err
	}
	words := sha256.Sum256([]byte(text))
	if err := changeOne(ctx, c, "INSERT INTO agy_prompts(box,hub_id,answer,above,words) VALUES(?,?,?,?,?)", w.Box, w.HubID, call, g.above, words[:]); err != nil {
		return false, err
	}
	if err := turnBegan(ctx, c, w.child, pick.request, w.LineID); err != nil {
		return false, err
	}
	return true, changeOne(ctx, c, "UPDATE box_drivers SET turn=? WHERE box=? AND job=? AND disposition='live' AND turn IS nullif(?,'')",
		w.LineID, w.Box, w.Job, turn)
}

func (r *router) agyStep(ctx context.Context, k child, kind string) (input, error) {
	w := input{child: k, request: request{Source: "hub", Key: startSteps[kind].key + k.Job, Kind: kind}}
	return r.startStep(ctx, w, func(ctx context.Context, db records) (input, bool, error) {
		return db.saveLine(ctx, k, w.request, nil, func() (inputLine, error) {
			id := adapter.LineID(k.Box, w.Source, w.Key)
			if kind == "handshake" {
				return agyLine(agy.InitializeLine(id))
			}
			s, err := scanStart(db.db.DB.QueryRowContext(ctx, selectStart+" WHERE box=? AND job=?", k.Box, k.Job))
			if err != nil {
				return inputLine{}, err
			}
			var payload []byte
			err = db.db.DB.QueryRowContext(ctx, `SELECT e.payload FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
				JOIN box_events e ON e.box=r.box AND e.matched_hub_id=r.hub_id AND e.instance=i.instance AND e.process=i.process
				WHERE r.box=? AND r.job=? AND r.source='hub' AND r.request_key='handshake:'||r.job AND r.kind='handshake'
				AND i.instance=? AND i.process=? AND i.outcome='written' AND e.decision='applied'
				AND e.kind='control_ok' AND e.correlation=r.line_id`, k.Box, k.Job, k.Instance, k.Process).Scan(&payload)
			if err != nil {
				return inputLine{}, err
			}
			var caps agy.Capabilities
			if err := json.Unmarshal(payload, &caps); err != nil {
				return inputLine{}, err
			}
			with := agy.Start{Folder: s.Resolved.Folder, Session: s.Session}
			if s.Operation == "create" {
				if err := r.describe(ctx, &s); err != nil {
					return inputLine{}, err
				}
				with.Instructions = stockText(&s)
			}
			return agyLine(agy.SessionLine(id, with, caps))
		})
	})
}

// The session observation and the control following it are one frame. Refusing
// the control must also refuse the claim. Server requests have their own IDs.
func matchAgy(ctx context.Context, c *sql.Conn, k child, e event) (string, error) {
	var kind, key, source, op string
	err := c.QueryRowContext(ctx, `SELECT r.kind,r.request_key,r.source,s.operation FROM box_requests r
		JOIN box_inputs i USING(box,source,request_key) JOIN agent_starts s USING(box,job)
		WHERE r.box=? AND r.job=? AND r.line_id=? AND r.line_version=? AND r.state='dispatched'
		AND i.instance=? AND i.process=? AND i.outcome<>'notWritten'
		AND NOT EXISTS (SELECT 1 FROM box_events a WHERE a.box=r.box AND a.matched_hub_id=r.hub_id
			AND a.decision IN ('applied','recorded') AND a.kind IN ('control_ok','control_error','result'))`,
		k.Box, k.Job, e.Correlation, agy.LineVersion, k.Instance, k.Process).Scan(&kind, &key, &source, &op)
	if errors.Is(err, sql.ErrNoRows) {
		return "unmatched_reply", nil
	}
	if err != nil {
		return "", err
	}
	if e.Kind == "result" {
		if kind != "message" || e.Turn != e.Correlation {
			return "turn_conflict", nil
		}
		return "", nil
	}
	var reply struct {
		agy.Capabilities
		Method string
	}
	if err := json.Unmarshal(e.Payload, &reply); err != nil {
		return "", err
	}
	if source != "hub" || kind != "model" && key != kind+":"+k.Job || e.Correlation != adapter.LineID(k.Box, source, key) {
		return "unmatched_reply", nil
	}
	switch kind {
	case "handshake":
		if reply.Method != "initialize" {
			return "unmatched_reply", nil
		}
		if e.Kind == "control_ok" {
			if op == "resume" && !reply.Resume {
				return "no_resume", nil
			}
			if op == "create" && !reply.Append {
				return "no_append", nil
			}
		}
	case "session":
		if op == "create" && reply.Method != "session/new" || op == "resume" && reply.Method != "session/resume" {
			return "unmatched_reply", nil
		}
	case "model":
		if reply.Method != "session/set_model" {
			return "unmatched_reply", nil
		}
	default:
		return "unmatched_reply", nil
	}
	return "", nil
}

// undoOpening runs in the same transaction as takeBack. An applied result
// or evidence already linked to a step contradicts the relay. Keep both
// records and suspend that agent instead of making the prompt eligible again.
func undoOpening(ctx context.Context, c *sql.Conn, w input) (bool, error) {
	var matches bool
	var offset int64
	err := c.QueryRowContext(ctx, `SELECT d.turn IS ?5 AND NOT EXISTS
		(SELECT 1 FROM box_events e WHERE e.box=d.box AND e.matched_hub_id=?6 AND e.kind='result' AND e.decision='applied')
		AND NOT EXISTS (SELECT 1 FROM agy_prompts a WHERE a.box=d.box AND a.hub_id=?6 AND a.line IS NOT NULL),p.stdout_consumed
		FROM box_starts s JOIN box_drivers d USING(box,job,agent,harness) JOIN box_processes p USING(box,instance,process)
		WHERE s.box=?1 AND s.instance=?2 AND s.process=?3 AND s.job=?4 AND d.disposition='live' AND s.harness='agy'`,
		w.Box, w.Instance, w.Process, w.Job, w.LineID, w.HubID).Scan(&matches, &offset)
	if err != nil {
		return false, err
	}
	if !matches {
		return false, saveRange(ctx, c, w.child, "fault", streamRange{Stream: "stdout", Start: offset, End: &offset, Code: "write_conflict"})
	}
	if err := changeOne(ctx, c, `UPDATE box_drivers SET turn=(
		SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM box_events e WHERE e.box=r.box AND e.matched_hub_id=r.hub_id
		AND e.kind='result' AND e.decision IN ('applied','recorded')) THEN r.line_id END
		FROM box_inputs i CROSS JOIN box_requests r USING(box,source,request_key)
		WHERE i.box=?1 AND i.instance=?4 AND i.process=?5 AND i.input_id<?6 AND r.job=?2 AND r.kind='message'
		AND i.outcome='written' ORDER BY i.input_id DESC LIMIT 1)
		WHERE box=?1 AND job=?2 AND turn=?3`, w.Box, w.Job, w.LineID, w.Instance, w.Process, w.InputID); err != nil {
		return false, err
	}
	_, err = c.ExecContext(ctx, "DELETE FROM agy_prompts WHERE box=? AND hub_id=?", w.Box, w.HubID)
	return true, err
}

// A result can only be superseded by a later prompt in the same process.
// A pending write may still come back notWritten. Leave the frame unread
// until the relay settles that write, including after hub recovery.
func agySuperseded(ctx context.Context, db rowReader, k child, line string) (bool, error) {
	var outcome string
	err := db.QueryRowContext(ctx, `SELECT j.outcome FROM box_requests a
		JOIN box_inputs i USING(box,source,request_key)
		JOIN box_drivers d ON d.box=a.box AND d.job=a.job
		JOIN box_requests b ON b.box=d.box AND b.job=d.job AND b.line_id=d.turn
		JOIN box_inputs j ON j.box=b.box AND j.source=b.source AND j.request_key=b.request_key
		WHERE a.box=?1 AND a.job=?2 AND a.line_id=?3 AND a.kind='message' AND a.state='dispatched'
		AND i.instance=?4 AND i.process=?5 AND i.outcome='written' AND i.input_id<j.input_id
		AND b.kind='message' AND b.state='dispatched' AND j.process=i.process AND j.instance=i.instance`,
		k.Box, k.Job, line, k.Instance, k.Process).Scan(&outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if outcome == "pending" {
		return false, errPendingSteer
	}
	return outcome == string(client.Written) || outcome == string(client.Unknown), err
}
