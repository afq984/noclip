package boxes

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/msgwire"
)

// Agents of both harnesses on the host start each other and hear how that went. One that
// doesn't say which harness starts one of its own.
func TestCodexBetweenAgents(t *testing.T) {
	withCodex(t)
	f := newPlayers(t)
	begins, ends := codexTurn(thread1, "one", "inProgress"), codexTurn(thread1, "one", "completed")
	folder := func(thread string) string {
		return codexIntent(t, thread, map[string]string{"thread": thread,
			"says-prompt": strings.ReplaceAll(begins+codexSays(thread1, "one", "Done.")+ends, thread1, thread)}).Requested.Folder
	}
	start := func(who StartedAgent, box, harness, folder string) msgwire.Answer {
		t.Helper()
		f.keys++
		return f.request(t, box, who, msgwire.Request{Op: "start", Key: fmt.Sprint("k", f.keys), Name: "helper", Harness: harness, Folder: folder, Text: "Look."})
	}
	started := func(a msgwire.Answer, harness string) StartedAgent {
		t.Helper()
		if !a.OK {
			t.Fatal(a)
		}
		f.ready(t, launch.HostID, a.Agent)
		got, err := readAgent(t.Context(), f.db, launch.HostID, a.Agent)
		check(t, err)
		if got.Kind != harness {
			t.Errorf("started one of %s, want %s", got.Kind, harness)
		}
		return StartedAgent{Agent: a.Agent, Run: got.Driver.Run}
	}

	dir := folder(thread1)
	// The user's choice of a model for the boss is for agents of the same harness.
	f.exec(t, "INSERT INTO agent_choices(box,agent,kind,request,value,took) VALUES(?,?,'model',1,'opusplan',1)", launch.HostID, f.boss.Agent)
	x := started(start(f.boss, launch.HostID, "codex", dir), "codex")
	var model string
	check(t, f.db.DB.QueryRow("SELECT model FROM "+starts+" WHERE agent=?", x.Agent).Scan(&model))
	if model != "default" {
		t.Errorf("has the boss's model %q", model)
	}
	const said = "Its last message is every line that starts with >:\n\n> "
	f.heard(t, f.boss, "An agent you started ended its turn: "+x.Agent+`, named "helper". `+said+"Done.")
	if got := codexHeard(t, dir); len(got) != 1 || !strings.HasSuffix(got[0], "\n\n> Look.") {
		t.Errorf("heard %q", got)
	}
	if text := codexAsked(t, dir, 2).DeveloperInstructions; !strings.HasPrefix(text, "Started by "+f.boss.Agent+" in noclip.") ||
		!strings.Contains(text, "starts an agent like you, or with `--harness claude` a Claude Code agent, and") {
		t.Errorf("is told %q", text)
	}

	c := started(start(x, launch.HostID, "claude", dir), "claude")
	until(t, "what its own agent said", func() bool {
		all := codexHeard(t, dir)
		return strings.HasSuffix(all[len(all)-1], "ended its turn: "+c.Agent+`, named "helper". `+said+"ok")
	})
	// What was chosen for it, the effort too, is for one of its own harness.
	f.exec(t, "INSERT INTO agent_choices(box,agent,kind,request,value,took) VALUES(?1,?2,'model',1,'vast-3',1),(?1,?2,'effort',1,'high',1)", launch.HostID, x.Agent)
	own := folder(thread2)
	started(start(x, launch.HostID, "", own), "codex")
	if p := codexAsked(t, own, 2); p.Model != "vast-3" || p.Config.Effort != "high" {
		t.Errorf("one of its own was asked for %q %v", p.Model, p.Config)
	}

	// Codex judges a model that's named until it has told which ones it has.
	name := func(model, dir string) msgwire.Answer {
		t.Helper()
		f.keys++
		return f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Key: fmt.Sprint("k", f.keys), Name: "helper", Harness: "codex", Folder: dir, Model: model, Text: "Look."})
	}
	early := folder(thread1[:len(thread1)-1] + "3")
	started(name("vast-9", early), "codex")
	if p := codexAsked(t, early, 2); p.Model != "vast-9" || p.Config.Effort != "" {
		t.Errorf("the one named before any was told was asked for %q %v", p.Model, p.Config)
	}
	f.exec(t, `INSERT INTO harness_models(box,harness,list) VALUES(?,'codex','[{"value":"vast-3"}]')`, launch.HostID)
	if a := name("vast-9", early); a.Error != "bad_request" || !strings.Contains(a.Message, "model") {
		t.Errorf("one that Codex doesn't list: %+v", a)
	}

	in := f.owner(t, f.made, "in a box")
	for what, a := range map[string]msgwire.Answer{"in a box": start(in, f.made, "codex", ""), "an unknown one": start(f.boss, launch.HostID, "agy", ""),
		"none": start(x, launch.HostID, "Codex", dir)} {
		if a.Error != "bad_request" || !strings.Contains(a.Message, "harness") {
			t.Errorf("%s: %+v", what, a)
		}
	}
	q := msgwire.Request{Op: "start", Key: "same", Name: "n", Folder: dir, Text: "Look."}
	f.request(t, launch.HostID, f.boss, q)
	q.Harness = "codex"
	if a := f.request(t, launch.HostID, f.boss, q); a.Error != "bad_request" {
		t.Errorf("a repeat for another harness: %+v", a)
	}
	// Whether an agent of the other harness is as strict can't be told.
	f.exec(t, "UPDATE box_starts SET mode='stricter' WHERE agent=?", f.boss.Agent)
	if a := start(f.boss, launch.HostID, "codex", dir); a.Error != "bad_request" {
		t.Errorf("from a stricter mode: %+v", a)
	}
	// Nor what one of its own would have in this version, if a later one saved its mode.
	f.exec(t, "UPDATE agent_starts SET mode='stricter' WHERE job=?", x.Run)
	if a := start(x, launch.HostID, "", dir); a.Error != "bad_request" {
		t.Errorf("one of its own from a mode that isn't known: %+v", a)
	}
}

// An agent is told of the other harness only where it can start both.
func TestStockTextHarness(t *testing.T) {
	const more = " like you, or with `--harness codex` a Codex agent"
	says := func(box string) bool {
		return strings.Contains(stockText(&start{startKey: startKey{Box: box}, startIntent: startIntent{Harness: "claude"}, Resolved: startChoices{Mode: claude.ModeNoAsk}, Starter: "owner", StockVersion: 2}), more)
	}
	t.Run("not offered", func(t *testing.T) {
		leavesCodex(t)
		if says(launch.HostID) {
			t.Error("a hub that doesn't offer Codex names it")
		}
	})
	withCodex(t)
	if !says(launch.HostID) || says("b-1") {
		t.Error("it is named in the wrong places")
	}
}

// One of Antigravity's that asks before it does things can't start an agent that doesn't, and isn't
// told how. Its own kind is started in its mode, if one can be started in that at all.
func TestAgyBetweenAgents(t *testing.T) {
	withCodex(t)
	offerAgy(true)
	t.Cleanup(func() { offerAgy(false) })
	f := newPlayers(t)
	f.hasAgy(t)
	begin := func(who StartedAgent, harness, thread string) (msgwire.Answer, string) {
		t.Helper()
		dir := t.TempDir()
		check(t, os.WriteFile(dir+"/session", []byte(thread), 0600))
		f.keys++
		return f.request(t, launch.HostID, who, msgwire.Request{Op: "start", Key: fmt.Sprint("k", f.keys), Name: "helper", Harness: harness, Folder: dir, Text: "Look."}), dir
	}
	mode := func(agent string) (got string) {
		t.Helper()
		check(t, f.db.DB.QueryRow("SELECT mode FROM "+starts+" WHERE agent=?", agent).Scan(&got))
		return got
	}
	const others = " like you, or with `--harness claude` a Claude Code agent, or with `--harness codex` a Codex agent"
	told := func(dir string) bool {
		t.Helper()
		b, err := os.ReadFile(dir + "/in")
		check(t, err)
		if !strings.Contains(string(b), "starts an agent") {
			t.Errorf("isn't told how to start one: %s", b)
		}
		return strings.Contains(string(b), others)
	}

	a, dir := begin(f.boss, "agy", thread1)
	if !a.OK {
		t.Fatal(a)
	}
	f.ready(t, launch.HostID, a.Agent)
	asks := StartedAgent{Agent: a.Agent, Run: f.childOf(t, launch.HostID, a.Agent).Job}
	if mode(asks.Agent) != agyAsks || told(dir) {
		t.Errorf("one that asks: mode %q, told of others: %v", mode(asks.Agent), told(dir))
	}
	for _, harness := range []string{"claude", "codex"} {
		if a, _ := begin(asks, harness, thread2); a.Error != "bad_request" {
			t.Errorf("one that asks starts %s: %+v", harness, a)
		}
	}
	if a, _ := begin(asks, "", thread2); !a.OK || mode(a.Agent) != agyAsks {
		t.Errorf("one that asks starts its own kind: %+v", a)
	}

	f.exec(t, "UPDATE agent_starts SET mode=? WHERE job=?", agyFullAccess, asks.Run)
	if a, _ := begin(asks, "", thread2); a.Error != "bad_request" {
		t.Errorf("in a mode that none can be started in: %+v", a)
	}
	c, _ := begin(asks, "claude", thread2)
	if !c.OK || mode(c.Agent) != claude.ModeNoAsk {
		t.Errorf("one with full access starts Claude Code: %+v", c)
	}
	for mode, want := range map[string]bool{agyAsks: false, agyFullAccess: true} {
		s := start{startKey: startKey{Box: launch.HostID}, startIntent: startIntent{Harness: "agy"}, Resolved: startChoices{Mode: mode}, Starter: "owner", StockVersion: 2}
		if got := strings.Contains(stockText(&s), others); got != want {
			t.Errorf("in mode %s it's told of the others: %v", mode, got)
		}
	}
	s := start{startKey: startKey{Box: launch.HostID}, startIntent: startIntent{Harness: "claude"}, Resolved: startChoices{Mode: claude.ModeNoAsk}, Starter: "owner", StockVersion: 2}
	if text := stockText(&s); !strings.Contains(text, " or with `--harness agy` an Antigravity agent") {
		t.Errorf("Claude Code is told %q", text)
	}
}
