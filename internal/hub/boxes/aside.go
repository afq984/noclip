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
)

// asideAfter is how long an agent's reading or tending has to fail, without a
// success between, before the agent is set aside.
var asideAfter = 5 * time.Second

// forgetAfter without a failure, the next one is a first one again.
const forgetAfter = 30 * time.Second

// unfollowed is the code of the fault of an agent set aside: nothing more of its
// output is read, and nothing is written to it but what stops it.
const unfollowed = "unfollowed"

// agents says that an error is one agent's own. A lost or silent box, a call that
// was given up, and records that changed under the reader are the box's, which
// is opened again for them.
func (r *router) agents(ctx context.Context, err error) bool {
	_, network := errors.AsType[net.Error](err)
	return !network && ctx.Err() == nil && r.ctx.Err() == nil && !errors.Is(err, client.ErrProtocol) &&
		!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, errStale) && !errors.Is(err, sql.ErrNoRows)
}

type agentFailure struct {
	k    child
	what string // "read" or "tend"
}

type failing struct{ since, last time.Time }

// again says that an error is one agent's own, which has failed before. The
// first failure closes the box, to be opened again, as what it left undone is
// then settled; one that repeats must not keep the others from their box.
func (r *router) again(ctx context.Context, k child, err error) bool {
	_, read := r.failing.Load(agentFailure{k, "read"})
	_, tend := r.failing.Load(agentFailure{k, "tend"})
	return (read || tend) && r.agents(ctx, err)
}

// setAside takes an error of one agent's off the box's hands, and says whether it
// did. The next pass tries again; after asideAfter of this the agent gets a
// fault, which its page shows.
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
	err := r.local.db.Tx(ctx, func(c *sql.Conn) error {
		var saved int64
		if err := c.QueryRowContext(ctx, `SELECT stdout_consumed FROM box_processes
			WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process).Scan(&saved); err != nil {
			return err
		}
		reason := cause.Error()
		return saveRange(ctx, c, k, "fault", streamRange{Stream: "stdout", Start: saved,
			Code: unfollowed, Reason: reason[:min(len(reason), 1000)]})
	})
	if err == nil {
		log.Printf("box %s: process %d: no longer followed", k.Box, k.Process)
		r.failing.Store(key, failing{since: now, last: now}) // it still counts as one that fails
	}
	return true
}
