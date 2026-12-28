package boxes

import (
	"context"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// answers is how an agent of these tests begins. It accepts Initialize, and keeps
// what it was sent and what it wrote in the files $1/in and $1/out.
const answers = `
	say() { printf '{"type":"assistant","n":"%s"}\n' "$1" | tee -a "$dir/out"; }
	needed() { [ -d "$dir" ] && [ -d "/proc/$PPID" ]; } # its folder and its box
	wait() { while [ ! -e "$dir/$1" ]; do needed || exit 9; sleep .02; done; }
	dir=$1; read -r line || exit 4; printf '%s\n' "$line" >>"$dir/in"
	id=${line#*\"request_id\":\"}; id=${id%%\"*}
	printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success"}}\n' "$id" | tee -a "$dir/out"
	`

// hear records what the hub tells of agents, one line for each event.
func (f *fleet) hear() {
	note := func(a AgentRun, what string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.heard = append(f.heard, a.Box+" "+a.Agent+" "+what)
	}
	f.m.OnAgents(AgentEvents{
		Live:    func(a AgentRun, l claude.Live) { note(a, string(l.Frame)) },
		Ended:   func(a AgentRun) { note(a, "ended") },
		Changed: func(a AgentRun) { note(a, "changed") },
	})
}

func (f *fleet) told(id, agent string) (all []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, line := range f.heard {
		if what, ok := strings.CutPrefix(line, id+" "+agent+" "); ok {
			all = append(all, what)
		}
	}
	return all
}

// quiet waits until nothing more is told of an agent, and returns how much was.
func (f *fleet) quiet(id, agent string) int {
	for n := -1; ; time.Sleep(300 * time.Millisecond) {
		if was := n; was == len(f.told(id, agent)) {
			return was
		}
		n = len(f.told(id, agent))
	}
}

// agent starts one in an open box, and returns its folder.
func (f *fleet) agent(t *testing.T, id, name, script string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "TestLiveAgent")
	check(t, err)
	t.Cleanup(func() { // it may still write there
		os.WriteFile(dir+"/quit", nil, 0600)
		until(t, "its folder to go", func() bool { return os.RemoveAll(dir) == nil })
	})
	check(t, startAgent(t.Context(), f.opened(t, id), name, script, dir))
	return dir
}

func startAgent(ctx context.Context, r *router, name, script, dir string) error {
	return startScript(ctx, r, name, answers+script, dir)
}

func startScript(ctx context.Context, r *router, name, script, dir string) error {
	i := agentIntent(name, name, "")
	i.Harness, i.Operation = "claude", "create"
	_, err := r.issueStart(ctx, i, func(s *start) (client.Command, error) {
		s.Session, s.Starter, s.StockVersion, s.SnapshotPolicy = claude.LineID(s.Box, "session", name), "owner", 1, "default"
		s.Resolved = startChoices{Folder: "/work", Mode: claude.ModeNoAsk, Model: "default"}
		return client.Command{Args: []string{"/bin/sh", "-c", script, "agent", dir}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: "/"}, nil
	})
	return err
}

// run is the agent's start-up, input and exit, whether it was released, and
// how its run is shown.
func (f *fleet) run(t *testing.T, id, agent string) (got string) {
	t.Helper()
	check(t, f.db.DB.QueryRow(`SELECT p.startup||' '||p.input_state||' '||coalesce(p.exit_code,'-')||' '||p.forget_state||' '||d.disposition
		FROM box_starts s JOIN box_processes p USING(box,instance,process) JOIN box_drivers d USING(box,job) WHERE s.box=? AND s.agent=?`, id, agent).Scan(&got))
	return got
}

func liveFleet(t *testing.T, n int) *fleet {
	t.Helper()
	f := newFleet(t, n)
	f.hear()
	for _, id := range f.ids {
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	}
	return f
}

// An agent started in an open box gets its Initialize, is read while it works
// and is released when it has ended.
func TestLiveAgent(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.agent(t, id, "a", `say 1; say 2; wait go; say 3; say 4; exit 3`)
	until(t, "the first frames", func() bool { return len(f.told(id, "a")) > 3 && f.run(t, id, "a") == "ready open - kept live" })
	line, err := os.ReadFile(dir + "/in")
	check(t, err)
	if strings.Count(string(line), "\n") != 1 || !strings.Contains(string(line), `"initialize"`) {
		t.Fatalf("was sent %s", line)
	}
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	until(t, "the end", func() bool { return slices.Contains(f.told(id, "a"), "ended") })
	f.quiet(id, "a")
	if got := f.run(t, id, "a"); got != "ready closed 3 forgotten ended" && got != "ready open 3 forgotten ended" {
		t.Error("reads", got)
	}
	var frames []string
	all := f.told(id, "a")
	for i, what := range all {
		if n, ok := strings.CutPrefix(what, `{"type":"assistant","n":"`); ok {
			frames = append(frames, n[:1])
		}
		if what == "ended" && !slices.Equal(all[i:], []string{"ended", "changed"}) {
			t.Error("after its end:", all[i:])
		}
	}
	if !slices.Equal(frames, []string{"1", "2", "3", "4"}) {
		t.Error("frames", frames)
	}
}

// What's saved for an agent from elsewhere is told, and nothing else is.
func TestLiveChanged(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.agent(t, id, "a", `wait text; say hello; wait result; echo '{"type":"result","subtype":"success","is_error":false}'; wait quit`)
	until(t, "ready", func() bool { return strings.HasPrefix(f.run(t, id, "a"), "ready") })
	quiet, running := f.quiet(id, "a"), runtime.NumGoroutine()
	for range 20 {
		f.m.Wake(id)
		time.Sleep(60 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > running+5 {
		t.Errorf("%d goroutines, %d before", n, running)
	}
	if all := f.told(id, "a"); len(all) != quiet {
		t.Fatalf("told %q for nothing", all[quiet:])
	}
	// Text only streams. The end of a turn is saved for the agent.
	check(t, os.WriteFile(dir+"/text", nil, 0600))
	until(t, "the text", func() bool { return len(f.told(id, "a")) > quiet })
	if n := f.quiet(id, "a"); n != quiet+1 {
		t.Fatalf("told %q of a line of text", f.told(id, "a")[quiet:])
	}
	check(t, os.WriteFile(dir+"/result", nil, 0600))
	until(t, "the result", func() bool { return slices.Contains(f.told(id, "a")[quiet+1:], "changed") })
	for i, set := range []string{"startup='failed'", "startup='ready'", "input_state='closing'"} {
		before := len(f.told(id, "a"))
		f.exec(t, "UPDATE box_processes SET "+set)
		f.m.Wake(id)
		until(t, set, func() bool { return len(f.told(id, "a")) > before })
		if i == 2 { // a close that's owed is made
			until(t, "the close", func() bool { return f.run(t, id, "a") == "ready closed - kept live" })
		}
	}
	// Without an Initialize there's nothing to send to a closed input, nor to wake for.
	f.exec(t, "UPDATE box_processes SET last_input_id=0")
	f.quiet(id, "a")
	f.m.mu.Lock()
	wake := f.m.wakes[id]
	f.m.mu.Unlock()
	for range 100 {
		if len(wake) != 0 {
			t.Fatal("it wakes itself for nothing")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// An agent that writes nonsense before its Initialize is saved never gets one, and
// the loop doesn't try without a pause.
func TestLiveFaultFirst(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	next := 1 // its process number
	hold, err := r.readTurn(t.Context(), next)
	check(t, err)
	check(t, startScript(t.Context(), r, "a", "echo nonsense; exec cat >/dev/null", ""))
	until(t, "the nonsense", func() bool {
		list, err := r.client.Watch(t.Context(), 0, 0)
		check(t, err)
		return list.Processes[0].Number == next && list.Processes[0].Stdout.End > 0
	})
	hold() // now the loop may read it
	until(t, "the fault", func() (found bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*)>0 FROM box_stream_ranges WHERE kind='fault'").Scan(&found))
		return found
	})
	f.quiet(id, "a")
	if got := f.run(t, id, "a"); got != "waiting open - kept live" {
		t.Fatal("reads", got)
	}
	f.m.mu.Lock()
	wake := f.m.wakes[id]
	f.m.mu.Unlock()
	for range 100 {
		if len(wake) != 0 {
			t.Fatal("it wakes itself for nothing")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// An agent that exited is told of at once, but released only when nobody holds
// its output or its input any more. Neither closes the box.
func TestLiveReleaseWaits(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	dir := f.agent(t, id, "a", `wait go; wait closed & exit 3`)
	until(t, "ready", func() bool { return strings.HasPrefix(f.run(t, id, "a"), "ready") })
	before := f.quiet(id, "a")
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	until(t, "the exit", func() bool { return f.run(t, id, "a") == "ready open 3 kept live" && len(f.told(id, "a")) > before })
	f.exec(t, "UPDATE box_inputs SET outcome='pending'")
	check(t, os.WriteFile(dir+"/closed", nil, 0600))
	time.Sleep(300 * time.Millisecond)
	if got := f.run(t, id, "a"); got != "ready open 3 kept live" {
		t.Error("with a write under way it reads", got)
	}
	f.exec(t, "UPDATE box_inputs SET outcome='written'")
	until(t, "the end", func() bool {
		all := f.told(id, "a")
		return slices.Equal(all[len(all)-2:], []string{"ended", "changed"})
	})
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// The wait for news doesn't hold up other calls.
func TestLiveWaitsApart(t *testing.T) {
	f := liveFleet(t, 1)
	r := f.opened(t, f.ids[0])
	time.Sleep(200 * time.Millisecond)
	// A call that is held up takes most of a second, and half of them would be.
	// A busy computer slows one or two.
	var slow []time.Duration
	for range 10 {
		begun := time.Now()
		_, err := r.client.Watch(t.Context(), 0, 0)
		if took := time.Since(begun); took > 500*time.Millisecond {
			slow = append(slow, took)
		}
		check(t, err)
		time.Sleep(60 * time.Millisecond) // the loop waits again
	}
	if len(slow) > 3 {
		t.Error("calls were held up:", slow)
	}
}

// An agent that closed its input gets a closed input, and its neighbours carry on.
func TestLiveStoppedInput(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	f.agent(t, id, "deaf", `exec <&-; : >"$dir/shut"; wait quit`)
	good := f.agent(t, id, "good", "wait talk; say hello; wait quit")
	until(t, "both to be ready", func() bool {
		return strings.HasPrefix(f.run(t, id, "deaf"), "ready") && strings.HasPrefix(f.run(t, id, "good"), "ready")
	})
	f.prompt(t, r, "deaf", "hi")
	until(t, "the close", func() bool { return f.run(t, id, "deaf") == "ready closed - kept live" })
	check(t, os.WriteFile(good+"/talk", nil, 0600))
	until(t, "the neighbour", func() bool { return strings.Contains(strings.Join(f.told(id, "good"), ""), "hello") })
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// prompt writes one to an agent, and returns once the box took it or refused it.
func (f *fleet) prompt(t *testing.T, r *router, agent, text string) {
	t.Helper()
	var k child
	check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts WHERE agent=?", agent).Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
	hold, err := r.holdPrompt(t.Context(), k, message(agent+" "+text), []promptBlock{{"text", "", []byte(text)}})
	check(t, err)
	r.dispatchPrompt(t.Context(), hold, func(claude.Queue) (bool, error) { return true, nil })
}

// A close that's owed waits for the write under way, and cuts nothing off.
func TestLiveCloseAfterWrite(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.agent(t, id, "a", `wait go; cat >"$dir/rest"; say done`)
	until(t, "ready", func() bool { return strings.HasPrefix(f.run(t, id, "a"), "ready") })
	r, text := f.opened(t, id), strings.Repeat("x", 300<<10) // more than a pipe holds
	written := attempt(func() error { f.prompt(t, r, "a", text); return nil })
	until(t, "the write", func() (on bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_inputs WHERE outcome='pending'").Scan(&on))
		return on
	})
	f.exec(t, "UPDATE box_processes SET input_state='closing'")
	f.m.Wake(id)
	time.Sleep(300 * time.Millisecond)
	if got := f.run(t, id, "a"); got != "ready closing - kept live" {
		t.Error("during the write it reads", got)
	}
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	receive(t, written)
	until(t, "the end", func() bool { return slices.Contains(f.told(id, "a"), "ended") })
	if rest, err := os.ReadFile(dir + "/rest"); err != nil || strings.Count(string(rest), "x") < len(text) {
		t.Errorf("the agent got %d bytes (%v)", len(rest), err)
	}
}

// The hub ends, and a Start cuts off its next opening, at random moments just after
// an agent was started. Each agent still gets its Initialize.
func TestLiveCutOff(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	const agents = 40
	for n := range agents {
		f.agent(t, id, strconv.Itoa(n), "exec cat >/dev/null")
		time.Sleep(rand.N(3 * time.Millisecond))
		f.hub(t)
		time.Sleep(rand.N(20 * time.Millisecond))
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	}
	var ready, failed int
	until(t, "all to be ready", func() bool {
		check(t, f.db.DB.QueryRow(`SELECT count(*) FILTER (WHERE startup='ready'),count(*) FILTER (WHERE startup='failed')
			FROM box_processes`).Scan(&ready, &failed))
		return ready+failed == agents
	})
	if failed != 0 {
		t.Errorf("%d of %d agents failed to start", failed, agents)
	}
}

// Once the app is told that a box has stopped, nothing comes from its agents.
func TestLiveStopsFirst(t *testing.T) {
	f := newFleet(t, 1)
	id := f.ids[0]
	var stopped atomic.Bool
	event := func(AgentRun) {
		time.Sleep(3 * time.Millisecond)
		if stopped.Load() {
			t.Error("an event after the box stopped")
		}
	}
	f.m.OnAgents(AgentEvents{Changed: event, Ended: event, Live: func(a AgentRun, _ claude.Live) { event(a) }})
	f.m.OnChange(func(b hub.Box) { f.tell(b); stopped.Store(b.Phase == "stopped") })
	for n := range 15 {
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
		f.agent(t, id, strconv.Itoa(n), `while needed; do echo '{"type":"result","subtype":"success","is_error":false}'; sleep .01; done`)
		time.Sleep(rand.N(150 * time.Millisecond))
		check(t, f.m.SetRunning(t.Context(), id, f.s, false))
	}
	time.Sleep(50 * time.Millisecond)
}

// Agents that never stop writing hold up neither their neighbours nor other boxes.
func TestLiveBusy(t *testing.T) {
	f := liveFleet(t, 4)
	for _, id := range f.ids[:3] {
		f.agent(t, id, "loud", `while [ ! -e "$dir/quit" ] && needed; do say 1; say 2; say 3; say 4; say 5; say 6; done`)
	}
	until(t, "three busy boxes", func() bool { return f.m.busy.Load() == 3 })
	for _, id := range f.ids {
		f.agent(t, id, "quiet", "say hello; exec cat >/dev/null")
		// One that the busy agents hold up is never heard.
		within(t, time.Minute, "the quiet one", func() bool { return strings.Contains(strings.Join(f.told(id, "quiet"), ""), "hello") })
	}
	f.m.Bar()
	f.m.Close()
	if n := f.m.busy.Load(); n != 0 {
		t.Errorf("%d busy boxes at the end", n)
	}
}
