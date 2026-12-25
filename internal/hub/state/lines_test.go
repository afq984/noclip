package state_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
)

const lineBox = "b-0123456789abcdef"

func lineAgent(n int, status string) hub.Agent {
	term := fmt.Sprintf("a-0123456789ab-%016x", n)
	return hub.Agent{M: "box:" + lineBox, Term: term, Status: status,
		Box: &hub.BoxRef{Box: lineBox, Agent: term}, Driver: &hub.Driver{State: "live", Run: "j"}}
}

// phone follows a registry as an app does.
type phone struct {
	r     *state.Registry
	epoch string
	v     int64
}

func newPhone(t *testing.T, r *state.Registry, agents ...hub.Agent) *phone {
	r.Box(hub.Box{Box: lineBox, Harnesses: []string{}, Phase: "running"})
	r.BoxAgents(lineBox, agents)
	at := r.Catchup("", 0)[0].(state.Snapshot)
	return &phone{r, at.Epoch, at.V}
}

// news is what has come since it last looked: a word for each agent sent, and
// how many bytes it all was.
func (p *phone) news(t *testing.T) (got []string, size int) {
	t.Helper()
	for _, m := range p.r.Catchup(p.epoch, p.v) {
		d := m.(state.Delta)
		p.v = d.V
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		size += len(data)
		for _, a := range d.Upsert {
			got = append(got, "agent "+a.Status+" "+string(a.Line2))
		}
		for _, l := range d.Lines {
			got = append(got, "line "+string(l.Line2))
		}
	}
	return got, size
}

// A line is the tool in use while the agent works, else the start of its last
// text. A new line alone goes by itself, in a while; with the agent, at once.
func TestLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := state.New(hubtest.Store(t))
		a := lineAgent(1, "working")
		p := newPhone(t, r, a)
		want := func(when string, lines ...string) {
			t.Helper()
			if got, _ := p.news(t); strings.Join(got, "\n") != strings.Join(lines, "\n") {
				t.Errorf("%s: %q, want %q", when, got, lines)
			}
		}
		doing := func(step, reply string, done bool) { r.Doing(lineBox, a.Term, "j", step, reply, done) }
		doing("", "Let me look.\x1b[1m", false)
		doing("Edit docs/start.md", "", false)
		want("at once")
		time.Sleep(5 * time.Second)
		synctest.Wait()
		want("in a while", `line {"src":"step","text":"Edit docs/start.md"}`)
		doing("Edit docs/start.md", "", false)
		time.Sleep(time.Minute)
		want("the same again")

		// The turn ends: its last text stays.
		doing("", "Done.\t\u202eyes\nmore", false)
		doing("", "", true)
		a.Status = "idle"
		r.BoxAgents(lineBox, []hub.Agent{a})
		const last = `{"src":"reply","text":"Done. \\u202eyes"}`
		want("with the agent", "agent idle "+last)
		time.Sleep(time.Minute)
		want("and not again")
		if at := r.Catchup("", 0)[0].(state.Snapshot); string(at.Agents[0].Line2) != last {
			t.Errorf("a new app gets %s", at.Agents[0].Line2)
		}

		// It's gone once the agent goes on with an empty conversation.
		a.Conv = &hub.Conv{Key: "claude/one"}
		r.BoxAgents(lineBox, []hub.Agent{a})
		want("the same conversation", "agent idle "+last)
		a.Conv = &hub.Conv{Key: "claude/another"}
		r.BoxAgents(lineBox, []hub.Agent{a})
		want("another conversation", "agent idle ")
		doing("", "Done.", false)
		time.Sleep(time.Minute)
		p.news(t)

		// One that goes takes its line along.
		r.BoxAgents(lineBox, nil)
		r.BoxAgents(lineBox, []hub.Agent{a})
		p.news(t)
		if at := r.Catchup("", 0)[0].(state.Snapshot); at.Agents[0].Line2 != nil {
			t.Errorf("after it was removed: %s", at.Agents[0].Line2)
		}
	})
}

const ordinary = "Running the tests of the package once more, with a longer timeout"

// A step is never shown once its run or its turn is over, whatever said so, and
// what was written stays in a later turn only while that turn may be the same.
func TestLinesOldStep(t *testing.T) {
	for name, c := range map[string]struct {
		over func(*state.Registry, *hub.Agent)
		line string
	}{
		"stopped, then resumed": {func(r *state.Registry, a *hub.Agent) {
			a.Status, a.Driver = "unknown", &hub.Driver{State: "stopped", Run: "j"}
			r.BoxAgents(lineBox, []hub.Agent{*a})
			a.Status, a.Driver = "working", &hub.Driver{State: "live", Run: "k"}
		}, ""},
		"a new run": {func(_ *state.Registry, a *hub.Agent) { a.Driver = &hub.Driver{State: "live", Run: "k"} }, ""},
		"the box closed": {func(r *state.Registry, _ *hub.Agent) {
			r.Box(hub.Box{Box: lineBox, Harnesses: []string{}, Phase: "running", Router: "recovering"})
			r.Box(hub.Box{Box: lineBox, Harnesses: []string{}, Phase: "running"})
		}, `{"src":"reply","text":"On it."}`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := state.New(hubtest.Store(t))
				a := lineAgent(1, "working")
				newPhone(t, r, a)
				r.Doing(lineBox, a.Term, "j", "", "On it.", false)
				r.Doing(lineBox, a.Term, "j", "rm -r build", "", false)
				time.Sleep(5 * time.Second)
				synctest.Wait()
				c.over(r, &a)
				r.BoxAgents(lineBox, []hub.Agent{a})
				time.Sleep(time.Minute)
				if got := string(r.Catchup("", 0)[0].(state.Snapshot).Agents[0].Line2); got != c.line {
					t.Error(got)
				}
			})
		})
	}
}

// A new turn shows nothing until it has brought something, also in the same
// words as the last.
func TestLinesNewTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := state.New(hubtest.Store(t))
		a := lineAgent(1, "working")
		p := newPhone(t, r, a)
		const last = `{"src":"reply","text":"All done."}`
		listed := func(when, status, line string) {
			t.Helper()
			a.Status = status
			r.BoxAgents(lineBox, []hub.Agent{a})
			if got, _ := p.news(t); strings.Join(got, "\n") != "agent "+status+" "+line {
				t.Errorf("%s: %q", when, got)
			}
		}
		r.Doing(lineBox, a.Term, "j", "", "All done.", false)
		r.Doing(lineBox, a.Term, "j", "", "", true)
		listed("idle", "idle", last)
		listed("the next turn", "working", "")
		time.Sleep(time.Minute)
		synctest.Wait()
		p.news(t)
		r.Doing(lineBox, a.Term, "j", "", "All done.", false)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got, _ := p.news(t); strings.Join(got, "\n") != "line "+last {
			t.Errorf("said again: %q", got)
		}
		// With the last turn's result and the next turn's start both unrecorded,
		// as when a message waited for it.
		r.Doing(lineBox, a.Term, "j", "", "", true)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got, _ := p.news(t); strings.Join(got, "\n") != "line " {
			t.Errorf("after the result: %q", got)
		}
	})
}

// A lone carriage return ends a line, too.
func TestLinesReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := state.New(hubtest.Store(t))
		a := lineAgent(1, "idle")
		newPhone(t, r, a)
		r.Doing(lineBox, a.Term, "j", "", "one\rtwo", false)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := string(r.Catchup("", 0)[0].(state.Snapshot).Agents[0].Line2); got != `{"src":"reply","text":"one"}` {
			t.Error(got)
		}
	})
}

// Live traffic ranks first: what 50 agents that write without a pause cost a
// phone in a minute, and that idle ones cost nothing.
func TestLinesBytes(t *testing.T) {
	for name, c := range map[string]struct {
		text  string
		turns bool // once a second one's background work changes, so all are read
		bound int
	}{
		"ordinary lines": {ordinary, false, 110_000},
		"the longest":    {strings.Repeat("<", 4000), false, 220_000},
		"one changes":    {ordinary, true, 160_000},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := state.New(hubtest.Store(t))
				var agents []hub.Agent
				for n := range 50 {
					agents = append(agents, lineAgent(n, "working"))
				}
				p := newPhone(t, r, agents...)
				for n := range 600 { // each writes ten times a second
					for _, a := range agents {
						r.Doing(lineBox, a.Term, "j", "", fmt.Sprint(n, " ", c.text), false)
					}
					if c.turns && n%10 == 0 {
						one := &agents[n/10%len(agents)]
						one.Background = &hub.BoxBackground{Commands: 1 + n/len(agents)/10%2}
						r.BoxAgents(lineBox, slices.Clone(agents))
					}
					time.Sleep(100 * time.Millisecond)
				}
				synctest.Wait()
				got, size := p.news(t)
				t.Logf("%d lines, %d B in a minute", len(got), size)
				if len(got) < 500 || len(got) > 660 || size > c.bound {
					t.Errorf("%d lines, %d B in a minute, want at most %d B", len(got), size, c.bound)
				}
				time.Sleep(10 * time.Second) // the last ones
				synctest.Wait()
				p.news(t)
				time.Sleep(time.Hour)
				if got, size := p.news(t); size != 0 {
					t.Errorf("idle: %d B, %q", size, got)
				}
			})
		})
	}
}
