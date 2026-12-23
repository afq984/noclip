package boxes

// What the list says of an agent, its last line and when it was last at work, is
// kept in memory only. A new hub reads it again from the end of each session's
// file, in the background: a host agent's on this computer, a box's in its box,
// once that is open.

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	rows "github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// recallEvery is how often to look for boxes that have opened.
const recallEvery = 2 * time.Second

// remembered is an agent that the hub found as it is.
type remembered struct {
	AgentRun
	session, folder, home string
}

// recall tells what each agent that the records have now did last, one at a
// time, and returns when all have been read.
func (m *Manager) recall(tell func(a AgentRun, what claude.Activity, at int64)) {
	left, err := m.toRecall(m.ctx)
	if err != nil {
		log.Printf("the agents' last lines can't be read: %v", err)
	}
	for len(left) > 0 {
		var later []remembered
		for _, a := range left {
			what, at, err := m.lastOf(m.ctx, a)
			switch {
			case m.ctx.Err() != nil:
				return
			case errors.Is(err, errAway):
				later = append(later, a)
			case err == nil:
				tell(a.AgentRun, what, max(0, min(at.UnixMilli(), time.Now().UnixMilli())))
			case !errors.Is(err, claude.ErrNoFile):
				log.Printf("box %s: agent %s: its last line can't be read: %v", a.Box, a.Agent, err)
			}
		}
		left = later
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(recallEvery):
		}
	}
}

func (m *Manager) toRecall(ctx context.Context) (out []remembered, err error) {
	rows, err := m.store.DB.QueryContext(ctx, `SELECT d.box,d.agent,d.job,s.session,coalesce(s.folder,''),b.home
		FROM box_drivers d JOIN box_starts s USING(box,job) JOIN boxes b ON b.id=d.box
		LEFT JOIN box_processes p USING(box,instance,process)
		WHERE d.harness='claude' AND s.session<>''
		AND NOT (s.operation='attach' AND d.disposition='ended' AND coalesce(p.startup,'')<>'ready')
		ORDER BY d.agent DESC`) // the newest, which the user looks for, first
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a remembered
		if err := rows.Scan(&a.Box, &a.Agent, &a.Run, &a.session, &a.folder, &a.home); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// lastOf reads the end of a's session. It waits for its turn among the reads of
// open conversations.
func (m *Manager) lastOf(ctx context.Context, a remembered) (what claude.Activity, at time.Time, err error) {
	var r *router
	if a.Box != launch.HostID {
		m.mu.Lock()
		r = m.routers[a.Box]
		m.mu.Unlock()
		if r == nil || !m.open(a.Box) {
			return what, at, errAway
		}
	}
	if err := m.convs.turn.take(ctx, false); err != nil {
		return what, at, err
	}
	defer m.convs.turn.give()
	return claude.Last(ctx, a.folder, func(off, n int64) (claude.Range, error) {
		if r == nil {
			return fileRange(a.home, a.session, off, n)
		}
		out, err := r.runHelper(ctx, "transcript", int(n)+claude.RangeFrame, func(home string) (client.Command, error) {
			return claude.RangeCommand(home, a.session, off, n)
		})
		if err != nil {
			return claude.Range{}, err
		}
		return claude.ParseRange(out, off, n)
	})
}

// fileRange is RangeCommand for a session of this computer's.
func fileRange(home, session string, off, n int64) (claude.Range, error) {
	path, err := rows.Find(home, session)
	if errors.Is(err, os.ErrNotExist) {
		return claude.Range{}, nil
	} else if err != nil {
		return claude.Range{}, err
	}
	f, err := jsonl.OpenRegular(path)
	if err != nil {
		return claude.Range{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return claude.Range{}, err
	}
	data := make([]byte, max(0, min(n, info.Size()-off)))
	if _, err := f.ReadAt(data, off); err != nil && err != io.EOF {
		return claude.Range{}, err
	}
	return claude.Range{ID: path, Size: info.Size(), Data: data}, nil
}
