package boxes

import (
	"database/sql"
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
		!strings.Contains(text, "starts an agent like you, or with `--harness claude` a Claude Code agent, or with `--harness agy` an Antigravity agent, and") {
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
	f.exec(t, `INSERT INTO harness_lists VALUES('codex','[{"value":"vast-3"}]',0)`)
	if a := name("vast-9", early); a.Error != "bad_request" || !strings.Contains(a.Message, "model") {
		t.Errorf("one that Codex doesn't list: %+v", a)
	}

	in := f.owner(t, f.made, "in a box")
	for what, a := range map[string]msgwire.Answer{"in a box": start(in, f.made, "codex", ""), "an unknown one": start(f.boss, launch.HostID, "vi", ""),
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
	says := func(box string, has ...string) bool {
		return strings.Contains(stockText(&start{startKey: startKey{Box: box}, startIntent: startIntent{Harness: "claude"}, Resolved: startChoices{Mode: claude.ModeNoAsk}, Starter: "owner", StockVersion: 2, has: strings.Join(has, " ")}), more)
	}
	t.Run("not offered", func(t *testing.T) {
		leavesCodex(t)
		if says(launch.HostID, hostHarnesses()...) {
			t.Error("a hub that doesn't offer Codex names it")
		}
	})
	withCodex(t)
	if !says(launch.HostID, hostHarnesses()...) || !says("b-1", "claude", "codex") || says("b-1", "claude") {
		t.Error("it is named in the wrong places")
	}
}

// One of Antigravity's that asks before it does things, as an earlier version started them, can't
// start one that doesn't, of any kind, and isn't told how.
func TestAgyBetweenAgents(t *testing.T) {
	withCodex(t)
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
	one := StartedAgent{Agent: a.Agent, Run: f.childOf(t, launch.HostID, a.Agent).Job}
	if mode(one.Agent) != agyFullAccess || !told(dir) {
		t.Errorf("mode %q, told of others: %v", mode(one.Agent), told(dir))
	}
	if a, _ := begin(one, "", thread2); !a.OK || mode(a.Agent) != agyFullAccess {
		t.Errorf("starts its own kind: %+v", a)
	}
	if a, _ := begin(one, "claude", thread2); !a.OK || mode(a.Agent) != claude.ModeNoAsk {
		t.Errorf("starts Claude Code: %+v", a)
	}

	f.exec(t, "UPDATE agent_starts SET mode=? WHERE job=?", agyAsks, one.Run)
	for _, harness := range []string{"", "agy", "claude", "codex"} {
		if a, _ := begin(one, harness, thread2); a.Error != "bad_request" {
			t.Errorf("one that asks starts %q: %+v", harness, a)
		}
	}
	for mode, want := range map[string]bool{agyAsks: false, agyFullAccess: true} {
		s := start{startKey: startKey{Box: launch.HostID}, startIntent: startIntent{Harness: "agy"}, Resolved: startChoices{Mode: mode}, Starter: "owner", StockVersion: 2, has: strings.Join(hostHarnesses(), " ")}
		if got := strings.Contains(stockText(&s), others); got != want {
			t.Errorf("in mode %s it's told of the others: %v", mode, got)
		}
	}
	s := start{startKey: startKey{Box: launch.HostID}, startIntent: startIntent{Harness: "claude"}, Resolved: startChoices{Mode: claude.ModeNoAsk}, Starter: "owner", StockVersion: 2, has: strings.Join(hostHarnesses(), " ")}
	if text := stockText(&s); !strings.Contains(text, " or with `--harness agy` an Antigravity agent") {
		t.Errorf("Claude Code is told %q", text)
	}
}

// Explicit --effort is validated and applied for Codex and Antigravity starts,
// both with --model and when inheriting the starter's chosen model.
func TestAgentStartEffortCodexAndAgy(t *testing.T) {
	withCodex(t)
	f := newPlayers(t)
	f.hasAgy(t)
	begins, ends := codexTurn(thread1, "one", "inProgress"), codexTurn(thread1, "one", "completed")
	codexDir := func(thread string) string {
		return codexIntent(t, thread, map[string]string{"thread": thread,
			"says-prompt": strings.ReplaceAll(begins+codexSays(thread1, "one", "Done.")+ends, thread1, thread)}).Requested.Folder
	}
	ask := func(who StartedAgent, harness, folder, model, effort string) msgwire.Answer {
		t.Helper()
		f.keys++
		return f.request(t, launch.HostID, who, msgwire.Request{
			Op: "start", Key: fmt.Sprint("ef", f.keys), Name: "helper",
			Harness: harness, Folder: folder, Model: model, Effort: effort, Text: "Look.",
		})
	}
	thread := func(n int) string { return fmt.Sprintf("%s%02x", thread1[:len(thread1)-2], n) }

	// Before Codex has a saved list: --effort alone and --model default are refused;
	// --model + --effort (and inheriting a real model with explicit --effort) go to Codex to judge.
	d0 := codexDir(thread(10))
	if a := ask(f.boss, "codex", d0, "", "high"); a.Error != "bad_request" || !strings.Contains(a.Message, "effort") {
		t.Fatalf("codex effort without model or list: %+v", a)
	}
	if a := ask(f.boss, "codex", d0, "default", "high"); a.Error != "bad_request" {
		t.Fatalf("codex --model default --effort high without list: %+v", a)
	}
	if a := ask(f.boss, "codex", d0, "default", ""); a.Error != "bad_request" {
		t.Fatalf("codex --model default without list: %+v", a)
	}
	a0 := ask(f.boss, "codex", d0, "vast-9", "high")
	if !a0.OK {
		t.Fatalf("codex unlisted model+effort before list: %+v", a0)
	}
	f.ready(t, launch.HostID, a0.Agent)
	if p := codexAsked(t, d0, 2); p.Model != "vast-9" || p.Config.Effort != "high" {
		t.Errorf("before list got %q %q", p.Model, p.Config.Effort)
	}
	// Inherited real model + explicit --effort with no saved list goes to Codex to judge;
	// inherited sentinel "default" + explicit --effort is refused.
	noListStarter := StartedAgent{Agent: a0.Agent, Run: f.childOf(t, launch.HostID, a0.Agent).Job}
	d0b := codexDir(thread(14))
	if a0b := ask(noListStarter, "", d0b, "", "low"); !a0b.OK {
		t.Fatalf("codex inherited real model + explicit effort without list: %+v", a0b)
	} else {
		f.ready(t, launch.HostID, a0b.Agent)
		if p := codexAsked(t, d0b, 2); p.Model != "vast-9" || p.Config.Effort != "low" {
			t.Errorf("codex inherited vast-9 + low without list got %q %q", p.Model, p.Config.Effort)
		}
	}
	f.exec(t, "UPDATE agent_choices SET value='default' WHERE box=? AND agent=? AND kind='model'", launch.HostID, noListStarter.Agent)
	if bad := ask(noListStarter, "", d0b, "", "high"); bad.Error != "bad_request" {
		t.Fatalf("codex inherited default + explicit effort without list: %+v", bad)
	}

	// With Codex's saved list: validate explicit effort with and without --model.
	f.exec(t, `INSERT INTO harness_lists VALUES('codex','[{"value":"vast-3","name":"Vast 3","efforts":["low","high"],"usual":"low"},{"value":"swift-3","name":"Swift 3"}]',0)`)
	d1 := codexDir(thread(11))
	for name, tc := range map[string][2]string{
		"effort without model":  {"", "high"},
		"unlisted effort":       {"vast-3", "highest"},
		"model without efforts": {"swift-3", "low"},
		"unlisted model+effort": {"vast-9", "high"},
	} {
		if a := ask(f.boss, "codex", d1, tc[0], tc[1]); a.Error != "bad_request" {
			t.Errorf("codex %s: %+v", name, a)
		}
	}
	a := ask(f.boss, "codex", d1, "vast-3", "high")
	if !a.OK {
		t.Fatalf("codex vast-3 high: %+v", a)
	}
	f.ready(t, launch.HostID, a.Agent)
	if p := codexAsked(t, d1, 2); p.Model != "vast-3" || p.Config.Effort != "high" {
		t.Errorf("codex vast-3 high got %q %q", p.Model, p.Config.Effort)
	}

	// Same-harness Codex starter inherits vast-3 and overrides effort when --effort is explicit,
	// and validates it against vast-3's offered efforts.
	codexStarter := StartedAgent{Agent: a.Agent, Run: f.childOf(t, launch.HostID, a.Agent).Job}
	d2 := codexDir(thread(12))
	if bad := ask(codexStarter, "", d2, "", "highest"); bad.Error != "bad_request" {
		t.Errorf("codex inherited model with bogus effort: %+v", bad)
	}
	a2 := ask(codexStarter, "", d2, "", "low")
	if !a2.OK {
		t.Fatalf("codex inherited model with explicit low effort: %+v", a2)
	}
	f.ready(t, launch.HostID, a2.Agent)
	if p := codexAsked(t, d2, 2); p.Model != "vast-3" || p.Config.Effort != "low" {
		t.Errorf("codex inherited vast-3 + low got %q %q", p.Model, p.Config.Effort)
	}
	// Explicit --model without --effort does not inherit the starter's effort.
	d3 := codexDir(thread(13))
	a3 := ask(codexStarter, "", d3, "swift-3", "")
	if !a3.OK {
		t.Fatalf("codex explicit swift-3: %+v", a3)
	}
	f.ready(t, launch.HostID, a3.Agent)
	if p := codexAsked(t, d3, 2); p.Model != "swift-3" || p.Config.Effort != "" {
		t.Errorf("codex swift-3 got %q %q", p.Model, p.Config.Effort)
	}
	// Inherited model without efforts refuses explicit --effort.
	swiftStarter := StartedAgent{Agent: a3.Agent, Run: f.childOf(t, launch.HostID, a3.Agent).Job}
	if bad := ask(swiftStarter, "", d3, "", "low"); bad.Error != "bad_request" {
		t.Errorf("codex inherited swift-3 with effort: %+v", bad)
	}

	// Antigravity: without a saved list, any explicit --effort is refused upfront
	// (Antigravity composes model-effort into one identifier, so effort requires a saved list).
	agyDir := func(sess string) string {
		dir := t.TempDir()
		check(t, os.WriteFile(dir+"/session", []byte(sess), 0600))
		check(t, os.WriteFile(dir+"/models", []byte(agyModels), 0600))
		return dir
	}
	ad0 := agyDir(thread(20))
	for name, tc := range map[string][2]string{
		"effort without model":   {"", "low"},
		"default model+effort":   {"default", "high"},
		"plain-1+high no list":   {"plain-1", "high"},
		"swift-3+medium no list": {"swift-3", "medium"},
		"129-byte combined id":   {strings.Repeat("m", 124), "high"},
	} {
		if bad := ask(f.boss, "agy", ad0, tc[0], tc[1]); bad.Error != "bad_request" {
			t.Errorf("agy no-list %s: %+v", name, bad)
		}
	}

	// With a saved list, enforce the 128-byte combined model-effort boundary alongside offered checks.
	maxModel, overModel := strings.Repeat("m", 123), strings.Repeat("m", 124)
	f.exec(t, `INSERT OR REPLACE INTO harness_lists VALUES('agy','[`+
		`{"value":"vast-3","name":"Vast 3","efforts":["high","low"],"usual":"high"},`+
		`{"value":"swift-3","name":"Swift 3","efforts":["high","medium"],"usual":"high"},`+
		`{"value":"plain-1","name":"Plain 1"},`+
		`{"value":"`+maxModel+`","name":"Max","efforts":["high"],"usual":"high"},`+
		`{"value":"`+overModel+`","name":"Over","efforts":["high"],"usual":"high"}]',0)`)
	for name, tc := range map[string][2]string{
		"effort without model":  {"", "low"},
		"wrong effort":          {"swift-3", "low"},
		"model without efforts": {"plain-1", "high"},
		"129-byte combined id":  {overModel, "high"},
	} {
		if bad := ask(f.boss, "agy", ad0, tc[0], tc[1]); bad.Error != "bad_request" {
			t.Errorf("agy %s: %+v", name, bad)
		}
	}
	adMax := agyDir(thread(22))
	if agMax := ask(f.boss, "agy", adMax, maxModel, "high"); !agMax.OK {
		t.Fatalf("agy 128-byte combined model-effort: %+v", agMax)
	}
	until(t, "agy 128-byte model-effort dispatched", func() bool { return agySent(t, adMax) == "model:"+maxModel+"-high text" })
	ag1 := ask(f.boss, "agy", ad0, "swift-3", "medium")
	if !ag1.OK {
		t.Fatalf("agy swift-3 medium: %+v", ag1)
	}
	until(t, "agy set_model swift-3-medium", func() bool { return agySent(t, ad0) == "model:swift-3-medium text" })

	// Antigravity starter inheriting swift-3 validates and applies an explicit --effort override.
	agyStarter := StartedAgent{Agent: ag1.Agent, Run: f.childOf(t, launch.HostID, ag1.Agent).Job}
	ad1 := agyDir(thread(21))
	if bad := ask(agyStarter, "", ad1, "", "low"); bad.Error != "bad_request" {
		t.Errorf("agy inherited swift-3 with unsupported effort: %+v", bad)
	}
	ag2 := ask(agyStarter, "", ad1, "", "high")
	if !ag2.OK {
		t.Fatalf("agy inherited swift-3 with explicit high: %+v", ag2)
	}
	until(t, "agy set_model swift-3-high", func() bool { return agySent(t, ad1) == "model:swift-3-high text" })

	// If a list refresh removes "medium" from swift-3 while "high" remains, resuming ag1 or
	// starting a same-harness child still requests swift-3-medium and refuses with model_gone
	// rather than silently substituting swift-3-high.
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "agy", []claude.Model{
			{Value: "vast-3", Name: "Vast 3", Efforts: []string{"high", "low"}, Usual: "high"},
			{Value: "swift-3", Name: "Swift 3", Efforts: []string{"high"}, Usual: "high"},
			{Value: "plain-1", Name: "Plain 1"},
		}, true)
	}))
	noMedium := strings.Replace(agyModels, `,{"modelId":"swift-3-medium","name":"Swift 3 (Medium)"}`, "", 1)
	check(t, os.WriteFile(ad0+"/models", []byte(noMedium), 0600))
	check(t, os.WriteFile(ad0+"/fails-model", nil, 0600))
	f.paired(t, "device")
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: "stop-ag1", Box: launch.HostID, Agent: ag1.Agent, Run: agyStarter.Run}))
	f.ended(t, launch.HostID, ag1.Agent)
	check(t, os.Remove(ad0+"/in"))
	resumedRun, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: "resume-ag1", Box: launch.HostID, Agent: ag1.Agent, Run: agyStarter.Run})
	check(t, err)
	f.ready(t, launch.HostID, ag1.Agent)
	if count(t, f.db, "harness_lists WHERE harness='agy' AND list LIKE '%swift-3%' AND list NOT LIKE '%medium%'") != 1 {
		t.Fatal("harness_lists did not drop medium from swift-3")
	}
	if bad := ask(f.boss, "agy", ad0, "swift-3", "medium"); bad.Error != "bad_request" {
		t.Errorf("explicit swift-3 medium after list refresh: %+v", bad)
	}
	rid := f.sendsAgy(t, StartedAgent{Agent: ag1.Agent, Run: resumedRun}, "Again.")
	until(t, "resumed ag1 refused with model_gone", func() bool {
		s := f.appSays(t, "device")[rid]
		return s.State == "done" && s.Outcome == "refused" && s.Reason == noModel
	})
	if got := agySent(t, ad0); got != "model:swift-3-medium" {
		t.Errorf("resumed ag1 after list refresh sent %q, want model:swift-3-medium", got)
	}

	adGone := agyDir(thread(24))
	check(t, os.WriteFile(adGone+"/models", []byte(noMedium), 0600))
	check(t, os.WriteFile(adGone+"/fails-model", nil, 0600))
	ag3 := ask(StartedAgent{Agent: ag1.Agent, Run: resumedRun}, "", adGone, "", "")
	if !ag3.OK {
		t.Fatalf("agy child inheriting swift-3+medium after list refresh: %+v", ag3)
	}
	until(t, "agy child refused with model_gone", func() bool {
		return count(t, f.db, "box_sends m JOIN box_requests r USING(box,hub_id) WHERE m.agent='"+ag3.Agent+"' AND r.state='discarded' AND m.reason='"+noModel+"'") == 1
	})
	if got := agySent(t, adGone); got != "model:swift-3-medium" {
		t.Errorf("agy child after list refresh sent %q, want model:swift-3-medium", got)
	}

	// Pure inheritance keeps working when a parent switched from an effort-bearing model
	// to a listed 124-byte effort-less model (carrying over "high" in agent_choices):
	// the child sends the bare 124-byte model, while explicit 124-byte + "high" is still refused.
	longPlain := strings.Repeat("p", 124)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "agy", []claude.Model{
			{Value: "vast-3", Name: "Vast 3", Efforts: []string{"high", "low"}, Usual: "high"},
			{Value: "swift-3", Name: "Swift 3", Efforts: []string{"high"}, Usual: "high"},
			{Value: longPlain, Name: "Long Plain"},
			{Value: overModel, Name: "Over", Efforts: []string{"high"}, Usual: "high"},
		}, true)
	}))
	ag2Starter := StartedAgent{Agent: ag2.Agent, Run: f.childOf(t, launch.HostID, ag2.Agent).Job}
	_, err = f.m.ConfigureAgent(t.Context(), AgentChoice{Device: "device", Key: "to-long-plain", Box: launch.HostID, Agent: ag2Starter.Agent, Run: ag2Starter.Run, Model: longPlain})
	check(t, err)
	f.sendsAgy(t, ag2Starter, "Switch.")
	until(t, "ag2 switched to bare 124-byte model", func() bool {
		return agySent(t, ad1) == "model:swift-3-high text model:"+longPlain+" text"
	})
	if eff, err := chosen(t.Context(), f.db.DB, launch.HostID, ag2Starter.Agent, "effort"); err != nil || eff != "high" {
		t.Fatalf("ag2 carried-over effort = %q (%v), want high", eff, err)
	}
	adLong := agyDir(thread(25))
	agLong := ask(ag2Starter, "", adLong, "", "")
	if !agLong.OK {
		t.Fatalf("agy child inheriting 124-byte effort-less model + carried-over effort: %+v", agLong)
	}
	until(t, "agy child sends bare 124-byte model", func() bool {
		return agySent(t, adLong) == "model:"+longPlain+" text"
	})
	if bad := ask(f.boss, "agy", adLong, overModel, "high"); bad.Error != "bad_request" {
		t.Errorf("explicit 124-byte model + high: %+v", bad)
	}
	if bad := ask(ag2Starter, "", adLong, "", "high"); bad.Error != "bad_request" {
		t.Errorf("inherited 124-byte model + explicit high: %+v", bad)
	}
}
