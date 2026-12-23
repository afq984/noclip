package boxes

import (
	"testing"
	"time"
)

// working is a box with 3 agents in the middle of a turn and one at rest.
func (f *fixture) working(t *testing.T) box {
	t.Helper()
	b := f.live(t, "i")
	for n, agent := range []string{"a", "b", "c", "d"} {
		f.original(t, b, agent, "create", uint64(n+1), n+7)
	}
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	f.exec(t, "UPDATE box_drivers SET disposition='live',turn='t1' WHERE agent<>'d'")
	f.exec(t, "UPDATE box_drivers SET disposition='live' WHERE agent='d'")
	return f.want(t, b.ID, "running", 1, 1, "i")
}

func (f *fixture) cuts(t *testing.T) []Cut {
	t.Helper()
	now := time.Now().UnixMilli()
	got, err := ReadCuts(t.Context(), f.db, now-time.Hour.Milliseconds(), now)
	check(t, err)
	return got
}

func TestCuts(t *testing.T) {
	t.Run("a crash", func(t *testing.T) {
		f, ctx := newFixture(t), t.Context()
		b := f.working(t)
		if got := f.cuts(t); got != nil {
			t.Fatal("a running box, as after a restart of the hub:", got)
		}
		var job string
		check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE agent='a'").Scan(&job))
		withBox := func() bool {
			got, err := ReadTurns(ctx, f.db, b.ID, "a", job)
			check(t, err)
			return got.EndedWithBox
		}
		if withBox() {
			t.Fatal("the box runs")
		}
		check(t, f.ended(ctx, b, "exited", false))
		if !withBox() {
			t.Fatal("the agent's run ended with its box")
		}
		f.reopen(t)
		if got := f.cuts(t); len(got) != 1 || got[0] != (Cut{b.ID, "i", 3}) {
			t.Fatal(got)
		}
		// The user's Stop afterwards takes it back.
		check(t, f.dismiss(ctx, b.ID))
		if got := f.cuts(t); got != nil {
			t.Fatal("dismissed:", got)
		}
	})
	t.Run("a Stop", func(t *testing.T) {
		f, ctx := newFixture(t), t.Context()
		b := f.working(t)
		check(t, f.stopping(ctx, b))
		b = f.want(t, b.ID, "stopping", 1, 1, "i")
		check(t, f.ended(ctx, b, "stopped", false))
		if got := f.cuts(t); got != nil {
			t.Fatal(got)
		}
	})
	// An agent that ended inside a turn long before keeps its unfinished turn,
	// to Resume it, and the box no longer held its process.
	t.Run("agents that had ended", func(t *testing.T) {
		for working, want := range map[string]int{"a": 1, "none": 0} {
			f, ctx := newFixture(t), t.Context()
			b := f.working(t)
			f.exec(t, `UPDATE box_processes SET forget_state='forgotten' WHERE (box,instance,process) IN
				(SELECT s.box,s.instance,s.process FROM box_starts s JOIN box_drivers d USING(box,job) WHERE d.agent<>?)`, working)
			f.exec(t, `UPDATE box_drivers SET disposition='ended',resume_job=job,resume_turn=turn,turn=NULL,session=coalesce(session,agent)
				WHERE agent<>? AND turn IS NOT NULL`, working)
			check(t, f.ended(ctx, b, "exited", false))
			got := f.cuts(t)
			if want == 0 && got != nil || want > 0 && (len(got) != 1 || got[0].Working != want) {
				t.Fatal(working, got)
			}
		}
	})
	t.Run("a Resume", func(t *testing.T) {
		f, ctx := newFixture(t), t.Context()
		b := f.working(t)
		check(t, f.ended(ctx, b, "exited", false))
		b = f.want(t, b.ID, "stopped", 1, 0, "")
		check(t, f.starting(ctx, b))
		check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), "j", 1))
		f.original(t, f.want(t, b.ID, "running", 1, 1, "j"), "e", "create", 1, 7)
		if got := f.cuts(t); got != nil {
			t.Fatal(got)
		}
	})
	t.Run("a replaced program", func(t *testing.T) {
		f, ctx := newFixture(t), t.Context()
		b := f.working(t)
		check(t, f.ended(ctx, b, "replacement", true))
		if got := f.cuts(t); got != nil {
			t.Fatal("while it starts:", got)
		}
		check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), "j", 1))
		if got := f.cuts(t); len(got) != 1 || got[0].Working != 3 {
			t.Fatal(got)
		}
	})
}
