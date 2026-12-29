package boxes

import (
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// The user removes an agent that has ended from the list and puts it back. Another run of it stands
// in the list. The app is told, though it has the agent as ended already, and so it is of a new name.
func TestSetRemoved(t *testing.T) {
	f, ctx := newTalkers(t), t.Context()
	changes := make(chan string, 100)
	f.events.Store(&AgentEvents{Changed: func(a AgentRun) { changes <- a.Agent }})
	for _, box := range []string{launch.HostID, f.made} {
		who := f.owner(t, box, "greeter")
		has := map[string]hub.Agent{} // the app
		listed := func() hub.Agent {
			t.Helper()
			all, bad, err := Agents(ctx, f.db, box, func(_, term string) (hub.Agent, bool, bool) {
				a, ok := has[term]
				return a, ok, true
			})
			check(t, bad)
			check(t, err)
			for _, a := range all {
				has[a.Term] = a
			}
			return has[who.Agent]
		}
		set := func(run string, removed bool, want error) {
			t.Helper()
			if err := f.m.SetRemoved(ctx, box, who.Agent, run, removed); err != want {
				t.Errorf("%s: %v, want %v", box, err, want)
			}
		}
		is := func(removed bool) {
			t.Helper()
			if a := listed(); a.Removed != removed {
				t.Errorf("%s: removed is %v", box, a.Removed)
			}
		}
		set(who.Run, true, AgentState("live"))
		is(false)
		check(t, f.m.StopAgent(ctx, AgentStop{Device: "dev_phone", Key: "s" + box, Box: box, Agent: who.Agent, Run: who.Run}))
		until(t, "a stop", func() bool { return listed().Driver.State == "stopped" })
		set("another", true, AgentState("run_changed"))
		is(false)
		for len(changes) > 0 {
			<-changes
		}
		for range 2 {
			set(who.Run, true, nil)
			is(true)
		}
		if len(changes) == 0 {
			t.Error("nobody was told in", box)
		}
		check(t, f.m.Rename(ctx, box, who.Agent, "Later", ByUser))
		if a := listed(); a.Name != "Later" || !a.Removed {
			t.Errorf("%s: %q, removed is %v", box, a.Name, a.Removed)
		}
		for range 2 {
			set(who.Run, false, nil)
			is(false)
		}
		set(who.Run, true, nil)
		run, err := f.m.ResumeAgent(ctx, f.s, AgentResume{Device: "dev_phone", Key: "r" + box, Box: box, Agent: who.Agent, Run: who.Run})
		check(t, err)
		is(false)
		set(who.Run, true, AgentState("run_changed"))
		if now := f.up(t, box, who.Agent); now.Run != run {
			t.Errorf("%s: runs %s", box, now.Run)
		}
		is(false)
		check(t, f.m.StopAgent(ctx, AgentStop{Device: "dev_phone", Key: "t" + box, Box: box, Agent: who.Agent, Run: run}))
		until(t, "another stop", func() bool { return listed().Driver.State == "stopped" })
		is(false)
		set(run, true, nil)
		is(true)
	}
	if err := f.m.SetRemoved(ctx, launch.HostID, "a-none", "x", true); err != ErrNoAgent {
		t.Error(err)
	}
}
