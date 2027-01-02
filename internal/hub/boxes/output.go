package boxes

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

type decodedBatch struct {
	in      adapter.Input
	runtime string
	end     int64 // first frame the decoder refuses, or zero
	code    string
	faults  []streamRange
	started bool       // by another agent, which hears of its turns
	unasked *loopBound // of those that nobody asked for
	moved   string     // the session that the run goes on in, from the batch's last frame
	named   string     // the session of a run that had none yet
	said    map[int64]adapter.Said
	live    []adapter.Live

	superseded map[int64]bool // matched replies that leave a newer prompt running
}

// Preserve the decoder's fields. Only a known control outcome can
// establish readiness or fail initialization.
func (l localRecords) commitOutput(ctx context.Context, k child, in adapter.Input, d adapter.Output, faults ...streamRange) error {
	if k.Box != l.id || d.Stdout < 0 || d.Stdout > int64(len(in.Stdout)) || d.Stderr != int64(len(in.Stderr)) {
		return errStale
	}
	start := in.Checkpoint
	old := checkpoint{start.Stdout, start.Stderr, decoder{start.Version, start.State}}
	b := decodedBatch{in: in, runtime: l.runtime, unasked: l.bound, moved: d.Moved, said: d.Said, live: d.Live}
	for _, f := range d.Faults {
		b.faults = append(b.faults, streamRange{Stream: f.Stream, Start: f.Offset, Code: f.Code})
	}
	out := prefix{Bytes: in.Stdout[:d.Stdout]}
	last, ordinal := start.Stdout, 0
	codec, session := codecs[in.Harness], in.Session
	for _, o := range d.Observations {
		if o.End < last {
			return errStale
		}
		if last != o.End {
			last, ordinal = o.End, 0
		}
		if o.Ordinal != ordinal || o.End <= start.Stdout || o.End > start.Stdout+d.Stdout {
			return errStale
		}
		ordinal++
		kind := o.Kind
		if codec.receipt != nil && (kind == "receipt" || kind == "declined") {
			kind, o.Payload = "receipt", codec.receipt(o)
		}
		switch kind {
		case "control":
			var p struct{ Subtype string }
			if err := json.Unmarshal(o.Payload, &p); err != nil {
				return err
			}
			switch p.Subtype {
			case "success":
				kind = "control_ok"
			case "error":
				kind = "control_error"
			}
		case "fault", "reset", "session":
			code, stop := codec.suspends(o)
			if o.Kind == "session" && session == "" {
				session, b.named = o.Correlation, o.Correlation
			}
			if o.Kind == "session" && o.Correlation != session && o.Correlation != d.Moved {
				code, stop = "session_change", true
			}
			if stop && b.end == 0 {
				b.end, b.code = o.End, code
			}
		}
		out.Events = append(out.Events, event{o.End, kind, o.Turn, o.Question, o.Correlation, codec.payload, o.Payload})
	}
	return (records{l.db}).saveObservation(ctx, k, old, out, prefix{Bytes: in.Stderr}, decoder{d.Version, d.State}, faults, &b)
}

type outputDriver struct {
	agent, live, claimed, origin bool
	assigns, receipts            bool
	over                         map[string]bool // Codex's turns that ended
	taken                        string          // the session that the run moved to or was given, if another agent has it
	turn, lastStep               string          // lastStep is the line that the agent is ready after, while it waits for that
}

// The run already owns its session, unless its harness names it. A reported one can
// confirm that, or follow a /clear, but never take another agent's. Check turn
// changes in order so a whole read needs no scan of earlier results.
func (d *outputDriver) apply(e event) string {
	switch e.Kind {
	case "turn", "session", "question", "result":
	case "receipt":
		if !d.receipts || e.Turn == "" {
			return ""
		}
	case "control_ok", "control_error":
		if d.lastStep == "" || d.lastStep != e.Correlation {
			return ""
		}
	case "withdrawn":
		if e.Turn == "" || d.receipts {
			return ""
		}
	default:
		return ""
	}
	switch {
	case !d.agent:
		return "no_driver"
	case !d.live:
		return "driver_inactive"
	case !d.claimed:
		return "driver_session"
	case e.Kind == "session" && e.Correlation == d.taken:
		return "session_change"
	case e.Kind == "control_ok" || e.Kind == "control_error":
		if e.Kind == "control_ok" && !d.origin {
			return "resume_conflict"
		}
	case e.Kind == "session" && d.assigns:
	case e.Kind == "receipt":
		// Codex names the turn as it takes the prompt, and again as the turn begins. It
		// may end in between.
		if d.turn == "" && !d.over[e.Turn] {
			d.turn = e.Turn
		}
	case e.Kind == "turn" && d.receipts && d.turn == e.Turn:
	case e.Kind == "turn":
		if d.turn != "" || e.Turn == "" {
			return "turn_conflict"
		}
		d.turn = e.Turn
	case e.Turn == "" || d.turn != e.Turn:
		return "turn_conflict"
	case e.Kind == "result":
		d.turn = ""
		if d.receipts {
			d.over[e.Turn] = true
		}
	}
	return ""
}

// Under the write lock distinguish a stale reader from an effect refused
// on a verified child. Stage all effects of a frame before changing the
// driver. A rejected frame keeps its facts and none of its effects.
func (b *decodedBatch) prepare(ctx context.Context, c *sql.Conn, k child, current checkpoint, fresh bool, to *checkpoint, out *prefix) error {
	codec := codecs[b.in.Harness]
	driver := outputDriver{assigns: codec.assigns, receipts: codec.receipt != nil}
	err := c.QueryRowContext(ctx, `SELECT s.kind='agent',d.disposition IS 'live',d.session IS s.session,
		d.resume_job IS s.origin_job AND d.resume_turn IS s.origin_turn,coalesce(d.turn,''),
		coalesce((SELECT r.line_id FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			WHERE p.startup='waiting' AND i.box=p.box AND i.instance=p.instance AND i.process=p.process
			AND r.job=s.job AND r.kind=?9 AND r.source='hub' AND r.request_key=?10||s.job),''),
		coalesce(s.starter,'owner')<>'owner',
		CASE WHEN EXISTS (SELECT 1 FROM box_drivers o WHERE o.box=s.box AND o.harness=s.harness AND o.session=?8 AND o.agent<>s.agent)
			THEN ?8 ELSE '' END
		FROM `+starts+` s JOIN box_instances i USING(box,instance) JOIN boxes b ON b.id=s.box
		JOIN box_processes p USING(box,instance,process) LEFT JOIN box_drivers d USING(box,job,agent,harness)
		WHERE s.box=?1 AND s.instance=?2 AND s.process=?3 AND s.job=?4 AND s.start_id=?5 AND b.runtime_dir=?6
		AND b.phase='running' AND i.revision=b.launch_revision AND s.revision=i.revision
		AND (s.kind<>'agent' OR (s.harness `+inRuns+` AND coalesce(s.session,'') IN (?7,?8) AND d.job IS NOT NULL))`,
		k.Box, k.Instance, k.Process, k.Job, k.ID, b.runtime, b.in.Session, cmp.Or(b.moved, b.named), codec.last, startSteps[codec.last].key). // or this batch is saved already
		Scan(&driver.agent, &driver.live, &driver.claimed, &driver.origin, &driver.turn, &driver.lastStep, &b.started, &driver.taken)
	if err != nil {
		return err
	}
	if driver.receipts {
		if driver.over, err = codec.endedTurns(ctx, c, k, out.Events); err != nil {
			return err
		}
	}
	start := b.in.Checkpoint.Stdout
	end, code := b.end, b.code
	switch {
	case !fresh:
		// An uncertain commit may have stopped before the proposed end.
		// Only the original fault can shorten replay.
		if current.Stdout <= start || current.Stdout >= to.Stdout {
			return nil
		}
		err := c.QueryRowContext(ctx, `SELECT end_offset FROM box_stream_ranges WHERE box=? AND instance=? AND process=?
			AND stream='stdout' AND kind='fault' AND end_offset=?`, k.Box, k.Instance, k.Process, current.Stdout).Scan(&end)
		if err != nil {
			return err
		}
	default:
		if codec.began != nil && driver.turn != "" {
			if err := codec.began(ctx, c, k, driver.turn, b.live); err != nil {
				return err
			}
		}
		initial, before := driver.turn, driver.turn
		seen := map[string]bool{}
		for i, e := range out.Events {
			if end != 0 && e.End >= end {
				break
			}
			if i == 0 || out.Events[i-1].End != e.End { // save the turn before this frame
				before = driver.turn
			}
			var conflict string
			if codec.match != nil && (e.Kind == "control_ok" || e.Kind == "control_error" || e.Kind == "result") {
				if seen[e.Correlation] {
					conflict = "duplicate_reply"
				} else if conflict, err = codec.match(ctx, c, k, e); err != nil {
					return err
				}
				seen[e.Correlation] = true
			}
			if conflict == "" && codec.superseded != nil && e.Kind == "result" && driver.turn != "" && driver.turn != e.Turn &&
				driver.agent && driver.live && driver.claimed {
				older, err := codec.superseded(ctx, c, k, e.Turn)
				if err != nil {
					return err
				}
				if older {
					if b.superseded == nil {
						b.superseded = make(map[int64]bool)
					}
					b.superseded[e.End] = true
					delete(b.said, e.End) // don't publish a premature Done with a partial reply
					continue
				}
			}
			if conflict == "" {
				conflict = driver.apply(e)
			}
			if conflict != "" {
				driver.turn = before
				end, code = e.End, conflict
				break
			}
		}
		if initial != driver.turn {
			if err := changeOne(ctx, c, `UPDATE box_drivers SET turn=nullif(?,'') WHERE box=? AND job=? AND disposition='live'`, driver.turn, k.Box, k.Job); err != nil {
				return err
			}
		}
	}
	if end == 0 {
		return nil
	}
	n := end - start
	if fresh {
		from := start + int64(bytes.LastIndexByte(out.Bytes[:n-1], '\n')+1)
		span := streamRange{Stream: "stdout", Start: from, End: &end, Code: code}
		b.faults = []streamRange{span}
	}
	return b.trim(end, to, out)
}

func (b *decodedBatch) trim(end int64, to *checkpoint, out *prefix) error {
	n := end - b.in.Checkpoint.Stdout
	if end < to.Stdout {
		// The decoder read ahead. Keep all stderr and only the stdout state
		// through this frame. The reader will decode the suffix again.
		if n > 0 && out.Bytes[n-1] != '\n' {
			return errStale
		}
		in := b.in
		in.Stdout = out.Bytes[:n]
		d, err := codecs[in.Harness].decode(in)
		if err != nil || d.Stdout != n || len(d.Faults) > 0 {
			return errStale
		}
		if n == 0 && len(in.Stderr) == 0 {
			d.Version, d.State = in.Version, in.State
		}
		to.Stdout, to.decoder = end, decoder{d.Version, d.State}
		for len(out.Events) > 0 && out.Events[len(out.Events)-1].End > end {
			out.Events = out.Events[:len(out.Events)-1]
		}
	}
	return nil
}
