package boxes

import (
	"os"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// driverOf is an agent as the app reads it.
func (f *fleet) driverOf(t *testing.T, id, agent string) hub.Driver {
	t.Helper()
	a, err := readAgent(t.Context(), f.db, id, agent)
	check(t, err)
	return *a.Driver
}

func (f *fleet) ready(t *testing.T, id, agent string) {
	t.Helper()
	until(t, agent+" to be ready", func() bool { return f.run(t, id, agent) == "ready open - kept live" })
}

func (f *fleet) stopAgent(t *testing.T, id, agent string) {
	t.Helper()
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + agent, Box: id, Agent: agent, Run: f.driverOf(t, id, agent).Run}))
}

func (f *fleet) ended(t *testing.T, id, agent string) (d hub.Driver) {
	t.Helper()
	until(t, agent+" to end", func() bool { d = f.driverOf(t, id, agent); return d.Ended() })
	return d
}

// idles reads until its input ends.
const idles = `while read -r line; do :; done; `

// A run that the user's Stop of its agent ended says so, and still does after
// the hub restarts. One that crashed, or ended by itself, doesn't.
func TestAgentStoppedByUser(t *testing.T) {
	grace := stopGrace
	stopGrace = time.Second
	t.Cleanup(func() { stopGrace = grace })
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	const crash = `kill -SEGV $$`
	agents := map[string]struct {
		script        string
		stop, stopped bool
	}{
		"idle":     {idles + "exit 0", true, true},
		"deaf":     {"wait quit", true, true}, // it takes the Stop's signal
		"itself":   {"wait go; exit 0", false, false},
		"crashes":  {"wait go; exit 1", false, false},
		"segfault": {idles + crash, true, false}, // as the Stop came
		"turn":  {"sid=" + claude.LineID(id, "session", "turn") + works + "; exit 1", true, true},
	}
	dirs := map[string]string{}
	for name, a := range agents {
		dirs[name] = f.agent(t, id, name, a.script)
	}
	for name := range agents {
		f.ready(t, id, name)
	}
	f.message(t, "device", id, "turn", "one")
	until(t, "a turn", func() bool { return f.turnOf(t, id, "turn") != "" })
	for name, a := range agents {
		if a.stop {
			f.stopAgent(t, id, name)
			if d := f.driverOf(t, id, name); d.UserStopped && !d.Ended() {
				t.Error(name, "reads stopped by the user before its end", d)
			}
		} else {
			check(t, os.WriteFile(dirs[name]+"/go", nil, 0600))
		}
	}
	all := func() {
		t.Helper()
		for name, a := range agents {
			if d := f.ended(t, id, name); d.UserStopped != a.stopped {
				t.Errorf("%s reads %+v; its run: %s", name, d, f.run(t, id, name))
			}
		}
	}
	all()
	f.hub(t)
	f.opened(t, id)
	all()
}

// Stop of a box says it of the agents it ended, and not of one that had ended.
// A box that goes by itself says it of none, though a Stop of the agent was
// under way.
func TestBoxStoppedByUser(t *testing.T) {
	grace := stopGrace
	stopGrace = time.Minute
	t.Cleanup(func() { stopGrace = grace })
	f := liveFleet(t, 2)
	stopped, dies := f.ids[0], f.ids[1]
	f.agent(t, stopped, "runs", "wait quit")
	f.agent(t, stopped, "stopping", "wait quit")
	gone := f.agent(t, stopped, "gone", "wait go; exit 0")
	f.agent(t, dies, "runs", "wait quit")
	f.agent(t, dies, "stopping", "wait quit")
	for _, id := range f.ids {
		f.ready(t, id, "runs")
		f.ready(t, id, "stopping")
	}
	f.ready(t, stopped, "gone")
	check(t, os.WriteFile(gone+"/go", nil, 0600))
	f.ended(t, stopped, "gone")
	f.stopAgent(t, stopped, "stopping")
	f.stopAgent(t, dies, "stopping")
	check(t, f.m.SetRunning(t.Context(), stopped, f.s, false))
	_, err := f.unit(dies, "stop") // it goes, and nobody asked
	check(t, err)
	for agent, want := range map[string]bool{"runs": true, "stopping": true, "gone": false} {
		if d := f.ended(t, stopped, agent); d.UserStopped != want {
			t.Errorf("in the stopped box %s reads %+v", agent, d)
		}
	}
	for _, agent := range []string{"runs", "stopping"} {
		if d := f.ended(t, dies, agent); d.UserStopped {
			t.Errorf("in the box that died %s reads %+v", agent, d)
		}
	}
}
