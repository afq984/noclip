package notify

// One push for a box, or the host, that stopped by itself with agents at work,
// in place of one for each of them.

import (
	"context"
	"fmt"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// cutNews is how long after a box stopped it is still news: a hub that was down
// longer says nothing, and an old record is never pushed again once its row in
// notifications is deleted.
const cutNews = time.Hour

// boxesStopped pushes each run of a box that ended by itself, once, after the
// delay that a Stop or a Resume can still overtake it in.
func (n *Manager) boxesStopped(ctx context.Context, now time.Time, badge int, resolved closing) error {
	cuts, err := n.Cuts(ctx, now.Add(-cutNews).UnixMilli(), now.Add(-n.FinishedDelay).UnixMilli())
	if err != nil {
		return err
	}
	for _, c := range cuts {
		name := "Host"
		if c.Box != launch.HostID {
			label := c.Box
			if b, ok := n.State.ListedBox(c.Box); ok && b.Label != "" {
				label = b.Label
			}
			name = "Box " + label
		}
		body := "1 agent was working"
		if c.Working > 1 {
			body = fmt.Sprintf("%d agents were working", c.Working)
		}
		a := hub.Agent{M: "box:" + c.Box, Name: name, Title: body}
		if err := n.decide(ctx, now, a, c.Instance, "stopped", badge, resolved); err != nil {
			return err
		}
	}
	return nil
}
