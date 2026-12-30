package boxes

import (
	"context"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

const opsAtOnce = 4 // in a box, which has places for 32 of all that the hub attaches

var (
	opsTimeout = 10 * time.Second // for one request, its wait included
	// opsProgram is noclip-ops in a box.
	opsProgram = launch.ProgramsDir + "/noclip-ops"
)

// TakePrograms gives what puts the hub's own noclip-ops where the boxes see it, unless it's there.
// One of another hub is never asked. Call it before any box opens.
func (m *Manager) TakePrograms(put func() error) { m.programs = put }

// placeOf is where the files of a box's agents are, and run how the box is asked.
func placeOf(box, home string, run ops.Runner) ops.Place {
	if box == launch.HostID {
		return ops.Host(home)
	}
	return ops.Box(home, run)
}

// place is r's. A box without attach answers client.ErrNoAttach.
func (r *router) place() ops.Place { return placeOf(r.local.id, r.home, r.runOps) }

// place is that of a box which may be closed or opened again meanwhile. It answers ErrAway
// while it isn't open.
func (m *Manager) place(box, home string) ops.Place {
	return placeOf(box, home, func(ctx context.Context, request []byte, most int32) ([]byte, error) {
		r := m.opened(box)
		if r == nil {
			return nil, ErrAway
		}
		return r.runOps(ctx, request, most)
	})
}

func (r *router) runOps(ctx context.Context, request []byte, most int32) ([]byte, error) {
	if r.programs != nil {
		if err := r.programs(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, opsTimeout)
	defer cancel()
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return nil, err
	}
	defer done()
	select {
	case r.ops <- struct{}{}:
		defer func() { <-r.ops }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	answer, err := r.client.Attach(ctx, client.Command{Args: []string{opsProgram}, Dir: "/", Env: []string{}}, request, most)
	// A router that stops closes the connections before ctx hears of it.
	if err != nil && r.ctx.Err() != nil {
		return nil, errStale
	}
	return answer, err
}
