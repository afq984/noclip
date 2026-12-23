package api

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/coder/websocket"
)

// powerDevices is a hub with one stopped box, and a phone and a tablet on it.
func powerDevices(t *testing.T) (*boxHub, func() *websocket.Conn, *websocket.Conn) {
	t.Helper()
	f := newAPI(t)
	if err := f.s.Store.InstallBoxes(); err != nil {
		t.Fatal(err)
	}
	h := newBoxHub(t, f)
	record(t, f, h, recordedBox{Box: "b-1", Label: "one", Harnesses: []string{"claude"}, Phase: "stopped"})
	showRecorded(t, f)
	f.s.Boxes = &Boxes{Create: h.create, Power: h.power}
	connect := func(as apiFixture) *websocket.Conn {
		c, _ := connectWelcome(t, &as)
		send(t, c, map[string]any{"t": "resume", "id": "r"})
		read(t, c)
		return c
	}
	tablet := *f
	tablet.device, tablet.key = hubtest.Pair(t, f.s.Auth, "Tablet")
	return h, func() *websocket.Conn { return connect(*f) }, connect(tablet)
}

// seen reads until the box is in phase, and returns the box.
func seen(t *testing.T, c *websocket.Conn, phase string) hub.Box {
	t.Helper()
	for {
		m := read(t, c)
		for _, b := range get[[]hub.Box](m, "boxUpsert") {
			if b.Phase == phase {
				return b
			}
		}
	}
}

// answered reads until the reply to id.
func answered(t *testing.T, c *websocket.Conn, id string) map[string]json.RawMessage {
	t.Helper()
	for {
		if m := read(t, c); get[string](m, "re") == id {
			return m
		}
	}
}

// held makes the unit's next starts and stops wait.
func held(h *boxHub) (entered chan string, release func()) {
	entered, gate := make(chan string, 4), make(chan struct{})
	h.mu.Lock() // a unit's call may still be on its way to the last one
	defer h.mu.Unlock()
	h.hold = func(op string) {
		entered <- op
		<-gate
	}
	return entered, func() { close(gate) }
}

func within[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing happened")
		panic("unreachable")
	}
}

// A start or a stop finishes when the phone that asked for it goes away.
func TestPowerPhoneGone(t *testing.T) {
	h, phone, tablet := powerDevices(t)
	for _, step := range []struct{ t, during, after string }{{"box.start", "starting", "running"}, {"box.stop", "stopping", "stopped"}} {
		entered, release := held(h)
		c := phone()
		send(t, c, map[string]any{"t": step.t, "id": step.t, "box": "b-1"})
		within(t, entered)
		seen(t, tablet, step.during) // it shows while the unit is still at it
		c.CloseNow()
		time.Sleep(100 * time.Millisecond) // for the hub to notice
		release()
		seen(t, tablet, step.after)
	}
}

// The phone that asked for a start can stop it while it runs.
func TestPowerStopOvertakesStart(t *testing.T) {
	h, phone, tablet := powerDevices(t)
	c := phone()
	h.fail = "silent"
	send(t, c, map[string]any{"t": "box.start", "id": "1", "box": "b-1"})
	seen(t, tablet, "starting")
	send(t, c, map[string]any{"t": "box.stop", "id": "2", "box": "b-1"})
	replies := map[string]map[string]json.RawMessage{} // in either order
	for len(replies) < 2 {
		if m := read(t, c); get[string](m, "re") != "" {
			replies[get[string](m, "re")] = m
		}
	}
	r := replies["1"]
	if d := get[map[string]string](r, "detail"); get[string](r, "code") != "box_failed" || d["reason"] != "cancelled" || d["box"] != "b-1" {
		t.Fatal(raw(r))
	}
	if r := replies["2"]; get[string](r, "t") != "ok" {
		t.Fatal(raw(r))
	}
	if b, _ := h.f.s.State.ListedBox("b-1"); b.Phase != "stopped" || b.Reason != "" {
		t.Fatal(b)
	}
}

// Two devices start one box at once: one start, two answers.
func TestPowerTwoStarts(t *testing.T) {
	h, phone, tablet := powerDevices(t)
	c := phone()
	entered, release := held(h)
	send(t, c, map[string]any{"t": "box.start", "id": "1", "box": "b-1"})
	within(t, entered)
	send(t, tablet, map[string]any{"t": "box.start", "id": "2", "box": "b-1"})
	time.Sleep(100 * time.Millisecond) // for the second to queue
	release()
	for device, r := range []map[string]json.RawMessage{answered(t, c, "1"), answered(t, tablet, "2")} {
		if get[string](r, "t") != "ok" {
			t.Fatal(device, raw(r))
		}
	}
	if h.starts != 1 {
		t.Fatal(h.starts)
	}
}

// What went wrong on the host stays in the log.
func TestPowerHidesErrors(t *testing.T) {
	for _, tc := range []struct {
		err       error
		msg, code string
	}{
		{errors.New("sql: database is locked"), "box_failed", "box_failed"},
		{NotSetUp("the runtime folder is in use"), "the runtime folder is in use", "box_failed"},
		{boxes.Moved{Folder: "the home folder", Was: "/a", Now: "/b"},
			"this box was set up with the home folder at /a, but the hub now uses /b. To use the box, start the hub with /a again.", "box_failed"},
	} {
		got := powered("b-1", tc.err)
		if got["code"] != tc.code || got["msg"] != tc.msg || strings.Contains(string(raw(got)), "sql") ||
			!slices.Equal([]string{got["detail"].(map[string]string)["box"], got["detail"].(map[string]string)["reason"]}, []string{"b-1", "setup"}) {
			t.Fatal(got)
		}
	}
}

// A box still being made takes neither a start nor a stop.
func TestBoxPowerWhilePreparing(t *testing.T) {
	h, phone, _ := powerDevices(t)
	h.f.s.State.Box(hub.Box{Box: "b-2", Label: "two", Harnesses: []string{}, Phase: "creating"})
	c := phone()
	for id, kind := range map[string]string{"1": "box.start", "2": "box.stop"} {
		send(t, c, map[string]any{"t": kind, "id": id, "box": "b-2"})
		r := answered(t, c, id)
		if get[string](r, "code") != "box_unavailable" || get[map[string]string](r, "detail")["reason"] != "preparing" {
			t.Fatal(kind, r)
		}
	}
}

// What the host refused may name a long path: the reply carries the start of it.
func TestNotSetUpIsCut(t *testing.T) {
	short, long := NotSetUp("no"), NotSetUp(strings.Repeat("é", 600))
	if got := long.Error(); short.Error() != "no" || got != strings.Repeat("é", 256)+"…" {
		t.Fatal(short.Error(), len(got))
	}
}
