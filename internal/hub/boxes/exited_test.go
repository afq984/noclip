package boxes

import (
	"errors"
	"testing"

	"github.com/afq984/noclip/internal/hub"
)

// A box that went without a Stop reads exited, also after the hub restarts,
// until it starts again or the user stops it. A Stop cut off by the computer
// going down was the user's.
func TestExitedIsSaved(t *testing.T) {
	u := testUnit(t)
	var told hub.Box
	restart := func() {
		t.Helper()
		u.restart(t)
		u.m.OnChange(func(b hub.Box) { told = b })
	}
	// The computer goes down, and the next hub finds no unit.
	down := func() {
		t.Helper()
		u.state("", nil)
		restart()
		if _, err := u.m.openBox(t.Context(), u.id, u.s); !errors.Is(err, errNotUp) {
			t.Fatal(err)
		}
	}
	reads := func(reason string) { // by a hub that has just started
		t.Helper()
		v, err := records{u.db}.view(t.Context(), u.id, nil)
		check(t, err)
		if v.Phase != "stopped" || v.Reason != reason {
			t.Fatalf("reads %q %q, want %q", v.Phase, v.Reason, reason)
		}
	}
	up := func(instance string) box { t.Helper(); return u.up(t, instance, 1) }

	up("first")
	down()
	reads("exited")
	restart()
	reads("exited")
	check(t, u.set(t.Context(), false))
	if told.Phase != "stopped" || told.Reason != "" {
		t.Fatal("after the Stop the app reads", told)
	}
	reads("")

	b := up("half stopped")
	check(t, u.stopping(t.Context(), b))
	down()
	reads("")

	up("cut off")
	down()
	reads("exited")
	up("again")
	check(t, u.set(t.Context(), false))
	reads("") // the earlier run doesn't count

	// A box replaced within its unit, whose new process never answers.
	b = up("replaced")
	check(t, u.retire(t.Context(), u.m, b, "replacement", true))
	down()
	reads("exited")
}
