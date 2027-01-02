package boxes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/testbin"
)

func (f *talkers) saved(t *testing.T) string {
	t.Helper()
	return fmt.Sprint(count(t, f.db, "box_drivers"), count(t, f.db, "box_sends"))
}

// command runs noclip-api with the environment that the hub gave a run, as a
// child of the agent has it.
func (f *talkers) command(t *testing.T, who StartedAgent, text string, args ...string) (code int, out, errs string) {
	t.Helper()
	var env []string
	until(t, "an environment", func() bool {
		files, _ := filepath.Glob(f.said + "/*.env")
		for _, file := range files {
			if b, err := os.ReadFile(file); err == nil && bytes.Contains(b, []byte(msgwire.TokenEnv+"="+who.Run+".")) {
				env = strings.Split(strings.TrimSpace(string(b)), "\n")
				return true
			}
		}
		return false
	})
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(testbin.RequireBinary(t, "NOCLIP_MSG_BIN"), args...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, strings.NewReader(text), &stdout, &stderr
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

// Agents on the host start others and write to them with the real command. Each
// reaches those it started and its starter, and no one else.
func TestMessagesBetweenAgents(t *testing.T) {
	f := newTalkers(t)
	run := func(who StartedAgent, want int, in, text string, args ...string) string {
		t.Helper()
		before := f.saved(t)
		code, out, errs := f.command(t, who, text, args...)
		if code != want || !strings.Contains(out+errs, in) {
			t.Fatalf("%q: exit %d, %q, %q", args, code, out, errs)
		}
		if after := f.saved(t); (after != before) != (code == 0 && args[0] != "list" && args[0] != "models") {
			t.Fatalf("%q: %s saved, and %s before", args, after, before)
		}
		return out
	}
	start := func(who StartedAgent, name string) StartedAgent {
		t.Helper()
		out := run(who, 0, "Started "+name+" (", "Look at it.", "start", "--name", name)
		_, id, _ := strings.Cut(out, "(")
		id, _, _ = strings.Cut(id, ")")
		return f.up(t, launch.HostID, id)
	}
	boss, other := f.owner(t, launch.HostID, "coordinator"), f.owner(t, launch.HostID, "other")
	run(boss, 0, "You haven't started any agent.", "", "list")
	helper := start(boss, "helper")
	inner := start(helper, "inner")

	run(boss, 0, "Saved for helper.", "news", "send", helper.Agent)
	run(helper, 0, "Saved for coordinator.", "done", "send", "starter")
	run(helper, 0, "Saved for coordinator.", "done", "send", boss.Agent)
	run(boss, 1, "The user started you", "news", "send", "starter")
	run(inner, 1, "You can write to agents you started", "news", "send", "owner")
	for _, to := range []string{inner.Agent, other.Agent, boss.Agent, "owner", "a-000000000000-00000000", "x y"} {
		run(boss, 1, "You can write to agents you started", "news", "send", to)
	}
	run(inner, 1, "You can write to agents you started", "news", "send", boss.Agent)
	f.exec(t, `INSERT INTO harness_lists VALUES('claude','[{"value":"big","name":"Big 1.0","efforts":["low","high"]}]',0),('codex','[{"value":"vast-3","name":"Vast 3.0","efforts":["low","high"],"usual":"low"}]',0)`)
	run(boss, 0, "claude (Claude Code)\n  big  Big 1.0  efforts: low, high\n", "", "models")
	modelsOut := run(boss, 0, `"defaultEffort":"low"`, "", "models", "--json")
	var modelsGot struct {
		Harnesses []msgwire.Harness `json:"harnesses"`
	}
	check(t, json.Unmarshal([]byte(modelsOut), &modelsGot))
	if len(modelsGot.Harnesses) == 0 || modelsGot.Harnesses[0].Harness != "claude" || modelsGot.Harnesses[0].Models[0].Value != "big" {
		t.Fatalf("models --json: %+v", modelsGot)
	}
	run(boss, 1, "can't be used", "news", "start", "--name", "x", "--model", "none")
	run(boss, 1, "can't be used", "news", "start", "--name", "x", "--model", "big", "--effort", "bogus")
	out := run(boss, 0, "Started focused (", "Look at it.", "start", "--name", "focused", "--model", "big", "--effort", "high")
	_, focusedID, _ := strings.Cut(out, "(")
	focusedID, _, _ = strings.Cut(focusedID, ")")
	var savedEffort string
	check(t, f.db.DB.QueryRow("SELECT value FROM agent_choices WHERE box=? AND agent=? AND kind='effort' AND request=0", launch.HostID, focusedID).Scan(&savedEffort))
	if savedEffort != "high" {
		t.Fatalf("saved effort %q, want high", savedEffort)
	}
	focused := f.up(t, launch.HostID, focusedID)
	f.exec(t, `INSERT OR REPLACE INTO agent_models(box,agent,job,list,model,effort,since,due,message) VALUES(?,?,?,'[{"value":"big","name":"Big 1.0","efforts":["low","high"]}]','big','high',1,0,0)`,
		launch.HostID, focused.Agent, focused.Run)

	second := start(boss, "second")
	if got, want := run(boss, 0, "", "", "list"), fmt.Sprintf("%s  second  idle\n%s  focused  idle\n%s  helper  idle\n", second.Agent, focused.Agent, helper.Agent); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	listOut := run(boss, 0, `"harness":"claude"`, "", "list", "--json")
	var listGot struct {
		Agents []struct {
			Agent, Name, Harness, State, Model, Effort string
		} `json:"agents"`
	}
	check(t, json.Unmarshal([]byte(listOut), &listGot))
	if len(listGot.Agents) != 3 || listGot.Agents[1].Agent != focused.Agent || listGot.Agents[1].Harness != "claude" ||
		listGot.Agents[1].State != "idle" || listGot.Agents[1].Model != "Big 1.0" || listGot.Agents[1].Effort != "high" {
		t.Fatalf("list --json: %+v", listGot)
	}
	f.stop(t, second)
	run(boss, 0, second.Agent+"  second  exited\n", "", "list")
	run(boss, 1, "isn't running", "news", "send", second.Agent)
	run(second, 1, "doesn't know this run", "news", "send", "starter")

	// A resumed agent is still the one its starter started.
	second = f.resume(t, second)
	run(second, 0, "Saved for coordinator.", "back", "send", "starter")
	run(boss, 0, "Saved for second.", "go on", "send", second.Agent)

	// The hub that comes next serves the same runs.
	f.hub(t)
	run(helper, 0, "Saved for coordinator.", "still here", "send", "starter")
}

// An agent in a box starts others in that box, never on the host.
func TestMessagesInBox(t *testing.T) {
	f := newTalkers(t)
	boxed, host := f.owner(t, f.made, "boxed"), f.owner(t, launch.HostID, "host")
	start := msgwire.Request{Op: "start", Key: "k", Name: "x", Text: "hello"}
	before := f.saved(t)
	for box, who := range map[string]StartedAgent{launch.HostID: boxed, f.made: host} {
		if a := f.request(t, box, who, start); a.Error != msgwire.BadToken || f.saved(t) != before {
			t.Fatal(a)
		}
	}
	a := f.request(t, f.made, boxed, start)
	if !a.OK {
		t.Fatal(a)
	}
	made := f.up(t, f.made, a.Agent)
	if a := f.request(t, f.made, made, msgwire.Request{Op: "send", Key: "k", To: host.Agent, Text: "hello"}); a.Error != "not_allowed" {
		t.Fatal(a)
	}
	start.Key, start.Folder = "k2", "/root"
	if a := f.request(t, f.made, boxed, start); a.Error != "bad_request" {
		t.Fatal(a)
	}
}

// What isn't a whole request saves nothing. A saved one is answered again, also
// when it was refused for a limit meanwhile or the receiver has stopped.
func TestMessageRequests(t *testing.T) {
	f := newTalkers(t)
	boss := f.owner(t, launch.HostID, "boss")
	before := f.saved(t)
	for _, q := range []msgwire.Request{
		{Op: "stop", Key: "k"}, {Op: "send", To: "starter", Text: "x"}, {Op: "send", Key: "k k", To: "starter", Text: "x"},
		{Op: "start", Key: "k", Name: "x"}, {Op: "start", Key: "k", Name: "x", Text: " \n"}, {Op: "start", Key: "k", Text: "x"},
		{Op: "start", Key: "k", Name: "x", Text: strings.Repeat("x", msgwire.MaxText+1)}, {Op: "start", Key: "k", Name: "a\nb", Text: "x"},
		{Op: "start", Key: "k", Name: strings.Repeat("n", msgwire.MaxName+1), Text: "x"}, {Op: "start", Key: "k", Name: "x", Folder: "tmp", Text: "x"},
	} {
		if a := f.request(t, launch.HostID, boss, q); a.Error != "bad_request" || a.Message == "" {
			t.Errorf("%.80v: %v", q, a)
		}
	}
	good := `{"v":1,"op":"start","token":"` + RunToken(f.s.RunKey, boss.Run) + `","key":"k1","name":"x","text":"hello"}`
	if a := f.ask(t, launch.HostID, []byte(good)); a.OK || a.Error != "" { // no newline
		t.Error(a)
	}
	if got := f.saved(t); got != before {
		t.Fatal(got, before)
	}

	first := f.ask(t, launch.HostID, []byte(good+"\n"+good+"\n"))
	if !first.OK || first.Name != "x" {
		t.Fatal(first)
	}
	helper := f.up(t, launch.HostID, first.Agent)
	send := msgwire.Request{Op: "send", Key: "s1", To: helper.Agent, Text: "hello"}
	if a := f.request(t, launch.HostID, boss, send); !a.OK || a.Agent != helper.Agent || a.Name != "x" {
		t.Fatal(a)
	}
	for i := range hourly {
		f.m.bound.take("starts host/"+boss.Agent, fmt.Sprint(i))
	}
	f.stop(t, helper)
	before = f.saved(t)
	if a := f.ask(t, launch.HostID, []byte(good+"\n")); !a.OK || a.Agent != first.Agent {
		t.Fatal(a)
	}
	if a := f.request(t, launch.HostID, boss, send); !a.OK || a.Agent != helper.Agent {
		t.Fatal(a)
	}
	if got := f.saved(t); got != before {
		t.Fatal(got, before)
	}
	changed := send
	changed.Text = "another"
	if a := f.request(t, launch.HostID, boss, changed); a.Error != "bad_request" {
		t.Fatal(a)
	}
}

// A save that takes long is answered in time, and again once it is done. It keeps
// nobody from a list, and the box from closing neither.
func TestMessagesLate(t *testing.T) {
	life, answer := msgLife, msgAnswer
	msgLife, msgAnswer = 4*time.Second, 2*time.Second
	f := newTalkers(t)
	t.Cleanup(func() { f.m.Close(); msgLife, msgAnswer = life, answer })
	boss, other := f.owner(t, launch.HostID, "boss"), f.owner(t, launch.HostID, "other")
	stop := f.m.serveMessages(launch.HostID, *f.s.Host) // in the place of the box's own
	start := msgwire.Request{Op: "start", Key: "k1", Name: "x", Text: "hello"}
	lock, _ := f.m.asking.LoadOrStore("host/"+boss.Agent, new(sync.Mutex))
	lock.(*sync.Mutex).Lock()
	var all sync.WaitGroup
	for range msgCalls {
		all.Go(func() {
			if a := f.request(t, launch.HostID, boss, start); a.Error != msgwire.Unknown {
				t.Error(a)
			}
		})
	}
	all.Wait()
	if a := f.request(t, launch.HostID, boss, start); a.Error != msgwire.Busy {
		t.Fatal(a)
	}
	if a := f.request(t, launch.HostID, other, msgwire.Request{Op: "list"}); !a.OK {
		t.Fatal(a)
	}
	stop()
	// With no time limit near, closing ends only if it waits for none.
	msgLife, msgAnswer = time.Hour, time.Hour
	stop = f.m.serveMessages(launch.HostID, *f.s.Host)
	all.Go(func() { f.request(t, launch.HostID, boss, start) })
	time.Sleep(200 * time.Millisecond)
	closed := attempt(func() error { stop(); return nil })
	select {
	case <-closed:
	case <-time.After(time.Minute):
		t.Fatal("closing waits for a call under way")
	}
	all.Wait()
	lock.(*sync.Mutex).Unlock()
	defer f.m.serveMessages(launch.HostID, *f.s.Host)()
	until(t, "the answer", func() bool { return f.request(t, launch.HostID, boss, start).OK })
	if n := count(t, f.db, "box_drivers"); n != 3 {
		t.Fatal(n, "agents")
	}
}

// The bound is one count for two agents, and for all that one of the user's set
// off. What isn't saved isn't counted, and the user's word starts it anew.
func TestMessageBound(t *testing.T) {
	f := newTalkers(t)
	boss, other := f.owner(t, launch.HostID, "boss"), f.owner(t, launch.HostID, "other")
	n := 0
	ask := func(who StartedAgent, q msgwire.Request) msgwire.Answer {
		t.Helper()
		n++
		q.Key, q.Text = fmt.Sprint("k", n), "hello"
		return f.request(t, launch.HostID, who, q)
	}
	want := func(a msgwire.Answer, code string) string {
		t.Helper()
		if a.Error != code || a.OK != (code == "") {
			t.Fatalf("%v, want %q", a, code)
		}
		if code == "limit" && (a.RetryAfter < 1 || a.RetryAfter > 3600 || a.RetryAt <= time.Now().UnixMilli()) {
			t.Fatalf("missing retry time: %+v", a)
		}
		return a.Agent
	}
	start := msgwire.Request{Op: "start", Name: "x"}
	helper := f.up(t, launch.HostID, want(ask(boss, start), ""))
	starts, pair := "starts host/"+boss.Agent, "host/"+boss.Agent+" host/"+helper.Agent
	for i := range hourly - 2 {
		f.m.bound.take(starts, fmt.Sprint(i))
	}
	for i := range hourly - 1 {
		f.m.bound.take(pair, fmt.Sprint(i))
	}
	bad := start
	bad.Harness = "none"
	want(ask(helper, bad), "bad_request") // not counted
	inner := want(ask(helper, start), "") // the 30th that boss set off
	want(ask(boss, start), "limit")       // directly
	want(ask(helper, start), "limit")     // and through another
	want(ask(other, start), "")           // another of the user's
	f.up(t, launch.HostID, inner)         // so that the next send isn't held up
	send := func(to string) msgwire.Request { return msgwire.Request{Op: "send", To: to} }
	// The 30th between the two. It counts also while nobody can tell whether it is saved.
	_, err := f.db.DB.Exec("CREATE TRIGGER broken BEFORE INSERT ON box_sends BEGIN SELECT RAISE(ABORT,'broken'); END")
	check(t, err)
	last := msgwire.Request{Op: "send", To: "starter", Key: "last", Text: "hello"}
	want(f.request(t, launch.HostID, helper, last), msgwire.Unknown)
	want(ask(boss, send(helper.Agent)), "limit")
	_, err = f.db.DB.Exec("DROP TRIGGER broken")
	check(t, err)
	want(f.request(t, launch.HostID, helper, last), "")
	before := f.saved(t)
	want(ask(boss, send(helper.Agent)), "limit")
	want(ask(helper, send("starter")), "limit")
	if got := f.saved(t); got != before {
		t.Fatal(got, before)
	}
	want(ask(helper, send(inner)), "") // another pair
	post := func() {
		t.Helper()
		_, err := f.m.send(t.Context(), boxSend{Device: "dev_phone", RID: fmt.Sprintf("b%064d", 1), Box: launch.HostID, Agent: boss.Agent,
			Kind: "text", Run: boss.Run, Text: "go on"}, sendLimits{16 << 10, 8, nil})
		check(t, err)
	}
	post()
	want(ask(boss, send(helper.Agent)), "")
	want(ask(boss, start), "")
	for i := range hourly {
		f.m.bound.take(pair, fmt.Sprint("again", i))
	}
	want(ask(boss, send(helper.Agent)), "limit")
	post() // the same message once more
	want(ask(boss, send(helper.Agent)), "limit")
}

func TestLoopBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b loopBound
		take := func(key string, want, first bool) {
			t.Helper()
			if ok, f, _ := b.take("w", key, "a", "b"); ok != want || f != first {
				t.Fatal(key, ok, f)
			}
		}
		// Many at once, from anywhere, get as many as there are.
		var got int
		var mu sync.Mutex
		var all sync.WaitGroup
		for i := range 4 * hourly {
			all.Go(func() {
				ok, _, _ := b.take("w", fmt.Sprint(i))
				mu.Lock()
				defer mu.Unlock()
				if ok {
					got++
				}
			})
		}
		all.Wait()
		if got != hourly {
			t.Fatal(got)
		}
		take("x", false, false) // no longer the first refused
		held := b.asked["w"].keys[3]
		take(held, true, false) // a repeat of one that counts
		b.giveBack("w", held)
		b.giveBack("w", held)
		b.giveBack("", held)
		take("x", true, false)
		take("y", false, true)
		take("y", false, false)
		if ok, _, _ := b.take("other", "y"); !ok {
			t.Fatal("another count is full")
		}
		time.Sleep(time.Hour - time.Second)
		take("y", false, false)
		time.Sleep(time.Second)
		for i := range hourly {
			take(fmt.Sprint("later", i), true, false)
		}
		take("z", false, true)
		b.userWrote("c")
		take("z", false, false)
		time.Sleep(time.Millisecond)
		b.userWrote("b")
		time.Sleep(time.Millisecond)
		take("z", true, false)
		time.Sleep(2 * time.Hour)
		b.userWrote("d")
		b.take("another", "k")
		if len(b.asked) != 1 || len(b.wrote) != 1 {
			t.Fatal(b.asked, b.wrote)
		}
	})
}

// The app hears of an agent that another one started and that never ran.
func TestMessageStartFails(t *testing.T) {
	f := newTalkers(t)
	boss := f.owner(t, launch.HostID, "boss")
	f.hear()
	check(t, os.Remove(filepath.Join(f.s.Home, ".local/bin/claude")))
	a := f.request(t, launch.HostID, boss, msgwire.Request{Op: "start", Key: "k", Name: "x", Text: "hello"})
	if told := f.told(launch.HostID, a.Agent); !a.OK || len(told) == 0 || told[0] != "changed" {
		t.Fatal(a, told)
	}
}

// An agent that starts Codex in a box that has it only after a restart is told so at once. Asked to
// wait, it would try again for what only the user can change.
func TestMessageStartNeedsRestart(t *testing.T) {
	withCodex(t)
	f := newTalkers(t)
	check(t, os.Remove(filepath.Join(f.s.Home, ".local/bin/codex")))
	boss := f.owner(t, f.made, "boss")
	f.exec(t, `UPDATE box_settings SET harnesses='["claude","codex"]' WHERE box=?`, f.made)
	before := f.saved(t)
	a := f.request(t, f.made, boss, msgwire.Request{Op: "start", Key: "k", Name: "x", Harness: "codex", Text: "hello"})
	if a.OK || a.Error != "bad_request" || a.Message != "Restart box work to use Codex. Nothing was started." || f.saved(t) != before {
		t.Fatal(a, f.saved(t), before)
	}
}

func TestRetryTime(t *testing.T) {
	var b loopBound
	for i := range hourly {
		b.take("pair", fmt.Sprint(i), "a")
	}
	_, _, at := b.take("pair", "extra", "a")
	if !at.Equal(b.asked["pair"].at[0].Add(time.Hour)) {
		t.Fatal(at)
	}
	for left, want := range map[time.Duration]int64{0: 1, time.Millisecond: 1, time.Second: 1, time.Second + 1: 2, time.Hour: 3600} {
		a := (hourlyLimit{"full", at}).answer(at.Add(-left))
		if a.RetryAfter != want || a.RetryAt != at.UnixMilli() {
			t.Fatal(left, a)
		}
	}
	b.userWrote("a")
	if ok, _, at := b.take("pair", "extra", "a"); !ok || !at.IsZero() {
		t.Fatal(ok, at)
	}
}
