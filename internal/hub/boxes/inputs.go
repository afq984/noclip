package boxes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
)

type child struct {
	startKey
	Process int
}

type request struct {
	Source, Key, Kind, Turn, Question string
}

type promptBlock struct {
	Kind, MediaType string
	Data            []byte
}

// The digest covers the user's ordered blocks, independent of the line
// encoder. Frame each field by its byte count so boundaries are unambiguous.
func promptDigest(blocks []promptBlock) []byte {
	h := sha256.New()
	for _, b := range blocks {
		for _, field := range [][]byte{[]byte(b.Kind), []byte(b.MediaType), b.Data} {
			h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
			h.Write(field)
		}
	}
	return h.Sum(nil)
}

type inputLine struct {
	LineID, LineVersion string
	Body                []byte
	CancelQueued        bool
}

// A prompt the relay didn't write returns to its hold in wire format.
// Use its saved version even when the harness is no longer offered.
func (l inputLine) heldText() string {
	if l.LineVersion == textVersion || l.LineVersion == slashVersion || l.LineVersion == skillVersion {
		var text string
		if json.Unmarshal(l.Body, &text) == nil {
			return text
		}
		return ""
	}
	if text := codecForLine(l.LineVersion).text; text != nil {
		return text(l.Body)
	}
	return ""
}

type input struct {
	child
	request
	inputLine
	HubID, InputID uint64
	LineBytes      int
	State          string
	Outcome        client.Outcome
	digest         []byte
	steer          string // harness of a saved steer still awaiting settlement
	opening        string // harness whose write may need its turn undone
}

// Check a linked send against the original job even after a Resume.
// A broken link must fail the scan so recovery sees the error.
var selectInput string

func selectInputSQL() string {
	return `SELECT r.box,r.job,s.instance,s.start_id,s.process,r.source,r.request_key,r.kind,
	coalesce(r.turn,''),coalesce(r.question,''),CASE WHEN i.instance=s.instance AND i.process=s.process THEN i.input_id ELSE 0 END,
	r.state,coalesce(i.outcome,''),r.body,r.body_sha,r.hub_id,
	coalesce(r.line_id,''),coalesce(r.line_version,''),coalesce(r.line_bytes,0),coalesce(r.cancel_queued,0),
	s.kind='agent' AND s.harness ` + inRuns + `,coalesce(s.harness,''),
	CASE WHEN m.device_id IS NULL THEN r.request_key NOT GLOB 'send/*'
		ELSE m.device_id=r.source AND r.request_key='send/'||m.rid
		AND m.kind=r.kind AND s.kind='agent' AND m.agent IS s.agent
		AND r.state<>'local' AND (r.state='discarded')=(m.reason IS NOT NULL) END
	FROM box_requests r JOIN box_starts s USING(box,job)
	LEFT JOIN box_sends m ON m.box=r.box AND m.hub_id=r.hub_id
	LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key`
}

func scanInput(row interface{ Scan(...any) error }) (input, error) {
	var w input
	var cli, validSend bool
	var harness string
	err := row.Scan(&w.Box, &w.Job, &w.Instance, &w.ID, &w.Process, &w.Source, &w.Key, &w.Kind, &w.Turn, &w.Question,
		&w.InputID, &w.State, &w.Outcome, &w.Body, &w.digest, &w.HubID,
		&w.LineID, &w.LineVersion, &w.LineBytes, &w.CancelQueued, &cli, &harness, &validSend)
	if err != nil {
		return input{}, err
	}
	// A new encoder version can still settle an earlier write of the same harness.
	if w.State == "dispatched" && w.Body != nil {
		if w.Kind == "message" && codecs[harness].undoOpening != nil {
			w.opening = harness
		}
		if steers := codecs[harness].steers; steers != nil && steers(w.Body) {
			w.steer = harness
		}
	}
	// A foreign child projects a zero ID but still has an outcome.
	if !validSend || (w.State == "dispatched") != (w.InputID != 0) || (w.InputID != 0) != (w.Outcome != "") ||
		cli != (w.State == "local" || w.LineID != "") ||
		w.LineID != "" && (w.Body != nil) != (w.State == "held" || w.Outcome == "pending" || w.Outcome == "written" && w.steer != "") {
		return input{}, errStale
	}
	return w, nil
}

func loadInput(ctx context.Context, c interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, k child, q request) (input, error) {
	w, err := scanInput(c.QueryRowContext(ctx, selectInput+` WHERE r.box=? AND r.source=? AND r.request_key=?`, k.Box, q.Source, q.Key))
	if err == nil && (w.child != k || w.request != q) {
		return input{}, errStale
	}
	return w, err
}

// All unresolved records of the instance, including holds on closed
// children. Dispatch uses holdHeads instead.
func (r records) openInputs(ctx context.Context, b box) ([]input, error) {
	return r.inputs(ctx, ` WHERE r.box=?1 AND coalesce(i.instance,s.instance)=?2
		AND (r.state='held' OR i.outcome='pending' OR (r.state='dispatched')<>(i.input_id IS NOT NULL)) AND EXISTS
		(SELECT 1 FROM box_instances WHERE box=?1 AND instance=?2 AND retired_at IS NULL)`, b.ID, b.Instance)
}

// holdRuns says a hold's agent still takes input. Only one that isn't suspended
// has a current hold.
const holdRuns = `EXISTS (SELECT 1 FROM box_processes p JOIN box_instances b USING(box,instance)
	JOIN box_drivers d ON d.box=p.box AND d.job=s.job AND d.agent=s.agent AND d.harness=s.harness
	WHERE (p.box,p.instance,p.process)=(s.box,s.instance,s.process) AND b.retired_at IS NULL
	AND d.disposition='live' AND d.session IS s.session AND p.input_state='open' AND p.forget_state='kept'
	AND p.exit_code IS NULL AND p.exit_unknown=0)`

const currentHold = `(` + holdRuns + ` AND NOT EXISTS (SELECT 1 FROM box_stream_ranges f
	WHERE (f.box,f.instance,f.process)=(s.box,s.instance,s.process) AND f.kind='fault'))`

// revokedHold says a hold's device was unpaired.
const revokedHold = `EXISTS (SELECT 1 FROM devices WHERE id=r.source AND revoked_at IS NOT NULL)`

// isHeld finds a box's holds by their own index. Else SQLite looks through all
// the messages the box ever had, on each pass of the live loop.
const isHeld = `r.state='held' AND r.hub_id IN (SELECT hub_id FROM box_requests INDEXED BY box_request_held WHERE box=?1 AND state='held')`

// Holds that never go. A hold follows its original job even after Resume
// replaces the driver. One of a pending start still waits for its process.
// What is kept over a box's stop for the receiver's next run isn't old (keptSends).
const whereOld = ` WHERE r.box=?1 AND ` + isHeld + ` AND s.process IS NOT NULL AND (NOT ` + currentHold + ` OR ` + revokedHold + `)
	AND NOT (` + fromNoclip + ` AND EXISTS (SELECT 1 FROM box_instances WHERE box=s.box AND instance=s.instance AND retired_at IS NOT NULL))`

func (r records) oldHolds(ctx context.Context, id string) ([]input, error) {
	return r.inputs(ctx, whereOld, id)
}

// The writer checks eligibility again in the allocation transaction. An agent is
// first asked what it uses, if that is due. So what a /model or /effort changes is
// told from what was before, also if it is the first message or follows another.
var whereHead = ` WHERE r.box=?1 AND s.instance=?2 AND ` + isHeld + ` AND ` + currentHold + `
		AND EXISTS (SELECT 1 FROM box_instances WHERE ` + runningInstance + `)
		AND EXISTS (SELECT 1 FROM box_processes WHERE box=?1 AND instance=?2 AND process=s.process AND startup='ready')
		AND NOT EXISTS (SELECT 1 FROM agent_models WHERE box=?1 AND agent=s.agent AND job=s.job AND due=1)
		AND NOT EXISTS (SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=s.process AND outcome='pending')
		AND r.hub_id=` + nextHeld("r.box", "r.job")

func (r records) holdHeads(ctx context.Context, b box) ([]input, error) {
	return r.inputs(ctx, whereHead, b.ID, b.Instance)
}

func (r records) inputs(ctx context.Context, where string, args ...any) ([]input, error) {
	rows, err := r.db.DB.QueryContext(ctx, selectInput+where+` ORDER BY r.hub_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []input
	for rows.Next() {
		w, err := scanInput(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, w)
	}
	return all, rows.Err()
}

func questionOpen(ctx context.Context, c *sql.Conn, k child, q request) (bool, error) {
	var open bool
	err := c.QueryRowContext(ctx, `SELECT coalesce((SELECT kind='question' FROM box_events
		WHERE box=?1 AND instance=?2 AND process=?3 AND turn=?4 AND question=?5
		AND kind IN ('question','withdrawn') AND decision='applied' ORDER BY end_offset DESC,ordinal DESC LIMIT 1),0)
		AND NOT EXISTS (SELECT 1 FROM box_events WHERE box=?1 AND instance=?2 AND process=?3 AND turn=?4
		AND decision='applied' AND (kind='result' OR (kind='answer' AND question=?5)))
		AND EXISTS (SELECT 1 FROM box_drivers WHERE box=?1 AND job=?6 AND turn=?4 AND disposition='live')`,
		k.Box, k.Instance, k.Process, q.Turn, q.Question, k.Job).Scan(&open)
	return open, err
}

// Non-CLI inputs compare the submitted bytes directly by digest.
// Login bytes never enter the records layer.
func (r records) saveInput(ctx context.Context, k child, q request, body []byte, hold bool) (input, bool, error) {
	w, err := rawInput(k, q, body, hold)
	if err != nil {
		return input{}, false, err
	}
	return r.recordInput(ctx, w, hold)
}

func rawInput(k child, q request, body []byte, hold bool) (input, error) {
	if q.Source == "" || q.Key == "" || q.Kind == "" || hold && q.Kind != "message" ||
		(q.Kind == "answer") != (q.Question != "") || q.Question != "" && q.Turn == "" ||
		q.Kind == "message" && q.Turn != "" || q.Kind == "login" && (body != nil || q.Turn != "") ||
		q.Kind == "drain" || q.Kind == "stop" {
		return input{}, errStale
	}
	var digest []byte
	if q.Kind != "login" {
		sum := sha256.Sum256(body)
		digest = sum[:]
	}
	return input{child: k, request: q, inputLine: inputLine{Body: body}, digest: digest}, nil
}

// The step key, not the input number, identifies a startup write. Refusals can
// intervene. Codex's thread write also acknowledges initialize, and asks for skills and models.
var startSteps = map[string]struct {
	key   string
	after int64
	lines int
}{
	"initialize": {"init:", 0, 1},
	"handshake":  {"handshake:", 0, 1},
	"thread":     {"thread:", 1, 4},
	"session":    {"session:", 1, 1},
}

const (
	isStartStep  = `IN ('initialize','handshake','thread','session')`
	finalStepKey = `r.request_key IN ('init:'||s.job,'thread:'||s.job,'session:'||s.job)`
)

// Look up a CLI request before encoding. The transaction repeats the check
// in case another caller saved the key while we were building the line.
// A nil encoder selects a local Drain or Stop without an interrupt.
func (r records) saveLine(ctx context.Context, k child, q request, blocks []promptBlock, encode func() (inputLine, error)) (input, bool, error) {
	prompt := q.Kind == "message"
	step, starts := startSteps[q.Kind]
	if q.Source == "" || q.Key == "" || q.Question != "" || prompt != (len(blocks) > 0) ||
		(q.Kind == "interrupt") != (q.Turn != "") || (q.Source == "hub") != starts ||
		starts && q.Key != step.key+k.Job {
		return input{}, false, errStale
	}
	switch q.Kind {
	case "message", "interrupt", "stop", "drain":
	default:
		if !starts {
			return input{}, false, errStale
		}
	}
	lines := 1
	if starts {
		lines = step.lines
	}
	w := input{child: k, request: q}
	if prompt {
		w.digest = promptDigest(blocks)
	}
	saved, err := loadInput(ctx, r.db.DB, k, q)
	if !errors.Is(err, sql.ErrNoRows) {
		if err == nil && !bytes.Equal(saved.digest, w.digest) {
			return input{}, false, errStale
		}
		return saved, false, err
	}
	if encode == nil {
		if q.Kind != "stop" && q.Kind != "drain" {
			return input{}, false, errStale
		}
		w.State = "local"
	} else {
		if q.Kind == "drain" {
			return input{}, false, errStale
		}
		w.inputLine, err = encode()
		if err != nil {
			return input{}, false, err
		}
		w.LineBytes = len(w.Body)
		if w.LineID == "" || w.LineVersion == "" || w.CancelQueued && q.Kind != "stop" ||
			!utf8.Valid(w.Body) || w.LineBytes < 2 || w.Body[w.LineBytes-1] != '\n' || bytes.Count(w.Body, []byte("\n")) != lines {
			return input{}, false, errStale
		}
	}
	return r.recordInput(ctx, w, prompt)
}

// The counter is independent of lifecycle revisions. A failed allocation
// rolls back the increment along with the request and any child input.
func insertRequest(ctx context.Context, c *sql.Conn, w *input) error {
	if err := c.QueryRowContext(ctx, `UPDATE boxes SET last_request_id=last_request_id+1
		WHERE id=? AND last_request_id<? RETURNING last_request_id`, w.Box, math.MaxInt64).Scan(&w.HubID); err != nil {
		return err
	}
	return changeOne(ctx, c, `INSERT INTO box_requests
		(box,hub_id,source,request_key,job,kind,turn,question,claimed,state,body,body_sha,line_id,line_version,line_bytes,cancel_queued)
		VALUES(?,?,?,?,?,?,nullif(?,''),nullif(?,''),?,?,?,?,nullif(?,''),nullif(?,''),nullif(?,0),?)`,
		w.Box, w.HubID, w.Source, w.Key, w.Job, w.Kind, w.Turn, w.Question, w.Question != "", w.State, w.Body, w.digest,
		w.LineID, w.LineVersion, w.LineBytes, sql.NullBool{Bool: w.CancelQueued, Valid: w.Kind == "stop" && w.State == "dispatched"})
}

// Only the dispatcher can promote an existing hold. Its copy may be stale.
func (r records) promote(ctx context.Context, w input, g *gate) (input, bool, error) {
	if w.HubID == 0 || w.State != "held" || w.Kind != "message" {
		return input{}, false, errStale
	}
	return r.allocateInput(ctx, w, false, g, nil)
}

func (r records) recordInput(ctx context.Context, w input, hold bool) (input, bool, error) {
	return r.allocateInput(ctx, w, hold, nil, nil)
}

// Only send=true authorises one Write.
func (r records) allocateInput(ctx context.Context, w input, hold bool, g *gate, stop *stopPlan) (input, bool, error) {
	send := false
	err := r.db.Tx(ctx, func(c *sql.Conn) error { return allocate(ctx, c, &w, &send, hold, g, stop) })
	if err != nil && (send || stop != nil && stop.fresh) {
		return input{}, false, errors.Join(errInputCommit, err)
	}
	if err != nil {
		return input{}, false, err
	}
	return w, send, nil
}

// allocate is allocateInput within a transaction. Its commit authorises the Write.
func allocate(ctx context.Context, c *sql.Conn, w *input, send *bool, hold bool, g *gate, stop *stopPlan) error {
	k, q := w.child, w.request
	closing := q.Kind == "stop" || q.Kind == "drain"
	saved, err := loadInput(ctx, c, k, q)
	if err == nil {
		if !bytes.Equal(saved.digest, w.digest) || w.HubID != 0 && w.HubID != saved.HubID {
			return errStale
		}
		dispatch := w.HubID != 0 && saved.State == "held"
		*w = saved
		if !dispatch {
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	} else if w.HubID != 0 {
		return errStale
	}

	if stop != nil {
		if err := stop.choose(ctx, c, w); err != nil {
			return err
		}
	}
	local := w.State == "local"
	// Neither foreign key on box_inputs proves the job owns this process.
	var last int64
	var turn, startup, harness string
	var cli bool
	if err := c.QueryRowContext(ctx, `SELECT p.last_input_id,coalesce(d.turn,''),s.kind='agent' AND s.harness `+inRuns+`,s.harness,coalesce(p.startup,'')
		FROM box_processes p JOIN box_starts s USING(box,instance,process)
		LEFT JOIN box_drivers d USING(box,job)
		WHERE p.box=?1 AND p.instance=?2 AND p.process=?3 AND s.job=?4 AND s.start_id=?5
		AND (s.kind='login')=?6 AND (s.agent IS NULL OR d.disposition='live')
		AND (s.kind<>'agent' OR s.harness NOT `+inRuns+` OR
			(d.agent=s.agent AND d.harness=s.harness AND d.session IS s.session))
		AND (p.input_state='open' OR (?7 AND p.input_state='closing'))
		AND p.exit_code IS NULL AND p.exit_unknown=0 AND p.forget_state='kept'
		AND (?7 OR `+noFault+`) AND EXISTS (SELECT 1 FROM box_instances WHERE `+runningInstance+`)`,
		k.Box, k.Instance, k.Process, k.Job, k.ID, q.Kind == "login", local).Scan(&last, &turn, &cli, &harness, &startup); err != nil {
		return err
	}
	if cli != (local || w.LineID != "") {
		return errStale
	}
	if local {
		if err := insertRequest(ctx, c, w); err != nil {
			return err
		}
		if err := markClosing(ctx, c, k); err != nil {
			return err
		}
		if stop != nil {
			stop.fresh = true
		}
		return nil
	}
	codec := codecs[harness]
	if step, ok := startSteps[q.Kind]; cli && ok {
		if startup != "waiting" || (q.Kind != codec.first && q.Kind != codec.last) ||
			(last != step.after && !(codec.earlyRefusal && step.after > 0 && last > step.after)) {
			return errStale
		}
	} else if cli && startup != "ready" && !(startup == "waiting" && (hold || q.Kind == "refuse" && (last > 1 || codec.earlyRefusal && last > 0))) {
		// An agent may wait for a refusal before it answers a startup step.
		return errStale
	}
	if last == math.MaxInt64 {
		return errStale
	}
	if cli && !hold && q.Kind == "message" {
		if w.HubID == 0 || g == nil {
			return errStale
		}
		if !codec.offered || codec.dispatch == nil {
			return nil
		}
		ok, err := codec.dispatch(ctx, c, g, w, turn)
		if err != nil || !ok {
			return err
		}
	} else if !hold && !closing && turn != q.Turn && !anyTurn(q.Kind) {
		return errStale
	}
	if cli && !hold && !codec.acceptOlderLines && w.LineVersion != codec.line {
		return errStale
	}
	// Count the wire envelope with one base64 quartet. Avoid encoding
	// the message itself while holding the store's only connection.
	id := uint64(last + 1)
	if hold {
		id = math.MaxInt64
	}
	frame, _ := json.Marshal(wire.Request{Op: "write", Process: k.Process, ID: id, Data: []byte{0}})
	if len(w.Body) > wire.MaxRequest || len(frame)-4+base64.StdEncoding.EncodedLen(len(w.Body)) > wire.MaxRequest {
		return wire.ErrSize
	}
	if hold {
		w.State = "held"
		return insertRequest(ctx, c, w)
	}
	if q.Question != "" {
		open, err := questionOpen(ctx, c, k, q)
		if err != nil {
			return err
		}
		if !open {
			return errStale
		}
	}
	w.State = "dispatched"
	if w.HubID == 0 {
		if err := insertRequest(ctx, c, w); err != nil {
			return err
		}
	} else if err := errors.Join(changeOne(ctx, c, `UPDATE box_requests SET state='dispatched'
		WHERE box=? AND hub_id=? AND state='held'`, k.Box, w.HubID), sendChanged(ctx, c, *w, ""), clearOrName(ctx, c, *w)); err != nil {
		return err
	}
	w.InputID = id
	if err := changeOne(ctx, c, `UPDATE box_processes SET last_input_id=? WHERE box=? AND instance=? AND process=? AND last_input_id=?`,
		w.InputID, k.Box, k.Instance, k.Process, last); err != nil {
		return err
	}
	w.Outcome = "pending"
	if err := changeOne(ctx, c, `INSERT INTO box_inputs(box,instance,process,input_id,source,request_key) VALUES(?,?,?,?,?,?)`,
		k.Box, k.Instance, k.Process, w.InputID, q.Source, q.Key); err != nil {
		return err
	}
	// The final interrupt must be allocated while input is still open.
	if closing {
		if err := markClosing(ctx, c, k); err != nil {
			return err
		}
	}
	*send = true
	return nil
}

// anyTurn says that a kind of request isn't tied to the open turn.
func anyTurn(kind string) bool {
	switch kind {
	case "refuse", "models", "settings", "context", "skills", "model", "effort":
		return true
	}
	return false
}

func markClosing(ctx context.Context, c *sql.Conn, k child) error {
	return changeOne(ctx, c, `UPDATE box_processes SET input_state=CASE WHEN input_state='open' THEN 'closing' ELSE input_state END,
		startup=CASE WHEN startup='waiting' THEN 'failed' ELSE startup END
		WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process)
}

// refuseMode ends a start in a mode that this version of the hub doesn't know.
func (r records) refuseMode(ctx context.Context, k child) error {
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		var at int64
		if err := c.QueryRowContext(ctx, "SELECT stdout_consumed FROM box_processes WHERE box=? AND instance=? AND process=?",
			k.Box, k.Instance, k.Process).Scan(&at); err != nil {
			return err
		}
		if err := saveRange(ctx, c, k, "fault", streamRange{Stream: "stdout", Start: at, End: &at, Code: modeUnknown}); err != nil {
			return err
		}
		return markClosing(ctx, c, k)
	})
}

// Either the pipe outcome or the matched control response may arrive last.
// A matched error ends the wait even if the write is still pending.
func checkStartup(ctx context.Context, c *sql.Conn, k child) error {
	var failed bool
	err := c.QueryRowContext(ctx, `SELECT p.input_state<>'open' OR p.exit_code IS NOT NULL OR p.exit_unknown
		OR e.kind='control_error' AS failed
		FROM box_processes p JOIN box_starts s USING(box,instance,process)
		LEFT JOIN box_requests r ON r.box=s.box AND r.job=s.job AND r.kind `+isStartStep+` AND r.source='hub'
			AND (`+finalStepKey+` OR r.request_key='handshake:'||s.job)
		LEFT JOIN box_inputs i ON (i.box,i.instance,i.process)=(p.box,p.instance,p.process)
			AND r.source=i.source AND r.request_key=i.request_key
		LEFT JOIN box_events e ON (e.box,e.instance,e.process)=(p.box,p.instance,p.process)
			AND e.matched_hub_id=r.hub_id AND e.decision='applied'
		WHERE p.box=?1 AND p.instance=?2 AND p.process=?3 AND s.job=?4 AND s.start_id=?5
		AND p.startup='waiting' AND (failed OR (p.forget_state='kept' AND `+noFault+`
			AND e.kind='control_ok' AND i.outcome='written' AND `+finalStepKey+` AND e.correlation=r.line_id AND s.session IS NOT NULL))
		ORDER BY failed DESC LIMIT 1`, k.Box, k.Instance, k.Process, k.Job, k.ID).Scan(&failed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if failed {
		return markClosing(ctx, c, k)
	}
	if err := changeOne(ctx, c, `UPDATE box_drivers AS d SET resume_job=NULL,resume_turn=NULL
		FROM `+starts+` AS s WHERE s.box=? AND s.job=? AND d.box=s.box AND d.job=s.job AND d.disposition='live'
		AND d.agent=s.agent AND d.harness=s.harness AND d.session=s.session
		AND d.resume_job IS s.origin_job AND d.resume_turn IS s.origin_turn`, k.Box, k.Job); err != nil {
		return err
	}
	// Only now: a run that fails before this would drop what's held for it.
	if _, err := c.ExecContext(ctx, keptSends, k.Box, k.Job); err != nil {
		return err
	}
	return changeOne(ctx, c, `UPDATE box_processes SET startup='ready' WHERE box=? AND instance=? AND process=? AND startup='waiting'`,
		k.Box, k.Instance, k.Process)
}

// An app's message keeps why it was dropped, saved with the discard.
func (r records) discardHeld(ctx context.Context, w input, reason string) error {
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		if err := undelivered(ctx, c, w.Box, w.HubID, takesNoMore); err != nil {
			return err
		}
		if err := changeOne(ctx, c, `UPDATE box_requests SET state='discarded',body=NULL WHERE box=?1 AND job=?2
			AND source=?3 AND request_key=?4 AND hub_id=?8 AND state='held' AND NOT EXISTS
			(SELECT 1 FROM box_inputs WHERE box=?1 AND source=?3 AND request_key=?4) AND EXISTS (SELECT 1 FROM box_starts
			WHERE box=?1 AND job=?2 AND instance=?5 AND start_id=?6 AND process=?7)`,
			w.Box, w.Job, w.Source, w.Key, w.Instance, w.ID, w.Process, w.HubID); err != nil {
			return err
		}
		return sendChanged(ctx, c, w, reason)
	})
}

func (r records) settleInput(ctx context.Context, w input, outcome client.Outcome) error {
	return r.finishInput(ctx, w, outcome, false, false)
}

// maxCuts is how often in a row an agent's writes may be cut off before a
// message is given up. It may be what ends the hub each time. A cut write leaves
// only a gap in the input IDs, so what deletes old rows must keep the latest.
const maxCuts = 3

// takeBack settles a prompt of which the box says that nothing was written, and
// that nothing will be under its input ID, or which Codex says it didn't take. It
// goes back on hold, before any later one, while its run takes input. Otherwise it's
// discarded. stopped says the box doesn't take the agent's input any more. Each cut
// leaves a gap in the IDs.
func takeBack(ctx context.Context, c *sql.Conn, w input, stopped bool) error {
	if err := changeOne(ctx, c, "DELETE FROM box_inputs WHERE box=? AND instance=? AND process=? AND input_id=? AND outcome IN ('notWritten','written')",
		w.Box, w.Instance, w.Process, w.InputID); err != nil {
		return err
	}
	if err := namedNothing(ctx, c, w.Box, w.Job, int64(w.HubID)); err != nil {
		return err
	}
	if w.steer != "" {
		line, err := codecs[w.steer].rehold(w)
		if err != nil {
			return err
		}
		if err := changeOne(ctx, c, "UPDATE box_requests SET body=?,line_version=?,line_bytes=? WHERE box=? AND hub_id=? AND state='dispatched'",
			line.Body, line.LineVersion, len(line.Body), w.Box, w.HubID); err != nil {
			return err
		}
	}
	var reason string
	if err := c.QueryRowContext(ctx, `SELECT CASE WHEN ?3 OR NOT `+holdRuns+` THEN 'agent_gone'
		WHEN NOT `+currentHold+` THEN 'agent_suspended'
		WHEN last_input_id-(SELECT coalesce(max(input_id),0) FROM box_inputs i
			WHERE (i.box,i.instance,i.process)=(s.box,s.instance,s.process))>=?4 THEN 'not_written' ELSE '' END
		FROM box_starts s JOIN box_processes USING(box,instance,process) WHERE s.box=?1 AND s.job=?2`,
		w.Box, w.Job, stopped, maxCuts).Scan(&reason); err != nil {
		return err
	}
	if reason != "" {
		why := takesNoMore
		if reason == "not_written" {
			why = notWritten
		}
		if err := undelivered(ctx, c, w.Box, w.HubID, why); err != nil {
			return err
		}
	}
	if err := changeOne(ctx, c, `UPDATE box_requests SET state=CASE ?3 WHEN '' THEN 'held' ELSE 'discarded' END,
		body=CASE ?3 WHEN '' THEN body END WHERE box=?1 AND hub_id=?2 AND state='dispatched'`, w.Box, w.HubID, reason); err != nil {
		return err
	}
	return sendChanged(ctx, c, w, reason)
}

func (r records) finishInput(ctx context.Context, w input, outcome client.Outcome, missing, stopped bool) error {
	if outcome != client.Written && outcome != client.NotWritten && outcome != client.Unknown {
		return errStale
	}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		saved, err := loadInput(ctx, c, w.child, w.request)
		if err != nil {
			return err
		}
		if saved.HubID != w.HubID {
			return errStale
		}
		if err := changeOne(ctx, c, `UPDATE box_inputs SET outcome=?7 WHERE box=?1 AND instance=?2 AND process=?3
			AND input_id=?4 AND source=?5 AND request_key=?6 AND outcome='pending'
			AND EXISTS (SELECT 1 FROM box_instances WHERE box=?1 AND instance=?2 AND retired_at IS NULL)`,
			w.Box, w.Instance, w.Process, w.InputID, w.Source, w.Key, outcome); err != nil {
			return err
		}
		release := false
		if outcome == client.NotWritten && w.Question != "" {
			var err error
			release, err = questionOpen(ctx, c, w.child, w.request)
			if err != nil {
				return err
			}
		}
		if missing {
			if _, err := c.ExecContext(ctx, `UPDATE box_processes SET exit_unknown=1 WHERE box=? AND instance=? AND process=? AND exit_code IS NULL`, w.Box, w.Instance, w.Process); err != nil {
				return err
			}
		}
		_, step := startSteps[w.Kind]
		if missing || outcome == client.Unknown || step && outcome == client.NotWritten {
			if err := markClosing(ctx, c, w.child); err != nil {
				return err
			}
		} else if step {
			if err := checkStartup(ctx, c, w.child); err != nil {
				return err
			}
		}
		if outcome == client.NotWritten && saved.Kind == "message" && saved.LineID != "" {
			ok := true
			if undo := codecs[saved.opening].undoOpening; undo != nil {
				if ok, err = undo(ctx, c, saved); err != nil {
					return err
				}
			}
			if ok {
				return takeBack(ctx, c, saved, stopped)
			}
		}
		if outcome == client.Written && saved.steer != "" {
			if err := sendChanged(ctx, c, w, ""); err != nil {
				return err
			}
			return codecs[saved.steer].settleSteer(ctx, c, w.child, w.HubID)
		}
		if outcome == client.Written && saved.Kind == "interrupt" {
			if err := crossedCancel(ctx, c, w.child, w.Turn); err != nil {
				return err
			}
		}
		if err := changeOne(ctx, c, `UPDATE box_requests SET body=NULL,claimed=CASE WHEN ? THEN 0 ELSE claimed END
			WHERE box=? AND source=? AND request_key=? AND job=? AND state='dispatched'`,
			release, w.Box, w.Source, w.Key, w.Job); err != nil {
			return err
		}
		return sendChanged(ctx, c, w, "")
	})
}
