package boxes

import (
	"cmp"
	"context"
	"database/sql"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func initialization(k child) input {
	return input{child: k, request: request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}}
}

func (w input) saveInit(ctx context.Context, db records) (input, bool, error) {
	return db.saveLine(ctx, w.child, w.request, nil, func() (inputLine, error) {
		return claudeLine(claude.InitializeLine(claude.LineID(w.Box, w.Source, w.Key)))
	})
}

// whole covers an Initialize from its save until it's written. No later attempt can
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
	_, err = r.writeSaved(call, w, s, nil)
	return err
}

// A written Initialize still waits for its own matched control response.
func (r *router) initialize(ctx context.Context, k child) (input, error) {
	init := initialization(k)
	w, err := r.issueInput(ctx, init, nil, init.saveInit)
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
	return loadInput(ctx, r.local.db.DB, k, init.request)
}

func claudeLine(line claude.Line, err error) (inputLine, error) {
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
		return claudeLine(claude.PromptLine(claude.LineID(k.Box, q.Source, q.Key), parts))
	})
	return s, err
}

// A pure decision on the allocation transaction's snapshot. A false
// result leaves the head on hold until a later observation or settlement.
type eligibility func(claude.Queue) (bool, error)

func (r *router) dispatchPrompt(ctx context.Context, w input, eligible eligibility) (input, error) {
	if w.HubID == 0 || w.LineID == "" || eligible == nil {
		return input{}, errStale
	}
	return r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
		return db.promote(ctx, w, eligible)
	})
}

// Read the head and its history on the allocating connection. A missing
// or foreign input must fail the scan, never silently return queue space.
func mayDispatch(ctx context.Context, c *sql.Conn, w input, turn string, eligible eligibility) (bool, error) {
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
	rows, err := c.QueryContext(ctx, `WITH results AS (
		SELECT turn,max(end_offset) AS last FROM box_events WHERE box=?1 AND instance=?2 AND process=?3
		AND stream='stdout' AND decision='applied' AND kind='result' GROUP BY turn)
		SELECT r.line_id,r.line_bytes,coalesce(i.outcome,''),coalesce(e.kind,''),coalesce(e.turn,''),coalesce(e.version,0),e.payload,
			coalesce(results.last>e.end_offset,0)
		FROM box_requests r INDEXED BY box_request_job
		LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
			AND i.instance=?2 AND i.process=?3
		LEFT JOIN box_events e ON e.box=r.box AND e.instance=?2 AND e.process=?3 AND e.matched_hub_id=r.hub_id
			AND e.stream='stdout' AND e.decision='applied' AND e.correlation=r.line_id AND e.kind IN ('receipt','listed')
		LEFT JOIN results ON e.kind='listed' AND e.turn=results.turn
		WHERE r.box=?1 AND r.job=?4 AND r.kind='message' AND r.state='dispatched'
			AND i.outcome IS NOT 'notWritten'
		ORDER BY r.hub_id,e.end_offset,e.ordinal`, w.Box, w.Instance, w.Process, w.Job)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var p claude.WrittenPrompt
		var e claude.PromptEvent
		var outcome string
		if err := rows.Scan(&p.LineID, &p.LineBytes, &outcome, &e.Kind, &e.Turn, &e.Version, &e.Payload, &e.Result); err != nil {
			return false, err
		}
		if outcome != "written" {
			return false, errStale
		}
		n := len(q.Written)
		if n == 0 || q.Written[n-1].LineID != p.LineID {
			q.Written = append(q.Written, p)
		}
		if e.Kind != "" {
			last := &q.Written[len(q.Written)-1]
			last.Events = append(last.Events, e)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return eligible(q)
}
