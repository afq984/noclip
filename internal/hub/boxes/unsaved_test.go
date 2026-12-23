package boxes

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// Claude Code saves a conversation from its first message on, and answers a
// --resume of one it never saved by failing. An agent that stopped before that
// is resumed by making its session again.
func TestResumeBeforeAnythingSaved(t *testing.T) {
	f := hostFleet(t)
	said := t.TempDir()
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	// The stand-in saves a session when a message says to, and notes how it
	// was run.
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexport PATH=/usr/bin:/bin\n"+
		"while [ $# -gt 0 ]; do case $1 in --session-id|--resume) how=$1 sid=$2;; esac; shift; done\n"+
		"set -- "+said+"\necho $how >>$1/$sid.how\n"+
		"if [ $how = --resume ] && [ ! -e $1/$sid.saved ]; then echo \"No conversation found with session ID: $sid\" >&2; exit 1; fi\n"+
		answers+"while read -r line; do case $line in *keep*) : >$dir/$sid.saved;; esac; done\n"), 0700))
	check(t, os.Mkdir(filepath.Join(f.s.Home, "work"), 0700))
	_, err := f.db.DB.Exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('dev_phone','d',x'00','a',1,1)`)
	check(t, err)
	start := func(key, text string) StartedAgent {
		q := AgentStart{Device: "dev_phone", Key: key, Box: launch.HostID, Harness: "claude", Folder: "work"}
		if text != "" {
			q.Message = StartMessage{RID: "b" + strings.Repeat(strconv.Itoa(len(key)%10), 64), Text: text}
		}
		got, err := f.m.StartAgent(t.Context(), f.s, q)
		check(t, err)
		return got
	}
	// The first had no message. The second had one that the CLI didn't save,
	// as when it ends before reading it, and the third one that it did.
	silent, unread, kept := start("silent", ""), start("unread", "drop"), start("kept", "keep")
	until(t, "the agents to be ready and the messages written", func() bool {
		var written int
		check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			WHERE r.kind='message' AND i.outcome='written'`).Scan(&written))
		saved, err := filepath.Glob(said + "/*.saved")
		check(t, err)
		for _, a := range []StartedAgent{silent, unread, kept} {
			if !strings.HasPrefix(f.run(t, launch.HostID, a.Agent), "ready open") {
				return false
			}
		}
		return written == 2 && len(saved) == 1
	})
	driver := func(a StartedAgent) *hub.Driver {
		got, err := readAgent(t.Context(), f.db, launch.HostID, a.Agent)
		check(t, err)
		return got.Driver
	}
	_, err = f.unit(launch.HostID, "stop") // it kills the program
	check(t, err)
	agents := []StartedAgent{silent, unread, kept}
	for _, a := range agents {
		until(t, "an ended run", func() bool { d := driver(a); return d.State == "stopped" && d.Resume })
	}
	resume := func(a StartedAgent, key string) {
		t.Helper()
		_, err := f.m.ResumeAgent(context.Background(), f.s, AgentResume{Device: "dev_phone", Key: key,
			Box: launch.HostID, Agent: a.Agent, Run: driver(a).Run})
		check(t, err)
	}
	ran := func(a StartedAgent) string {
		var session string
		check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", a.Agent).Scan(&session))
		b, err := os.ReadFile(said + "/" + session + ".how")
		check(t, err)
		return strings.Join(strings.Fields(string(b)), " ")
	}
	live := func(a StartedAgent) {
		t.Helper()
		until(t, "a resumed run", func() bool { return driver(a).State == "live" })
	}
	for _, a := range agents {
		resume(a, "go"+a.Agent)
	}
	live(silent)
	live(kept)
	until(t, "the refusal", func() bool { d := driver(unread); return d.State == "failed" && d.Resume })
	// The records don't say whether it was read; the CLI's answer does.
	resume(unread, "again")
	live(unread)
	for a, want := range map[StartedAgent]string{
		silent: "--session-id --session-id",
		unread: "--session-id --resume --session-id",
		kept:   "--session-id --resume",
	} {
		if got := ran(a); got != want {
			t.Errorf("run with %q, want %q", got, want)
		}
	}
}
