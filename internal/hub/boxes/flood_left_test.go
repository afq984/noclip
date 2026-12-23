package boxes

import (
	"os"
	"testing"
	"time"
)

// An ended agent whose output a command holds is stopped on time beside one that
// writes without a pause, which keeps the box's output space, shared by both,
// full. The neighbour goes on, and nothing of it is lost.
func TestAgentLeavesCommandBesideFlood(t *testing.T) {
	grace, limit := stopGrace, readLimit
	stopGrace, readLimit = time.Second, 4*time.Second
	t.Cleanup(func() { stopGrace, readLimit = grace, limit })
	f := newFleet(t, 1)
	f.flags = []string{"--journal-bytes", "4194304"} // soon full
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	const digits = 60000
	line := len(`{"type":"assistant","n":""}`+"\n") + digits
	flood := f.agent(t, id, "flood", `wait go; line=$(printf '{"type":"assistant","n":"%060000d"}' 0)
		while needed && [ ! -e "$dir/enough" ]; do printf '%s\n%s\n%s\n%s\n' "$line" "$line" "$line" "$line"; echo >>"$dir/times"; done
		while needed; do sleep .05; done`)
	held := f.agent(t, id, "held", `wait go
		/usr/bin/setsid sh -c 'while [ -d "$0" ]; do sleep .05; done' "$dir" & say 1; exit 7`)
	for _, name := range []string{"flood", "held"} {
		until(t, name+" to be ready", func() bool { return f.run(t, id, name) == "ready open - kept live" })
	}
	written := func(name string) int {
		b, err := os.ReadFile(name)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return len(b)
	}
	check(t, os.WriteFile(flood+"/go", nil, 0600))
	until(t, "the flood to run", func() bool { return written(flood+"/times") > 50 })
	check(t, os.WriteFile(held+"/go", nil, 0600))
	until(t, "the held one to be stopped", func() bool {
		a, err := readAgent(t.Context(), f.db, id, "held")
		check(t, err)
		return a.Driver.State == "stopped" && a.Driver.Resume && a.Driver.Reason == "output_lost"
	})
	// What was read of it is kept.
	saved := func(name string) (n int) {
		check(t, f.db.DB.QueryRow(`SELECT p.stdout_consumed FROM box_drivers d JOIN box_starts s USING(box,job)
			JOIN box_processes p USING(box,instance,process) WHERE d.box=? AND d.agent=?`, id, name).Scan(&n))
		return n
	}
	if got, want := saved("held"), written(held+"/out"); got < want {
		t.Fatal("saved", got, "of", want)
	}
	a, err := readAgent(t.Context(), f.db, id, "flood")
	check(t, err)
	if a.Driver.State != "live" || a.Driver.Reason != "" {
		t.Fatal("the neighbour reads", a.Driver)
	}
	check(t, os.WriteFile(flood+"/enough", nil, 0600))
	var last int
	since := time.Now()
	until(t, "all of the flood", func() bool {
		if now := written(flood + "/times"); now != last {
			last, since = now, time.Now()
		}
		want := written(flood+"/out") + 4*line*last
		return time.Since(since) > time.Second && saved("flood") == want
	})
	var losses int
	check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_stream_ranges f JOIN box_starts s USING(box,instance,process)
		WHERE f.box=? AND s.agent='flood'`, id).Scan(&losses))
	if losses != 0 {
		t.Fatal("the neighbour lost output")
	}
}
