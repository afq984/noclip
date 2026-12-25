package boxes

import (
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// The user names any agent, and an agent itself and those it started, until the
// user has. The name that an agent has from its start stays below.
func TestRename(t *testing.T) {
	f := newTalkers(t)
	changes := make(chan string, 100)
	f.m.OnAgents(AgentEvents{Changed: func(a AgentRun) { changes <- a.Agent }})
	agent := func(who StartedAgent) hub.Agent {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
		check(t, err)
		return a
	}
	is := func(who StartedAgent, name string, renamed hub.Renamed) {
		t.Helper()
		if a := agent(who); a.Name != name || a.Renamed != renamed {
			t.Errorf("%q %+v, want %q %+v", a.Name, a.Renamed, name, renamed)
		}
	}
	boss, other := f.owner(t, launch.HostID, "boss"), f.owner(t, launch.HostID, "other")
	run := func(who StartedAgent, want int, in string, args ...string) {
		t.Helper()
		code, out, errs := f.command(t, who, "", args...)
		if code != want || !strings.Contains(out+errs, in) {
			t.Errorf("%q: exit %d, %q, %q", args, code, out, errs)
		}
	}
	_, out, _ := f.command(t, boss, "Look.", "start", "--name", "helper")
	_, id, _ := strings.Cut(out, "(")
	id, _, _ = strings.Cut(id, ")")
	helper := f.up(t, launch.HostID, id)

	// By the agent, of itself and of one it started, and of no other.
	run(boss, 0, "You're now called planner.", "rename", "--name", "planner")
	is(boss, "planner", hub.Renamed{By: ByAgent, Was: "boss"})
	run(boss, 0, helper.Agent+" is now called reader.", "rename", "--name", "reader", helper.Agent)
	is(helper, "reader", hub.Renamed{By: ByAgent, Was: "helper"})
	run(boss, 0, "reader", "list")
	for _, not := range []string{other.Agent, "a-none"} {
		run(boss, 1, "You can rename yourself and agents you started", "rename", "--name", "mine", not)
	}
	run(helper, 1, "You can rename yourself", "rename", "--name", "chief", boss.Agent)
	run(boss, 1, "at most 64 bytes", "rename", "--name", "\u200b")
	is(other, "other", hub.Renamed{})
	// A message goes by the ID, so it arrives all the same.
	code, out, errs := f.command(t, boss, "Go on.", "send", helper.Agent)
	if code != 0 || !strings.Contains(out, "Saved for reader.") {
		t.Error(code, out, errs)
	}

	for len(changes) > 0 {
		<-changes
	}
	// The user's name wins, and saying it again changes nothing.
	ctx := t.Context()
	for range 2 {
		check(t, f.m.Rename(ctx, launch.HostID, boss.Agent, "Login work", ByUser))
	}
	is(boss, "Login work", hub.Renamed{By: ByUser, Was: "boss"})
	told := 0
	for len(changes) > 0 {
		if <-changes == boss.Agent {
			told++
		}
	}
	if told == 0 {
		t.Error("nobody was told")
	}
	run(boss, 1, "The user chose this agent's name", "rename", "--name", "planner")
	is(boss, "Login work", hub.Renamed{By: ByUser, Was: "boss"})
	check(t, f.m.Rename(ctx, launch.HostID, helper.Agent, "Docs", ByUser))
	run(boss, 1, "The user chose this agent's name", "rename", "--name", "reader", helper.Agent)

	// An empty name takes it back, and the agent may name itself again.
	check(t, f.m.Rename(ctx, launch.HostID, boss.Agent, "", ByUser))
	is(boss, "boss", hub.Renamed{})
	run(boss, 0, "now called planner", "rename", "--name", "planner")

	for name, err := range map[string]error{
		"two\nlines":            f.m.Rename(ctx, launch.HostID, boss.Agent, "two\nlines", ByUser),
		strings.Repeat("n", 65): f.m.Rename(ctx, launch.HostID, boss.Agent, strings.Repeat("n", 65), ByUser),
		"an agent's empty one":  f.m.Rename(ctx, launch.HostID, boss.Agent, "", ByAgent),
	} {
		if err != ErrBadName {
			t.Error(name, err)
		}
	}
	if err := f.m.Rename(ctx, launch.HostID, "a-none", "x", ByUser); err != ErrNoAgent {
		t.Error(err)
	}

	// A stopped one too.
	check(t, f.m.StopAgent(ctx, AgentStop{Device: "dev_phone", Key: "s", Box: launch.HostID, Agent: other.Agent, Run: other.Run}))
	until(t, "a stop", func() bool { return agent(other).Driver.State == "stopped" })
	is(other, "other", hub.Renamed{})
	check(t, f.m.Rename(ctx, launch.HostID, other.Agent, "Later", ByUser))
	is(other, "Later", hub.Renamed{By: ByUser, Was: "other"})
}

// What noclip tells a starter names an agent as it is called then.
func TestRenamedInNotices(t *testing.T) {
	f := newPlayers(t)
	who := f.start(t, "helper", "look")
	f.heard(t, f.boss, `named "helper"`)
	check(t, f.m.Rename(t.Context(), launch.HostID, who.Agent, "Docs", ByUser))
	f.send(t, who, "again")
	f.heard(t, f.boss, `named "Docs"`)
}
