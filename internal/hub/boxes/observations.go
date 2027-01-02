package boxes

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"reflect"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// Version zero means no state. A version without bytes or bytes without
// a version is errStale. An adapter must never retry that pair unchanged.
type decoder struct {
	Version int
	State   []byte
}

type checkpoint struct {
	Stdout, Stderr int64
	decoder
}

type event struct {
	End                               int64 // absolute position after the complete frame
	Kind, Turn, Question, Correlation string
	Version                           int
	Payload                           []byte
}

// Only complete prefixes, starting at the saved pair. Neither a journal's
// advertised end nor the decoder's read-ahead cursor is a safe position.
type prefix struct {
	Bytes  []byte
	Events []event
}

func position(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, k child) (checkpoint, error) {
	var p checkpoint
	err := db.QueryRowContext(ctx, `SELECT stdout_consumed,stderr_consumed,coalesce(adapter_version,0),adapter_state
		FROM box_processes JOIN box_starts USING(box,instance,process) JOIN box_instances USING(box,instance)
		WHERE box=? AND instance=? AND process=? AND job=? AND start_id=? AND retired_at IS NULL AND forget_state='kept'`,
		k.Box, k.Instance, k.Process, k.Job, k.ID).Scan(&p.Stdout, &p.Stderr, &p.Version, &p.State)
	return p, err
}

type streamRange struct {
	Stream, Code, Reason string
	Start                int64
	End                  *int64 // exclusive, nil for an unknown extent
}

const noFault = `NOT EXISTS (SELECT 1 FROM box_stream_ranges
	WHERE box=?1 AND instance=?2 AND process=?3 AND kind='fault')`

// Keep the first fault even if a later read finds a different problem.
// Discard records loss separately in the forget transaction.
func saveRange(ctx context.Context, c *sql.Conn, k child, kind string, span streamRange) error {
	return changeOne(ctx, c, `INSERT INTO box_stream_ranges
		(box,instance,process,stream,kind,start_offset,end_offset,code,reason)
		SELECT box,instance,process,?,?,?,?,?,? FROM box_starts
		WHERE box=? AND instance=? AND process=? AND job=? AND start_id=?
		ON CONFLICT DO UPDATE SET code=code WHERE kind='fault'`,
		span.Stream, kind, span.Start, span.End, span.Code, span.Reason, k.Box, k.Instance, k.Process, k.Job, k.ID)
}

// A Stop already saved owns the end, including any last words written
// after TERM. A final partial line at EOF is evidence of an end, never
// a reason to claim we caused it.
const canCutOff = `EXISTS (SELECT 1 FROM box_processes WHERE box=?1 AND instance=?2 AND process=?3
 AND input_state='open' AND exit_code IS NULL AND exit_unknown=0)`

// A decoder's "malformed" includes fields it doesn't understand. Only
// reject the line itself here, independently of the harness schema.
// Failed startup requirements are separate.
func cutoffNote(f streamRange, in adapter.Input) string {
	switch f.Code {
	case "no_resume", "no_append", "malformed", "oversized":
	default:
		return ""
	}
	at := f.Start - in.Checkpoint.Stdout
	if f.Stream != "stdout" || at < 0 || at >= int64(len(in.Stdout)) {
		return ""
	}
	line, _, _ := bytes.Cut(in.Stdout[at:], []byte("\n"))
	kind := "unexpected"
	if f.Code == "oversized" {
		kind = "oversized"
	} else if !utf8.Valid(line) || !json.Valid(line) {
		kind = "invalid"
	} else if f.Code == "malformed" && bytes.TrimSpace(line)[0] == '{' {
		return ""
	}
	return fmt.Sprintf("auto:protocol:%s:%d:%s", kind, len(line), base64.StdEncoding.EncodeToString(line[:min(len(line), 3000)]))
}

// logFault logs a stream's first fault. The log is kept and passed on, and a
// faulted line of stream-json is often a message or a tool's output, so text is
// logged only where it reads as something printed instead, as why a process
// failed, which is nowhere else. Something printed without a line end runs into
// the frame after it, so only what stands before a { or [ of its own is logged.
func logFault(ctx context.Context, c *sql.Conn, k child, fault streamRange, in adapter.Input) {
	var known bool
	if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_stream_ranges
		WHERE box=? AND instance=? AND process=? AND stream=? AND kind='fault')`,
		k.Box, k.Instance, k.Process, fault.Stream).Scan(&known); err != nil || known {
		return
	}
	var line []byte
	if at := fault.Start - in.Checkpoint.Stdout; fault.Stream == "stdout" && at >= 0 && at < int64(len(in.Stdout)) {
		line, _, _ = bytes.Cut(in.Stdout[at:], []byte("\n"))
	}
	said := fmt.Sprintf("%d bytes so far", len(line))
	// Only of a line that isn't JSON. After a gap a piece may begin in the middle
	// of one.
	if fault.Code == "malformed" || fault.Code == "truncated" {
		printed := line
		for i, b := range line {
			if b == '{' || b == '[' && (i == 0 || line[i-1] != 0x1b) { // ESC [ is a terminal's colour
				printed = line[:i]
				break
			}
		}
		if len(bytes.TrimSpace(printed)) > 0 && !json.Valid(line) {
			said = fmt.Sprintf("%q", printed[:min(len(printed), 500)])
		}
	}
	log.Printf("box %s: process %d: %s can't be followed (%s) from byte %d: %s",
		k.Box, k.Process, fault.Stream, fault.Code, fault.Start, said)
}

func (r records) observe(ctx context.Context, k child, old checkpoint, out, stderr prefix, next decoder, faults ...streamRange) error {
	return r.saveObservation(ctx, k, old, out, stderr, next, faults, nil)
}

func (r records) saveObservation(ctx context.Context, k child, old checkpoint, out, stderr prefix, next decoder, faults []streamRange, batch *decodedBatch) error {
	for _, d := range []*decoder{&old.decoder, &next} {
		if len(d.State) == 0 {
			d.State = nil
		}
		if d.Version < 0 || (d.Version == 0) != (d.State == nil) {
			return errStale
		}
	}
	progress := len(out.Bytes) != 0 || len(stderr.Bytes) != 0
	if old.Stdout < 0 || old.Stderr < 0 || old.Stdout > math.MaxInt64-int64(len(out.Bytes)) || old.Stderr > math.MaxInt64-int64(len(stderr.Bytes)) ||
		!progress && (len(faults) == 0 && (batch == nil || len(batch.faults) == 0) || !reflect.DeepEqual(old.decoder, next)) {
		return errStale
	}
	to := checkpoint{old.Stdout + int64(len(out.Bytes)), old.Stderr + int64(len(stderr.Bytes)), next}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		current, err := position(ctx, c, k)
		if err != nil {
			return err
		}
		var safe, open bool
		if err := c.QueryRowContext(ctx, `SELECT `+noFault+`, `+canCutOff, k.Box, k.Instance, k.Process).Scan(&safe, &open); err != nil {
			return err
		}
		fresh := reflect.DeepEqual(current, old)
		if batch != nil {
			if !safe && fresh && progress {
				return errStale
			}
			if err := batch.prepare(ctx, c, k, current, fresh, &to, &out); err != nil {
				return err
			}
			faults = append(faults, batch.faults...)
		}
		replay := progress && !fresh && reflect.DeepEqual(current, to)
		if !replay && !fresh {
			return errStale
		}
		from := map[string]int64{"stdout": old.Stdout, "stderr": old.Stderr}
		limits := map[string]int64{"stdout": to.Stdout, "stderr": to.Stderr}
		for _, fault := range faults {
			if replay {
				break
			}
			end, ok := limits[fault.Stream]
			if !ok || fault.Start < from[fault.Stream] || fault.Start > end ||
				fault.Start < end && (fault.End == nil || *fault.End != end) {
				return errStale
			}
			limits[fault.Stream] = fault.Start
		}
		if !safe {
			limits["stdout"], limits["stderr"] = -1, -1
		}
		if err := recordPrefix(ctx, c, k, "stdout", old.Stdout, to.Stdout, limits["stdout"], out.Events, replay, batch); err != nil {
			return err
		}
		if err := recordPrefix(ctx, c, k, "stderr", old.Stderr, to.Stderr, limits["stderr"], stderr.Events, replay, nil); err != nil || replay {
			return err
		}
		// A matched Initialize reply in the safe prefix precedes any
		// suspension from this read, even when both arrive together.
		if progress {
			if err := checkStartup(ctx, c, k); err != nil {
				return err
			}
		}
		for _, fault := range faults {
			if batch != nil {
				logFault(ctx, c, k, fault, batch.in)
				if note := cutoffNote(fault, batch.in); safe && open && note != "" {
					fault.Reason = note
					if err := markClosing(ctx, c, k); err != nil {
						return err
					}
				}
			}
			if err := saveRange(ctx, c, k, "fault", fault); err != nil {
				return err
			}
		}
		// A bad reply while opening a session cannot be recovered by a later frame.
		if len(faults) != 0 && batch != nil && codecs[batch.in.Harness].match != nil {
			if _, err := c.ExecContext(ctx, `UPDATE box_processes SET startup='failed',input_state=CASE WHEN input_state='open' THEN 'closing' ELSE input_state END
				WHERE box=? AND instance=? AND process=? AND startup='waiting'`, k.Box, k.Instance, k.Process); err != nil {
				return err
			}
		}
		if !progress {
			return nil
		}
		return changeOne(ctx, c, `UPDATE box_processes SET stdout_consumed=?,stderr_consumed=?,adapter_version=nullif(?,0),adapter_state=?
			WHERE box=? AND instance=? AND process=? AND stdout_consumed=? AND stderr_consumed=?`,
			to.Stdout, to.Stderr, to.Version, to.State, k.Box, k.Instance, k.Process, old.Stdout, old.Stderr)
	})
}

// Derive the ordinal within a frame. An exact retry after an uncertain
// commit must match the entire interval and never apply its effects again.
func recordPrefix(ctx context.Context, c *sql.Conn, k child, stream string, from, to, limit int64, events []event, replay bool, batch *decodedBatch) error {
	if replay {
		var count int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM box_events WHERE box=? AND instance=? AND process=?
			AND stream=? AND end_offset>? AND end_offset<=?`, k.Box, k.Instance, k.Process, stream, from, to).Scan(&count); err != nil {
			return err
		}
		if count != len(events) {
			return errStale
		}
	}
	var h codec
	if batch != nil {
		h = codecs[batch.in.Harness]
	}
	last, ordinal := from, 0
	for _, e := range events {
		if e.End <= from || e.End < last || e.End > to || e.Kind == "" || !replay && limit >= 0 && e.End > limit && e.End != to {
			return errStale
		}
		if last != e.End {
			last, ordinal = e.End, 0
		}
		args := []any{k.Box, k.Instance, k.Process, stream, e.End, ordinal, e.Kind, e.Turn, e.Question, e.Correlation, e.Version, e.Payload}
		ordinal++
		if replay {
			var match int
			if err := c.QueryRowContext(ctx, `SELECT 1 FROM box_events WHERE box=? AND instance=? AND process=? AND stream=?
				AND end_offset=? AND ordinal=? AND kind=? AND turn IS nullif(?,'') AND question IS nullif(?,'')
				AND correlation IS nullif(?,'') AND version=? AND payload=coalesce(?,x'')`, args...).Scan(&match); err != nil {
				return err
			}
			continue
		}
		decision := "recorded"
		var match sql.NullInt64
		var key, asked string
		promptResult := e.Kind == "result" && h.match != nil
		messageReply := promptResult || slices.Contains([]string{"receipt", "untaken", "listed"}, e.Kind)
		switch {
		case messageReply || e.Kind == "control_ok" || e.Kind == "control_error":
			err := c.QueryRowContext(ctx, `SELECT r.hub_id,r.request_key,r.kind FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
				WHERE r.box=? AND i.instance=? AND i.process=? AND r.job=? AND r.state='dispatched' AND r.line_id=?
				AND ?='stdout' AND CASE WHEN ? THEN r.kind='message' ELSE r.kind `+isStartStep+` OR r.kind IN ('interrupt','stop','models','settings','context','model','effort') END`,
				k.Box, k.Instance, k.Process, k.Job, e.Correlation, stream, messageReply).Scan(&match, &key, &asked)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if match.Valid {
				decision = "applied"
			}
		case e.Kind == "turn" || e.Kind == "session" || e.Kind == "question" || e.Kind == "result" || e.Kind == "commands" || e.Kind == "models":
			decision = "applied"
		case e.Kind == "answer" || e.Kind == "withdrawn":
			if e.Turn == "" || e.Question == "" {
				break
			}
			decision = "applied"
			// What becomes of the question says that of the user's answer, if one was saved.
			err := c.QueryRowContext(ctx, `SELECT r.hub_id,r.request_key FROM box_requests r INDEXED BY box_question_claim
				JOIN box_inputs i USING(box,source,request_key)
				WHERE r.box=? AND r.job=? AND r.turn=? AND r.question=? AND r.claimed=1 AND i.instance=? AND i.process=?`,
				k.Box, k.Job, e.Turn, e.Question, k.Instance, k.Process).Scan(&match, &key)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if e.End > limit && (limit >= 0 || decision == "applied") {
			decision = "refused"
		}
		// Keep the original frame for replay and its match for delivery. Only
		// an applied result counts a completion and runs the turn-end effects.
		if decision == "applied" && promptResult && batch.superseded[e.End] {
			decision = "recorded"
		}
		if err := changeOne(ctx, c, `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,question,
			correlation,version,payload,decision,matched_hub_id)
			VALUES(?,?,?,?,?,?,?,nullif(?,''),nullif(?,''),nullif(?,''),?,coalesce(?,x''),?,?)`, append(args, decision, match)...); err != nil {
			return err
		}
		if decision != "refused" && match.Valid {
			if err := sendChanged(ctx, c, input{child: k, request: request{Key: key}, HubID: uint64(match.Int64)}, ""); err != nil {
				return err
			}
			if e.Kind == "receipt" || e.Kind == "untaken" {
				if h.settleSteer != nil {
					if err := h.settleSteer(ctx, c, k, uint64(match.Int64)); err != nil {
						return err
					}
				}
				if err := commandBegan(ctx, c, k, e); err != nil {
					return err
				}
				if err := turnBegan(ctx, c, k, match.Int64, e.Turn); err != nil {
					return err
				}
			}
			if e.Kind == "control_ok" && h.setModel == nil {
				if err := saveModels(ctx, c, k, asked, match.Int64, e.Payload); err != nil {
					return err
				}
			}
		}
		if decision == "applied" && e.Kind == "models" {
			if err := addOffered(ctx, c, k, e.Payload); err != nil {
				return err
			}
		}
		if decision == "applied" && (e.Kind == "commands" || e.Kind == "control_ok" && asked == "initialize") {
			if err := saveCommands(ctx, c, k, e.Payload); err != nil {
				return err
			}
		}
		if decision == "applied" && e.Kind == "session" && batch != nil && e.Correlation == batch.moved {
			if err := moveSession(ctx, c, k, batch.in.Session, batch.moved, e.Payload); err != nil {
				return err
			}
		}
		if decision == "applied" && e.Kind == "session" && batch != nil && batch.named != "" {
			if err := claimSession(ctx, c, k.startKey, batch.named); err != nil {
				return err
			}
		}
		if decision == "applied" && e.Kind == "session" && batch != nil && report(batch.in.Harness).ModelNextTurn {
			if err := sessionUses(ctx, c, k, batch.in.Harness, e.Payload); err != nil {
				return err
			}
		}
		if decision == "applied" && promptResult {
			if h.cancelByResult {
				if err := tellAll(ctx, c, k, e.Turn, cancels); err != nil {
					return err
				}
			}
			if err := crossedCancel(ctx, c, k, e.Turn); err != nil {
				return err
			}
			if h.onPromptResult != nil {
				if err := h.onPromptResult(ctx, c, k, e.Payload); err != nil {
					return err
				}
			}
		}
		if decision == "applied" && e.Kind == "result" {
			if err := tellAll(ctx, c, k, e.Turn, unconfirmed); err != nil {
				return err
			}
			if bytes.Contains(e.Payload, []byte(endedEarly)) {
				if err := tellAll(ctx, c, k, e.Turn, hitters); err != nil {
					return err
				}
			}
		}
		// The trigger counted it as a finished turn. One with no work in it isn't.
		if decision == "applied" && e.Kind == "result" && bytes.Contains(e.Payload, []byte(`"empty":true`)) {
			if err := changeOne(ctx, c, `UPDATE box_drivers SET completions=completions-1 WHERE box=?1 AND agent=
				(SELECT agent FROM box_starts WHERE box=?1 AND instance=?2 AND process=?3)`,
				k.Box, k.Instance, k.Process); err != nil {
				return err
			}
		}
		if decision == "applied" && e.Kind == "result" {
			if k.Box != launch.HostID {
				if err := recordLoginResult(ctx, c, k, e.Payload); err != nil {
					return err
				}
			}
			if err := commandDone(ctx, c, k, e); err != nil {
				return err
			}
		}
		if decision == "applied" && e.Kind == "result" && batch != nil && batch.started {
			if err := tell(ctx, c, k.startKey, func() error { return batch.turnEnded(ctx, c, k, e) }); err != nil {
				return err
			}
		}
		if decision != "applied" || batch != nil {
			continue
		}
		if err := projectEvent(ctx, c, k, e); err != nil {
			return err
		}
	}
	return nil
}

// Questions and observed answers remain keyed by job, turn and question.
// A pipe result never edits those facts.
func projectEvent(ctx context.Context, c *sql.Conn, k child, e event) error {
	switch e.Kind {
	case "session":
		return claimSession(ctx, c, k.startKey, e.Correlation)
	case "question", "answer", "turn", "result":
		if e.Turn == "" || (e.Kind == "question" || e.Kind == "answer") && e.Question == "" {
			return errStale
		}
		if e.Kind == "answer" {
			return nil
		}
		return changeOne(ctx, c, `UPDATE box_drivers SET turn=CASE WHEN NOT EXISTS
			(SELECT 1 FROM box_events WHERE box=?1 AND instance=?2 AND process=?3 AND kind='result' AND turn=?4 AND decision='applied')
			THEN ?4 END WHERE box=?1 AND job=?5 AND disposition='live' AND (turn IS NULL OR turn=?4)`,
			k.Box, k.Instance, k.Process, e.Turn, k.Job)
	}
	return nil
}

// recordLoginResult runs with the applied result. Replaying output cannot
// move its time forward. A background notification isn't a new attempt. Only
// a turn without an error says that the login is taken again: one that found
// no network, an overloaded API or an Interrupt says nothing about it.
func recordLoginResult(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var result struct {
		Reason  string
		Subtype string // Claude Code's end of a turn, and whether it's an error
		Error   any
		Status  string // Codex's
		Empty   bool
		Command string
	}
	if json.Unmarshal(payload, &result) != nil || result.Empty || result.Command != "" {
		return nil
	}
	if result.Reason == "login_rejected" {
		_, err := c.ExecContext(ctx, `INSERT INTO login_rejections(box,agent,first_at,last_at)
		SELECT box,agent,?4,?4 FROM box_starts WHERE box=?1 AND instance=?2 AND process=?3
		ON CONFLICT(box,agent) DO UPDATE SET last_at=excluded.last_at`, k.Box, k.Instance, k.Process, time.Now().UnixMilli())
		return err
	}
	if (result.Subtype != "success" || result.Error == true) && result.Status != "completed" {
		return nil
	}
	_, err := c.ExecContext(ctx, `DELETE FROM login_rejections WHERE box=?1 AND agent=
		(SELECT agent FROM box_starts WHERE box=?1 AND instance=?2 AND process=?3)`, k.Box, k.Instance, k.Process)
	return err
}

// loginRefused looks beside the loop whether a's login was refused in the turn that all ended, for a
// harness that says so only in its file. A hub that ends meanwhile doesn't look again.
func (x *liveLoop) loginRefused(ctx context.Context, a *liveAgent, all []adapter.Observation) {
	refused := codecs[a.harness].loginRefused
	all = slices.DeleteFunc(slices.Clone(all), func(o adapter.Observation) bool { return o.Kind != "result" })
	if refused == nil || len(all) == 0 || x.local.id == launch.HostID {
		return
	}
	o, at := all[len(all)-1], time.Now().UnixMilli()
	x.beside.Go(func() {
		is, err := refused(ctx, x.place(), a.session, o.Payload)
		if is {
			// Only if nothing later is known of the agent.
			_, err = x.local.db.DB.ExecContext(ctx, `INSERT INTO login_rejections(box,agent,first_at,last_at)
				SELECT box,agent,?5,?5 FROM box_drivers WHERE box=?1 AND job=?4 AND ?6=(SELECT max(end_offset) FROM box_events
					WHERE box=?1 AND instance=?2 AND process=?3 AND kind='result' AND decision='applied')
				ON CONFLICT(box,agent) DO UPDATE SET last_at=excluded.last_at`, x.local.id, a.Instance, a.Process, a.Run, at, o.End)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("box %s: agent %s: whether its login was refused: %v", x.local.id, a.Agent, err)
		} else if is && err == nil && x.m.agents.Changed != nil {
			x.m.agents.Changed(a.AgentRun)
		}
	})
}
