package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
)

// wait answers one poll. Never keep the connection while an agent works.
func (x *msgServer) wait(me asker, ids []string, late <-chan time.Time) msgwire.Answer {
	if len(ids) == 0 || len(ids) > msgwire.MaxReceipts {
		return sayNo("bad_request", unreadable)
	}
	ctx, cancel := context.WithCancel(x.ctx)
	defer cancel()
	go func() {
		select {
		case <-late:
			cancel()
		case <-ctx.Done():
		}
	}()
	a := msgwire.Answer{OK: true}
	seen := map[string]bool{}
	for _, id := range ids {
		if !IsSendRID(id) || seen[id] {
			return sayNo("bad_request", unreadable)
		}
		seen[id] = true
		t, err := x.turnStatus(ctx, agentSource+me.agent, id)
		if errors.Is(err, sql.ErrNoRows) {
			return sayNo("not_found", "No such receipt for this agent.")
		}
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("box %s: reading turn status: %v", x.box, err)
			}
			return sayNo(msgwire.Busy, "noclip can't read its records right now")
		}
		t.Settled = t.State != "queued" && t.State != "running" && t.State != "kept"
		a.Turns = append(a.Turns, t)
	}
	return a
}

const linkedPromptWritten = `EXISTS (SELECT 1 FROM agy_prompts p WHERE p.box=r.box AND p.hub_id=r.hub_id)`

// Follow the original request, including after the receiver has resumed.
// A queued receipt may name an unrelated open turn. Only a started receipt,
// a listing or the matched result itself places the message in a turn.
var receiptStatus string

func receiptStatusSQL() string {
	return `SELECT m.agent,coalesce(` + ShownName + `,''),r.job,m.accepted_at,coalesce(m.reason,''),
	r.state,coalesce(i.outcome,''),` + sentReceipts + `,` + runGoing + `,
	coalesce(i.instance,''),coalesce(i.process,0),coalesce(t.end_offset,e.end_offset,0),t.payload,coalesce(e.decision='recorded',0),
	e.turn IS NOT NULL OR ` + linkedPromptWritten + `,
	EXISTS (SELECT 1 FROM box_stream_ranges f WHERE (f.box,f.instance,f.process)=(s.box,s.instance,s.process) AND f.kind='fault'),
	EXISTS (SELECT 1 FROM box_processes p WHERE (p.box,p.instance,p.process)=(s.box,s.instance,s.process) AND p.exit_unknown=1),
	coalesce(d.disposition,''),coalesce(d.harness,''),d.resume_job IS NOT NULL AND EXISTS (
	SELECT 1 FROM ` + starts + ` s WHERE s.box=d.box AND s.job=d.job AND ` + keptThread + `)
	FROM box_sends m JOIN box_requests r USING(box,hub_id)
	JOIN box_starts s ON s.box=r.box AND s.job=r.job
	LEFT JOIN box_drivers d ON d.box=m.box AND d.agent=m.agent
	LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
	LEFT JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id
	AND ` + acceptedEvent + ` AND e.turn IS NOT NULL AND (` + turnMessage + `)
	LEFT JOIN box_events t INDEXED BY box_event_turn ON t.box=e.box AND t.instance=e.instance AND t.process=e.process
	AND t.kind='result' AND t.turn=e.turn AND t.decision='applied'
	WHERE m.box=? AND m.device_id=? AND r.source=m.device_id AND m.rid=?
	ORDER BY e.end_offset,e.ordinal,t.end_offset,t.ordinal LIMIT 1`
}

func (x *msgServer) turnStatus(ctx context.Context, device, id string) (msgwire.Turn, error) {
	t := msgwire.Turn{Receipt: id}
	var state, input, instance, disposition, harness string
	var said, process int
	var going, started, fault, exitUnknown, resumable, superseded bool
	var offset int64
	var payload []byte
	db := x.m.store.DB
	err := db.QueryRowContext(ctx, receiptStatus, x.box, device, id).Scan(
		&t.Agent, &t.Name, &t.Run, &t.Since, &t.Detail, &state, &input, &said, &going, &instance, &process, &offset, &payload, &superseded, &started,
		&fault, &exitUnknown, &disposition, &harness, &resumable)
	if err != nil {
		return t, err
	}
	if payload != nil || superseded {
		p := turnResult{superseded: superseded}
		if !superseded {
			if err := json.Unmarshal(payload, &p); err != nil {
				return t, err
			}
		}
		if p.outcome() == "running" {
			if err := x.follow(ctx, t, instance, process, &offset, &p, going && !fault && !exitUnknown); err != nil {
				return t, err
			}
		}
		t.State = p.outcome()
		if t.State != "running" {
			if t.State == "error" {
				if reason, ok := p.Error.(string); ok {
					t.Detail = transcript.Head(reason, 256)
				}
			}
			// A later Stop must not reclassify an interruption already reported.
			if t.State == "interrupted" {
				var stopped bool
				err = db.QueryRowContext(ctx, interruptCheck,
					x.box, t.Run, offset, instance, process, noclipSource+t.Agent).Scan(&stopped)
				if stopped {
					t.State = "stopped"
				}
			}
			return t, err
		}
	}
	switch {
	case expiredSend(t.Detail):
		t.State = "expired"
	case state == "discarded" || input == "notWritten" || said&saidStarted == 0 && said&(saidRefused|saidCancelled|saidDiscarded) != 0:
		t.State = "discarded"
		if t.Detail == "" {
			switch {
			case said&saidRefused != 0:
				t.Detail = "refused"
			case said&saidCancelled != 0:
				t.Detail = "cancelled"
			case input == "notWritten":
				t.Detail = "not_written"
			}
		}
	// keptSends moves a surviving hold only once its successor is ready.
	case state == "held" && !going && (disposition == "starting" || disposition == "live"):
		t.State = "queued"
	case state == "held" && !going && resumable && startsIn(x.box, harness):
		t.State, t.Detail = "kept", "Will deliver on resume. Do not resend."
	case exitUnknown && going:
		t.State, t.Detail = "error", "exit_unknown"
	case fault && going:
		t.State, t.Detail = "error", "agent_suspended"
	case !going:
		t.State = "stopped"
	case started || said&saidStarted != 0:
		t.State = "running"
	default:
		t.State = "queued"
		if input == "written" && said == 0 {
			t.Detail = "awaiting_acknowledgement"
		}
	}
	return t, nil
}

// Read the chain in one ordered range, stopping at the first settling result.
const followingResults = `SELECT end_offset,payload FROM box_events
	WHERE box=? AND instance=? AND process=? AND stream='stdout' AND end_offset>? AND kind='result' AND decision='applied'
	ORDER BY end_offset,ordinal`

const idleCheck = `SELECT EXISTS(SELECT 1 FROM box_drivers d JOIN box_processes p ON p.box=d.box
	WHERE d.box=? AND d.job=? AND p.instance=? AND p.process=? AND d.turn IS NULL AND d.disposition='live'
	AND NOT EXISTS (SELECT 1 FROM box_events e WHERE (e.box,e.instance,e.process)=(p.box,p.instance,p.process)
	AND e.stream='stdout' AND e.end_offset>? AND e.kind='result' AND e.decision='applied')
	AND coalesce(CAST(p.adapter_state AS TEXT)->>'$.background.agents',0)=0)`

var interruptCheck = `SELECT (` + stoppedTurn + `)
	AND NOT EXISTS (SELECT 1 FROM box_requests WHERE box=?1 AND source=?6 AND request_key='` + noticeKey + `interrupted/'||?2||'/'||?3)
	AND ?3=(SELECT max(end_offset) FROM box_events
	WHERE box=?1 AND instance=?4 AND process=?5 AND stream='stdout' AND kind='result' AND decision='applied')`

type idleResult struct {
	run    string
	offset int64
	since  time.Time
}

// A background list can empty just before the next turn opens. Require
// two idle observations of the same result at least half a second apart.
// After a hub restart the grace period starts again.
func (x *msgServer) follow(ctx context.Context, t msgwire.Turn, instance string, process int, offset *int64, p *turnResult, live bool) error {
	db := x.m.store.DB
	rows, err := db.QueryContext(ctx, followingResults, x.box, instance, process, *offset)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(offset, &data); err != nil {
			return err
		}
		*p = turnResult{}
		if err := json.Unmarshal(data, p); err != nil {
			return err
		}
		if p.outcome() != "running" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	idle := false
	if live && !p.superseded {
		err = db.QueryRowContext(ctx, idleCheck, x.box, t.Run, instance, process, *offset).Scan(&idle)
		if err != nil {
			return err
		}
	}
	x.idleMu.Lock()
	defer x.idleMu.Unlock()
	last := x.idle[t.Agent]
	switch {
	case !idle:
		if last.run == t.Run {
			delete(x.idle, t.Agent)
		}
	case last.run != t.Run || last.offset != *offset:
		if x.idle == nil {
			x.idle = map[string]idleResult{}
		}
		x.idle[t.Agent] = idleResult{t.Run, *offset, time.Now()}
	case time.Since(last.since) >= 500*time.Millisecond:
		p.Agents = 0
	}
	return nil
}
