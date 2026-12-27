package boxes

import (
	"testing"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// What the box says its processes left goes to the agents whose runs they were,
// is told when it changes, and ending names a run of the agent asked about.
func TestLeftRunning(t *testing.T) {
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.agent(t, id, "one", "while needed; do sleep .02; done")
	until(t, "the agent", func() bool { return f.run(t, id, "one") == "ready open - kept live" })
	var job string
	var process int
	check(t, f.db.DB.QueryRow("SELECT job,process FROM box_starts WHERE box=? AND agent='one'", id).Scan(&job, &process))
	r := f.opened(t, id)
	// A box without cgroups has nothing to say.
	if found, err := r.client.Left(t.Context()); err != nil || len(found) != 0 {
		t.Fatal(found, err)
	}
	x := &liveLoop{router: r, m: &Manager{}}
	found := []wire.Left{{Process: process, More: 2, Rows: []wire.LeftRow{{PID: 8, Start: 20, Since: 1000, Command: "b"},
		{PID: 7, Start: 10, Since: 900, Command: "a"}}}, {Process: 999, Rows: []wire.LeftRow{{PID: 9}}}}
	agents, err := x.byAgent(t.Context(), found)
	check(t, err)
	l := agents["one"]
	if len(agents) != 1 || l == nil || l.More != 2 || len(l.Commands) != 2 || l.Commands[0].Command != "a" || l.Commands[0].Run != job {
		t.Fatalf("%+v", l)
	}
	told := 0
	x.m.agents.Left = func(_, _ string, now *hub.LeftRunning) { told++ }
	x.tellLeft(agents)
	// The clock wavers; the start of the same process is the same.
	found[0].Rows[1].Since = 901
	again, err := x.byAgent(t.Context(), found)
	check(t, err)
	x.tellLeft(again)
	if told != 1 {
		t.Fatal("told", told)
	}
	x.tellLeft(nil)
	if told != 2 {
		t.Fatal("not taken back", told)
	}
	// The box has no such row, and another agent's name ends nothing.
	for _, agent := range []string{"one", "two"} {
		check(t, f.m.EndLeft(t.Context(), id, agent, []hub.LeftCommand{{Run: job, PID: 1, Start: 1}}))
	}
}
