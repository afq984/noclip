package boxes

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// What an agent in a box writes is told as what it's doing, with the paths under
// its folder.
func TestLiveActivity(t *testing.T) {
	f := newFleet(t, 1)
	var got []adapter.Activity
	f.events.Store(&AgentEvents{Activity: func(_ AgentRun, a adapter.Activity) {
		f.mu.Lock()
		defer f.mu.Unlock()
		got = append(got, a)
	}})
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.agent(t, id, "a", `say 1; echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Edit","input":{"file_path":"/work/docs/start.md"}}]}}'; `+
		`echo '{"type":"assistant","message":{"content":[{"type":"text","text":"Done."}]}}'; wait quit`)
	want := []adapter.Activity{{Step: "Edit docs/start.md"}, {Reply: "Done."}}
	until(t, "what it does", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Equal(got, want)
	})
}

// doing collects what the host's agents are told to be doing.
func (f *fleet) doing() (are func(t *testing.T, what string, want ...adapter.Activity)) {
	var got []adapter.Activity
	f.events.Store(&AgentEvents{Activity: func(_ AgentRun, a adapter.Activity) {
		f.mu.Lock()
		defer f.mu.Unlock()
		got = append(got, a)
	}})
	return func(t *testing.T, what string, want ...adapter.Activity) {
		t.Helper()
		until(t, what, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return slices.Equal(got, want)
		})
	}
}

// recalled is what a new hub reads of the only agent there is, and when it was.
func (f *fleet) recalled(t *testing.T) (what adapter.Activity, at int64) {
	t.Helper()
	told := 0
	f.m.recall(func(_ AgentRun, a adapter.Activity, then int64, _ map[string]int64) { what, at, told = a, then, told+1 })
	if told != 1 {
		t.Error("told", told, "times")
	}
	return what, at
}

func TestCodexActivity(t *testing.T) { codexPlaces(t, codexActivity) }

func codexActivity(t *testing.T, f *fleet, id string, rollout func(string) string) {
	f.paired(t, "dev_phone")
	are := f.doing()
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "says-prompt": codexTurn(thread1, "one", "inProgress") +
		codexItem("started", "one", `{"type":"commandExecution","id":"c","command":"/bin/bash -lc 'make test'","commandActions":[{"type":"unknown","command":"make test"}]}`) +
		codexItem("completed", "one", `{"type":"agentMessage","id":"m","text":"All done.\nMore."}`) + codexTurn(thread1, "one", "completed")}).Requested.Folder
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "one", Box: id, Harness: "codex", Folder: dir, Name: "helper"})
	check(t, err)
	f.ready(t, id, a.Agent)
	f.message(t, "dev_phone", id, a.Agent, "Look.")
	are(t, "a turn", adapter.Activity{Step: "make test"}, adapter.Activity{Done: true}, adapter.Activity{Reply: "All done."}, adapter.Activity{Done: true})

	path := rollout(thread1)
	row := func(at, rest string) string {
		return `{"timestamp":"2026-12-26T00:0` + at + `:00Z","type":` + rest + "}\n"
	}
	check(t, os.WriteFile(path, []byte(row("1", `"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Look."}]}`)+
		row("2", `"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I'll look."}]}`)+
		row("3", `"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"c","changes":{"`+dir+`/a.go":{"type":"delete"}}}}`)), 0600))
	what, at := f.recalled(t)
	if want := (adapter.Activity{Step: "Edit a.go", Reply: "I'll look."}); what != want || at != time.Date(2026, 12, 26, 0, 3, 0, 0, time.UTC).UnixMilli() {
		t.Error("recalled", what, at)
	}
}

func TestAgyActivity(t *testing.T) {
	f := toldFleet(t)
	are := f.doing()
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, launch.HostID, a.Agent)
	w := f.promptAgy(t, a.Agent, thread1, "one")
	say(t, dir, agyChunk(thread1, 1, "I'll lo")+agyChunk(thread1, 1, "ok.")+
		agyUpdate(thread1, "tool_call", `"toolCallId":"c","name":"read_file","rawInput":{"Path":"`+dir+`/docs/a.md"},"status":"in_progress"`))
	are(t, "a step", adapter.Activity{Step: "Read docs/a.md"})
	say(t, dir, agyChunk(thread1, 3, "All ")+agyChunk(thread1, 3, "done.\nMore.")+acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`)+
		agyUpdate(thread1, "tool_call", `"toolCallId":"d","name":"run_command","rawInput":{"CommandLine":"make long"},"status":"in_progress"`))
	are(t, "its end, and then the next", adapter.Activity{Step: "Read docs/a.md"}, adapter.Activity{Reply: "All done."}, adapter.Activity{Done: true}, adapter.Activity{Step: "make long"})

	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	at := func(n int) string { return proto(1, proto(1, 1798000000+n)) }
	file.put(0, 14, 3, at(0), proto(19, proto(2, "Look.")))
	file.put(1, 15, 3, at(1), proto(20, proto(1, "I'll look.")))
	file.put(2, 132, 2, at(2)+proto(4, proto(1, "c")+proto(2, "run_command")+proto(3, `{"CommandLine":"make"}`)), proto(140, ""))
	what, when := f.recalled(t)
	if want := (adapter.Activity{Step: "make", Reply: "I'll look."}); what != want || when != 1798000002000 {
		t.Error("recalled", what, when)
	}
	const asked = `{"questions":[{"question":"Which color?","options":["Blue","Green"]}]}`
	file.put(3, 132, 9, at(3)+proto(4, proto(1, "q")+proto(2, "ask_question")+proto(3, asked)), proto(140, ""))
	if what, when = f.recalled(t); what.Reply != "Which color?" || when != 1798000003000 {
		t.Error("recalled of a question", what, when)
	}
}
