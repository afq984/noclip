package boxes

// What the list says of an agent, its last line, when it was last at work and
// when it asked what's open, is kept in memory only. A new hub reads it again
// from the end of each session's file, in the background: a host agent's on this
// computer, a box's in its box, once that is open.

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
)

const (
	recallEvery = 2 * time.Second // between looks whether a box has opened
	recallTries = 4               // of a read that fails in an open box
)

// remembered is an agent that the hub found as it is.
type remembered struct {
	AgentRun
	harness, session, folder, home string
	tries                          int
}

// Recalled takes what a session's file says of an agent's run: what it did last,
// when, and when it asked each of its open questions, by their IDs. Times are in
// ms, and what the file doesn't tell is left out.
type Recalled func(a AgentRun, what adapter.Activity, at int64, asked map[string]int64)

// recall tells what each agent that the records have now did last, and returns
// when all have been read. Each box's agents are read one at a time, apart from
// the others', as a box may be slow or never open: tell is called from several
// at once.
func (m *Manager) recall(tell Recalled) {
	all, err := m.toRecall(m.ctx)
	if err != nil {
		log.Printf("the agents' last lines can't be read: %v", err)
	}
	boxes := map[string][]remembered{}
	for _, a := range all {
		boxes[a.Box] = append(boxes[a.Box], a)
	}
	var reading sync.WaitGroup
	for _, left := range boxes {
		reading.Go(func() { m.recallBox(left, tell) })
	}
	reading.Wait()
}

func (m *Manager) recallBox(left []remembered, tell Recalled) {
	for len(left) > 0 {
		a, wait := left[0], time.Duration(0)
		what, at, calls, err := m.lastOf(m.ctx, a)
		var asked map[string]int64
		if err == nil {
			asked, err = askedAt(m.ctx, m.store, a.AgentRun, calls)
		}
		switch {
		case m.ctx.Err() != nil:
			return
		case err == nil:
			tell(a.AgentRun, what, pastMilli(at), asked)
			left = left[1:]
		case errors.Is(err, adapter.ErrNoFile):
			left = left[1:]
		case errors.Is(err, ErrAway) || a.Box != launch.HostID && !m.open(a.Box):
			wait = recallEvery // not the agent's fault
		default:
			log.Printf("box %s: agent %s: its last line can't be read: %v", a.Box, a.Agent, err)
			left = left[1:]
			if a.tries++; a.tries < recallTries {
				left, wait = append(left, a), recallEvery<<a.tries
			}
		}
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (m *Manager) toRecall(ctx context.Context) (out []remembered, err error) {
	rows, err := m.store.DB.QueryContext(ctx, `SELECT d.box,d.agent,d.job,d.harness,s.session,coalesce(s.folder,''),b.home
		FROM box_drivers d JOIN `+starts+` s USING(box,job) JOIN boxes b ON b.id=d.box
		LEFT JOIN box_processes p USING(box,instance,process)
		WHERE s.session<>''
		AND NOT (s.operation='attach' AND d.disposition='ended' AND coalesce(p.startup,'')<>'ready')
		ORDER BY d.agent DESC`) // the newest, which the user looks for, first
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a remembered
		if err := rows.Scan(&a.Box, &a.Agent, &a.Run, &a.harness, &a.session, &a.folder, &a.home); err != nil {
			return nil, err
		}
		if codecs[a.harness].offered {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// lastOf reads the end of a's session. It waits for its turn among the reads of
// open conversations, and gives it up when it is slow, as they do.
func (m *Manager) lastOf(ctx context.Context, a remembered) (what adapter.Activity, at time.Time, calls map[string]time.Time, err error) {
	if a.Box != launch.HostID && m.opened(a.Box) == nil {
		return what, at, nil, ErrAway
	}
	if err := m.convs.turn.take(ctx, false); err != nil {
		return what, at, nil, err
	}
	slow, stop := m.convs.clock.After(slowRead)
	defer stop()
	read := make(chan struct{})
	go func() {
		defer close(read)
		what, at, calls, err = a.last(ctx, m.place(a.Box, a.home))
	}()
	select {
	case <-read:
		m.convs.turn.give()
	case <-slow: // it goes on, but holds up nobody
		m.convs.turn.give()
		<-read
	}
	return what, at, calls, err
}

// last reads the file at place.
func (a remembered) last(ctx context.Context, place ops.Place) (adapter.Activity, time.Time, map[string]time.Time, error) {
	if recent := codecs[a.harness].recent; recent != nil {
		entries, err := recent(ctx, place, a.session)
		var events []transcript.Event
		for _, e := range entries {
			events = append(events, e.Events...)
		}
		what, at, calls := adapter.Last(events, a.folder)
		return what, at, calls, agyViewError(codexViewError(err))
	}
	return claude.Last(ctx, a.folder, func(off, n int64) (adapter.Range, error) {
		return claude.ReadRange(ctx, place, a.session, off, n)
	})
}

// pastMilli is at in ms, as far as that is a time and not after now.
func pastMilli(at time.Time) int64 { return max(0, min(at.UnixMilli(), time.Now().UnixMilli())) }
