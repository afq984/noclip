package boxes

import (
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
		return a.Driver.State == "live" && a.Driver.Reason == "output_unusable"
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
