package boxes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
)

// What the answer that opens a session has beside the session, as Antigravity sends it.
const agyModels = `,"models":{"availableModels":[{"modelId":"vast-3-high","name":"Vast 3 (High)"},{"modelId":"vast-3-low","name":"Vast 3 (Low)"},` +
	`{"modelId":"swift-3-high","name":"Swift 3 (High)"},{"modelId":"swift-3-medium","name":"Swift 3 (Medium)"},{"modelId":"plain-1","name":"Plain 1"}],"currentModelId":"vast-3-high"},` +
	`"configOptions":[{"id":"model","options":[{"value":"vast-3","name":"Vast 3"},{"value":"swift-3","name":"Swift 3"},{"value":"plain-1","name":"Plain 1"}]}]`

// agySent are the models and the texts that an agent was sent, in order.
func agySent(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(dir + "/in")
	if os.IsNotExist(err) {
		return ""
	}
	check(t, err)
	var all []string
	for line := range strings.Lines(string(data)) {
		var said struct {
			Method string
			Params struct{ ModelID string }
		}
		switch check(t, json.Unmarshal([]byte(line), &said)); said.Method {
		case "session/set_model":
			all = append(all, "model:"+said.Params.ModelID)
		case "session/prompt":
			all = append(all, "text")
		}
	}
	return strings.Join(all, " ")
}

// Antigravity is told the model that the user picked before the next message goes, and that waits for
// the answer. So it is for a new agent, a running one, and one that is resumed, under any hub.
func TestAgyModelPicked(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	dir := t.TempDir()
	for name, data := range map[string]string{"session": thread1, "models": agyModels} {
		check(t, os.WriteFile(dir+"/"+name, []byte(data), 0600))
	}
	flag := func(name string, on bool) {
		t.Helper()
		if on {
			check(t, os.WriteFile(dir+"/"+name, nil, 0600))
		} else {
			check(t, os.Remove(dir+"/"+name))
		}
	}
	start := func(key, model, effort string) (StartedAgent, error) {
		return f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "device", Key: key, Box: id, Harness: "agy", Folder: dir, Model: model, Effort: effort,
			Message: StartMessage{RID: randomRID(), Text: "Go."}})
	}
	sent := func(want string) {
		t.Helper()
		until(t, want, func() bool { return agySent(t, dir) == want })
	}
	a, err := start("usual", "", "")
	check(t, err)
	uses := func(want string) {
		t.Helper()
		until(t, want, func() bool {
			got, err := readAgent(t.Context(), f.db, id, a.Agent)
			check(t, err)
			said := strings.TrimSpace(got.Model + " " + got.Effort)
			if got.NextModel != nil {
				said += strings.TrimRight(fmt.Sprintf(" -> %s %s", got.NextModel.Model, got.NextModel.Effort), " ")
			}
			return said == want
		})
	}
	sent("text")
	uses("Vast 3 high")
	if got, err := f.m.AgentModels(t.Context(), id, a.Agent); err != nil || fmt.Sprint(Choices(got.Models)) != "[{vast-3 Vast 3  [high low] high} {swift-3 Swift 3  [high medium] high} {plain-1 Plain 1  [] }]" || got.Value != "vast-3" {
		t.Errorf("offers %+v (%v)", got, err)
	}
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	for what, pick := range map[string][2]string{"another's effort": {"swift-3", "low"}, "an effort alone": {"", "low"}} {
		if _, err := start(what, pick[0], pick[1]); !errors.Is(err, ErrNotOffered) {
			t.Errorf("%s: %v", what, err)
		}
	}

	check(t, os.WriteFile(dir+"/session", []byte(thread2), 0600))
	check(t, os.Remove(dir+"/in"))
	flag("wait-model", true)
	a, err = start("picked", "swift-3", "medium")
	check(t, err)
	sent("model:swift-3-medium")
	uses("Vast 3 high -> Swift 3 medium")
	f.hub(t)
	f.opened(t, id)
	f.ready(t, id, a.Agent)
	flag("wait-prompt", true)
	flag("wait-model", false)
	sent("model:swift-3-medium text") // and not told again by another hub
	uses("Swift 3 medium")

	// In a turn it isn't told. What was picked last by its end counts.
	pick := func(model, effort string) (AgentModels, error) {
		return f.m.ConfigureAgent(t.Context(), AgentChoice{Device: "device", Key: "k", Box: id, Agent: a.Agent, Run: a.Run, Model: model, Effort: effort})
	}
	_, err = pick("vast-3", "low")
	check(t, err)
	if got, err := pick("plain-1", ""); err != nil || got.Value != "plain-1" || got.Next == nil || *got.Next != (hub.ModelUse{Model: "Plain 1"}) {
		t.Errorf("then it's %+v (%v)", got, err)
	}
	second := f.sendsAgy(t, a, "Two.")
	until(t, "the message to wait", func() bool { return f.appSays(t, "device")[second].State == "queued" })
	uses("Swift 3 medium -> Plain 1")
	flag("wait-prompt", false)
	sent("model:swift-3-medium text model:plain-1 text")
	uses("Plain 1")
	f.sendsAgy(t, a, "Three.")
	sent("model:swift-3-medium text model:plain-1 text text")

	// A new process has the usual one until it's told.
	resume := func(key string) {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: "stop " + key, Box: id, Agent: a.Agent, Run: a.Run}))
		f.ended(t, id, a.Agent)
		check(t, os.Remove(dir+"/in"))
		a.Run, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: key, Box: id, Agent: a.Agent, Run: a.Run})
		check(t, err)
		f.ready(t, id, a.Agent)
	}
	resume("again")
	uses("Vast 3 high -> Plain 1")
	f.sendsAgy(t, a, "Four.")
	sent("model:plain-1 text")
	uses("Plain 1")
	_, err = pick("vast-3", "high") // the usual one, so there's nothing to tell after a Resume
	check(t, err)
	f.sendsAgy(t, a, "Five.")
	sent("model:plain-1 text model:vast-3-high text")
	resume("once more")
	uses("Vast 3 high")
	f.sendsAgy(t, a, "Six.")
	sent("text")

	// One that it refuses goes with no message, and each message tries it again.
	flag("fails-model", true)
	_, err = pick("swift-3", "")
	check(t, err)
	refused := func(text string) {
		t.Helper()
		rid := f.sendsAgy(t, a, text)
		until(t, "a refusal", func() bool {
			s := f.appSays(t, "device")[rid]
			return s.State == "done" && s.Outcome == "refused" && s.Reason == noModel
		})
	}
	refused("Seven.")
	refused("Eight.")
	sent("text model:swift-3-high model:swift-3-high")
	uses("Vast 3 high -> Swift 3 high")
	flag("fails-model", false)
	f.sendsAgy(t, a, "Nine.")
	sent("text model:swift-3-high model:swift-3-high model:swift-3-high text")
	uses("Swift 3 high")

	// An answer to the process before counts for nothing.
	flag("wait-model", true)
	_, err = pick("vast-3", "low")
	check(t, err)
	check(t, os.Remove(dir+"/in"))
	rid := f.sendsAgy(t, a, "Ten.")
	sent("model:vast-3-low")
	if s, err := f.m.Cancel(t.Context(), "device", rid); err != nil || s.Outcome != "cancelled" {
		t.Fatalf("cancels: %+v (%v)", s, err)
	}
	flag("wait-model", false)
	until(t, "the answer", func() bool {
		return count(t, f.db, "turn_models t JOIN box_events e ON e.box=t.box AND e.matched_hub_id=t.request WHERE e.kind='control_ok' AND t.named_model='vast-3'") == 1
	})
	resume("the last time")
	uses("Vast 3 high -> Vast 3 low")
	f.sendsAgy(t, a, "Eleven.")
	sent("model:vast-3-low text")

	// Going back to the usual one is a pick too, and lasts like any other, whether what waited was
	// refused or never told.
	for _, fails := range []bool{true, false} {
		resume(fmt.Sprint("fails: ", fails))
		uses("Vast 3 high -> Vast 3 low")
		if fails {
			flag("fails-model", true)
			refused("Twelve.")
			flag("fails-model", false)
		}
		_, err = pick("vast-3", "high")
		check(t, err)
		for n := range 2 {
			resume(fmt.Sprint("back, fails: ", fails, n))
			uses("Vast 3 high")
		}
		_, err = pick("vast-3", "low")
		check(t, err)
		f.sendsAgy(t, a, "Thirteen.")
		sent("model:vast-3-low text")
	}

	// A start may name a model alone.
	dir = t.TempDir()
	for name, data := range map[string]string{"session": thread1[:len(thread1)-1] + "3", "models": agyModels} {
		check(t, os.WriteFile(dir+"/"+name, []byte(data), 0600))
	}
	a, err = start("alone", "swift-3", "")
	check(t, err)
	sent("model:swift-3-high text")
	uses("Swift 3 high")
}

// With the records alone: what comes between the request and the message.
func TestAgyWaitingPick(t *testing.T) {
	p := newAgyPeer(t)
	p.paired(t, "device")
	for _, kind := range []string{"handshake", "session"} {
		w := saveAgyStep(t, p.fixture, p.k, kind)
		check(t, p.settleInput(t.Context(), w, client.Written))
		reply := acpReply("initialize", w.LineID, acpCaps)
		if kind == "session" {
			reply = acpReply("session/new", w.LineID, `{"sessionId":"`+thread1+`"`+agyModels+`}`)
		}
		p.writes(t, p.k, reply)
	}
	m := &Manager{store: p.db, wakes: map[string]chan struct{}{p.b.ID: make(chan struct{}, 1)}}
	picks := func(model, effort string) {
		t.Helper()
		check(t, m.pickForTurn(t.Context(), AgentChoice{Box: p.b.ID, Agent: "x", Run: p.k.Job, Model: model, Effort: effort}, "agy"))
		select {
		case <-m.wakes[p.b.ID]:
		default:
			t.Error("a message that waits isn't looked at again")
		}
	}
	p.holdFor(t, p.k, "x", "Go.")
	heads, err := p.holdHeads(t.Context(), p.b)
	check(t, err)
	w := heads[0]
	state := func(want string) pick {
		t.Helper()
		got, err := waitingPick(t.Context(), p.db.DB, w)
		check(t, err)
		if got.state != want {
			t.Errorf("state %q, want %q", got.state, want)
		}
		return got
	}
	tells := func(now pick, send bool) input {
		t.Helper()
		q := ofHub("model")
		line, err := agyLine(agy.ModelLine(adapter.LineID(p.k.Box, q.Source, q.Key), now.session, now.use.Model, now.use.Effort))
		check(t, err)
		told, sends, err := p.saveTold(t.Context(), input{child: p.k, request: q, inputLine: line, LineBytes: len(line.Body), digest: make([]byte, 32)}, w, now)
		if err != nil || sends != send {
			t.Fatalf("sends it: %v (%v)", sends, err)
		}
		return told
	}
	goes := func(want bool) {
		t.Helper()
		on, sends, err := p.promote(t.Context(), w, &gate{})
		if err != nil || sends != want {
			t.Fatalf("the message goes: %v (%v)", sends, err)
		}
		if sends {
			check(t, p.settleInput(t.Context(), on, client.Written))
		}
	}
	state("")
	picks("vast-3", "low")
	first := state("tell")
	goes(false)
	picks("swift-3", "medium")
	tells(first, false) // it's another by now
	told := tells(state("tell"), true)
	tells(first, false)
	state("told")
	goes(false)
	check(t, p.settleInput(t.Context(), told, client.NotWritten))
	told = tells(state("tell"), true)
	check(t, p.settleInput(t.Context(), told, client.Written))
	state("told")
	picks("vast-3", "low") // before the answer
	state("tell")
	p.writes(t, p.k, acpReply("session/set_model", told.LineID, `{}`))
	goes(false)
	picks("swift-3", "medium")
	state("") // as it's told
	goes(true)
	state("")
	if n := count(t, p.db, "turn_models WHERE (model,effort)=('swift-3','medium') AND next_model IS NULL AND named_model IS NULL"); n != 1 {
		t.Error("it doesn't use what it was told")
	}
	picks("vast-3", "")
	state("turn")
	p.writes(t, p.k, acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`))
	told = tells(state("tell"), true)
	check(t, p.settleInput(t.Context(), told, client.Written))
	p.reads(t, p.k, thread1, "", "")
	p.writes(t, p.k, acpReply("session/new", told.LineID, `{"sessionId":"`+thread1+`"}`)) // no answer to this
	p.reads(t, p.k, thread1, "", "unmatched_reply")
}

// Upgrading from an earlier hub whose pickForTurn carried a previous model's
// effort onto an effort-less model (plain-1) clears the stale effort for both
// already-applied and pending choices, while an explicit empty-list start with
// plain-1 + high is still preserved, refused, and recoverable via ConfigureAgent.
func TestAgyLegacyEffortUpgrade(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	dir := t.TempDir()
	for name, data := range map[string]string{"session": thread1, "models": agyModels} {
		check(t, os.WriteFile(dir+"/"+name, []byte(data), 0600))
	}
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{
		Device: "device", Key: "base", Box: id, Harness: "agy", Folder: dir,
		Message: StartMessage{RID: randomRID(), Text: "One."},
	})
	check(t, err)
	sent := func(want string) {
		t.Helper()
		until(t, want, func() bool { return agySent(t, dir) == want })
	}
	sent("text")

	resume := func(key string) {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: "stop-" + key, Box: id, Agent: a.Agent, Run: a.Run}))
		f.ended(t, id, a.Agent)
		check(t, os.Remove(dir+"/in"))
		a.Run, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: key, Box: id, Agent: a.Agent, Run: a.Run})
		check(t, err)
		f.ready(t, id, a.Agent)
	}

	// 1. Legacy already-applied choice (plain-1 + high saved with request > 0 on pre-upgrade hub).
	f.exec(t, "DELETE FROM agent_choices WHERE box=? AND agent=?", id, a.Agent)
	f.exec(t, "INSERT INTO agent_choices(box,agent,kind,request,value,took) VALUES(?1,?2,'model',7,'plain-1',1),(?1,?2,'effort',7,'high',2)", id, a.Agent)
	f.exec(t, "UPDATE turn_models SET model='plain-1',effort='high',next_model=NULL,next_effort=NULL,named_model=NULL,named_effort=NULL,level='high' WHERE box=? AND agent=?", id, a.Agent)
	resume("applied")
	f.sendsAgy(t, a, "Two.")
	sent("model:plain-1 text")
	if eff, err := chosen(t.Context(), f.db.DB, id, a.Agent, "effort"); err != nil || eff != "" {
		t.Errorf("healed effort after resume: %q (%v)", eff, err)
	}

	// When Antigravity's own default is plain-1, legacy already-applied (plain-1, high) matches without set_model.
	plainDefault := strings.Replace(agyModels, `"currentModelId":"vast-3-high"`, `"currentModelId":"plain-1"`, 1)
	check(t, os.WriteFile(dir+"/models", []byte(plainDefault), 0600))
	f.exec(t, "DELETE FROM agent_choices WHERE box=? AND agent=?", id, a.Agent)
	f.exec(t, "INSERT INTO agent_choices(box,agent,kind,request,value,took) VALUES(?1,?2,'model',8,'plain-1',1),(?1,?2,'effort',8,'high',2)", id, a.Agent)
	f.exec(t, "UPDATE turn_models SET model='plain-1',effort='high',next_model=NULL,next_effort=NULL,named_model=NULL,named_effort=NULL,level='high' WHERE box=? AND agent=?", id, a.Agent)
	resume("applied-default")
	f.sendsAgy(t, a, "Three.")
	sent("text")
	if eff, err := chosen(t.Context(), f.db.DB, id, a.Agent, "effort"); err != nil || eff != "" {
		t.Errorf("healed effort matching default: %q (%v)", eff, err)
	}
	check(t, os.WriteFile(dir+"/models", []byte(agyModels), 0600))

	// 2a. Legacy pending choice saved before upgrade, dispatched live without resuming.
	resume("live-pending")
	f.exec(t, "DELETE FROM agent_choices WHERE box=? AND agent=?", id, a.Agent)
	f.exec(t, "UPDATE turn_models SET model='vast-3',effort='high',next_model='plain-1',next_effort='high',named_model=NULL,named_effort=NULL,level='high' WHERE box=? AND agent=?", id, a.Agent)
	if got, err := f.m.AgentModels(t.Context(), id, a.Agent); err != nil || got.Value != "plain-1" || got.Next == nil || *got.Next != (hub.ModelUse{Model: "Plain 1"}) {
		t.Errorf("legacy pending AgentModels: %+v (%v)", got, err)
	}
	f.sendsAgy(t, a, "Four.")
	sent("model:plain-1 text")

	// 2b. Legacy pending choice saved before upgrade, dispatched after a resume.
	f.exec(t, "DELETE FROM agent_choices WHERE box=? AND agent=?", id, a.Agent)
	f.exec(t, "UPDATE turn_models SET model='vast-3',effort='high',next_model='plain-1',next_effort='high',named_model=NULL,named_effort=NULL,level='high' WHERE box=? AND agent=?", id, a.Agent)
	resume("resumed-pending")
	f.sendsAgy(t, a, "Five.")
	sent("model:plain-1 text")

	// 3. Explicit empty-list start --model plain-1 --effort high: preserved through dispatch,
	// refused on set_model error, shown as unselected with its effort, and recoverable by picking plain-1.
	f.exec(t, "DELETE FROM harness_lists WHERE harness='agy'")
	dir2 := t.TempDir()
	for name, data := range map[string]string{"session": thread2, "models": agyModels, "fails-model": ""} {
		check(t, os.WriteFile(dir2+"/"+name, []byte(data), 0600))
	}
	rid := randomRID()
	b, err := f.m.StartAgent(t.Context(), f.s, AgentStart{
		Device: "device", Key: "explicit-plain-high", Box: id, Harness: "agy", Folder: dir2,
		Model: "plain-1", Effort: "high",
		Message: StartMessage{RID: rid, Text: "Bad."},
	})
	check(t, err)
	until(t, "explicit plain-1-high refused", func() bool {
		s := f.appSays(t, "device")[rid]
		return s.State == "done" && s.Outcome == "refused" && s.Reason == noModel
	})
	if got := agySent(t, dir2); got != "model:plain-1-high" {
		t.Fatalf("explicit start sent %q, want model:plain-1-high", got)
	}
	if got, err := f.m.AgentModels(t.Context(), id, b.Agent); err != nil || got.Value != "" || got.Next == nil || *got.Next != (hub.ModelUse{Model: "Plain 1", Effort: "high"}) {
		t.Fatalf("refused explicit AgentModels: %+v (%v)", got, err)
	}
	check(t, os.Remove(dir2+"/fails-model"))
	if got, err := f.m.ConfigureAgent(t.Context(), AgentChoice{Device: "device", Key: "recover", Box: id, Agent: b.Agent, Run: b.Run, Model: "plain-1"}); err != nil ||
		got.Value != "plain-1" || got.Next == nil || *got.Next != (hub.ModelUse{Model: "Plain 1"}) {
		t.Fatalf("recover configure plain-1: %+v (%v)", got, err)
	}
	f.sendsAgy(t, b, "Recovered.")
	until(t, "recovered plain-1", func() bool { return agySent(t, dir2) == "model:plain-1-high model:plain-1 text" })
}
