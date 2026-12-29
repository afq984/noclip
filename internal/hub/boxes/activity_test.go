package boxes

import (
	"slices"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// What an agent in a box writes is told as what it's doing, with the paths under
// its folder.
func TestLiveActivity(t *testing.T) {
	f := newFleet(t, 1)
	var got []claude.Activity
	f.events.Store(&AgentEvents{Activity: func(_ AgentRun, a claude.Activity) {
		f.mu.Lock()
		defer f.mu.Unlock()
		got = append(got, a)
	}})
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.agent(t, id, "a", `say 1; echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Edit","input":{"file_path":"/work/docs/start.md"}}]}}'; `+
		`echo '{"type":"assistant","message":{"content":[{"type":"text","text":"Done."}]}}'; wait quit`)
	want := []claude.Activity{{Step: "Edit docs/start.md"}, {Reply: "Done."}}
	until(t, "what it does", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Equal(got, want)
	})
}
