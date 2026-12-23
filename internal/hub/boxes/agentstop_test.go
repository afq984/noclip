package boxes

import (
	"errors"
	"testing"
	"time"
)

// A stop ends an agent however it takes the closed input: by itself, on
// SIGTERM when it hangs, or on SIGKILL, also after a hub restart. Other agents
// are left alone.
func TestStopAgent(t *testing.T) {
	grace := stopGrace
	stopGrace = 300 * time.Millisecond
	t.Cleanup(func() { stopGrace = grace })
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	const hang = `while needed; do sleep .02; done`
	f.agent(t, id, "leaves", `while read -r line; do :; done; exit 7`)
	f.agent(t, id, "hangs", hang)
	// It exits, and leaves a child of its group holding the output.
	f.agent(t, id, "parent", `sh -c 'while [ -d "$0" ]; do sleep .02; done' "$dir" & while read -r line; do :; done; exit 7`)
	f.agent(t, id, "deaf", `trap '' TERM; `+hang)
	f.agent(t, id, "stays", hang)
	run := func(agent string) (job string) {
		check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent=?", id, agent).Scan(&job))
		return job
	}
	for _, agent := range []string{"leaves", "hangs", "parent", "deaf", "stays"} {
		until(t, agent+" to be ready", func() bool { return f.run(t, id, agent) == "ready open - kept live" })
	}
	stop := func(q AgentStop) error { return f.m.StopAgent(t.Context(), q) }
	ask := func(key, agent string) AgentStop {
		return AgentStop{Device: "dev_phone", Key: key, Box: id, Agent: agent, Run: run(agent)}
	}
	// What is refused saves nothing.
	stale := ask("stale", "stays")
	stale.Run = run("hangs")
	missing := ask("leaves", "leaves")
	missing.Agent, missing.Key = "nobody", "nobody"
	for _, c := range []struct {
		q    AgentStop
		want error
	}{{stale, AgentState("run_changed")}, {missing, ErrNoAgent}} {
		if err := stop(c.q); !errors.Is(err, c.want) {
			t.Fatal(err, c.want)
		}
	}

	leaves := ask("leaves", "leaves")
	check(t, stop(leaves))
	until(t, "one that exits by itself", func() bool { return f.run(t, id, "leaves") == "ready closed 7 forgotten ended" })
	hangs := ask("hangs", "hangs")
	check(t, stop(hangs))
	check(t, stop(hangs)) // a repeat
	// The key names one agent's stop; another device's is its own.
	other := ask("hangs", "stays")
	if err := stop(other); !errors.Is(err, ErrKeyReused) {
		t.Fatal(err)
	}
	until(t, "one that hangs", func() bool { return f.run(t, id, "hangs") == "ready closed -15 forgotten ended" })
	if err := stop(ask("again", "hangs")); !errors.Is(err, AgentState("stopped")) {
		t.Fatal(err)
	}
	check(t, stop(ask("parent", "parent")))
	until(t, "a child left behind", func() bool { return f.run(t, id, "parent") == "ready closed 7 forgotten ended" })
	// The next hub ends what the last one was asked to stop.
	stopGrace = time.Second
	deaf := ask("deaf", "deaf")
	check(t, stop(deaf))
	if err := stop(ask("twice", "deaf")); !errors.Is(err, AgentState("stopping")) {
		t.Fatal(err)
	}
	f.hub(t)
	until(t, "one that ignores SIGTERM", func() bool { return f.run(t, id, "deaf") == "ready closed -9 forgotten ended" })
	if got := f.run(t, id, "stays"); got != "ready open - kept live" {
		t.Fatal(got)
	}
	// A repeat is answered whatever the box does now.
	stays := ask("stays", "stays")
	check(t, f.m.SetRunning(t.Context(), id, f.s, false))
	check(t, stop(deaf))
	if err := stop(stays); err == nil || errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}
