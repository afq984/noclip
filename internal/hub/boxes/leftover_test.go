package boxes

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// An agent is stopped though a command it left in a group of its own holds its
// output, whether it ended by itself or on a Stop. All it wrote is kept.
func TestAgentLeavesCommandBehind(t *testing.T) {
	grace := stopGrace
	stopGrace = 5 * time.Second
	t.Cleanup(func() { stopGrace = grace })
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	// The command runs while its agent's folder is there.
	left := func(script string) string {
		return `/usr/bin/setsid sh -c 'while [ -d "$0" ]; do ` + script + `; done' "$dir" `
	}
	const lines = `n=0; while [ $n -lt 300 ]; do say $n; n=$((n+1)); done; `
	quiet := left("sleep .05")
	const self, stopped = "", "while read -r line; do :; done; "
	agents := map[string]struct{ script, end string }{
		"quiet":   {quiet + "& " + lines + "exit 7", self},
		"stderr":  {quiet + ">/dev/null & " + lines + "exit 7", self},
		"logs":    {left(`trap "" PIPE; echo log || : >"$0/broken"; sleep .01`) + "& " + lines + "exit 7", self},
		"errlogs": {left("echo log >&2; sleep .01") + ">/dev/null & " + lines + "exit 7", self},
		"stopped": {quiet + "& " + stopped + lines + "exit 7", stopped},
		// This one writes on for a moment and goes.
		"soon": {lines + `/usr/bin/setsid sh -c 'n=0; while [ $n -lt 30 ]; do echo log >&2; sleep .05; n=$((n+1)); done' & exit 7`, self},
	}
	dirs := map[string]string{}
	for name, a := range agents {
		// None ends before the hub has seen it ready.
		dirs[name] = f.agent(t, id, name, "wait go; "+a.script)
	}
	for name, a := range agents {
		until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
		check(t, os.WriteFile(dirs[name]+"/go", nil, 0600))
		if a.end == stopped {
			var job string
			check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent=?", id, name).Scan(&job))
			check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: name, Box: id, Agent: name, Run: job}))
		}
	}
	for name := range agents {
		until(t, name+" to be stopped", func() bool {
			a, err := readAgent(t.Context(), f.db, id, name)
			check(t, err)
			// Nothing of a quiet one's is missing.
			return a.Driver.State == "stopped" && a.Driver.Resume && (name != "quiet" || a.Driver.Reason == "")
		})
		wrote, err := os.ReadFile(dirs[name] + "/out")
		check(t, err)
		var saved, lost int
		check(t, f.db.DB.QueryRow(`SELECT p.stdout_consumed,
			(SELECT count(*) FROM box_stream_ranges f WHERE f.box=p.box AND f.instance=p.instance AND f.process=p.process AND f.kind='loss')
			FROM box_drivers d JOIN box_starts s USING(box,job) JOIN box_processes p USING(box,instance,process)
			WHERE d.box=? AND d.agent=?`, id, name).Scan(&saved, &lost))
		// What is still held open is a loss; output that closed in time isn't.
		if saved < len(wrote) || (lost > 0) == (name == "soon") {
			t.Fatal(name, ": saved "+strconv.Itoa(saved)+" of ", len(wrote), ", losses ", lost)
		}
		if name == "logs" { // its command writes on, into a pipe nothing reads
			until(t, "a broken pipe", func() bool { _, err := os.Stat(dirs[name] + "/broken"); return err == nil })
		}
	}
}
