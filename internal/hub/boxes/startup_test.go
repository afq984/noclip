package boxes

import (
	"testing"

	"github.com/afq984/noclip/internal/box/client"
)

func (f *fixture) control(t *testing.T, k child, kind, id string) {
	t.Helper()
	p := f.point(t, k)
	e := event{End: p.Stdout + 1, Kind: kind, Correlation: id, Version: 1}
	check(t, f.observe(t.Context(), k, p, prefix{[]byte("x"), []event{e}}, prefix{}, p.decoder))
}

func (f *fixture) initialize(t *testing.T, k child) input {
	t.Helper()
	q := request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}
	w, send, err := f.saveLine(t.Context(), k, q, nil, func() (inputLine, error) { return encoded(firstLine) })
	check(t, err)
	if !send || w.InputID != 1 {
		t.Fatalf("initialize %+v, send %v", w, send)
	}
	return w
}

func (f *fixture) status(t *testing.T, k child, want string) {
	t.Helper()
	var got string
	check(t, f.db.DB.QueryRow(`SELECT coalesce(startup,'-')||'/'||input_state FROM box_processes
		WHERE box=? AND instance=? AND process=?`, k.Box, k.Instance, k.Process).Scan(&got))
	if got != want {
		t.Fatalf("startup %s, want %s", got, want)
	}
}

func TestStartupOrder(t *testing.T) {
	for _, first := range []string{"reply", "write"} {
		t.Run(first, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b := f.live(t, "i")
			a := f.released(t, b, "attach", "old")
			s := f.save(t, b, resumeIntent(a, "resume", "old"), 2)
			check(t, f.settleStart(ctx, s.startKey, "started", 8))
			k := child{s.startKey, 8}
			f.status(t, k, "waiting/open")
			hold := f.hold(t, k, "early", secondLine)
			_, _, err := f.dispatchHeld(ctx, hold)
			refused(t, "early dispatch", err)
			// A response before assignment stays unmatched even on replay.
			f.control(t, k, "control_ok", firstLine)
			w := f.initialize(t, k)
			f.control(t, k, "control_ok", secondLine)
			f.control(t, k, "receipt", firstLine)
			f.control(t, k, "control_error", secondLine)
			state := decoder{1, []byte("before first turn")}
			success := func() error {
				e := event{End: 5, Kind: "control_ok", Correlation: firstLine, Version: 1}
				return f.observe(ctx, k, checkpoint{Stdout: 4}, prefix{[]byte("x"), []event{e}}, prefix{}, state)
			}
			write := func() error { return f.settleInput(ctx, w, client.Written) }
			before, after := success, write
			if first == "write" {
				before, after = write, success
			}
			check(t, before())
			f.reopen(t)
			f.status(t, k, "waiting/open")
			f.wantDriver(t, s, "live", s.Session, 8)
			// No missed match can clear another target. An ignored ready
			// update must roll back both target removal and the last fact.
			for _, tc := range []struct{ edit, restore string }{
				{"resume_job=job", "resume_job='" + a.Job + "'"},
				{"resume_turn=NULL", "resume_turn='old'"},
				{"disposition='ended'", "disposition='live'"},
			} {
				f.exec(t, "UPDATE box_drivers SET "+tc.edit)
				refused(t, tc.edit, after())
				f.exec(t, "UPDATE box_drivers SET "+tc.restore)
			}
			f.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE OF startup ON box_processes
				WHEN NEW.startup='ready' BEGIN SELECT RAISE(IGNORE); END`)
			refused(t, "partial readiness", after())
			f.exec(t, "DROP TRIGGER interrupt")
			f.wantDriver(t, s, "live", s.Session, 8)
			f.status(t, k, "waiting/open")
			check(t, after())
			f.reopen(t)
			f.status(t, k, "ready/open")
			d, err := f.loadDriver(ctx, b.ID, s.Agent)
			check(t, err)
			if d.ResumeJob != "" || d.ResumeTurn != "" || d.Job != k.Job {
				t.Fatalf("target after readiness %+v", d)
			}
			f.saved(t, b, s, "started", 8)
			check(t, success())
			f.progress(t, k, checkpoint{Stdout: 5, decoder: state}, 5)
			dispatched, send, err := f.dispatchHeld(ctx, hold)
			check(t, err)
			if !send || dispatched.InputID != 2 {
				t.Fatal("held prompt didn't follow initialize")
			}
			var matches string
			check(t, f.db.DB.QueryRow(`SELECT group_concat(coalesce(matched_hub_id,0) ORDER BY end_offset) FROM box_events`).Scan(&matches))
			if matches != "0,0,0,0,2" {
				t.Fatalf("control matches %s", matches)
			}
		})
	}
}

func TestStartupFailure(t *testing.T) {
	for _, cause := range []string{"control_error", "unknown", "notWritten", "stop", "drain", "fault", "exit", "closed"} {
		t.Run(cause, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b := f.live(t, "i")
			a := f.released(t, b, "create", "")
			s := f.save(t, b, resumeIntent(a, "resume", ""), 2)
			check(t, f.settleStart(ctx, s.startKey, "started", 8))
			k := child{s.startKey, 8}
			w := f.initialize(t, k)
			want := "failed/closing"
			outcome := client.Written
			switch cause {
			case "control_error":
				f.control(t, k, cause, firstLine)
				f.status(t, k, want)
			case "unknown", "notWritten":
				outcome = client.Outcome(cause)
			case "stop", "drain":
				_, _, err := f.saveLine(ctx, k, request{Source: "device", Key: "close", Kind: cause}, nil, nil)
				check(t, err)
				f.status(t, k, want)
			case "fault":
				want = "waiting/open"
				f.control(t, k, "control_ok", firstLine)
				check(t, f.observe(ctx, k, f.point(t, k), prefix{}, prefix{}, decoder{}, streamRange{Stream: "stderr", Code: "gap"}))
			case "exit":
				f.exec(t, "UPDATE box_processes SET exit_code=1 WHERE process=8")
			case "closed":
				want = "failed/closed"
				f.exec(t, "UPDATE box_processes SET input_state='closed' WHERE process=8")
			}
			f.control(t, k, "control_ok", firstLine)
			check(t, f.settleInput(ctx, w, outcome))
			f.reopen(t)
			f.status(t, k, want)
			f.wantDriver(t, s, "live", s.Session, 8)
		})
	}
}

func TestStartupEvidence(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	k := f.claude(t, f.live(t, "i"), "one", 1)
	w := f.initialize(t, k)
	f.hold(t, k, "early", secondLine)
	f.control(t, k, "control_ok", firstLine)
	f.control(t, k, "control_ok", firstLine)
	// Neither a different match nor a refused control proves readiness.
	f.exec(t, "UPDATE box_events SET matched_hub_id=2 WHERE end_offset=1")
	f.exec(t, "UPDATE box_events SET decision='refused' WHERE end_offset=2")
	check(t, f.settleInput(ctx, w, client.Written))
	f.status(t, k, "waiting/open")
}

func TestStartupScope(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	f.status(t, f.worker(t, b, "other", 2, 2), "-/open")
	i := helperIntent("login")
	i.Harness = "claude"
	h := f.save(t, b, i, 3)
	check(t, f.settleStart(ctx, h.startKey, "started", 3))
	f.status(t, child{h.startKey, 3}, "-/open")
	q := request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}
	for _, edit := range []string{"last_input_id=1", "startup='ready'", "startup=NULL"} {
		f.exec(t, "UPDATE box_processes SET "+edit+" WHERE process=1")
		_, _, err := f.saveLine(ctx, k, q, nil, func() (inputLine, error) { return encoded(firstLine) })
		refused(t, edit, err)
		f.exec(t, "UPDATE box_processes SET last_input_id=0,startup='waiting' WHERE process=1")
	}
	_, _, err := f.saveLine(ctx, k, request{Source: "device", Key: "stop", Kind: "stop"}, nil, func() (inputLine, error) { return encoded(firstLine) })
	refused(t, "final interrupt during startup", err)
}
