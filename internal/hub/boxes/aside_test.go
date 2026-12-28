package boxes

import (
	"database/sql"
	"os"

	"strconv"
	"strings"
	"testing"
	"time"
)

// One agent whose output can't be saved is set aside and says so, while the box
// stays open and the others are read, over a restart of the box's reading too.
func TestOneAgentsErrorIsItsOwn(t *testing.T) {
	was := asideAfter
	asideAfter = time.Second
	t.Cleanup(func() { asideAfter = was })
	f := liveFleet(t, 1)
	id := f.ids[0]
	healthy := f.agent(t, id, "healthy", `say 1; wait go; say 2; wait more; say 3; while needed; do sleep .05; done`)
	broken := f.agent(t, id, "broken", `wait go; say 1; while needed; do sleep .05; done`)
	for _, name := range []string{"healthy", "broken"} {
		until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
	}
	var process int
	check(t, f.db.DB.QueryRow("SELECT process FROM box_starts WHERE box=? AND agent='broken'", id).Scan(&process))
	_, err := f.db.DB.Exec(`CREATE TRIGGER broken BEFORE UPDATE OF stdout_consumed ON box_processes WHEN new.process=` +
		strconv.Itoa(process) + ` BEGIN SELECT RAISE(ABORT,'this one is broken'); END`)
	check(t, err)
	check(t, os.WriteFile(broken+"/go", nil, 0600))
	check(t, os.WriteFile(healthy+"/go", nil, 0600))
	heard := func(n string) bool {
		return strings.Contains(strings.Join(f.told(id, "healthy"), " "), `"n":"`+n)
	}
	until(t, "the healthy one, beside it", func() bool { return heard("2") })
	until(t, "the broken one to be set aside", func() bool {
		a, err := readAgent(t.Context(), f.db, id, "broken")
		check(t, err)
		return a.Driver.State == "live" && a.Driver.Reason == "output_unusable" && a.Outcome == "unknown"
	})
	opened := f.opened(t, id) // the first failure may have opened it again
	check(t, os.WriteFile(healthy+"/more", nil, 0600))
	until(t, "the healthy one, after it", func() bool { return heard("3") })
	if f.opened(t, id) != opened {
		t.Fatal("the box was opened again")
	}
	a, err := readAgent(t.Context(), f.db, id, "healthy")
	check(t, err)
	if a.Driver.State != "live" || a.Driver.Reason != "" {
		t.Fatal("the healthy one reads", a.Driver)
	}
}

// So is one whose release fails, once it has ended.
func TestOneAgentsReleaseIsItsOwn(t *testing.T) {
	was := asideAfter
	asideAfter = time.Second
	t.Cleanup(func() { asideAfter = was })
	f := liveFleet(t, 1)
	id := f.ids[0]
	healthy := f.agent(t, id, "healthy", `say 1; wait go; say 2; wait more; say 3; while needed; do sleep .05; done`)
	broken := f.agent(t, id, "broken", `wait go; exit 3`)
	for _, name := range []string{"healthy", "broken"} {
		until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
	}
	var process int
	check(t, f.db.DB.QueryRow("SELECT process FROM box_starts WHERE box=? AND agent='broken'", id).Scan(&process))
	_, err := f.db.DB.Exec(`CREATE TRIGGER broken BEFORE UPDATE OF forget_state ON box_processes WHEN new.process=` +
		strconv.Itoa(process) + ` BEGIN SELECT RAISE(ABORT,'this one is broken'); END`)
	check(t, err)
	check(t, os.WriteFile(broken+"/go", nil, 0600))
	heard := func(n string) bool {
		return strings.Contains(strings.Join(f.told(id, "healthy"), " "), `"n":"`+n)
	}
	until(t, "the broken one to be set aside", func() bool {
		var n int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges WHERE code=?", unfollowed).Scan(&n))
		return n == 1
	})
	opened := f.opened(t, id)
	check(t, os.WriteFile(healthy+"/go", nil, 0600))
	until(t, "the healthy one, beside it", func() bool { return heard("2") })
	check(t, os.WriteFile(healthy+"/more", nil, 0600))
	until(t, "the healthy one, after it", func() bool { return heard("3") })
	if f.opened(t, id) != opened {
		t.Fatal("the box was opened again")
	}
	_, err = f.db.DB.Exec("DROP TRIGGER broken")
	check(t, err)
	until(t, "it to be released, once it can be", func() bool {
		a, err := readAgent(t.Context(), f.db, id, "broken")
		check(t, err)
		return a.Driver.State == "stopped"
	})
}

// floods is a test of one agent that is followed no further and writes on,
// beside a healthy one, in a journal soon full.
func TestUnfollowedOutputLeavesRoom(t *testing.T) {
	t.Helper()
	f := newFleet(t, 1)
	f.flags = []string{"--journal-bytes", "1048576"}
	f.hear()
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	healthy := f.agent(t, id, "healthy", `wait go; say 2; wait more; say 3; while needed; do sleep .05; done`)
	// After an unreadable checkpoint, fill the shared journal several times.
	flood := f.agent(t, id, "flood", `wait go; echo stray; n=0
		while [ $n -lt 2000 ]; do echo '{"type":"result","subtype":"success"}'; n=$((n+1)); done
		echo FIRST; head -c 6000000 /dev/zero | tr '\0' x | fold -w 1000; echo; echo LAST; : >"$dir/done"
		wait end; exit 3`)
	for _, name := range []string{"healthy", "flood"} {
		until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
	}
	f.exec(t, "UPDATE box_processes SET adapter_version=90,adapter_state=x'61' WHERE process=2")
	check(t, os.WriteFile(flood+"/go", nil, 0600))
	until(t, "all of the flood to be taken", func() bool { _, err := os.Stat(flood + "/done"); return err == nil })
	check(t, os.WriteFile(healthy+"/go", nil, 0600))
	until(t, "the healthy one, beside it", func() bool { return heardFrom(f, "healthy", "2") })
	if d := f.driverOf(t, id, "flood"); d.State != "live" || d.Reason != "output_unusable" || d.CutOff != "" {
		t.Fatal(d)
	}
	check(t, os.WriteFile(flood+"/end", nil, 0600))
	f.ended(t, id, "flood")
	if count(t, f.db, "box_stream_ranges WHERE kind='loss' AND stream='stdout'") == 0 {
		t.Fatal("loss not recorded")
	}
}

func heardFrom(f *fleet, agent, n string) bool {
	return strings.Contains(strings.Join(f.told(f.ids[0], agent), " "), `"n":"`+n)
}

// A release that fails with its agent's output lost, or that fails when it has
// begun, is the agent's too: the box stays open, and the release is finished once
// it can be.
func TestOneAgentsLostReleaseIsItsOwn(t *testing.T) {
	for name, when := range map[string]string{
		"not begun": `UPDATE OF forget_state ON box_processes WHEN new.forget_state='pending'`,
		"half done": `UPDATE OF forget_state ON box_processes WHEN new.forget_state='forgotten'`,
	} {
		t.Run(name, func(t *testing.T) {
			was := asideAfter
			asideAfter = time.Second
			t.Cleanup(func() { asideAfter = was })
			f := liveFleet(t, 1)
			id := f.ids[0]
			healthy := f.agent(t, id, "healthy", `wait go; say 2; wait more; say 3; while needed; do sleep .05; done`)
			// Keep the process alive until the hub closes input, so the exit
			// cannot win the race against saving the automatic stop.
			broken := f.agent(t, id, "broken", `wait go; echo stray; while read -r line; do :; done; exit 1`)
			for _, name := range []string{"healthy", "broken"} {
				until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
			}
			_, err := f.db.DB.Exec(`CREATE TRIGGER broken BEFORE ` + when + ` BEGIN SELECT RAISE(ABORT,'this one is broken'); END`)
			check(t, err)
			check(t, os.WriteFile(broken+"/go", nil, 0600))
			until(t, "failed release", func() bool {
				var n int
				check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges f JOIN box_processes p USING(box,instance,process) WHERE reason GLOB 'auto:*' AND p.exit_code IS NOT NULL").Scan(&n))
				return n == 1
			})
			time.Sleep(asideAfter + 500*time.Millisecond)
			opened := f.opened(t, id)
			check(t, os.WriteFile(healthy+"/go", nil, 0600))
			until(t, "the healthy one, beside it", func() bool { return heardFrom(f, "healthy", "2") })
			check(t, os.WriteFile(healthy+"/more", nil, 0600))
			until(t, "the healthy one, after it", func() bool { return heardFrom(f, "healthy", "3") })
			if f.opened(t, id) != opened {
				t.Fatal("the box was opened again")
			}
			_, err = f.db.DB.Exec("DROP TRIGGER broken")
			check(t, err)
			until(t, "it to be released, once it can be", func() bool {
				a, err := readAgent(t.Context(), f.db, id, "broken")
				check(t, err)
				return a.Driver.State == "stopped"
			})
		})
	}
}

// A database that can't be used is no agent's fault.
func TestDatabaseErrorIsNoAgents(t *testing.T) {
	db, err := sql.Open("sqlite", t.TempDir()+"/full.db")
	check(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TABLE t (x); PRAGMA max_page_count=2")
	check(t, err)
	_, full := db.Exec("INSERT INTO t VALUES (zeroblob(100000))")
	r := &router{ctx: t.Context()}
	if full == nil || r.agents(t.Context(), full) {
		t.Fatal("a full database: ", full)
	}
	if _, broken := db.Exec("SELECT nothing"); !r.agents(t.Context(), broken) {
		t.Fatal("an agent's own: ", broken)
	}
}
