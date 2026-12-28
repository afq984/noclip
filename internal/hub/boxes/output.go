package boxes

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

type decodedBatch struct {
	in      claude.Input
	runtime string
	end     int64 // first frame the decoder refuses, or zero
	code    string
	refused map[int64]bool // all observations of each offending frame
	faults  []streamRange
	started bool       // by another agent, which hears of its turns
	unasked *loopBound // of those that nobody asked for
	moved   string     // the session that the run goes on in, from the batch's last frame
	named   string     // the session of a run that had none yet
	said    map[int64]adapter.Said
	live    []claude.Live

	used, runStart int64
	digest         []byte
}

// Preserve the decoder's fields. Only a known control outcome can
// establish readiness or fail initialization.
func (l localRecords) commitOutput(ctx context.Context, k child, in claude.Input, d claude.Output, faults ...streamRange) error {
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
			if stop {
				if b.end == 0 {
					b.end, b.code = o.End, code
					b.refused = make(map[int64]bool)
				}
				b.refused[o.End] = true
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
	case !d.claimed, e.Kind == "session" && e.Correlation == d.taken:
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
func (b *decodedBatch) prepare(ctx context.Context, c *sql.Conn, k child, current checkpoint, fresh, safe bool, to *checkpoint, out *prefix) error {
	codec := codecs[b.in.Harness]
	driver := outputDriver{assigns: codec.assigns, receipts: codec.receipt != nil}
	err := c.QueryRowContext(ctx, `SELECT s.kind='agent',d.disposition IS 'live',d.session IS s.session,
		d.resume_job IS s.origin_job AND d.resume_turn IS s.origin_turn,coalesce(d.turn,''),
		coalesce((SELECT r.line_id FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			WHERE p.startup='waiting' AND i.box=p.box AND i.instance=p.instance AND i.process=p.process
			AND r.job=s.job AND r.kind=?9 AND r.source='hub' AND r.request_key=?10||s.job),''),p.suspended_bytes,coalesce(p.bad_start,-1),p.suspended_digest,
		coalesce(s.starter,'owner')<>'owner',
		CASE WHEN EXISTS (SELECT 1 FROM box_drivers o WHERE o.box=s.box AND o.harness=s.harness AND o.session=?8 AND o.agent<>s.agent)
			THEN ?8 ELSE '' END
		FROM `+starts+` s JOIN box_instances i USING(box,instance) JOIN boxes b ON b.id=s.box
		JOIN box_processes p USING(box,instance,process) LEFT JOIN box_drivers d USING(box,job,agent,harness)
		WHERE s.box=?1 AND s.instance=?2 AND s.process=?3 AND s.job=?4 AND s.start_id=?5 AND b.runtime_dir=?6
		AND b.phase='running' AND i.revision=b.launch_revision AND s.revision=i.revision
		AND (s.kind<>'agent' OR (s.harness `+inRuns+` AND coalesce(s.session,'') IN (?7,?8) AND d.job IS NOT NULL))`,
		k.Box, k.Instance, k.Process, k.Job, k.ID, b.runtime, b.in.Session, cmp.Or(b.moved, b.named), codec.last, startSteps[codec.last].key). // or this batch is saved already
		Scan(&driver.agent, &driver.live, &driver.claimed, &driver.origin, &driver.turn, &driver.lastStep, &b.used, &b.runStart, &b.digest, &b.started, &driver.taken)
	if err != nil {
		return err
	}
	if driver.receipts {
		if driver.over, err = endedTurns(ctx, c, k, out.Events); err != nil {
			return err
		}
	}
	if !safe && b.moved != "" { // a suspended agent doesn't go on in another session
		if b.refused == nil {
			b.refused, b.code = make(map[int64]bool), "session_change"
		}
		b.refused[out.Events[len(out.Events)-1].End] = true
	}
	start := b.in.Checkpoint.Stdout
	end, code := b.end, b.code
	switch {
	case !fresh:
		// An uncertain commit may have stopped before the proposed end.
		// Only the original fault or a capped read can shorten replay.
		if current.Stdout < start || current.Stdout >= to.Stdout || current.Stdout == start && b.used != suspendedLimit {
			return nil
		}
		if b.used == suspendedLimit {
			return b.trim(current.Stdout, to, out)
		}
		err := c.QueryRowContext(ctx, `SELECT end_offset FROM box_stream_ranges WHERE box=? AND instance=? AND process=?
			AND stream='stdout' AND kind='fault' AND end_offset=?`, k.Box, k.Instance, k.Process, current.Stdout).Scan(&end)
		if err != nil {
			return err
		}
	case safe:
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
	if end == 0 || fresh && !safe {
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

// Charge the fields and overhead of each retained event row.
// A frame either fits in full or stays in the box for explicit discard.
const suspendedLimit = 128 << 10

func (b *decodedBatch) bound(ctx context.Context, c *sql.Conn, k child, fresh, safe bool, to *checkpoint, out *prefix) error {
	used := b.used
	start := b.in.Checkpoint.Stdout
	if fresh {
		from := start
		if safe {
			from = b.faults[0].Start
		}
		end := to.Stdout
		if used == suspendedLimit {
			end = start
		}
		for _, e := range out.Events {
			if e.End <= from || e.End > end || !safe && b.refused[e.End] {
				continue
			}
			used += int64(256 + 2*(len(k.Box)+len(k.Instance)) + len(e.Kind) + len(e.Turn) + len(e.Question) + len(e.Correlation) + len(e.Payload))
			if used == suspendedLimit {
				end = e.End // another event in this frame can still put it over
			} else if used > suspendedLimit {
				used = suspendedLimit
				end = start + int64(bytes.LastIndexByte(out.Bytes[:e.End-start-1], '\n')+1)
				break
			}
		}
		if end < to.Stdout {
			if err := b.trim(end, to, out); err != nil {
				return err
			}
			if !safe {
				b.faults = nil
			}
		}
	} else if b.digest == nil {
		return nil
	}
	// Verify the last commit even when many decoded facts share one row.
	h := sha256.New()
	h.Write(out.Bytes[:to.Stdout-start])
	if err := json.NewEncoder(h).Encode(out.Events); err != nil {
		return err
	}
	var count int64
	var first, end *int64
	var moved bool
	keep := out.Events[:0]
	// The original refusal keeps its event rows. The run begins
	// with the first damaged frame after suspension.
	for _, e := range out.Events {
		if !b.refused[e.End] || safe || !fresh && (b.runStart < 0 || e.End <= b.runStart) {
			keep = append(keep, e)
			continue
		}
		moved = moved || e.Kind == "reset" || e.Kind == "session"
		if end != nil && e.End == *end {
			continue
		}
		if fresh && count == 0 && b.runStart < 0 {
			at := start + int64(bytes.LastIndexByte(out.Bytes[:e.End-start-1], '\n')+1)
			first = &at
			if err := saveRange(ctx, c, k, "fault", streamRange{Stream: "stdout", Code: b.code, Start: at, End: &e.End}); err != nil {
				return err
			}
		}
		count++
		end = &e.End
	}
	out.Events = keep
	if !fresh {
		if !bytes.Equal(h.Sum(nil), b.digest) {
			return errStale
		}
		return nil
	}
	return changeOne(ctx, c, `UPDATE box_processes SET suspended_bytes=?,suspended_digest=?,
		bad_count=bad_count+?,bad_start=coalesce(bad_start,?),bad_end=coalesce(?,bad_end),
		bad_code=coalesce(bad_code,CASE WHEN ? IS NOT NULL THEN ? END),bad_move=bad_move OR ?
		WHERE box=? AND instance=? AND process=?`, used, h.Sum(nil), count, first, end, first, b.code, moved, k.Box, k.Instance, k.Process)
}
