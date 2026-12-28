package boxes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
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
		"logs":    {left(`trap "" PIPE; echo "{}" || : >"$0/broken"; sleep .01`) + "& " + lines + "exit 7", self},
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

// A command left behind writes plain text only after the hub saw its
// agent exit. The agent's own output is complete and it ended by itself.
func TestPlainTextAfterExit(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.agent(t, id, "a", `wait go; say 1
		/usr/bin/setsid sh -c 'while [ ! -e "$0/write" ]; do [ -d "$0" ] || exit; sleep .02; done; echo log' "$dir" &
		exit 0`)
	f.ready(t, id, "a")
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	until(t, "saved exit", func() bool { return f.driverOf(t, id, "a").State == "stopping" })
	check(t, os.WriteFile(dir+"/write", nil, 0600))
	d := f.ended(t, id, "a")
	if d.CutOff != "" || d.UserStopped || !d.Resume {
		t.Fatal(d)
	}
	wrote, err := os.ReadFile(dir + "/out")
	check(t, err)
	var saved, fault int
	check(t, f.db.DB.QueryRow(`SELECT p.stdout_consumed, f.start_offset
		FROM box_processes p JOIN box_stream_ranges f USING(box,instance,process)
		WHERE f.kind='fault' AND f.stream='stdout' AND f.code='malformed'`).Scan(&saved, &fault))
	if saved < len(wrote) || fault != len(wrote) {
		t.Fatalf("agent wrote %d, saved %d, fault at %d", len(wrote), saved, fault)
	}
}

// Resume isn't offered while an ended agent's output is waited for, by this hub
// or by the next one. After that it works, though the command it left runs on.
func TestResumeBesideCommandLeftBehind(t *testing.T) {
	grace := stopGrace
	stopGrace = 3 * time.Second
	t.Cleanup(func() { stopGrace = grace })
	f := hostFleet(t)
	said := t.TempDir()
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	// The first run leaves a command that holds its output and goes on for as
	// long as the folder is there.
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexport PATH=/usr/bin:/bin\nset -- "+said+"\n"+answers+
		`[ -e "$dir/ran" ] || { : >"$dir/ran"; wait go; /usr/bin/setsid sh -c 'trap "" PIPE
		while [ -d "$0" ]; do echo >>"$0/beat"; sleep .05; done' "$dir" & exit 7; }
		while read -r line; do :; done
		`), 0700))
	started, err := f.m.StartAgent(t.Context(), f.s,
		AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude"})
	check(t, err)
	driver := func() *hub.Driver {
		got, err := readAgent(t.Context(), f.db, launch.HostID, started.Agent)
		check(t, err)
		return got.Driver
	}
	resume := func(key, run string) error {
		_, err := f.m.ResumeAgent(context.Background(), f.s, AgentResume{Device: "dev_phone", Key: key,
			Box: launch.HostID, Agent: started.Agent, Run: run})
		return err
	}
	until(t, "a live agent", func() bool { return driver().State == "live" })
	check(t, os.WriteFile(said+"/go", nil, 0600))
	until(t, "the hub to see the exit", func() bool { return driver().State == "stopping" })
	if err := resume("early", started.Run); !errors.Is(err, AgentState("stopping")) {
		t.Fatal(err)
	}
	f.hub(t) // the hub restarts during the wait
	f.opened(t, launch.HostID)
	if d := driver(); d.State != "stopping" {
		t.Fatal("after the restart", d)
	}
	until(t, "the agent to be stopped", func() bool { d := driver(); return d.State == "stopped" && d.Resume && d.Reason == "" })
	check(t, resume("go", started.Run))
	until(t, "the new run", func() bool { d := driver(); return d.State == "live" && d.Run != started.Run })
	beats := func() int64 {
		info, err := os.Stat(said + "/beat")
		check(t, err)
		return info.Size()
	}
	was := beats()
	until(t, "the command to run on", func() bool { return beats() > was })
}
