package boxes

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

type decodedBatch struct {
	in      claude.Input
	runtime string
	end     int64 // first frame the decoder refuses, or zero
	code    string
	refused map[int64]bool // all observations of each offending frame
	faults  []streamRange
}

// Preserve the decoder's fields. Only a known control outcome can
// establish readiness or fail initialization.
func (l localRecords) commitOutput(ctx context.Context, k child, in claude.Input, d claude.Output, faults ...streamRange) error {
	if k.Box != l.id || d.Stdout < 0 || d.Stdout > int64(len(in.Stdout)) || d.Stderr != int64(len(in.Stderr)) {
		return errStale
	}
	start := in.Checkpoint
	old := checkpoint{start.Stdout, start.Stderr, decoder{start.Version, start.State}}
	b := decodedBatch{in: in, runtime: l.runtime}
	for _, f := range d.Faults {
		b.faults = append(b.faults, streamRange{Stream: f.Stream, Start: f.Offset, Code: f.Code})
	}
	out := prefix{Bytes: in.Stdout[:d.Stdout]}
	last, ordinal := start.Stdout, 0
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
			code, stop := claude.Suspends(o)
			if o.Kind == "session" && o.Correlation != in.Session {
				code, stop = "session_change", true
			}
			if stop {
				if b.end == 0 {
					b.end, b.code = o.End, code
					b.refused = make(map[int64]bool)
				}
				b.refused[o.End] = true
			}
		}
		out.Events = append(out.Events, event{o.End, kind, o.Turn, o.Question, o.Correlation, claude.PayloadVersion, o.Payload})
	}
	return (records{l.db}).saveObservation(ctx, k, old, out, prefix{Bytes: in.Stderr}, decoder{d.Version, d.State}, faults, &b)
}

// One read can contain 65,536 empty lines. Insert their faults together
// to release the store connection sooner. Pass the encoded
// payload as a string so SQLite restores its exact bytes for replay.
type frameFault struct {
	End     int64
	Payload string
}

func insertFrameFaults(ctx context.Context, c *sql.Conn, k child, faults []frameFault) error {
	body, err := json.Marshal(faults)
	if err != nil {
		return err
	}
	return changeRows(ctx, c, int64(len(faults)), `INSERT INTO box_events
		(box,instance,process,stream,end_offset,ordinal,kind,version,payload,decision)
		SELECT ?,?,?,'stdout',value->>'End',0,'fault',?,CAST(value->>'Payload' AS BLOB),'refused'
		FROM json_each(?)`, k.Box, k.Instance, k.Process, claude.PayloadVersion, string(body))
}

type outputDriver struct {
	agent, live, claimed, origin bool
	turn, initialize             string
}

// The job already owns its immutable session. A reported session can
// confirm that claim but can never replace it. Check turn changes in
// order so a whole read needs no scan of earlier results.
func (d *outputDriver) apply(e event) string {
	switch e.Kind {
	case "turn", "session", "question", "result":
	case "control_ok", "control_error":
		if d.initialize == "" || d.initialize != e.Correlation {
			return ""
		}
	case "withdrawn":
		if e.Turn == "" {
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
		return "session_change"
	case e.Kind == "control_ok" || e.Kind == "control_error":
		if e.Kind == "control_ok" && !d.origin {
			return "resume_conflict"
		}
	case e.Kind == "turn":
		if d.turn != "" || e.Turn == "" {
			return "turn_conflict"
		}
		d.turn = e.Turn
	case e.Turn == "" || d.turn != e.Turn:
		return "turn_conflict"
	case e.Kind == "result":
		d.turn = ""
	}
	return ""
}

// Under the write lock distinguish a stale reader from an effect refused
// on a verified child. Stage all effects of a frame before changing the
// driver. A rejected frame keeps its facts and none of its effects.
func (b *decodedBatch) prepare(ctx context.Context, c *sql.Conn, k child, current checkpoint, fresh, safe bool, to *checkpoint, out *prefix) error {
	var driver outputDriver
	err := c.QueryRowContext(ctx, `SELECT s.kind='agent',d.disposition IS 'live',d.session IS s.session,
		d.resume_job IS s.origin_job AND d.resume_turn IS s.origin_turn,coalesce(d.turn,''),
		coalesce((SELECT r.line_id FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			WHERE p.startup='waiting' AND i.box=p.box AND i.instance=p.instance AND i.process=p.process
			AND i.input_id=1 AND r.job=s.job AND r.kind='initialize'),'')
		FROM box_starts s JOIN box_instances i USING(box,instance) JOIN boxes b ON b.id=s.box
		JOIN box_processes p USING(box,instance,process) LEFT JOIN box_drivers d USING(box,job,agent,harness)
		WHERE s.box=? AND s.instance=? AND s.process=? AND s.job=? AND s.start_id=? AND b.runtime_dir=?
		AND b.phase='running' AND i.revision=b.launch_revision AND s.revision=i.revision
		AND (s.kind<>'agent' OR (s.harness='claude' AND s.session=? AND d.job IS NOT NULL))`,
		k.Box, k.Instance, k.Process, k.Job, k.ID, b.runtime, b.in.Session).
		Scan(&driver.agent, &driver.live, &driver.claimed, &driver.origin, &driver.turn, &driver.initialize)
	if err != nil {
		return err
	}
	start := b.in.Checkpoint.Stdout
	end, code := b.end, b.code
	switch {
	case !fresh:
		// An uncertain commit may have stopped before the proposed end.
		// Only the original fault can authorize that shorter replay.
		if current.Stdout <= start || current.Stdout >= to.Stdout {
			return nil
		}
		err := c.QueryRowContext(ctx, `SELECT end_offset FROM box_stream_ranges WHERE box=? AND instance=? AND process=?
			AND stream='stdout' AND kind='fault' AND end_offset=?`, k.Box, k.Instance, k.Process, current.Stdout).Scan(&end)
		if err != nil {
			return err
		}
	case safe:
		initial, before := driver.turn, driver.turn
		for i, e := range out.Events {
			if end != 0 && e.End >= end {
				break
			}
			if i == 0 || out.Events[i-1].End != e.End { // save the turn before this frame
				before = driver.turn
			}
			if conflict := driver.apply(e); conflict != "" {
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
		if !safe {
			// Suspension already bars effects through the whole read. Keep
			// the first stdout fault even if stderr suspended us first.
			return saveRange(ctx, c, k, "fault", span)
		}
		b.faults = []streamRange{span}
	}
	if end < to.Stdout {
		// The decoder read ahead. Keep all stderr and only the stdout state
		// through this frame. The reader will decode the suffix again.
		if out.Bytes[n-1] != '\n' {
			return errStale
		}
		in := b.in
		in.Stdout = out.Bytes[:n]
		d, err := claude.Decode(in)
		if err != nil || d.Stdout != n || len(d.Faults) > 0 {
			return errStale
		}
		to.Stdout, to.decoder = end, decoder{d.Version, d.State}
		for len(out.Events) > 0 && out.Events[len(out.Events)-1].End > end {
			out.Events = out.Events[:len(out.Events)-1]
		}
	}
	return nil
}
