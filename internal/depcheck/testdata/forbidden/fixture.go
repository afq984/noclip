package forbidden

import (
	h "github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/hub"
	_ "github.com/afq984/noclip/internal/screen"
)

func check(a *hub.Agent, _ h.Client) string {
	return a.Status
}
