package boxes

import (
	"context"
	"database/sql"
	"math"
	"reflect"
)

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

func (r records) observe(ctx context.Context, k child, old checkpoint, out, stderr prefix, next decoder) error {
	for _, d := range []*decoder{&old.decoder, &next} {
		if len(d.State) == 0 {
			d.State = nil
		}
		if d.Version < 0 || (d.Version == 0) != (d.State == nil) {
			return errStale
		}
	}
	if old.Stdout < 0 || old.Stderr < 0 || old.Stdout > math.MaxInt64-int64(len(out.Bytes)) || old.Stderr > math.MaxInt64-int64(len(stderr.Bytes)) ||
		len(out.Bytes) == 0 && len(stderr.Bytes) == 0 {
		return errStale
	}
	to := checkpoint{old.Stdout + int64(len(out.Bytes)), old.Stderr + int64(len(stderr.Bytes)), next}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		current, err := position(ctx, c, k)
		if err != nil {
			return err
		}
		replay := reflect.DeepEqual(current, to)
		if !replay && !reflect.DeepEqual(current, old) {
			return errStale
		}
		if err := recordPrefix(ctx, c, k, "stdout", old.Stdout, to.Stdout, out.Events, replay); err != nil {
			return err
		}
		if err := recordPrefix(ctx, c, k, "stderr", old.Stderr, to.Stderr, stderr.Events, replay); err != nil || replay {
			return err
		}
		return changeOne(ctx, c, `UPDATE box_processes SET stdout_consumed=?,stderr_consumed=?,adapter_version=nullif(?,0),adapter_state=?
			WHERE box=? AND instance=? AND process=? AND stdout_consumed=? AND stderr_consumed=?`,
			to.Stdout, to.Stderr, next.Version, next.State, k.Box, k.Instance, k.Process, old.Stdout, old.Stderr)
	})
}

// Derive the ordinal within a frame. An exact retry after an uncertain
// commit must match the entire interval and never apply its effects again.
func recordPrefix(ctx context.Context, c *sql.Conn, k child, stream string, from, to int64, events []event, replay bool) error {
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
	last, ordinal := from, 0
	for _, e := range events {
		if e.End <= from || e.End < last || e.End > to || e.Kind == "" {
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
		if err := changeOne(ctx, c, `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,question,correlation,version,payload)
			VALUES(?,?,?,?,?,?,?,nullif(?,''),nullif(?,''),nullif(?,''),?,coalesce(?,x''))`, args...); err != nil {
			return err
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
			(SELECT 1 FROM box_events WHERE box=?1 AND instance=?2 AND process=?3 AND kind='result' AND turn=?4)
			THEN ?4 END WHERE box=?1 AND job=?5 AND disposition='live' AND (turn IS NULL OR turn=?4)`,
			k.Box, k.Instance, k.Process, e.Turn, k.Job)
	}
	return nil
}
