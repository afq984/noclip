package agy

import (
	"reflect"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript/conv"
)

// The two files bracket an end_turn. Step 1 continues after the result.
// Drive an independent client with the incremental updates and compare
// after every action, including actions on which nothing should change.
func FuzzOrder(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 1, 0, 4, 1, 5, 0, 1})
	f.Add([]byte{1, 0, 4, 1, 5, 3, 0, 1})
	f.Add([]byte{5, 4, 2, 0, 3, 1, 0, 5, 0, 1})
	f.Add([]byte{1, 7, 3, 0, 6, 1, 0, 1})
	f.Add([]byte{0, 6, 1, 3, 0, 1})
	f.Fuzz(func(t *testing.T, ops []byte) {
		s, db := database(t, "schema", "early")
		r, now := reader(s)
		client := map[int64]conv.Entry{}
		var gen string
		var finished, exited, missed bool
		var framed int
		want := map[int64]string{}
		n := min(48, len(ops))
		for i, op := range append(ops[:n:n], 1) {
			*now = now.Add(time.Second)
			priorFrames := framed
			switch op % 8 {
			case 0:
				switch framed {
				case 0:
					r.Live(chunk("step-1", "before-end", false))
					framed++
				case 1:
					if finished {
						r.Live(chunk("step-1", "after-end", false))
						framed++
					}
				case 2:
					r.Live(chunk("step-3", "\n\nnext", false))
					framed++
				}
			case 1:
				missed = false
				u := refresh(t, r)
				if u.Whole {
					clear(client)
					gen = u.Gen
				}
				if u.Gen != gen || gen == "" {
					t.Fatal("wrong generation", i)
				}
				var prior int64
				for _, e := range u.Entries {
					if e.ID <= prior || e.ID >= 1<<53 {
						t.Fatal("order", i, e)
					}
					prior = e.ID
					client[e.ID] = e
				}
				want[spacing] = ">overlap1"
				switch {
				case finished:
					want[2*spacing] = "before-endafter-end"
					want[3*spacing] = ">overlap2"
					want[4*spacing] = "next"
				case exited:
					want[2*spacing] = "before-end!cut-off"
				default:
					want[2*spacing] = "before-end…"
				}
			case 2:
				r.Result()
			case 3:
				if !finished {
					fixture(t, db, "overlap")
					finished = true
				}
			case 4:
				r.Ended()
				exited = true
			case 5, 7:
				s.Running = !exited
				r, now = reader(s)
				missed = false
				if op%8 == 7 && framed == 0 {
					// Attach after the first chunk. Only its suffix will arrive.
					framed, priorFrames = 1, 1
				}
			case 6:
				if !missed {
					execSQL(t, db, "ALTER TABLE steps RENAME TO hidden")
					u := refresh(t, r)
					if u.Whole || len(u.Entries) != 0 || r.NextRead().IsZero() {
						t.Fatalf("failed read changed the page or stopped retries at %d", i)
					}
					execSQL(t, db, "ALTER TABLE hidden RENAME TO steps")
					missed = true
				}
			}
			if (priorFrames != framed || op%8 == 2 || op%8 == 4) && r.NextRead().IsZero() {
				t.Fatalf("no read scheduled after action %d", i)
			}
			if op%8 == 1 && r.NextRead().IsZero() == (!finished && !exited) {
				t.Fatalf("wrong retry after read %d", i)
			}
			got := map[int64]string{}
			for id, e := range client {
				for n, ev := range e.Events {
					if ev.ID.Off != id || ev.ID.N != n {
						t.Fatal(i, ev.ID)
					}
					switch {
					case ev.User != nil:
						if ev.User.Sends != nil || ev.User.From == nil || ev.User.From.Name != "" {
							t.Fatal("guessed sender", i)
						}
						got[id] += ">" + ev.User.Text
					case ev.Text != nil:
						got[id] += ev.Text.Text
					case ev.Notice != nil:
						got[id] += "!" + ev.Notice.Code
					default:
						t.Fatal("unexpected", i, ev)
					}
				}
				if e.Writing {
					got[id] += "…"
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("after %d in %v: got %v want %v", i, ops, got, want)
			}
		}
	})
}
