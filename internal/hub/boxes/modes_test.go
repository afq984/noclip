package boxes

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
)

// A later version of the hub can have saved an agent in a mode that this one doesn't know.
// A Resume of it is refused and saves nothing, and the agent stays as it was.
func TestResumeUnknownMode(t *testing.T) {
	const id = launch.HostID
	withCodex(t)
	f := agyFleet(t)
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".local/bin/claude"), []byte("#!/bin/sh\nexport PATH=/usr/bin:/bin\nset -- \"$PWD\"\n"+answers+"while read -r line; do :; done\n"), 0700))
	start := func(harness, dir string) StartedAgent {
		t.Helper()
		a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "device", Key: harness, Box: id, Harness: harness, Folder: dir})
		check(t, err)
		return a
	}
	agy, _ := f.agyAgent(t, "agy", thread1)
	for harness, a := range map[string]StartedAgent{"claude": start("claude", t.TempDir()), "agy": agy,
		"codex": start("codex", codexIntent(t, "x", map[string]string{"thread": thread2, "says-thread": codexTurn(thread2, "one", "inProgress")}).Requested.Folder)} {
		f.ready(t, id, a.Agent)
		f.stopAgent(t, id, a.Agent)
		f.ended(t, id, a.Agent)
		table := "agent_starts"
		if harness == "claude" {
			table = "box_starts"
		}
		var known string
		check(t, f.db.DB.QueryRow("SELECT mode FROM "+table+" WHERE job=?", a.Run).Scan(&known))
		is := func(mode string) { f.exec(t, "UPDATE "+table+" SET mode=? WHERE job=?", mode, a.Run) }
		resume := func() (string, error) {
			return f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: "again-" + harness, Box: id, Agent: a.Agent, Run: a.Run})
		}
		is("stricter")
		before := count(t, f.db, "box_starts")
		if run, err := resume(); !errors.Is(err, Refusal("mode_unknown")) || !strings.Contains(err.Error(), `"stricter"`) || run != "" || count(t, f.db, "box_starts") != before {
			t.Errorf("%s: resumed as %q: %v", harness, run, err)
		}
		if d := f.driverOf(t, id, a.Agent); d.State != "stopped" || !d.Resume || d.Run != a.Run {
			t.Errorf("%s: %+v", harness, d)
		}
		is(known)
		_, err := resume() // as after an update, with the same key
		check(t, err)
		f.ready(t, id, a.Agent)
	}
}

// Codex is told what it may do only when its thread begins. A hub that goes on with a start of
// a later one's doesn't tell it that in a mode it doesn't know, and says why the start failed.
func TestStepUnknownMode(t *testing.T) {
	const id = launch.HostID
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "device")
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "later-handshake": ""}).Requested.Folder
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "device", Key: "x", Box: id, Harness: "codex", Folder: dir})
	check(t, err)
	until(t, "the handshake", func() bool { return codexSent(t, dir) == "initialize" })
	closeAgyHub(t, f)
	f.exec(t, "UPDATE agent_starts SET mode='stricter'")
	f.hub(t)
	f.hear()
	f.opened(t, id)
	check(t, os.WriteFile(dir+"/go-handshake", nil, 0600))
	d := f.ended(t, id, a.Agent)
	if d.State != "failed" || d.Reason != "init_failed" || !strings.Contains(d.Error, "set this agent’s permissions") || d.Original != "" {
		t.Errorf("it ended as %+v", d)
	}
	if sent := codexSent(t, dir); sent != "initialize" {
		t.Error("it was sent", sent)
	}
}
