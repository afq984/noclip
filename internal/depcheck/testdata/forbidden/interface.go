package forbidden

import (
	"context"

	"github.com/afq984/noclip/internal/depcheck/testdata/forbidden/helper"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/hub"
)

func wrapped(a hub.Agent) string { return helper.Status(a) }

func assertHerdr(i herdrsock.Identity) bool {
	_, ok := i.(interface {
		SendText(context.Context, string, string) error
	})
	return ok
}

func call(c hub.Coordinator, ctx context.Context) error {
	return c.Call(ctx, "input.send", nil, nil)
}

func assertCoordinator(c any) bool {
	_, ok := c.(interface {
		Call(context.Context, string, any, any) error
	})
	return ok
}
