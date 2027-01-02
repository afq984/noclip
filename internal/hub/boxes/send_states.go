package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/store"
)

// SendState is what the app is told about one of its messages to a box agent, a
// box.send.state (docs/design/api.md §2.9). It's worked out from the records on
// each read. Whatever changes it gives the message a new version in the same
// transaction (sendChanged).
type SendState struct {
	RID string `json:"rid"`
	// Run is the run that holds a message which asked for a resume, only in the
	// reply to it.
	Run     string `json:"run,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Version int64  `json:"version"`
	At      int64  `json:"at"`
	State   string `json:"state"`
	Outcome string `json:"outcome,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// PromptUID is the uid of the event that shows a saved message in the
	// conversation. One that answered Antigravity's question has none: the
	// question shows it.
	PromptUID string   `json:"promptUid,omitempty"`
	Receipt   []string `json:"receipt,omitempty"`
	// By names the device whose answer was first, only in the reply to a later one.
	By string `json:"by,omitempty"`
	// Hit are the PromptUIDs of the messages whose turn an Interrupt ended in
	// place of the one it names, the last MaxHit of them.
	Hit []string `json:"hit,omitempty"`
}

// MaxHit keeps a state within the 400 bytes that the app's connection takes. Where
// the harness files several messages as one row, that has the last one's uid.
const MaxHit = 4

// Started says that the harness began to work on the message.
func (s SendState) Started() bool { return slices.Contains(s.Receipt, "started") }

// Send is a box.send as the app posts it. Device is the authenticated one, and
// Blocks is what it has beside or in place of its text.
type Send struct {
	Device, RID, Box, Agent, Kind, Run, Turn, Question, Text string

	Answers []agentwire.Answer
	Approve bool
	Blocks  json.RawMessage
	HeldMS  int64
	Seen    *int64
	// Comments is payload.comments as posted.
	Comments json.RawMessage
	// Resume runs agent.resume, for a message that asks for one: nil if it
	// doesn't. AcceptIncompleteScan is that request's.
	Resume               func(context.Context, AgentResume) (string, error) `json:"-"`
	AcceptIncompleteScan bool
}

// Send saves a message, or finds the one saved under its rid, and says what it
// reads then. text and perAgent are welcome.limits. SendCode explains an error.
func (m *Manager) Send(ctx context.Context, q Send, text, perAgent int) (SendState, error) {
	s := boxSend{Device: q.Device, RID: q.RID, Box: q.Box, Agent: q.Agent, Kind: q.Kind, Run: q.Run, Turn: q.Turn,
		Question: q.Question, Text: q.Text, Answers: q.Answers, Approve: q.Approve, HeldMS: q.HeldMS, Seen: q.Seen}
	if q.Blocks != nil {
		s.Blocks = []promptBlock{{Kind: "blocks", Data: q.Blocks}}
	}
	if q.Comments != nil && json.Unmarshal(q.Comments, &s.Comments) != nil {
		return SendState{}, sendError("bad_request")
	}
	m.mu.Lock()
	db := m.store
	m.mu.Unlock()
	limits := sendLimits{Text: text, PerAgent: perAgent, Files: m.files}
	if q.Resume != nil {
		if q.Kind != "text" {
			return SendState{}, sendError("bad_request")
		}
		if err := m.resumeFor(ctx, db, &s, q, limits); err != nil {
			return SendState{}, err
		}
	}
	if _, err := m.send(ctx, s, limits); err != nil {
		return SendState{}, err
	}
	out, ok, err := ReadSend(ctx, db, q.Device, q.RID)
	if err == nil && !ok {
		err = errStale
	}
	if err == nil && q.Resume != nil {
		err = db.DB.QueryRowContext(ctx, `SELECT r.job FROM box_sends m JOIN box_requests r USING(box,hub_id)
			WHERE m.device_id=? AND m.rid=?`, q.Device, q.RID).Scan(&out.Run)
		if errors.Is(err, sql.ErrNoRows) { // refused at once, with no request
			err = nil
		}
	}
	if err == nil && out.Reason == "question_answered" {
		out.By, err = answeredBy(ctx, db, s)
	}
	return out, err
}

// ErrNoSend and ErrTooLate are Cancel's: the device has no such message, and it's no
// longer the hub's to take back.
var ErrNoSend, ErrTooLate = errors.New("no such message"), errors.New("the message doesn't wait any more")

// Cancel takes back a device's message that still waits for the agent. Again it says the
// same.
func (m *Manager) Cancel(ctx context.Context, device, rid string) (SendState, error) {
	m.mu.Lock()
	db := m.store
	m.mu.Unlock()
	if db == nil {
		return SendState{}, ErrNoSend
	}
	var w input
	err := db.Tx(ctx, func(c *sql.Conn) error {
		err := c.QueryRowContext(ctx, `UPDATE box_requests SET state='discarded',body=NULL WHERE state='held' AND kind='message'
			AND (box,hub_id)=(SELECT box,hub_id FROM box_sends WHERE device_id=? AND rid=?) RETURNING box,hub_id,request_key`,
			device, rid).Scan(&w.Box, &w.HubID, &w.Key)
		if err != nil {
			return err
		}
		return sendChanged(ctx, c, w, "cancelled")
	})
	if err == nil {
		m.Wake(w.Box) // the next one may go now
	} else if !errors.Is(err, sql.ErrNoRows) {
		return SendState{}, err
	}
	s, ok, err := ReadSend(ctx, db, device, rid)
	if err == nil && !ok {
		err = ErrNoSend
	} else if err == nil && s.Outcome != "cancelled" {
		err = ErrTooLate
	}
	return s, err
}

// SendCode is the app's code for an error of Send, and whether the app may post
// the same message again because nothing was saved. After "internal" that isn't
// known: the save may have gone in, so the app must not offer to drop it.
func SendCode(err error) (code string, again bool) {
	var e sendError
	switch {
	case errors.Is(err, ErrNotOpen):
		return "box_unavailable", true
	case !errors.As(err, &e):
		return "internal", false
	}
	return string(e), e != "not_found" && e != "bad_request" && e != "not_supported" && e != "rid_conflict"
}

// IsSendRID checks the form of a message ID supplied by the app.
func IsSendRID(rid string) bool { return sendRID.MatchString(rid) }

// The receipts in the order the app gets them, each a bit of sentReceipts.
var receipts = []string{"acknowledged", "started", "refused", "cancelled", "discarded"}

const saidStarted, saidRefused, saidCancelled, saidDiscarded = 1 << 1, 1 << 2, 1 << 3, 1 << 4

const linkedPromptStarted = `EXISTS (SELECT 1 FROM agy_prompts a WHERE a.box=r.box AND a.hub_id=r.hub_id AND (a.line IS NOT NULL OR a.call=a.answer))`
const linkedPromptAnswer = `EXISTS (SELECT 1 FROM agy_prompts a WHERE a.box=r.box AND a.hub_id=r.hub_id AND a.answer IS NOT NULL)`

// sentReceipts is what the harness said of a request r. An ID it only lists as
// in a turn is no receipt. A turn's result that names the message which opened it is, and so is
// that message's row in Antigravity's file, or the end of the question it answers.
var sentReceipts string

func sentReceiptsSQL() string {
	return `((SELECT coalesce(sum(DISTINCT ` + receiptBit + `),0) ` + receiptEvents + `)|coalesce(` + cancelled + `,0)
	|2*` + linkedPromptStarted + `)`
}

// cancelled says of an Interrupt r, whose input is i, whether it ended the turn that
// it names, or is NULL while that goes on and if it wasn't written. It gets no answer of its own.
var cancelled string

func cancelledSQL() string {
	return `CASE WHEN r.kind='interrupt' AND i.outcome<>'notWritten' AND r.line_version ` + inCancelByResult + ` THEN (SELECT CAST(t.payload AS TEXT)->>'stopReason' IS 'cancelled'
	FROM box_events t INDEXED BY box_event_turn WHERE t.box=i.box AND t.instance=i.instance AND t.process=i.process
	AND t.turn=r.turn AND t.kind='result' AND t.decision='applied') END`
}

const receiptBit = `CASE e.kind||' '||CASE WHEN json_valid(CAST(e.payload AS TEXT))
		THEN coalesce(CAST(e.payload AS TEXT)->>'state',CAST(e.payload AS TEXT)->>'list','') ELSE '' END
	WHEN 'receipt queued' THEN 1 WHEN 'receipt started' THEN 2 WHEN 'receipt refused' THEN 4
	WHEN 'receipt cancelled' THEN 8 WHEN 'listed cancelled' THEN 8 WHEN 'receipt discarded' THEN 16
	ELSE CASE e.kind WHEN 'control_ok' THEN 1 WHEN 'control_error' THEN 4 WHEN 'result' THEN 2
		WHEN 'answer' THEN 1 WHEN 'withdrawn' THEN 4 ELSE 0 END END`

// A recorded, matched result acknowledges a prompt superseded by a steer.
const acceptedEvent = "(e.decision='applied' OR e.kind='result' AND e.decision='recorded' AND e.matched_hub_id IS NOT NULL)"

const receiptEvents = `FROM box_events e INDEXED BY box_event_match WHERE e.box=r.box AND e.matched_hub_id=r.hub_id
	AND ` + acceptedEvent + ` AND e.kind IN ('receipt','listed','control_ok','control_error','answer','withdrawn','result')`

// runGoing says that the run of a request r may still say something about it.
const runGoing = `EXISTS (SELECT 1 FROM box_drivers d WHERE d.box=r.box AND d.job=r.job AND d.disposition<>'ended')`

// turnGoing says that of an answer r, whose input is i: the harness says nothing of
// a question after its turn's result.
const turnGoing = `NOT EXISTS (SELECT 1 FROM box_events t INDEXED BY box_event_turn WHERE t.box=i.box AND t.instance=i.instance
	AND t.process=i.process AND t.kind='result' AND t.turn=r.turn AND t.decision='applied')`

// A run's history grows without end, so what these read of it is bounded: CROSS
// JOIN and INDEXED BY hold SQLite to the answers of one request, or the few
// answers to a run's control requests, and from there to one turn.
//
// tookLate says that the turn an Interrupt r names had its result before the
// harness took the Interrupt. It then ended the next turn, or none.
const tookLate = `EXISTS (SELECT 1 FROM box_events e INDEXED BY box_event_match CROSS JOIN box_events t INDEXED BY box_event_turn USING(box,instance,process)
	WHERE e.box=r.box AND e.matched_hub_id=r.hub_id AND e.kind='control_ok' AND e.decision='applied'
	AND t.kind='result' AND t.turn=r.turn AND t.decision='applied' AND t.end_offset<e.end_offset)`

// endedEarly is in the saved result of a turn that Claude Code ended for an
// Interrupt.
const endedEarly = `"subtype":"error_during_execution"`

// hitTurn is the turn that was open when the harness took an Interrupt r and that
// has ended interrupted since. With tookLate it isn't the one the Interrupt names.
// It's none if the harness also took a Stop, or an Interrupt that names that turn,
// before the turn's result: the user wanted it to end.
const hitTurn = `(SELECT t.turn FROM box_events e INDEXED BY box_event_match CROSS JOIN box_events t INDEXED BY box_event_turn USING(box,instance,process)
	WHERE e.box=r.box AND e.matched_hub_id=r.hub_id AND e.kind='control_ok' AND e.decision='applied'
	AND t.kind='result' AND t.decision='applied' AND t.end_offset>e.end_offset AND instr(CAST(t.payload AS TEXT),'` + endedEarly + `')>0
	AND t.turn=(SELECT o.turn FROM box_events o WHERE (o.box,o.instance,o.process,o.stream)=(e.box,e.instance,e.process,'stdout')
		AND o.end_offset<e.end_offset AND o.kind='turn' AND o.decision='applied' ORDER BY o.end_offset DESC LIMIT 1)
	AND NOT EXISTS (SELECT 1 FROM box_events a INDEXED BY box_event_turn CROSS JOIN box_requests q ON q.box=a.box AND q.hub_id=a.matched_hub_id
		WHERE (a.box,a.instance,a.process)=(e.box,e.instance,e.process) AND a.kind='control_ok' AND a.decision='applied'
		AND a.end_offset<t.end_offset AND (q.kind='stop' OR q.kind='interrupt' AND q.turn=t.turn)))`

// hitLines are the line IDs of the hub's messages in that turn. i is the
// Interrupt's input.
const hitLines = `(SELECT group_concat(s.correlation,' ' ORDER BY s.end_offset) FROM box_events s INDEXED BY box_event_turn
	WHERE s.box=i.box AND s.instance=i.instance AND s.process=i.process AND s.kind='receipt' AND s.turn=` + hitTurn + `
	AND s.decision='applied' AND s.matched_hub_id IS NOT NULL AND instr(CAST(s.payload AS TEXT),'"state":"started"')>0)`

var sendStates string

func sendStatesSQL() string {
	return `SELECT m.rid,m.kind,m.version,m.at,coalesce(m.reason,''),coalesce(r.state,''),coalesce(i.outcome,''),
	` + sentReceipts + `,` + runGoing + ` AND (r.kind IS NOT 'answer' OR ` + turnGoing + `),
	CASE WHEN ` + linkedPromptAnswer + ` THEN '' ELSE coalesce(r.line_id,'') END,
	r.kind IS 'interrupt' AND (` + tookLate + ` OR i.outcome NOT IN ('pending','notWritten') AND ` + cancelled + ` IS 0),
	CASE WHEN r.kind='interrupt' AND ` + tookLate + ` THEN coalesce(` + hitLines + `,'') ELSE '' END
	FROM box_sends m LEFT JOIN box_requests r ON r.box=m.box AND r.hub_id=m.hub_id
	LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
	WHERE m.device_id=? AND m.box IS NOT NULL AND `
}

// ReadSend returns what a device's message says now, and false if it saved none
// under the rid. A hub that never served boxes saved none.
func ReadSend(ctx context.Context, db *store.Store, device, rid string) (SendState, bool, error) {
	all, err := readSends(ctx, db, sendStates+"m.rid=?", device, rid)
	if err != nil {
		if installed, e := hasTables(ctx, db); e == nil && !installed {
			return SendState{}, false, nil
		}
	}
	if err != nil || len(all) == 0 {
		return SendState{}, false, err
	}
	return all[0], true, nil
}

// SendsSince returns the device's messages that changed after a version, in the
// order of their versions: at most limit, the last ones.
func SendsSince(ctx context.Context, db *store.Store, device string, since int64, limit int) ([]SendState, error) {
	return readSends(ctx, db, `SELECT * FROM (`+sendStates+`m.version>? ORDER BY m.version DESC LIMIT ?) ORDER BY version`, device, since, limit)
}

func readSends(ctx context.Context, db *store.Store, query string, args ...any) (all []SendState, err error) {
	rows, err := db.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s SendState
		var state, outcome, line, hit string
		var said int
		var going, late bool
		if err := rows.Scan(&s.RID, &s.Kind, &s.Version, &s.At, &s.Reason, &state, &outcome, &said, &going, &line, &late, &hit); err != nil {
			return nil, err
		}
		if s.Kind == "message" {
			s.Kind = "text"
			if line != "" {
				s.PromptUID = promptUID(line)
			}
		}
		for i, name := range receipts {
			if said&(1<<i) != 0 {
				s.Receipt = append(s.Receipt, name)
			}
		}
		if s.State, s.Outcome, err = sendState(state, outcome, s.Reason, said, going); err != nil {
			return nil, err
		}
		if s.Outcome == "refused" && s.Reason == "" {
			s.Reason = "not_written"
		}
		if s.Outcome == "cancelled" {
			s.Reason = "" // which would say it twice
		}
		if late {
			s.State, s.Outcome, s.Reason = "done", "failed", "turn_changed"
		}
		if s.Kind == "answer" { // its state says all that the harness said
			s.Kind, s.Receipt = "ask", nil
			if s.Outcome == "failed" {
				s.Reason = "question_gone"
			}
		}
		lines := strings.Fields(hit)
		for _, line := range lines[max(0, len(lines)-MaxHit):] {
			s.Hit = append(s.Hit, promptUID(line))
		}
		all = append(all, s)
	}
	return all, rows.Err()
}

// promptUID is the uid of the event that shows a message with this line ID.
func promptUID(line string) string { return adapter.UID(line) + ":0" }

func expiredSend(reason string) bool { return reason == "held_too_long" || reason == "queued_too_long" }

// sendState judges a message by its request's state (empty if it was refused at
// once), its input's outcome and what the harness said.
func sendState(state, input, reason string, said int, going bool) (string, string, error) {
	switch {
	case state == "" || state == "discarded":
		switch {
		case reason == "":
			return "", "", errStale
		case expiredSend(reason):
			return "done", "expired", nil
		case reason == "cancelled":
			return "done", "cancelled", nil
		}
		return "done", "refused", nil
	case state == "held":
		return "queued", "", nil
	case input == "pending":
		return "sending", "", nil
	case input == "":
		return "", "", errStale // a write without its record
	case said&saidRefused != 0 && said&saidStarted == 0:
		return "done", "failed", nil
	case said != 0:
		return "done", "delivered", nil
	case input == "notWritten":
		return "done", "refused", nil
	case input == "unknown":
		return "done", "unknown", nil
	case going:
		return "sending", "", nil
	}
	return "done", "unconfirmed", nil
}
