package boxes

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// told records each box the manager tells the hub of, as label-free states.
type told struct{ boxes []hub.Box }

func (l *told) take() (states []string) {
	for _, b := range l.boxes {
		states = append(states, fmt.Sprintf("%s %s %s", b.Phase, b.Router, b.Reason))
	}
	l.boxes = nil
	return states
}

func wantTold(t *testing.T, l *told, want ...string) {
	t.Helper()
	if got := l.take(); !slices.Equal(got, want) {
		t.Fatalf("told %q, want %q", got, want)
	}
}

// A creation is told as soon as it is recorded, then as it ends.
func TestChangedCreate(t *testing.T) {
	m, _ := manager(t)
	var log told
	m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	root := m.runtime
	s := Setup{Home: root, ConfigHome: root, DataHome: root, RuntimeDir: root, Settings: settings("v1")}
	fail := errors.New("broken")
	var prepare, publish error
	s.Prepare = func(context.Context, string, []string, SaveFolder) ([]string, error) {
		wantTold(t, &log, "creating  ") // before the home is made
		return nil, prepare
	}
	s.Publish = func(string, launch.Settings, bool) error { return publish }
	create := func(key string) Creation {
		out, _ := m.Create(t.Context(), CreateRequest{Device: "d", Key: key, Label: "work"}, s)
		return out
	}

	create("done")
	wantTold(t, &log, "stopped  ")
	create("done") // never started, so it is published again
	wantTold(t, &log, "stopped  ")

	prepare = fail
	half := create("half")
	wantTold(t, &log, "creating  incomplete")
	create("half")
	wantTold(t, &log, "creating  incomplete")

	prepare, publish = nil, fail
	pending := create("pending")
	wantTold(t, &log, "stopped  pending_install")
	publish = nil
	create("pending")
	wantTold(t, &log, "stopped  ")
	if half.Failure() != "incomplete" || pending.Failure() != "pending_install" {
		t.Fatal(half, pending)
	}
}

// A start and a stop are told on the way and at their end. One that never got
// the box's lock tells nothing.
func TestChangedStartStop(t *testing.T) {
	u := testUnit(t)
	var log told
	u.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	u.up(t, "one", 1)
	// Until a router takes work, a running box is recovering.
	wantTold(t, &log, "starting  ", "running recovering ")
	check(t, u.set(t.Context(), false))
	wantTold(t, &log, "stopping  ", "stopped  ")

	gone, cancel := context.WithCancel(t.Context())
	cancel()
	refused(t, "a canceled start", u.set(gone, true))
	wantTold(t, &log)
}

// A start that hits its time limit still tells the box's true state.
func TestChangedTimeLimit(t *testing.T) {
	u := testUnit(t)
	var log told
	u.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	// The unit starts and nothing ever listens.
	short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	refused(t, "a start with no box", u.set(short, true))
	wantTold(t, &log, "starting  ", "starting  start_unconfirmed")
}

// What the last attempt found is kept until another says otherwise, and the
// router's state is worked out here.
func TestChangedKeepsAndWorksOut(t *testing.T) {
	m, f := manager(t)
	var log told
	m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	b := f.live(t, "one")

	m.changed(b.ID, nil)
	m.changed(b.ID, &found{Reason: "check_failed"})
	m.changed(b.ID, nil)
	wantTold(t, &log, "running recovering ", "running recovering check_failed", "running recovering check_failed")

	open := &router{ctx: t.Context(), client: client.New("", "")}
	m.routers[b.ID] = open
	m.changed(b.ID, nil)
	open.recovering = make(chan struct{})
	m.changed(b.ID, nil)
	open.recovering = nil
	m.changed(b.ID, &found{Reason: "incompatible"})
	m.changed(b.ID, &found{})
	delete(m.routers, b.ID) // it is no router Close could stop
	wantTold(t, &log, "running  check_failed", "running recovering check_failed", "running restart incompatible", "running  ")

	f.exec(t, "DELETE FROM box_instances WHERE box=?", b.ID)
	m.changed(b.ID, nil)
	wantTold(t, &log, "running  closed")

	m.cancel() // shutting down
	m.changed(b.ID, nil)
	wantTold(t, &log)
}

// Two changes to one box at the same moment end with the newer one told last.
func TestChangedNewestLast(t *testing.T) {
	m, f := manager(t)
	b := f.stopped(t)
	var labels []string
	first, release := make(chan struct{}), make(chan struct{})
	calls := make(chan struct{}, 2)
	m.OnChange(func(v hub.Box) {
		calls <- struct{}{}
		if len(calls) == 1 {
			close(first)
			<-release // the older one is slow to be told
		}
		labels = append(labels, v.Label)
	})
	older := attempt(func() error { m.changed(b.ID, nil); return nil })
	receive(t, first)
	f.exec(t, "UPDATE boxes SET label='newer' WHERE id=?", b.ID)
	newer := attempt(func() error { m.changed(b.ID, nil); return nil })
	select {
	case <-newer:
		t.Fatal("the newer change overtook the older one")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	receive(t, older)
	receive(t, newer)
	if !slices.Equal(labels, []string{"label", "newer"}) {
		t.Fatal(labels)
	}
}

// A start or a stop that works clears what an earlier attempt found. Stopping a
// box that never started looks at nothing, so it clears nothing.
func TestChangedSuccessClears(t *testing.T) {
	u := testUnit(t)
	var log told
	u.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })

	u.m.changed(u.id, &found{Reason: "pending_install"})
	check(t, u.set(t.Context(), false))
	wantTold(t, &log, "stopped  pending_install", "stopped  pending_install")

	u.m.changed(u.id, &found{Reason: "start_unconfirmed"})
	log.take()
	u.up(t, "one", 1)
	wantTold(t, &log, "starting  ", "running recovering ")

	// An attempt that fails keeps the reason.
	u.state("up", errors.New("no user manager"))
	refused(t, "stop", u.set(t.Context(), false))
	u.m.changed(u.id, &found{Reason: "stop_unconfirmed"})
	log.take()
	u.state("", nil)
	check(t, u.set(t.Context(), false))
	wantTold(t, &log, "stopping  ", "stopped  ")
}

// A start of a running box shows that it answers. An agent that keeps it closed
// still does.
func TestChangedStartRunning(t *testing.T) {
	u := testUnit(t)
	u.up(t, "one", 1)
	u.restart(t)
	var last hub.Box
	u.m.OnChange(func(b hub.Box) { last = b })
	for reason, want := range map[string]string{"stalled": "stalled", "recovery_failed": "recovery_failed", "check_failed": "", "incompatible": ""} {
		u.m.drop(u.id)
		u.m.changed(u.id, &found{Reason: reason, Agent: firstLine})
		u.up(t, "one", 1)
		agent := firstLine
		if want == "" {
			agent = ""
		}
		if last.Reason != want || last.Agent != agent || last.Router != "recovering" {
			t.Errorf("%s: told %+v", reason, last)
		}
	}
}

// Repeating a creation that never gets as far as publishing says nothing new
// about an installed box.
func TestChangedCreateAgain(t *testing.T) {
	u := testUnit(t)
	var log told
	u.m.OnChange(func(b hub.Box) { log.boxes = append(log.boxes, b) })
	moved := u.s
	moved.Home += "/moved"
	_, err := u.m.Create(t.Context(), creation(), moved)
	if err == nil {
		t.Fatal("created from moved folders")
	}
	wantTold(t, &log, "stopped  ")
}

// A box whose settings are saved between two reads of it is not closed.
func TestChangedWhileConfigured(t *testing.T) {
	m, f := manager(t)
	b := f.stopped(t)
	var closed int
	m.OnChange(func(v hub.Box) {
		if v.Reason == "closed" {
			closed++
		}
	})
	done := attempt(func() error {
		for range 300 {
			next, err := f.load(t.Context(), b.ID)
			if err == nil {
				err = f.configure(t.Context(), next, settings("v2"))
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	for {
		select {
		case err := <-done:
			check(t, err)
			if closed != 0 {
				t.Fatal("told closed", closed, "times")
			}
			return
		default:
			m.changed(b.ID, nil)
		}
	}
}

// A box without a list of models offers the latest of all, so it's told of when that
// is another one, and only then. One with its own list isn't.
func TestModelsChanged(t *testing.T) {
	m, f := manager(t)
	var told []string
	names := map[string]string{}
	m.OnChange(func(b hub.Box) {
		told = append(told, fmt.Sprint(names[b.Box], b.Models)) // which an app from before ModelsOf reads
		if !reflect.DeepEqual(b.Models, b.ModelsOf["claude"]) {
			t.Error("one app has", b.Models, "and another", b.ModelsOf["claude"])
		}
	})
	id := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d"} {
		b, _, err := f.create(t.Context(), CreateRequest{"device", name, name, []string{"claude"}, nil, nil}, paths)
		check(t, err)
		id[name], names[b.ID] = b.ID, name
	}
	list := func(name, model string, at int) {
		f.exec(t, "INSERT OR REPLACE INTO run_starts(box,job,at) VALUES(?,'j',?)", id[name], at)
		f.exec(t, `INSERT OR REPLACE INTO agent_models(box,agent,job,list,model,effort,since,due,message)
			VALUES(?1,'a','j',CASE ?2 WHEN '' THEN '[]' ELSE json_array(json_object('value',?2,'name',?2)) END,'','',0,0,0)`, id[name], model)
	}
	is := func(name string, want ...string) {
		t.Helper()
		told = nil
		m.modelsChanged(id[name])
		slices.Sort(told)
		if !slices.Equal(told, want) {
			t.Errorf("told %q, want %q", told, want)
		}
	}
	is("a", "a[]")
	list("d", "", 9)
	list("a", "big", 1)
	is("a", "a[{big big  [] }]", "b[{big big  [] }]", "c[{big big  [] }]", "d[{big big  [] }]")
	is("a", "a[{big big  [] }]")
	list("b", "small", 2)
	is("b", "b[{small small  [] }]", "c[{small small  [] }]", "d[{small small  [] }]")
	list("a", "older", 1)
	is("a", "a[{older older  [] }]")
}
