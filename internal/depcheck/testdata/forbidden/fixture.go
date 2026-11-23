package forbidden

import (
	h "github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/hub"
	_ "github.com/afq984/noclip/internal/screen"
)

func check(a *hub.Agent, _ h.Client) string {
	return a.Status
}

type AgentView hub.Agent

func cast(a hub.Agent) string        { return AgentView(a).Status }
func herdrStatus(a h.AgentInfo) bool { return a.Ready }
