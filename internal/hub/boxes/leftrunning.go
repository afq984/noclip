package boxes

// What ended runs of the host's agents left running (boxes.md, "What an ended
// agent left running"). The box holds the facts; the hub asks it and keeps
// nothing on disk, so what it can't ask it doesn't show.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// leftEvery is how often the box is asked: a command ends by itself unsaid.
var leftEvery = 3 * time.Second

// leftRunning is what one opening of the host box was last told.
type leftRunning struct {
	looked time.Time
	not    bool // the box is from before the question
	agents map[string]*hub.LeftRunning
}

// maxLeft is how many of an agent's commands the app is told.
const maxLeft = 32

// lookLeft asks the host box what its ended processes left, and tells of the
// agents of which that changed.
func (x *liveLoop) lookLeft(ctx context.Context) {
	if x.local.id != launch.HostID || x.m.agents.Left == nil || x.ran.not || time.Since(x.ran.looked) < leftEvery {
		return
	}
	x.ran.looked = time.Now()
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	found, err := x.client.Left(call)
	if _, refused := errors.AsType[*client.ReplyError](err); refused {
		x.ran.not = true
	}
	var agents map[string]*hub.LeftRunning
	if err == nil {
		agents, err = x.byAgent(call, found)
	}
	if err != nil {
		if ctx.Err() == nil {
			x.tellLeft(nil) // the box can't say
		}
		return
	}
	x.answered(agents)
}

// answered tells what the box has now. What was told of and isn't there has
// ended: said as an empty list, which is not the same as not knowing.
func (x *liveLoop) answered(agents map[string]*hub.LeftRunning) {
	for agent := range x.ran.agents {
		if agents[agent] == nil {
			agents[agent] = &hub.LeftRunning{Commands: []hub.LeftCommand{}}
		}
	}
	x.tellLeft(agents)
}

// byAgent gives what was found to the agents whose runs the processes were.
func (x *liveLoop) byAgent(ctx context.Context, found []wire.Left) (map[string]*hub.LeftRunning, error) {
	agents := map[string]*hub.LeftRunning{}
	for _, f := range found {
		var agent, job string
		err := x.local.db.DB.QueryRowContext(ctx, `SELECT agent,job FROM `+starts+`
			WHERE box=? AND instance=? AND process=? AND kind='agent'`, x.local.id, x.client.Instance(), f.Process).Scan(&agent, &job)
		if errors.Is(err, sql.ErrNoRows) {
			continue // a helper's
		}
		if err != nil {
			return nil, err
		}
		l := agents[agent]
		if l == nil {
			l = &hub.LeftRunning{}
			agents[agent] = l
		}
		l.More += max(f.More, 0)
		for _, r := range f.Rows {
			l.Commands = append(l.Commands, hub.LeftCommand{Run: job, PID: r.PID, Start: r.Start, Since: r.Since,
				Command: fmt.Sprintf("%.200s", r.Command), Folder: fmt.Sprintf("%.200s", r.Folder)})
		}
	}
	for _, l := range agents {
		slices.SortStableFunc(l.Commands, func(a, b hub.LeftCommand) int { return cmp.Compare(a.Start, b.Start) })
		if n := len(l.Commands) - maxLeft; n > 0 {
			l.More, l.Commands = l.More+n, l.Commands[:maxLeft]
		}
	}
	return agents, nil
}

// tellLeft keeps agents as what is left, and tells of each that changed.
func (x *liveLoop) tellLeft(agents map[string]*hub.LeftRunning) {
	was := x.ran.agents
	// When a command started is worked out from the clock, which wavers: the
	// first answer stays. So does its folder, which a reader may have open,
	// as long as the row says the same command.
	for agent, l := range agents {
		if old := was[agent]; old != nil {
			for i, c := range l.Commands {
				if j := slices.IndexFunc(old.Commands, func(o hub.LeftCommand) bool { return o.PID == c.PID && o.Start == c.Start }); j >= 0 {
					l.Commands[i].Since = old.Commands[j].Since
					if old.Commands[j].Command == c.Command {
						l.Commands[i].Folder = old.Commands[j].Folder
					}
				}
			}
		}
	}
	x.ran.agents = agents
	all := map[string]bool{}
	for _, m := range []map[string]*hub.LeftRunning{was, agents} {
		for agent := range m {
			all[agent] = true
		}
	}
	for agent := range all {
		if reflect.DeepEqual(was[agent], agents[agent]) {
			continue
		}
		x.m.agents.Left(x.local.id, agent, agents[agent])
		if x.m.agents.Changed != nil {
			x.m.agents.Changed(AgentRun{Box: x.local.id, Agent: agent})
		}
	}
}

// forgetLeft takes back what was told, as the box can't be asked any more.
func (x *liveLoop) forgetLeft() {
	if x.m.ctx.Err() == nil && len(x.ran.agents) > 0 {
		x.tellLeft(nil)
	}
}

// EndLeft ends commands that ended runs of an agent left, which are named as the
// box last listed them. One that the box no longer has counts as ended.
func (m *Manager) EndLeft(ctx context.Context, box, agent string, which []hub.LeftCommand) error {
	m.mu.Lock()
	r := m.routers[box]
	m.mu.Unlock()
	if r == nil {
		return ErrNotOpen
	}
	ctx, done, err := r.begin(ctx, true)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	for _, c := range which {
		// The run must be this agent's, in the box that runs now.
		process, err := r.leftProcess(ctx, box, agent, c.Run, r.client.Instance())
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnknown, err)
		}
		if process == 0 {
			continue // its box is gone, and all it left with it
		}
		if err := r.client.EndLeft(ctx, process, c.PID, c.Start); err != nil {
			return fmt.Errorf("%w: %w", ErrUnknown, err)
		}
	}
	return nil
}

// leftProcess is the number in the box of a run of the agent, 0 if the box of
// this instance didn't start it.
func (r *router) leftProcess(ctx context.Context, box, agent, job, instance string) (process int, err error) {
	err = r.local.db.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT process FROM `+starts+`
		WHERE box=? AND agent=? AND job=? AND instance=? AND kind='agent' AND outcome='started'),0)`,
		box, agent, job, instance).Scan(&process)
	return process, err
}
