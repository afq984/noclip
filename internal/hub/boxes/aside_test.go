package boxes

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestKeptPrefix(t *testing.T) {
	l := localRecords{db: newFixture(t).db}
	var k child
	k.Box, k.Instance, k.Process = "host", "ABCDEFGHIJKLMNOPQRST234567", 7
	dir := l.db.LostDir()
	if got := l.keptPrefix(k, "stdout"); got != filepath.Join(dir, "host-"+k.Instance+"-7-stdout-") {
		t.Fatalf("changed prefix %q", got)
	}
	// A record saved before the handshake check must still name a single file.
	for _, k.Instance = range []string{"../..", "../../..", "bad/../../../other"} {
		if path := piecePath(l.keptPrefix(k, "stdout"), 0); filepath.Dir(path) != dir {
			t.Errorf("piece %q outside %q", path, dir)
		}
	}
}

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
func floods(t *testing.T, before func(*fleet)) (f *fleet, flood, healthy string) {
	t.Helper()
	f = newFleet(t, 1)
	f.flags = []string{"--journal-bytes", "1048576"}
	f.hear()
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	healthy = f.agent(t, id, "healthy", `wait go; say 2; wait more; say 3; while needed; do sleep .05; done`)
	// After a stray line, more records than are kept for a suspended agent, and then text.
	flood = f.agent(t, id, "flood", `wait go; echo stray; n=0
		while [ $n -lt 2000 ]; do echo '{"type":"result","subtype":"success"}'; n=$((n+1)); done
		echo FIRST; head -c 6000000 /dev/zero | tr '\0' x | fold -w 1000; echo; echo LAST; : >"$dir/done"
		wait end; exit 3`)
	for _, name := range []string{"healthy", "flood"} {
		until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
	}
	before(f)
	check(t, os.WriteFile(flood+"/go", nil, 0600))
	until(t, "all of the flood to be taken", func() bool { _, err := os.Stat(flood + "/done"); return err == nil })
	check(t, os.WriteFile(healthy+"/go", nil, 0600))
	until(t, "the healthy one, beside it", func() bool { return heardFrom(f, "healthy", "2") })
	return f, flood, healthy
}

func heardFrom(f *fleet, agent, n string) bool {
	return strings.Contains(strings.Join(f.told(f.ids[0], agent), " "), `"n":"`+n)
}

// ends lets the flood end, and returns its record of what was lost of stdout.
func ends(t *testing.T, f *fleet, flood string) (reason string) {
	t.Helper()
	check(t, os.WriteFile(flood+"/end", nil, 0600))
	until(t, "the flood to be released, and able to Resume", func() bool {
		a, err := readAgent(t.Context(), f.db, f.ids[0], "flood")
		check(t, err)
		return a.Driver.State == "stopped" && a.Driver.Resume
	})
	check(t, f.db.DB.QueryRow(`SELECT r.reason FROM box_stream_ranges r JOIN box_starts s USING(box,instance,process)
		WHERE r.box=? AND s.agent='flood' AND r.stream='stdout' AND r.kind='loss'`, f.ids[0]).Scan(&reason))
	return reason
}

// It doesn't fill the journal that all the box's agents share: what it writes is
// saved beside. Of a long stream the first piece and the last two are kept, over
// a reopening of the box too, and the record says what isn't.
func TestUnfollowedOutputLeavesRoom(t *testing.T) {
	piece := keptPiece
	keptPiece = 1 << 19
	t.Cleanup(func() { keptPiece = piece })
	f, flood, healthy := floods(t, func(*fleet) {})
	id := f.ids[0]
	f.opened(t, id).pause() // the box is opened again, as after a lost connection
	until(t, "the box to be open again", func() bool {
		r := f.opened(t, id)
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.recovering == nil // what is read while it opens isn't told
	})
	check(t, os.WriteFile(healthy+"/more", nil, 0600))
	until(t, "the healthy one, after it", func() bool { return heardFrom(f, "healthy", "3") })
	reason := ends(t, f, flood)
	if !strings.Contains(reason, "; not kept: bytes ") {
		t.Fatal("the record says ", reason)
	}
	got := keptOutput(t, f, "flood")
	if !strings.Contains(got, "FIRST\n") || !strings.HasSuffix(got, "LAST\n") || len(got) > 4<<19 {
		t.Fatalf("kept %d bytes, ending %q", len(got), got[max(len(got)-20, 0):])
	}
}

// Where nothing can be saved, or no more, it is dropped, and the record says so.
// The others and the release don't wait for it.
func TestUnfollowedOutputDropped(t *testing.T) {
	for name, fail := range map[string]func(*testing.T, *fleet){
		"no folder": func(t *testing.T, f *fleet) { check(t, os.WriteFile(f.db.LostDir(), nil, 0600)) },
		"no more": func(t *testing.T, _ *fleet) {
			total := keptTotal
			keptTotal = 1 << 17
			t.Cleanup(func() { keptTotal = total })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, flood, _ := floods(t, func(f *fleet) { fail(t, f) })
			if reason := ends(t, f, flood); !strings.Contains(reason, "not kept: bytes ") {
				t.Fatal("the record says ", reason)
			}
		})
	}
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
			broken := f.agent(t, id, "broken", `wait go; echo stray; exit 1`)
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
