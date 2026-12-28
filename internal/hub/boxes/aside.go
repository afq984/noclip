package boxes

// The agents of a box share its connection and the loop that reads them. A fault
// of one agent's is kept to that agent: the box stays open for the others, and an
// agent that goes on failing is no longer followed.

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"net"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// asideAfter is how long one thing done for an agent has to fail, without a
// success between, before the agent is set aside.
var asideAfter = 5 * time.Second

// forgetAfter without a failure, the next one starts that time over.
const forgetAfter = 30 * time.Second

// unfollowed is the code of the fault of an agent set aside, and begins its
// reason, which also marks an agent that had another fault before: nothing more
// of its output is read, and nothing is written to it but what stops it.
const unfollowed = "unfollowed"

// agents says that an error is one agent's own. A lost or silent box, a database
// that can't be used, a call that was given up, and records that changed under
// the reader are the box's, which is opened again for them.
func (r *router) agents(ctx context.Context, err error) bool {
	if e, ok := errors.AsType[*sqlite.Error](err); ok {
		switch e.Code() & 0xff {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED, sqlite3.SQLITE_NOMEM, sqlite3.SQLITE_READONLY,
			sqlite3.SQLITE_INTERRUPT, sqlite3.SQLITE_IOERR, sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_FULL,
			sqlite3.SQLITE_CANTOPEN:
			return false
		}
	}
	_, network := errors.AsType[net.Error](err)
	return !network && ctx.Err() == nil && r.ctx.Err() == nil && !errors.Is(err, client.ErrProtocol) &&
		!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, errStale) && !errors.Is(err, sql.ErrNoRows)
}

// agentFailure is what of an agent's fails: "read", "tend" or "release".
type agentFailure struct {
	k    child
	what string
}

type failing struct{ since, last time.Time }

// releaseFailed marks, among what tending an agent can fail at, its release.
type releaseFailed struct{ error }

func (e releaseFailed) Unwrap() error { return e.error }

func (r *router) failedBefore(k child, what string) bool {
	_, ok := r.failing.Load(agentFailure{k, what})
	return ok
}

// again says that an error is one agent's own, which has failed before. The
// first failure closes the box, to be opened again, as what it left undone is
// then settled; one that repeats must not keep the others from their box.
func (r *router) again(ctx context.Context, k child, what string, err error) bool {
	if !r.agents(ctx, err) {
		return false
	}
	if r.failedBefore(k, "read") || r.failedBefore(k, "tend") || r.failedBefore(k, "release") {
		return true
	}
	// Remembered here: the pause that follows ends the caller's context.
	now := time.Now()
	r.failing.Store(agentFailure{k, what}, failing{since: now, last: now})
	log.Printf("box %s: process %d: can't %s it, and will try again: %.300q", k.Box, k.Process, what, err.Error())
	return false
}

// setAside takes an error of one agent's off the box's hands, and says whether it
// did. It is tried again; after asideAfter of this the agent gets a fault, which
// its page shows.
func (r *router) setAside(ctx context.Context, k child, what string, cause error) bool {
	if !r.agents(ctx, cause) {
		return false
	}
	now, key := time.Now(), agentFailure{k, what}
	was, known := r.failing.Load(key)
	f := failing{since: now, last: now}
	if known && now.Sub(was.(failing).last) < forgetAfter {
		f.since = was.(failing).since
	} else {
		log.Printf("box %s: process %d: can't %s it, and will try again: %.300q", k.Box, k.Process, what, cause.Error())
	}
	r.failing.Store(key, f)
	if now.Sub(f.since) < asideAfter {
		return true
	}
	var marked int64
	err := r.local.db.Tx(ctx, func(c *sql.Conn) error {
		var saved int64
		if err := c.QueryRowContext(ctx, `SELECT stdout_consumed FROM box_processes
			WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process).Scan(&saved); err != nil {
			return err
		}
		if err := saveRange(ctx, c, k, "fault", streamRange{Stream: "stdout", Start: saved, Code: unfollowed}); err != nil {
			return err
		}
		reason := unfollowed + ": " + cause.Error()
		done, err := c.ExecContext(ctx, `UPDATE box_stream_ranges SET reason=?
			WHERE box=? AND instance=? AND process=? AND stream='stdout' AND kind='fault' AND reason NOT GLOB ? AND reason NOT GLOB 'auto:*'`,
			reason[:min(len(reason), 1000)], k.Box, k.Instance, k.Process, unfollowed+": *")
		if err != nil {
			return err
		}
		marked, err = done.RowsAffected()
		return err
	})
	if err == nil && marked != 0 {
		log.Printf("box %s: process %d: no longer followed", k.Box, k.Process)
	}
	return true
}

// finishReleases goes on with releases that failed after they began: no later
// pass sees their agents, and reopening the box would wait for them.
func (x *liveLoop) finishReleases(ctx context.Context) error {
	rows, err := x.local.db.DB.QueryContext(ctx, `SELECT s.agent,s.job,s.start_id,s.process
		FROM box_starts s JOIN box_processes p USING(box,instance,process)
		WHERE s.box=? AND s.instance=? AND s.kind='agent' AND p.forget_state='pending'`, x.local.id, x.client.Instance())
	if err != nil {
		return err
	}
	type pending struct {
		AgentRun
		child
	}
	var all []pending
	for rows.Next() {
		var p pending
		p.AgentRun.Box, p.child.Box, p.Instance = x.local.id, x.local.id, x.client.Instance()
		if err := rows.Scan(&p.Agent, &p.Job, &p.ID, &p.Process); err != nil {
			rows.Close()
			return err
		}
		p.Run = p.Job
		all = append(all, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, p := range all {
		call, cancel := context.WithTimeout(ctx, callTimeout)
		err := x.release(call, p.child, outputPass{}, false)
		cancel()
		switch {
		case err == nil:
			x.m.convs.ended(p.AgentRun)
			if x.m.agents.Ended != nil {
				x.m.agents.Ended(p.AgentRun)
			}
			if x.m.agents.Changed != nil {
				x.m.agents.Changed(p.AgentRun)
			}
		case err == errReleaseWaiting || err == errStale || x.setAside(ctx, p.child, "release", err):
		default:
			return err
		}
	}
	return nil
}
