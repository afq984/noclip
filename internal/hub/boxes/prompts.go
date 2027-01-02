package boxes

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func initialization(k child) input {
	return input{child: k, request: request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}}
}

func (w input) saveInit(ctx context.Context, db records) (input, bool, error) {
	return db.saveLine(ctx, w.child, w.request, nil, func() (inputLine, error) {
		return claudeLine(claude.InitializeLine(adapter.LineID(w.Box, w.Source, w.Key)))
	})
}

func interruptLine(k child, q request, cancel bool) (inputLine, error) {
	l, err := claudeLine(claude.InterruptLine(adapter.LineID(k.Box, q.Source, q.Key), cancel))
	l.CancelQueued = cancel
	return l, err
}

// whole covers a step of an agent's start from its save until it's written. No later attempt can
// write a saved one, so a cancel in between would fail the agent. The context ends
// half a second after ctx does, and the router's connections stay open until then.
func (r *router) whole(ctx context.Context) (context.Context, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := cmp.Or(r.ctx.Err(), ctx.Err()); err != nil {
		return nil, nil, err
	}
	r.sending++
	call, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(time.Second/2, cancel) })
	return call, func() {
		stop()
		cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sending--
		if r.sending == 0 && r.ctx.Err() != nil {
			r.client.Close()
		}
	}, nil
}

// Only recovery can allocate the missing first input while admission is
// closed. A saved allocation belongs to Query, never to another Write.
func (r *router) firstInput(ctx context.Context, k child, epoch uint64) error {
	w := initialization(k)
	slot, release := r.inputSlot(r.writers, &w)
	defer release()
	call, done, err := r.turn(ctx, slot.turn, true)
	if err != nil {
		return err
	}
	defer done()
	if err := r.gate(call, epoch, false); err != nil {
		return err
	}
	call, sent, err := r.whole(call)
	if err != nil {
		return err
	}
	defer sent()
	s, send, err := w.saveInit(call, records{r.local.db})
	if err != nil {
		return err
	}
	if !send {
		return errStale
	}
	_, err = r.writeSaved(call, w, s, nil, nil)
	return err
}

// A written Initialize still waits for its own matched control response.
func (r *router) initialize(ctx context.Context, k child) (input, error) {
	init := initialization(k)
	return r.startStep(ctx, init, init.saveInit)
}

// startStep issues a step of an agent's start and settles its write.
func (r *router) startStep(ctx context.Context, step input, save func(context.Context, records) (input, bool, error)) (input, error) {
	w, err := r.issueInput(ctx, step, nil, save)
	if err != nil || w.Outcome != "pending" {
		return w, err
	}
	if err := r.recoverInput(ctx, w); err != nil {
		return w, err
	}
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return input{}, err
	}
	defer done()
	return loadInput(ctx, r.local.db.DB, step.child, step.request)
}

func claudeLine(line adapter.Line, err error) (inputLine, error) {
	return inputLine{LineID: line.ID, LineVersion: claude.LineVersion, Body: line.Bytes}, err
}

// Ticket before hashing or encoding. Holds can commit even while the
// child's writer waits for Initialize or a previous prompt to settle.
func (r *router) holdPrompt(ctx context.Context, k child, q request, blocks []promptBlock) (input, error) {
	if q.Kind != "message" || len(blocks) == 0 {
		return input{}, errStale
	}
	w := input{child: k, request: q}
	slot, release := r.inputSlot(r.holds, &w)
	defer release()
	w.digest = promptDigest(blocks)
	ctx, done, saved, err := r.inputTurn(ctx, slot, &w)
	if done == nil {
		return saved, err
	}
	defer done()
	s, _, err := (records{r.local.db}).saveLine(ctx, k, q, blocks, func() (inputLine, error) {
		parts := make([]claude.Block, len(blocks))
		for i, b := range blocks {
			switch {
			case b.Kind == "text" && b.MediaType == "":
				parts[i].Text = string(b.Data)
			case b.Kind == "image":
				parts[i].MediaType, parts[i].Data = b.MediaType, b.Data
			default:
				return inputLine{}, errStale
			}
		}
		return claudeLine(claude.PromptLine(adapter.LineID(k.Box, q.Source, q.Key), parts))
	})
	return s, err
}

// A pure decision on the allocation transaction's snapshot. A false
// result leaves the head on hold until a later observation or settlement.
type eligibility func(claude.Queue) (bool, error)

// gate decides on a run's holds, one at a time. It keeps which of the written
// messages may still wait in the CLI: those from hub ID next on, and open, which
// has the last one in any case. The others were released, which is for good, so they
// are read once, not again for each hold. The zero one has read none.
type gate struct {
	eligible eligibility
	above    sql.NullInt64 // for agyTakesNext, see agyAbove
	next     uint64
	open     []uint64
}

// gateOf is a process's gate, which its writer's slot guards.
func (r *router) gateOf(process int, eligible eligibility) *gate {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.gates[process]
	if g == nil {
		g = &gate{}
		r.gates[process] = g
	}
	g.eligible = eligible
	return g
}

func (r *router) dispatchPrompt(ctx context.Context, w input, eligible eligibility) (input, error) {
	if w.HubID == 0 || w.LineID == "" || eligible == nil {
		return input{}, errStale
	}
	return r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
		g := r.gateOf(w.Process, eligible)
		g.above = r.agyAbove(ctx, w)
		return db.promote(ctx, w, g)
	})
}

// nextHeld is the hub ID of a job's next message on hold: the oldest, but while a question waits
// for the next prompt, the oldest that may answer it.
func nextHeld(box, job string) string {
	return `(SELECT min(h.hub_id) FROM box_requests h INDEXED BY box_request_held WHERE h.box=` + box + ` AND h.job=` + job + ` AND h.state='held'
		AND NOT EXISTS (SELECT 1 FROM agy_questions q WHERE q.box=h.box AND q.job=h.job AND NOT (h.hub_id>q.since AND ` + mayAnswer("h.source") + `)))`
}

// mayAnswer says that a message from source may answer the question q: the user's, or that of the
// agent that started this one.
func mayAnswer(source string) string {
	return `(instr(` + source + `,':')=0 OR ` + source + ` IS '` + agentSource + `'||(SELECT starter FROM agent_starts WHERE box=q.box AND job=q.job))`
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

// isNext says that a message is the next on hold, with nothing before it that may still
// be written: hub ID ?4 of source ?6, to box ?1's process ?3 of instance ?2, whose job is ?5.
var isNext = `?4 IS ` + nextHeld("?1", "?5") + `
	AND NOT EXISTS (SELECT 1 FROM devices WHERE id=?6 AND revoked_at IS NOT NULL)
	AND NOT EXISTS (SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=?3 AND outcome='pending')`

// sendAs makes line what a message on hold is sent as.
func sendAs(ctx context.Context, c *sql.Conn, w *input, line inputLine) error {
	w.inputLine, w.LineBytes = line, len(line.Body)
	return changeOne(ctx, c, "UPDATE box_requests SET body=?,line_version=?,line_bytes=? WHERE box=? AND hub_id=? AND state='held'",
		w.Body, w.LineVersion, w.LineBytes, w.Box, w.HubID)
}

// Read the head and its history on the allocating connection. A missing
// or foreign input must fail the scan, never silently return queue space.
func (g *gate) mayDispatch(ctx context.Context, c *sql.Conn, w input, turn string) (bool, error) {
	var head uint64
	err := c.QueryRowContext(ctx, `SELECT min(hub_id) FROM box_requests INDEXED BY box_request_held
		WHERE box=?1 AND job=?2 AND state='held' AND NOT EXISTS
		(SELECT 1 FROM devices WHERE id=?3 AND revoked_at IS NOT NULL)`, w.Box, w.Job, w.Source).Scan(&head)
	if err != nil || head != w.HubID {
		return false, err
	}
	q := claude.Queue{CandidateBytes: w.LineBytes, Turn: turn}
	if err := c.QueryRowContext(ctx, `SELECT stdout_consumed,stderr_consumed,coalesce(adapter_version,0),adapter_state,s.session
		FROM box_processes p JOIN box_starts s USING(box,instance,process)
		WHERE box=?1 AND instance=?2 AND process=?3 AND NOT EXISTS
		(SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=?3 AND outcome='pending')`,
		w.Box, w.Instance, w.Process).Scan(&q.Stdout, &q.Stderr, &q.Version, &q.State, &q.Session); err != nil {
		return false, err
	}
	open, err := json.Marshal(g.open)
	if err != nil {
		return false, err
	}
	written := writtenAll
	if g.next != 0 {
		written = writtenSince
	}
	rows, err := c.QueryContext(ctx, written, w.Box, w.Instance, w.Process, w.Job, g.next, string(open))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ids []uint64 // of q.Written
	for rows.Next() {
		var id uint64
		var p claude.WrittenPrompt
		var e claude.PromptEvent
		var outcome string
		if err := rows.Scan(&id, &p.LineID, &p.LineBytes, &outcome, &e.Kind, &e.Turn, &e.Version, &e.Payload, &e.Result); err != nil {
			return false, err
		}
		if outcome != "written" {
			return false, errStale
		}
		n := len(q.Written)
		if n == 0 || q.Written[n-1].LineID != p.LineID {
			q.Written, ids = append(q.Written, p), append(ids, id)
		}
		if e.Kind != "" {
			last := &q.Written[len(q.Written)-1]
			last.Events = append(last.Events, e)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	q.Clears = w.clears()
	if len(ids) > 0 {
		if err := c.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM agent_clears WHERE box=? AND hub_id=?)",
			w.Box, ids[len(ids)-1]).Scan(&q.Cleared); err != nil {
			return false, err
		}
	}
	ok, err := g.eligible(q)
	if err != nil {
		return false, err
	}
	// Holds go in the order of their IDs, so no other message before w will.
	g.next, g.open = w.HubID, nil
	for i, p := range q.Written {
		if !p.Released() || i == len(ids)-1 {
			g.open = append(g.open, ids[i])
		}
	}
	return ok, nil
}

// What a run was written, with what Claude Code said of each: all of it, or what
// a gate hasn't seen released.
const (
	writtenAll   = `SELECT ` + writtenRow + ` FROM box_requests r INDEXED BY box_request_job ` + writtenRest
	writtenSince = `SELECT ` + writtenRow + ` FROM (SELECT value AS hub_id FROM json_each(?6)
		UNION SELECT hub_id FROM box_requests WHERE box=?1 AND hub_id>=?5) n
		CROSS JOIN box_requests r ON r.hub_id=n.hub_id ` + writtenRest
	writtenRow = `r.hub_id,r.line_id,r.line_bytes,coalesce(i.outcome,''),coalesce(e.kind,''),coalesce(e.turn,''),coalesce(e.version,0),e.payload,
		e.kind='listed' AND EXISTS (SELECT 1 FROM box_events x INDEXED BY box_event_turn WHERE x.box=?1 AND x.instance=?2 AND x.process=?3
			AND x.kind='result' AND x.turn=e.turn AND x.decision='applied' AND x.stream='stdout' AND x.end_offset>e.end_offset) IS TRUE`
	writtenRest = `LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
			AND i.instance=?2 AND i.process=?3
		LEFT JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.instance=?2 AND e.process=?3 AND e.matched_hub_id=r.hub_id
			AND e.stream='stdout' AND e.decision='applied' AND e.correlation=r.line_id AND e.kind IN ('receipt','listed')
		WHERE r.box=?1 AND r.job=?4 AND r.kind='message' AND r.state='dispatched'
		ORDER BY r.hub_id,e.end_offset,e.ordinal`
)
