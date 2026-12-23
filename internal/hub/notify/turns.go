package notify

// "Finished" and "stopped with an error" for agents in boxes.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/afq984/noclip/internal/hub"
)

// turnRow is a notify_turns row.
type turnRow struct {
	seen           int64
	users          int
	due            string
	user           bool
	turn           string
	began, settled int64
}

// finishedFloor is the shortest turn that "Finished" is pushed for, as for terminals.
const finishedFloor = time.Minute

// boxTurns pushes the end of what a box's agent was doing. An agent met for the
// first time, such as every one after an upgrade, is taken as it stands.
//
// A turn the user started is pushed when it ends. One that an agent's message or
// a background task started waits until every agent this one started, directly
// or further down, is done, and one push then covers all that waited.
func (n *Manager) boxTurns(ctx context.Context, now time.Time, a hub.Agent, agents []hub.Agent, badge int, resolved closing) error {
	var r turnRow
	err := n.Store.DB.QueryRowContext(ctx, "SELECT seen,users,due,user,turn,began,settled FROM notify_turns WHERE machine=? AND agent=?", a.M, a.Term).
		Scan(&r.seen, &r.users, &r.due, &r.user, &r.turn, &r.began, &r.settled)
	if errors.Is(err, sql.ErrNoRows) {
		t, err := n.Turns(ctx, a.Box.Box, a.Term, a.Driver.Run)
		if err != nil {
			return err
		}
		r = turnRow{seen: a.CompletionSeq, users: t.UserResults, turn: a.Turn}
		if a.Turn != "" {
			r.began = now.UnixMilli()
		}
		return n.saveTurns(ctx, a, r)
	}
	if err != nil {
		return err
	}
	old := r
	if a.CompletionSeq > r.seen {
		t, err := n.Turns(ctx, a.Box.Box, a.Term, a.Driver.Run)
		if err != nil {
			return err
		}
		r.user = r.user || t.UserResults > r.users
		r.seen, r.users, r.due, r.turn, r.settled = a.CompletionSeq, t.UserResults, t.Last, "", 0
		if t.Last == "interrupted" { // the user did that
			r.due, r.user, r.began = "", false, 0
		}
	}
	switch {
	case a.Turn != "":
		r.turn, r.settled = a.Turn, 0
		if r.began == 0 {
			r.began = now.UnixMilli()
		}
	case r.turn != "" && a.Driver.Ended():
		// The run ended inside a turn. A box that stopped took its agents
		// with it, which is no news about any one of them.
		t, err := n.Turns(ctx, a.Box.Box, a.Term, a.Driver.Run)
		if err != nil {
			return err
		}
		r.turn, r.settled = "", 0
		if b, ok := n.State.ListedBox(a.Box.Box); ok && b.Phase == "running" && !t.Stopped && !t.EndedWithBox {
			r.due = "failed"
		} else if r.due == "" {
			r.user, r.began = false, 0
		}
	}
	if r.due != "" {
		ready := a.Turn == "" && (r.due == "failed" || (a.Status == "idle" || a.Driver.Ended()) &&
			(a.Background == nil || a.Background.Agents == 0) && (r.user || !busyBelow(a, agents)))
		if !ready {
			r.settled = 0
		} else {
			if r.settled == 0 {
				r.settled = now.UnixMilli()
			}
			if now.UnixMilli()-r.settled >= n.FinishedDelay.Milliseconds() {
				if r.due == "failed" || r.began == 0 || r.settled-r.began >= finishedFloor.Milliseconds() {
					kind, episode := "finished", fmt.Sprintf("c%d", r.seen)
					if r.due == "failed" {
						kind, episode = "error", fmt.Sprintf("e%d-%s", r.seen, a.Driver.Run)
					}
					if err := n.decide(ctx, now, named(a), episode, kind, badge, resolved); err != nil {
						return err
					}
				}
				r.due, r.user, r.began, r.settled = "", false, 0, 0
			}
		}
	}
	if r == old {
		return nil
	}
	return n.saveTurns(ctx, a, r)
}

func (n *Manager) saveTurns(ctx context.Context, a hub.Agent, r turnRow) error {
	_, err := n.Store.DB.ExecContext(ctx, "INSERT OR REPLACE INTO notify_turns(machine,agent,seen,users,due,user,turn,began,settled) VALUES(?,?,?,?,?,?,?,?,?)",
		a.M, a.Term, r.seen, r.users, r.due, r.user, r.turn, r.began, r.settled)
	return err
}

// busyBelow says whether an agent that a started, directly or further down, is at
// work. One that waits for an answer isn't: nothing moves until the user looks.
func busyBelow(a hub.Agent, agents []hub.Agent) bool {
	below := map[string]bool{a.Term: true}
	for more := true; more; {
		more = false
		for _, b := range agents {
			if b.M != a.M || below[b.Term] || !below[b.StartedBy] {
				continue
			}
			below[b.Term], more = true, true
			if !b.Stale && (b.Status == "working" || b.Background != nil && b.Background.Agents > 0 ||
				b.Driver != nil && (b.Driver.State == "starting" || b.Driver.State == "initializing")) {
				return true
			}
		}
	}
	return false
}
