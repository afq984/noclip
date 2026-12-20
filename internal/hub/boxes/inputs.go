package boxes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"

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

type input struct {
	child
	request
	InputID      uint64
	State        string
	Outcome      client.Outcome
	Body, digest []byte
}

// Recover the owner through the job, including for messages still on hold.
const selectInput = `SELECT r.box,r.job,s.instance,s.start_id,s.process,r.source,r.request_key,r.kind,
	coalesce(r.turn,''),coalesce(r.question,''),CASE WHEN i.instance=s.instance AND i.process=s.process THEN i.input_id ELSE 0 END,
	r.state,coalesce(i.outcome,''),r.body,r.body_sha
	FROM box_requests r JOIN box_starts s USING(box,job)
	LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key`

func scanInput(row interface{ Scan(...any) error }) (input, error) {
	var w input
	err := row.Scan(&w.Box, &w.Job, &w.Instance, &w.ID, &w.Process, &w.Source, &w.Key, &w.Kind, &w.Turn, &w.Question,
		&w.InputID, &w.State, &w.Outcome, &w.Body, &w.digest)
	if err == nil && (w.State == "dispatched") != (w.InputID != 0) {
		return input{}, errStale
	}
	return w, err
}

func loadInput(ctx context.Context, c *sql.Conn, k child, q request) (input, error) {
	w, err := scanInput(c.QueryRowContext(ctx, selectInput+` WHERE r.box=? AND r.source=? AND r.request_key=?`, k.Box, q.Source, q.Key))
	if err == nil && (w.child != k || w.request != q) {
		return input{}, errStale
	}
	return w, err
}

// Query each pending ID. Only held messages still need a dispatch decision.
func (r records) openInputs(ctx context.Context, b box) ([]input, error) {
	rows, err := r.db.DB.QueryContext(ctx, selectInput+` WHERE r.box=?1 AND coalesce(i.instance,s.instance)=?2
		AND (r.state='held' OR i.outcome='pending') AND EXISTS
		(SELECT 1 FROM box_instances WHERE box=?1 AND instance=?2 AND retired_at IS NULL)`, b.ID, b.Instance)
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
	err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_events
		WHERE box=?1 AND instance=?2 AND process=?3 AND turn=?4 AND question=?5 AND kind='question')
		AND NOT EXISTS (SELECT 1 FROM box_events WHERE box=?1 AND instance=?2 AND process=?3 AND turn=?4
		AND (kind='result' OR (kind='answer' AND question=?5)))
		AND EXISTS (SELECT 1 FROM box_drivers WHERE box=?1 AND job=?6 AND turn=?4 AND disposition='live')`,
		k.Box, k.Instance, k.Process, q.Turn, q.Question, k.Job).Scan(&open)
	return open, err
}

// Only send=true authorises one Write. A retry sees the saved operation,
// including after settlement. Login bytes never enter the records layer.
func (r records) saveInput(ctx context.Context, k child, q request, body []byte, hold bool) (input, bool, error) {
	if q.Source == "" || q.Key == "" || q.Kind == "" || hold && q.Kind != "message" ||
		(q.Kind == "answer") != (q.Question != "") || q.Question != "" && q.Turn == "" ||
		q.Kind == "message" && q.Turn != "" || q.Kind == "login" && (body != nil || q.Turn != "") {
		return input{}, false, errStale
	}
	var digest []byte
	if q.Kind != "login" {
		sum := sha256.Sum256(body)
		digest = sum[:]
	}
	var w input
	send := false
	err := r.db.Tx(ctx, func(c *sql.Conn) error {
		saved, err := loadInput(ctx, c, k, q)
		if err == nil {
			if !bytes.Equal(saved.digest, digest) {
				return errStale
			}
			if hold || saved.State != "held" {
				w = saved
				return nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Neither foreign key on box_inputs proves the job owns this process.
		var last int64
		var turn string
		if err := c.QueryRowContext(ctx, `SELECT p.last_input_id,coalesce(d.turn,'')
			FROM box_processes p JOIN box_starts s USING(box,instance,process)
			LEFT JOIN box_drivers d USING(box,job)
			WHERE p.box=?1 AND p.instance=?2 AND p.process=?3 AND s.job=?4 AND s.start_id=?5
			AND (s.kind='login')=?6 AND (s.agent IS NULL OR d.disposition='live')
			AND p.input_state='open' AND p.exit_code IS NULL AND p.exit_unknown=0 AND p.forget_state='kept'
			AND EXISTS (SELECT 1 FROM box_instances WHERE `+runningInstance+`)`,
			k.Box, k.Instance, k.Process, k.Job, k.ID, q.Kind == "login").Scan(&last, &turn); err != nil {
			return err
		}
		if last == math.MaxInt64 || !hold && turn != q.Turn {
			return errStale
		}
		// Count the wire envelope with one base64 quartet. Avoid encoding
		// the message itself while holding the store's only connection.
		frame, _ := json.Marshal(wire.Request{Op: "write", Process: k.Process, ID: uint64(last + 1), Data: []byte{0}})
		if len(body) > wire.MaxRequest || len(frame)-4+base64.StdEncoding.EncodedLen(len(body)) > wire.MaxRequest {
			return wire.ErrSize
		}
		if saved.State == "" {
			if err := changeOne(ctx, c, `INSERT INTO box_requests
				(box,source,request_key,job,kind,turn,question,state,body,body_sha)
				VALUES(?,?,?,?,?,nullif(?,''),nullif(?,''),'held',?,?)`,
				k.Box, q.Source, q.Key, k.Job, q.Kind, q.Turn, q.Question, body, digest); err != nil {
				return err
			}
		}
		w = input{child: k, request: q, State: "held", Body: body, digest: digest}
		if hold {
			return nil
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
		w.InputID = uint64(last + 1)
		if err := changeOne(ctx, c, `UPDATE box_requests SET state='dispatched',claimed=?
			WHERE box=? AND source=? AND request_key=? AND job=? AND state='held'`,
			q.Question != "", k.Box, q.Source, q.Key, k.Job); err != nil {
			return err
		}
		if err := changeOne(ctx, c, `UPDATE box_processes SET last_input_id=? WHERE box=? AND instance=? AND process=? AND last_input_id=?`,
			w.InputID, k.Box, k.Instance, k.Process, last); err != nil {
			return err
		}
		w.State, w.Outcome, send = "dispatched", "pending", true
		return changeOne(ctx, c, `INSERT INTO box_inputs(box,instance,process,input_id,source,request_key) VALUES(?,?,?,?,?,?)`,
			k.Box, k.Instance, k.Process, w.InputID, q.Source, q.Key)
	})
	if err != nil {
		return input{}, false, err
	}
	return w, send, nil
}

func (r records) discardHeld(ctx context.Context, w input) error {
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		return changeOne(ctx, c, `UPDATE box_requests SET state='discarded',body=NULL WHERE box=?1 AND job=?2
			AND source=?3 AND request_key=?4 AND state='held' AND EXISTS (SELECT 1 FROM box_starts
			WHERE box=?1 AND job=?2 AND instance=?5 AND start_id=?6 AND process=?7)`,
			w.Box, w.Job, w.Source, w.Key, w.Instance, w.ID, w.Process)
	})
}

func (r records) settleInput(ctx context.Context, w input, outcome client.Outcome) error {
	if outcome != client.Written && outcome != client.NotWritten && outcome != client.Unknown {
		return errStale
	}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		if err := changeOne(ctx, c, `UPDATE box_inputs SET outcome=?7 WHERE box=?1 AND instance=?2 AND process=?3
			AND input_id=?4 AND source=?5 AND request_key=?6 AND outcome='pending'
			AND EXISTS (SELECT 1 FROM box_instances WHERE box=?1 AND instance=?2 AND retired_at IS NULL)`,
			w.Box, w.Instance, w.Process, w.InputID, w.Source, w.Key, outcome); err != nil {
			return err
		}
		if _, err := loadInput(ctx, c, w.child, w.request); err != nil {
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
		if outcome == client.Unknown {
			if err := changeOne(ctx, c, `UPDATE box_processes SET input_state=CASE WHEN input_state='open' THEN 'closing' ELSE input_state END
				WHERE box=? AND instance=? AND process=?`, w.Box, w.Instance, w.Process); err != nil {
				return err
			}
		}
		return changeOne(ctx, c, `UPDATE box_requests SET body=NULL,claimed=CASE WHEN ? THEN 0 ELSE claimed END
			WHERE box=? AND source=? AND request_key=? AND job=? AND state='dispatched'`,
			release, w.Box, w.Source, w.Key, w.Job)
	})
}
