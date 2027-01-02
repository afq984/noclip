package boxes

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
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
		"half":     {`printf '{"type":'; wait quit`, true, true},
		"lastword": {`trap 'echo Terminated; exit 0' TERM; wait quit`, true, true},
		"cutline":  {`wait go; printf '{"type":'; kill -9 $$`, false, false},
		"idle":     {idles + "exit 0", true, true},
		"deaf":     {"wait quit", true, true}, // it takes the Stop's signal
		"itself":   {"wait go; exit 0", false, false},
		"crashes":  {"wait go; exit 1", false, false},
		"segfault": {idles + crash, true, false}, // as the Stop came
		"turn":     {"sid=" + adapter.LineID(id, "session", "turn") + works + "; exit 1", true, true},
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
			if d := f.ended(t, id, name); d.UserStopped != a.stopped || d.CutOff != "" {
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

// What explains an outcome stays as long as the outcome does: while a Resume is
// under way, after one that failed, and until the new run is live.
func TestUserStoppedAcrossResume(t *testing.T) {
	f := hostFleet(t)
	f.hear()
	f.paired(t, "device")
	said := t.TempDir()
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	// It gives no result for a turn it was stopped in.
	cut := strings.Replace(works, `[ -z "$on" ] || { echo`, "true || { echo", 1)
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexport PATH=/usr/bin:/bin\n"+
		`for a; do case $was in --session-id|--resume) sid=$a ;; esac; was=$a; done
		set -- `+said+`
		[ ! -e "$1/fail" ] || exit 1
		while [ -e "$1/slow" ]; do sleep .02; done
		`+answers+cut), 0700))
	started, err := f.m.StartAgent(t.Context(), f.s,
		AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude"})
	check(t, err)
	read := func() (a hub.Agent) {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, launch.HostID, started.Agent)
		check(t, err)
		return a
	}
	is := func(when string) {
		t.Helper()
		if a := read(); a.Outcome != "unknown" || !a.Driver.UserStopped {
			t.Fatal(when, ": ", a.Outcome, *a.Driver)
		}
	}
	until(t, "a live agent", func() bool { return read().Driver.State == "live" })
	f.message(t, "device", launch.HostID, started.Agent, "one")
	until(t, "a turn", func() bool { return read().Turn != "" })
	f.stopAgent(t, launch.HostID, started.Agent)
	until(t, "the end", func() bool { return read().Driver.Resume })
	is("stopped in a turn")
	resume := func(key string) {
		t.Helper()
		_, err := f.m.ResumeAgent(context.Background(), f.s, AgentResume{Device: "dev_phone", Key: key,
			Box: launch.HostID, Agent: started.Agent, Run: read().Driver.Run})
		check(t, err)
	}
	check(t, os.WriteFile(said+"/fail", nil, 0600))
	resume("fails")
	until(t, "the failed run", func() bool { d := read().Driver; return d.State == "failed" && d.Run != started.Run })
	is("after a failed Resume")
	check(t, os.Remove(said+"/fail"))
	check(t, os.WriteFile(said+"/slow", nil, 0600))
	resume("works")
	until(t, "the new run", func() bool { return read().Driver.State == "initializing" })
	is("while it starts")
	check(t, os.Remove(said+"/slow"))
	until(t, "a live agent", func() bool { return read().Driver.State == "live" })
	if a := read(); a.Outcome != "" || a.Driver.UserStopped {
		t.Fatal("live again: ", a.Outcome, *a.Driver)
	}
}
