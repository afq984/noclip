package notify

// "Finished" and the errors for agents in boxes.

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
	due            string
	user, told     bool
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
// or further down, is done, and one push then covers all that waited. Turns that
// others start don't hold back the end of the user's turn, or an error. After an
// error, a turn that fails is silent until one succeeds or the user writes. One
// that ends with a question isn't finished: the question has a push of its own.
func (n *Manager) boxTurns(ctx context.Context, now time.Time, a hub.Agent, agents []hub.Agent, badge int, resolved closing) error {
	var r turnRow
	last := n.looked[a.M+"/"+a.Term]
	n.looked[a.M+"/"+a.Term] = now.UnixMilli()
	err := n.Store.DB.QueryRowContext(ctx, "SELECT seen,due,user,told,turn,began,settled FROM notify_turns WHERE machine=? AND agent=?", a.M, a.Term).
		Scan(&r.seen, &r.due, &r.user, &r.told, &r.turn, &r.began, &r.settled)
	if errors.Is(err, sql.ErrNoRows) {
		r = turnRow{seen: a.CompletionSeq, turn: a.Turn}
		if a.Turn != "" {
			r.began = now.UnixMilli()
		}
		return n.saveTurns(ctx, a, r)
	}
	if err != nil {
		return err
	}
	old := r
	// What is pushed however the turns that follow go, unless the user's.
	stands := func() bool { return r.due == "failed" || r.due == "done" && r.user }
	if a.CompletionSeq > r.seen {
		if r.began == 0 { // a turn that no look saw open is at most as long as the time since the last
			r.began = last
		}
		t, err := n.Turns(ctx, a.Box.Box, a.Driver.Run, a.CompletionSeq-r.seen)
		if err != nil {
			return err
		}
		if t.User || t.Succeeded {
			r.told = false
		}
		r.seen, r.turn = a.CompletionSeq, ""
		switch {
		case t.Last == "interrupted", t.Last == "asked" && (t.User || !stands()): // the user did that, or is asked
			r.due, r.user, r.began, r.settled = "", false, 0, 0
		case t.Last == "asked": // what others started doesn't hold back what stands
		case t.Last == "failed" && r.told:
		case t.Last == "done" && !t.User && r.due != "" && r.user: // the user's turn ended before this one
		case t.Last == "failed" && r.due == "failed" && !t.User:
		default:
			r.due, r.user, r.settled = t.Last, r.user || t.User, 0
		}
	}
	switch {
	case a.Turn != "":
		r.turn = a.Turn
		if !stands() {
			r.settled = 0
		}
		if r.began == 0 {
			r.began = now.UnixMilli()
		}
	case r.turn != "" && a.Driver.Ended():
		// The run ended inside a turn. A box that stopped took its agents
		// with it, which is no news about any one of them.
		t, err := n.Turns(ctx, a.Box.Box, a.Driver.Run, 0)
		if err != nil {
			return err
		}
		r.turn, r.settled = "", 0
		if b, ok := n.State.ListedBox(a.Box.Box); ok && b.Phase == "running" && !t.Stopped && !t.EndedWithBox {
			r.due = "failed"
		} else { // what still waited didn't finish either
			r.due, r.user, r.began = "", false, 0
		}
	case old.due == "done" && a.Driver.Ended():
		// The user's Stop is no news. A box that stopped cut off what this waited for.
		t, err := n.Turns(ctx, a.Box.Box, a.Driver.Run, 0)
		if err != nil {
			return err
		}
		b, ok := n.State.ListedBox(a.Box.Box)
		if t.Stopped || r.settled == 0 && (t.EndedWithBox || !ok || b.Phase != "running") {
			r.due, r.user, r.began, r.settled = "", false, 0, 0
		}
	}
	if r.due != "" {
		ready := (stands() || a.Turn == "" && (a.Status == "idle" || a.Driver.Ended()) && !busyBelow(a, agents)) &&
			(r.due == "failed" || a.Background == nil || a.Background.Agents == 0)
		if !ready {
			r.settled = 0
		} else if a.Driver.State != "stopping" { // how it ends says what is due
			if r.settled == 0 {
				r.settled = now.UnixMilli()
			}
			if now.UnixMilli()-r.settled >= n.FinishedDelay.Milliseconds() {
				if a.Turn != "" {
					t, err := n.Turns(ctx, a.Box.Box, a.Driver.Run, 0)
					if err != nil {
						return err
					}
					if t.OpenUser { // counted again from the end of that turn
						r.settled = 0
						return n.saveTurns(ctx, a, r)
					}
				}
				if r.due == "failed" || r.began == 0 || r.settled-r.began >= finishedFloor.Milliseconds() {
					kind, episode := "finished", fmt.Sprintf("c%d", r.seen)
					if r.due == "failed" {
						kind, episode = "error", fmt.Sprintf("e%d-%s", r.seen, a.Driver.Run)
						r.told = true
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
	_, err := n.Store.DB.ExecContext(ctx, "INSERT OR REPLACE INTO notify_turns(machine,agent,seen,due,user,told,turn,began,settled) VALUES(?,?,?,?,?,?,?,?,?)",
		a.M, a.Term, r.seen, r.due, r.user, r.told, r.turn, r.began, r.settled)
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
