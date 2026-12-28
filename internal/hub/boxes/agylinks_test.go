package boxes

import (
	"os"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
)

// A user's row is of whoever sent the message that Antigravity worked on as it wrote its first step
// or call. Until then, and if it's a terminal's, nobody knows.
func TestAgySenders(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	boss, _ := f.agyAgent(t, "boss", thread2)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, boss.Agent)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	page := f.page(t, a.Agent)
	// from is whom the page has the row from: "user", an agent or "unknown".
	from := func(idx int64) string {
		page.look()
		e := page.have[(idx+1)*4096]
		switch {
		case len(e.Events) == 0 || e.Events[0].User == nil:
			return "no row"
		case e.Events[0].User.From == nil:
			return "user"
		case e.Events[0].User.From.Agent == "":
			return "unknown"
		}
		return e.Events[0].User.From.Agent
	}
	is := func(idx int64, want string) {
		t.Helper()
		var got string
		defer func() {
			if t.Failed() {
				t.Logf("row %d is from %s, not %s", idx, got, want)
			}
		}()
		until(t, "a row from "+want, func() bool { got = from(idx); return got == want })
	}
	// opens waits until the next message is written, and puts its row into the file.
	sent := 0
	opens := func(idx int) {
		t.Helper()
		sent++
		until(t, "the message", func() bool { return len(agyHeard(t, dir)) == sent })
		text := agyHeard(t, dir)[sent-1]
		file.turn++
		file.asks(idx, text)
		is(int64(idx), "unknown")
	}
	ends := func() {
		t.Helper()
		turn := func() (line string) {
			check(t, f.db.DB.QueryRow("SELECT coalesce(turn,'') FROM box_drivers WHERE box=? AND agent=?", id, a.Agent).Scan(&line))
			return line
		}
		line := turn()
		say(t, dir, acpReply("session/prompt", line, `{"stopReason":"end_turn"}`))
		until(t, "the turn's end", func() bool { return turn() != line })
	}

	// By a step, while the turn goes on. The app hears that its message is in, and where.
	var told atomic.Bool
	f.m.OnAgents(AgentEvents{Changed: func(AgentRun) {
		if count(t, f.db, "agy_prompts WHERE line IS NOT NULL") == 1 {
			told.Store(true)
		}
	}})
	first := f.sendsAgy(t, a, "One.")
	opens(0)
	before := f.appSays(t, "device")[first]
	if before.State != "sending" {
		t.Errorf("before a word of it the app hears %+v", before)
	}
	file.says(1, 8, "ready")
	say(t, dir, agyChunk(thread1, 1, "ready"))
	is(0, "user")
	until(t, "the change to be told", told.Load)
	started := func() {
		t.Helper()
		got := f.appSays(t, "device")[first]
		if uid := page.have[4096].Events[0].UID; got.State != "done" || !slices.Equal(got.Receipt, []string{"started"}) || got.PromptUID != uid || got.Version <= before.Version {
			t.Errorf("the app hears %+v of the row %s", got, uid)
		}
	}
	started()
	ends()
	started()
	other := newAgySteps(t, f.s.Home, thread2, "WAL")
	other.turn = file.turn
	other.asks(0, "in a terminal")
	page = f.page(t, boss.Agent)
	is(0, "unknown") // though its number is the same
	page = f.page(t, a.Agent)
	file.turn++
	file.asks(2, "in a terminal")
	is(2, "unknown")

	// By a call, once a late word on an earlier message led to nothing new.
	_, err := f.m.SaveAgentRequest(t.Context(), f.s, AgentRequest{Box: id, Agent: boss.Agent, Run: boss.Run, Key: "k", To: a.Agent, Text: "Two."}, func() error { return nil })
	check(t, err)
	opens(3)
	say(t, dir, agyChunk(thread1, 1, "late"))
	until(t, "the late word", func() bool { return count(t, f.db, "agy_prompts WHERE line IS NULL AND message='step-1'") == 1 })
	file.runs(4, 2, "")
	say(t, dir, agyUpdate(thread1, "tool_call", `"toolCallId":"call_1","name":"run_command","status":"in_progress"`))
	is(3, boss.Agent)
	ends()

	// A row that comes after the frame is found at the end of the turn. What stands in the way of
	// that is over with the next hub.
	third := f.sendsAgy(t, a, "Three.")
	opens(5)
	say(t, dir, agyChunk(thread1, 6, "done"))
	until(t, "a step", func() bool { return count(t, f.db, "agy_prompts WHERE line IS NULL AND message='step-6'") == 1 })
	file.says(6, 3, "done")
	f.exec(t, "CREATE TEMP TRIGGER cut BEFORE UPDATE OF line ON main.agy_prompts BEGIN SELECT RAISE(ABORT,'cut'); END")
	ends()
	is(5, "unknown")
	f.hub(t)
	f.hear()
	f.opened(t, id)
	page = f.page(t, a.Agent)
	is(5, "user")
	if got := f.appSays(t, "device")[third]; got.PromptUID != page.have[6*4096].Events[0].UID {
		t.Errorf("the app hears %+v", got)
	}
	fourth := f.sendsAgy(t, a, "Four.")
	opens(7)
	say(t, dir, agyChunk(thread1, 8, "yes"))
	until(t, "another step", func() bool { return count(t, f.db, "agy_prompts WHERE line IS NULL AND message='step-8'") == 1 })
	f.quiet(id, a.Agent) // it has looked
	is(7, "unknown")
	file.says(8, 3, "yes")
	ends()
	is(7, "user")
	if got := f.appSays(t, "device")[fourth]; got.State != "done" {
		t.Errorf("the app hears %+v", got)
	}

	// An answer goes ahead of a message that waited longer, and has no row. The other one's is still found.
	f.sendsAgy(t, a, "Ask me.")
	opens(9)
	waited := f.sendsAgy(t, a, "Later.")
	asks := func(call, kind, status string) string {
		return agyUpdate(thread1, kind, `"toolCallId":"`+call+`","name":"ask_question","status":"`+status+`"`)
	}
	say(t, dir, asks("which", "tool_call", "in_progress")+asks("which", "tool_call_update", "pending"))
	ends()
	answer := f.sendsAgy(t, a, "Blue.")
	sent++
	until(t, "the answer", func() bool { return len(agyHeard(t, dir)) == sent })
	say(t, dir, asks("another", "tool_call_update", "completed"))
	f.quiet(id, a.Agent)
	written := f.appSays(t, "device")[answer]
	if written.State != "sending" {
		t.Errorf("before the question is over the app hears %+v", written)
	}
	say(t, dir, asks("which", "tool_call_update", "completed"))
	until(t, "the app to hear that it's taken", func() bool { return f.appSays(t, "device")[answer].State == "done" })
	if got := f.appSays(t, "device"); !slices.Equal(got[answer].Receipt, []string{"started"}) || got[answer].PromptUID != "" || got[answer].Version <= written.Version || got[waited].State != "queued" {
		t.Errorf("the app hears %+v of the answer, %+v of the other", got[answer], got[waited])
	}
	ends()
	opens(10)
	file.says(11, 8, "now")
	say(t, dir, agyChunk(thread1, 11, "now"))
	is(10, "user")
	ends()

	// The same words twice, the first time to no reply. Nobody knows of that one.
	f.sendsAgy(t, a, "continue")
	opens(12)
	ends()
	f.sendsAgy(t, a, "continue")
	opens(13)
	file.says(14, 8, "going")
	say(t, dir, agyChunk(thread1, 14, "going"))
	is(13, "user")
	is(12, "unknown")
	ends()

	// Nor once it's answered after all, while the next one waits for its first word.
	f.sendsAgy(t, a, "more")
	opens(15)
	file.turn -= 2
	file.says(16, 3, "late")
	file.turn += 2
	say(t, dir, agyChunk(thread1, 16, "late"))
	f.quiet(id, a.Agent)
	is(12, "unknown")
	file.says(17, 8, "more")
	say(t, dir, agyChunk(thread1, 17, "more"))
	is(15, "user")
	ends()

	// A new run goes on in the same file, where a terminal has just said the same.
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	file.turn++
	file.asks(18, "again")
	check(t, os.WriteFile(dir+"/says", nil, 0600))
	a.Run, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run})
	check(t, err)
	f.ready(t, id, a.Agent)
	f.sendsAgy(t, a, "again")
	page = f.page(t, a.Agent)
	opens(19)
	file.says(20, 8, "yes")
	say(t, dir, agyChunk(thread1, 20, "yes"))
	for idx, want := range map[int64]string{0: "user", 2: "unknown", 3: boss.Agent, 5: "user", 7: "user", 10: "user", 12: "unknown", 13: "user", 15: "user", 18: "unknown", 19: "user"} {
		is(idx, want)
	}
}
