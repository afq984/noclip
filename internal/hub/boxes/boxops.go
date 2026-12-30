package boxes

import (
	"context"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

const (
	opsAtOnce = 4        // in a box, which has places for 32 of all that the hub attaches
	opsAnswer = 64 << 20 // the longest: a page with a row of the longest, escaped
)

var (
	opsTimeout = 10 * time.Second // for one request, its wait included
	// opsProgram is noclip-ops in a box, where a new hub puts its own also while the box runs.
	opsProgram = launch.ProgramsDir + "/noclip-ops"
)

// place is where the files of r's agents are. A box without attach answers client.ErrNoAttach.
func (r *router) place() ops.Place {
	if r.local.id == launch.HostID {
		return ops.Host(r.home)
	}
	return ops.Box(r.home, r.runOps)
}

func (r *router) runOps(ctx context.Context, request []byte) ([]byte, error) {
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
	answer, err := r.client.Attach(ctx, client.Command{Args: []string{opsProgram}, Dir: "/", Env: []string{}}, request, opsAnswer)
	// A router that stops closes the connections before ctx hears of it.
	if err != nil && r.ctx.Err() != nil {
		return nil, errStale
	}
	return answer, err
}
