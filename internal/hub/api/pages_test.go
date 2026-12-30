package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/coder/websocket"
)

// boxAgent is one with the longest folder, of what takes six bytes each to
// encode (api.md §2.9).
func boxAgent(box string, i int, ended bool) hub.Agent {
	a := hub.Agent{M: "box:" + box, Term: fmt.Sprintf("a-%016x-0123456789abcdef", i), Kind: "claude", HarnessName: "Claude Code",
		Name: strings.Repeat("n", 40), Cwd: strings.Repeat("<", 256), Status: "idle", Box: &hub.BoxRef{Box: box, Agent: fmt.Sprint("a-", i)},
		Driver: &hub.Driver{State: "ready"}}
	if ended {
		a.Driver = &hub.Driver{State: "stopped"}
	}
	return a
}

// listed is a list of every sort of record: agents in boxes,
// ended or not, with questions of 3 KiB and names of every length.
func listed(n int) state.Snapshot {
	s := state.Snapshot{T: "agents.snapshot", Epoch: "e", V: 7,
		ApprovalDefaults: []hub.ApprovalDefault{{}}, Machines: []hub.Machine{{M: "local", Label: "here"}}}
	for i := range 40 {
		s.Boxes = append(s.Boxes, hub.Box{Box: fmt.Sprintf("b-%016x", i), Label: strings.Repeat("l", 64), Harnesses: []string{"claude"}, Phase: "running"})
	}
	for i := range n {
		var a hub.Agent
		switch i % 4 {
		case 0:
			a = boxAgent(s.Boxes[i%40].Box, i, false)
			a.Questions = []hub.BoxQuestion{{Kind: "ask", Parts: []hub.QuestionPart{{Question: strings.Repeat("q", 3<<10)}}}}
		case 1:
			a = boxAgent(s.Boxes[i%40].Box, i, true)
		case 2:
			a = boxAgent(s.Boxes[i%40].Box, i, false)
			a.Name = strings.Repeat("n", i%97)
		case 3:
			a = boxAgent(s.Boxes[i%40].Box, i, true)
			a.Outcome = "unknown"
		}
		s.Agents = append(s.Agents, a)
	}
	return s
}

func TestPages(t *testing.T) {
	for _, n := range []int{0, 1, 40, 41, 977, 5000} {
		s := listed(n)
		last := func(a hub.Agent) bool { return a.Driver.Ended() && a.Outcome == "" }
		// Those that haven't ended or left a turn unknown, in the order they came, then the rest.
		var want []hub.Agent
		for _, ended := range []bool{false, true} {
			for _, a := range s.Agents {
				if last(a) == ended {
					want = append(want, a)
				}
			}
		}
		out := pages(s)
		var got state.Snapshot
		bytes := 0
		for i, p := range out {
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			bytes += len(b)
			if len(b) > 64<<10 {
				t.Fatal("page", i, "of", n, "agents is", len(b), "bytes")
			}
			if p.Epoch != "e" || p.V != 7 || p.More != (i < len(out)-1) || (p.T == "agents.snapshot") != (i == 0) || (p.ApprovalDefaults != nil) != (i == 0) {
				t.Fatalf("page %d of %d: %s", i, len(out), b[:min(len(b), 200)])
			}
			got.Machines = append(got.Machines, p.Machines...)
			got.Boxes = append(got.Boxes, p.Boxes...)
			got.Agents = append(got.Agents, p.Agents...)
		}
		if string(raw(got.Machines)) != string(raw(s.Machines)) || string(raw(got.Boxes)) != string(raw(s.Boxes)) {
			t.Fatal("machines or boxes lost, repeated or out of order")
		}
		if len(got.Agents) != len(want) || len(want) > 0 && string(raw(got.Agents)) != string(raw(want)) {
			t.Fatal("agents lost, repeated or out of order:", len(got.Agents), "of", len(want))
		}
		if most := bytes/(60<<10) + 1; len(out) > most {
			t.Fatal(len(out), "pages for", bytes, "bytes")
		}
	}
	// A record too big for a page has one to itself, and the socket still takes it.
	s := listed(9)
	s.Agents[4].Title = strings.Repeat("t", 80<<10)
	s.Agents[4].Driver = nil
	big := s.Agents[4].Term
	found := 0
	for _, p := range pages(s) {
		if i := slices.IndexFunc(p.Agents, func(a hub.Agent) bool { return a.Term == big }); i >= 0 {
			found++
			if len(p.Agents) != 1 || len(p.Boxes) != 0 || len(raw(p)) > 128<<10 || !newOutbound(nil).push(p, 1) {
				t.Fatal("the big record shares its page, or the socket refuses it", len(p.Agents), len(raw(p)))
			}
		}
	}
	if found != 1 {
		t.Fatal("the big record came", found, "times")
	}
}

// longList gives the hub a list of some 10 MiB, more than the outbound queue and
// the socket's buffers hold between them, and returns the agents' IDs.
func longList(t *testing.T, f *apiFixture) map[string]bool {
	t.Helper()
	want := map[string]bool{}
	f.s.State.Box(hub.Box{Box: "host", Kind: "host", Phase: "running"})
	change(t, f, "idle")
	want[boxAgent("host", 5001, false).Term] = true
	for b := range 2 {
		box := fmt.Sprint("b-", b)
		f.s.State.Box(hub.Box{Box: box, Label: box, Harnesses: []string{}, Phase: "running"})
		agents := []hub.Agent{}
		for i := range 2500 {
			a := boxAgent(box, b*10000+i, i%2 == 0)
			agents, want[a.Term] = append(agents, a), true
		}
		f.s.State.BoxAgents(box, agents)
	}
	return want
}

// app collects a list as the web app does (web/client/session.ts).
type app struct {
	c      *websocket.Conn
	v      int
	agents map[string]bool
	pages  int // of the list being collected
}

// read takes the next message about the list, and says which it was.
func (a *app) read(t *testing.T) string {
	t.Helper()
	for {
		m := read(t, a.c)
		switch typ := get[string](m, "t"); typ {
		case "agents.snapshot", "agents.page":
			if typ == "agents.snapshot" {
				a.v, a.agents, a.pages = get[int](m, "v"), map[string]bool{}, 0
			} else if get[int](m, "v") != a.v {
				t.Fatal("a page of another list")
			}
			a.pages++
			for _, got := range get[[]hub.Agent](m, "agents") {
				if a.agents[got.Term] {
					t.Fatal("twice:", got.Term)
				}
				a.agents[got.Term] = true
			}
			if get[bool](m, "more") {
				return "page"
			}
			return "last"
		case "agents.delta":
			return fmt.Sprint("delta ", get[int](m, "v"))
		}
	}
}

func (a *app) whole(t *testing.T, want map[string]bool) {
	t.Helper()
	for got := a.read(t); got != "last"; got = a.read(t) {
		if got != "page" {
			t.Fatal("between the pages:", got)
		}
	}
	if len(a.agents) != len(want) {
		t.Fatal(len(a.agents), "agents of", len(want))
	}
}

// A list far over the outbound queue's limit arrives whole, and what changes
// while it does follows its last page.
func TestLongListArrives(t *testing.T) {
	f := newAPI(t)
	want := longList(t, f)
	a := &app{c: connect(t, f, websocket.CompressionDisabled)}
	a.c.SetReadLimit(128 << 10)
	send(t, a.c, map[string]any{"t": "resume", "id": "r"})
	if got := a.read(t); got != "page" {
		t.Fatal(got)
	}
	change(t, f, "working")
	time.Sleep(500 * time.Millisecond) // several turns of the publisher
	v := a.v
	a.whole(t, want)
	if got := a.read(t); got != fmt.Sprint("delta ", v+1) {
		t.Fatal("after the last page:", got)
	}
	if a.pages < 100 {
		t.Fatal("the list was to be long:", a.pages, "pages")
	}
}

// A resume while a list arrives drops the pages not yet queued. One that names
// nothing gets the whole list again; one that names where the app still is gets
// what it lacks from there, not from the list it never got.
func TestResumeAmongPages(t *testing.T) {
	f := newAPI(t)
	want := longList(t, f)
	a := &app{c: connect(t, f, websocket.CompressionDisabled)}
	a.c.SetReadLimit(128 << 10)
	before := f.s.State.Catchup("", 0)[0].(state.Snapshot).V
	change(t, f, "working")
	ask := func(id string, agents any) {
		t.Helper()
		m := map[string]any{"t": "resume", "id": id}
		if agents != nil {
			m["agents"] = agents
		}
		send(t, a.c, m)
	}
	ask("1", nil)
	a.read(t)
	ask("2", nil)
	dropped := 0
	for first := a.v; ; {
		if got := a.read(t); got == "last" {
			t.Fatal("the first list was finished")
		}
		if a.pages == 1 { // the second list's snapshot
			if a.v != first {
				t.Fatal("v", a.v, first)
			}
			break
		}
		dropped = a.pages
	}
	a.whole(t, want)
	if dropped >= a.pages-1 {
		t.Fatal("every page of the first list was sent:", dropped, a.pages)
	}

	ask("3", nil)
	a.read(t)
	ask("4", map[string]any{"epoch": f.s.State.Epoch, "v": before})
	for {
		got := a.read(t)
		if got == "page" {
			continue
		}
		if got != fmt.Sprint("delta ", before+1) {
			t.Fatal("after dropping the list:", got)
		}
		break
	}
}

// A change too big for one delta would close the socket, and again at every new
// connection that was owed it. The list goes instead, in pages.
func TestBigChangeSendsTheList(t *testing.T) {
	f := newAPI(t)
	box := hub.Box{Box: "b-0", Harnesses: []string{}, Phase: "running"}
	f.s.State.Box(box)
	agents, want := []hub.Agent{}, map[string]bool{}
	for i := range 500 {
		a := boxAgent("b-0", i, false)
		agents, want[a.Term] = append(agents, a), true
	}
	f.s.State.BoxAgents("b-0", agents)
	open := func(resume map[string]any) *app {
		a := &app{c: connect(t, f, websocket.CompressionDisabled)}
		a.c.SetReadLimit(128 << 10)
		send(t, a.c, resume)
		return a
	}
	a := open(map[string]any{"t": "resume", "id": "r"})
	a.whole(t, want)
	old := a.v

	box.Phase = "stopped"
	f.s.State.Box(box) // lost: every agent goes stale
	a.whole(t, want)
	if a.v != old+1 || a.pages < 2 {
		t.Fatal("v", a.v, "after", old, "in", a.pages, "pages")
	}
	b := open(map[string]any{"t": "resume", "id": "r", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": old}})
	b.whole(t, want)
}

// An app that comes back owed more deltas than the list is long gets the list.
func TestResumeOwedMoreThanTheList(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-0", Harnesses: []string{}, Phase: "running"})
	agents := []hub.Agent{}
	for i := range 100 {
		agents = append(agents, boxAgent("b-0", i, false))
	}
	f.s.State.BoxAgents("b-0", agents[:30])
	f.s.State.BoxAgents("b-0", agents[:60])
	f.s.State.BoxAgents("b-0", agents[:90])
	f.s.State.BoxAgents("b-0", agents)
	v := f.s.State.Catchup("", 0)[0].(state.Snapshot).V
	for range 120 {
		agents[0].Since++
		f.s.State.BoxAgents("b-0", agents)
	}
	c := connect(t, f, websocket.CompressionDisabled)
	c.SetReadLimit(128 << 10)
	send(t, c, map[string]any{"t": "resume", "id": "r", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": v}})
	if m := read(t, c); get[string](m, "t") != "agents.snapshot" {
		t.Fatal(get[string](m, "t"))
	}
}
