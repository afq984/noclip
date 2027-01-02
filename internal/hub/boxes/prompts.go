package boxes

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func initialization(k child) input {
	return input{child: k, request: request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}}
}

func (w input) saveInit(ctx context.Context, db records) (input, bool, error) {
	return db.saveLine(ctx, w.child, w.request, nil, func() (inputLine, error) {
		h, err := runCodec(ctx, db.db.DB, w.child)
		if err != nil {
			return inputLine{}, err
		}
		if h.initLine == nil {
			return inputLine{}, errStale
		}
		return h.initLine(adapter.LineID(w.Box, w.Source, w.Key))
	})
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
		h, err := runCodec(ctx, r.local.db.DB, k)
		if err != nil {
			return inputLine{}, err
		}
		if h.promptLine == nil {
			return inputLine{}, errStale
		}
		return h.promptLine(adapter.LineID(k.Box, q.Source, q.Key), blocks)
	})
	return s, err
}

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
	if w.HubID == 0 || w.LineID == "" {
		return input{}, errStale
	}
	return r.issueInput(ctx, w, nil, func(ctx context.Context, db records) (input, bool, error) {
		g := r.gateOf(w.Process, eligible)
		// File evidence is optional. Promotion still checks the run in its transaction.
		g.above = sql.NullInt64{}
		if h, err := runCodec(ctx, db.db.DB, w.child); err == nil && h.beforeDispatch != nil {
			h.beforeDispatch(r, ctx, g, w)
		}
		return db.promote(ctx, w, g)
	})
}

const heldQuestion = `SELECT 1 FROM agy_questions q WHERE q.box=h.box AND q.job=h.job`

// nextHeld is the hub ID of a job's next message on hold: the oldest, but while a question waits
// for the next prompt, the oldest that may answer it.
func nextHeld(box, job string) string {
	return `(SELECT min(h.hub_id) FROM box_requests h INDEXED BY box_request_held WHERE h.box=` + box + ` AND h.job=` + job + ` AND h.state='held'
		AND NOT EXISTS (` + heldQuestion + ` AND NOT (h.hub_id>q.since AND ` + mayAnswer("h.source") + `)))`
}

// mayAnswer says that a message from source may answer the question q: the user's, or that of the
// agent that started this one.
func mayAnswer(source string) string {
	return `(instr(` + source + `,':')=0 OR ` + source + ` IS '` + agentSource + `'||(SELECT starter FROM agent_starts WHERE box=q.box AND job=q.job))`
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

// lineFor is a message as it is held for an agent of a harness. For Claude Code that
// is the line it is sent. For another it is the text: its line names the thread, which
// the agent may not have yet.
func (s boxSend) lineFor(harness string) (inputLine, error) {
	q := s.request()
	return heldLine(harness, adapter.LineID(s.Box, q.Source, q.Key), s.Text)
}

func heldLine(harness, id, text string) (inputLine, error) {
	if encode := codecs[harness].encodeHeld; encode != nil {
		return encode(id, text)
	}
	return heldTextLine(id, text, textVersion)
}

// textVersion marks a held message stored as a JSON string.
const textVersion = "noclip-text/1"

func heldTextLine(id, text, version string) (inputLine, error) {
	body, err := json.Marshal(text)
	return inputLine{LineID: id, LineVersion: version, Body: append(body, '\n')}, err
}
