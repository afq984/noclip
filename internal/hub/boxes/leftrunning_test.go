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
		{PID: 7, Start: 10, Since: 900, Command: "a", Folder: "/srv"}}}, {Process: 999, Rows: []wire.LeftRow{{PID: 9}}}}
	agents, err := x.byAgent(t.Context(), found)
	check(t, err)
	l := agents["one"]
	if len(agents) != 1 || l == nil || l.More != 2 || len(l.Commands) != 2 || l.Commands[0].Command != "a" || l.Commands[0].Run != job {
		t.Fatalf("%+v", l)
	}
	told := 0
	var last *hub.LeftRunning
	x.m.agents.Left = func(_, _ string, now *hub.LeftRunning) { told, last = told+1, now }
	x.tellLeft(agents)
	// The clock wavers; the start of the same process is the same. Its folder is
	// the one first said, while the command is.
	found[0].Rows[1].Since, found[0].Rows[1].Folder = 901, "/"
	again, err := x.byAgent(t.Context(), found)
	check(t, err)
	x.tellLeft(again)
	if told != 1 || last.Commands[0].Folder != "/srv" {
		t.Fatal("told", told, last)
	}
	found[0].Rows[1].Command, found[0].Rows[1].Folder = "a2", "/srv/web"
	other, err := x.byAgent(t.Context(), found)
	check(t, err)
	x.tellLeft(other)
	if told != 2 || last.Commands[0].Folder != "/srv/web" {
		t.Fatal("another command", told, last)
	}
	// All ended is an empty list; a box that can't say leaves nothing.
	for range 2 {
		x.answered(map[string]*hub.LeftRunning{})
	}
	if told != 3 || last == nil || last.Commands == nil || len(last.Commands) != 0 {
		t.Fatal("all ended", told, last)
	}
	x.tellLeft(nil)
	if told != 4 || last != nil {
		t.Fatal("not taken back", told, last)
	}
	// Only a run of the agent asked about, in the box that runs now, is ended.
	now := r.client.Instance()
	for _, c := range []struct {
		agent, job, instance string
		want                 int
	}{{"one", job, now, process}, {"two", job, now, 0}, {"one", "other", now, 0}, {"one", job, "other", 0}} {
		if got, err := r.leftProcess(t.Context(), id, c.agent, c.job, c.instance); err != nil || got != c.want {
			t.Errorf("%+v: %d %v", c, got, err)
		}
	}
	// The box has no such row, and another agent's name ends nothing.
	for _, agent := range []string{"one", "two"} {
		check(t, f.m.EndLeft(t.Context(), id, agent, []hub.LeftCommand{{Run: job, PID: 1, Start: 1}}))
	}
}
