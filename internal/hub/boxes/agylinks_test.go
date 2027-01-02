package boxes

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
)

// from waits until the page has the user's row idx from want: "user", an agent or "unknown".
func (e *eyes) from(t *testing.T, idx int64, want string) {
	t.Helper()
	got := "no row"
	defer func() {
		if t.Failed() {
			t.Logf("row %d is from %s, not %s", idx, got, want)
		}
	}()
	until(t, "a row from "+want, func() bool {
		e.look()
		if row := e.have[(idx+1)*4096]; len(row.Events) > 0 && row.Events[0].User != nil {
			if from := row.Events[0].User.From; from == nil {
				got = "user"
			} else if got = from.Agent; got == "" {
				got = "unknown"
			}
		}
		return got == want
	})
}

// endsAgy has the open turn of an agent of Antigravity's end, which no other then has.
func (f *fleet) endsAgy(t *testing.T, a StartedAgent, dir string) {
	t.Helper()
	turn := func() (line string) {
		check(t, f.db.DB.QueryRow("SELECT coalesce(turn,'') FROM box_drivers WHERE box=? AND agent=?", cmp.Or(f.agents, launch.HostID), a.Agent).Scan(&line))
		return line
	}
	line := turn()
	say(t, dir, acpReply("session/prompt", line, `{"stopReason":"end_turn"}`))
	until(t, "the turn's end", func() bool { return turn() != line })
}

// linked is how many messages have their row for good.
func (f *fleet) linked(t *testing.T) int {
	t.Helper()
	return count(t, f.db, "agy_prompts WHERE line IS NOT NULL")
}

// links waits until n have.
func (f *fleet) links(t *testing.T, n int) {
	t.Helper()
	until(t, fmt.Sprint(n, " links"), func() bool { return f.linked(t) == n })
}

// A user's row is of whoever sent the message that Antigravity worked on as it wrote its first step
// or call. Until then the first row with the message's words is taken for it. Who wrote in a terminal
// nobody knows.
func TestAgySenders(t *testing.T) { agyPlaces(t, agySenders) }

func agySenders(t *testing.T, f *fleet, id string) {
	boss, _ := f.agyAgent(t, "boss", thread2)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, boss.Agent)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	page := f.page(t, a.Agent)
	is := func(idx int64, want string) { t.Helper(); page.from(t, idx, want) }
	// opens waits until the next message is written, and puts its row into the file.
	sent := 0
	opens := func(idx int, from string) {
		t.Helper()
		sent++
		until(t, "the message", func() bool { return len(agyHeard(t, dir)) == sent })
		text := agyHeard(t, dir)[sent-1]
		file.turn++
		had := f.linked(t)
		file.asks(idx, text)
		is(int64(idx), from)
		if f.linked(t) != had {
			t.Fatal("linked before a word of it")
		}
	}
	ends := func() { t.Helper(); f.endsAgy(t, a, dir) }

	// By a step, while the turn goes on. The app hears that its message is in, and where.
	var told atomic.Bool
	f.events.Store(&AgentEvents{Changed: func(AgentRun) {
		if count(t, f.db, "agy_prompts WHERE line IS NOT NULL") == 1 {
			told.Store(true)
		}
	}})
	first := f.sendsAgy(t, a, "One.")
	opens(0, "user")
	before, uid := f.appSays(t, "device")[first], page.have[4096].Events[0].UID
	if before.State != "sending" || before.PromptUID != uid {
		t.Errorf("before a word of it the app hears %+v of the row %s", before, uid)
	}
	file.says(1, 8, "ready")
	say(t, dir, agyChunk(thread1, 1, "ready"))
	until(t, "the change to be told", told.Load)
	is(0, "user")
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
	opens(3, boss.Agent)
	say(t, dir, agyChunk(thread1, 1, "late"))
	f.quiet(id, a.Agent)
	file.runs(4, 2, "")
	say(t, dir, agyUpdate(thread1, "tool_call", `"toolCallId":"call_1","name":"run_command","status":"in_progress"`))
	f.links(t, 2)
	is(3, boss.Agent)
	ends()

	// A row that comes after the frame is found at the end of the turn. What stands in the way of
	// that is over with the next hub.
	third := f.sendsAgy(t, a, "Three.")
	opens(5, "user")
	say(t, dir, agyChunk(thread1, 6, "done"))
	until(t, "a step", func() bool { return count(t, f.db, "agy_prompts WHERE line IS NULL AND message='step-6'") == 1 })
	file.says(6, 3, "done")
	f.exec(t, "CREATE TEMP TRIGGER cut BEFORE UPDATE OF line ON main.agy_prompts BEGIN SELECT RAISE(ABORT,'cut'); END")
	ends()
	f.quiet(id, a.Agent)
	is(5, "user")
	if f.linked(t) != 2 {
		t.Fatal("linked all the same")
	}
	f.hub(t)
	f.hear()
	f.opened(t, id)
	page = f.page(t, a.Agent)
	f.links(t, 3)
	is(5, "user")
	if got := f.appSays(t, "device")[third]; got.PromptUID != page.have[6*4096].Events[0].UID {
		t.Errorf("the app hears %+v", got)
	}
	fourth := f.sendsAgy(t, a, "Four.")
	opens(7, "user")
	say(t, dir, agyChunk(thread1, 8, "yes"))
	until(t, "another step", func() bool { return count(t, f.db, "agy_prompts WHERE line IS NULL AND message='step-8'") == 1 })
	f.quiet(id, a.Agent) // it has looked
	if f.linked(t) != 3 {
		t.Fatal("linked to a step that isn't there")
	}
	file.says(8, 3, "yes")
	ends()
	f.links(t, 4)
	is(7, "user")
	if got := f.appSays(t, "device")[fourth]; got.State != "done" {
		t.Errorf("the app hears %+v", got)
	}

	// An answer goes ahead of a message that waited longer, and has no row. The other one's is still found.
	f.sendsAgy(t, a, "Ask me.")
	opens(9, "user")
	asks := func(call, kind, status string) string {
		return agyUpdate(thread1, kind, `"toolCallId":"`+call+`","name":"ask_question","status":"`+status+`"`)
	}
	say(t, dir, asks("which", "tool_call", "in_progress")+asks("which", "tool_call_update", "pending"))
	waitAgyQuestion(t, f)
	waited := f.sendsAgy(t, a, "Later.")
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
	looked := func() (words [][32]byte) {
		t.Helper()
		sent, err := f.m.agySent(t.Context(), viewKey{box: id, agent: a.Agent}, thread1)
		check(t, err)
		for _, m := range sent {
			words = append(words, m.Words)
		}
		return words
	}
	if slices.Contains(looked(), sha256.Sum256([]byte("Blue."))) {
		t.Error("the answer's row is looked for")
	}
	ends()
	opens(10, "user")
	file.says(11, 8, "now")
	say(t, dir, agyChunk(thread1, 11, "now"))
	f.links(t, 6)
	is(10, "user")
	ends()

	// The same words twice, the first time to no reply. That one is found when its turn is over.
	had := f.linked(t)
	f.sendsAgy(t, a, "continue")
	opens(12, "user")
	ends()
	f.links(t, had+1)
	f.sendsAgy(t, a, "continue")
	opens(13, "user")
	file.says(14, 8, "going")
	say(t, dir, agyChunk(thread1, 14, "going"))
	f.links(t, had+2)
	is(13, "user")
	is(12, "user")
	ends()

	// A late word on it says nothing of the next one, which waits for its first.
	f.sendsAgy(t, a, "more")
	opens(15, "user")
	file.turn -= 2
	file.says(16, 3, "late")
	file.turn += 2
	say(t, dir, agyChunk(thread1, 16, "late"))
	f.quiet(id, a.Agent)
	had = f.linked(t)
	file.says(17, 8, "more")
	say(t, dir, agyChunk(thread1, 17, "more"))
	f.links(t, had+1)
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
	opens(19, "user")
	file.says(20, 8, "yes")
	say(t, dir, agyChunk(thread1, 20, "yes"))
	for idx, want := range map[int64]string{0: "user", 2: "unknown", 3: boss.Agent, 5: "user", 7: "user", 10: "user", 12: "user", 13: "user", 15: "user", 18: "unknown", 19: "user"} {
		is(idx, want)
	}
	until(t, "all rows to be found", func() bool { return len(looked()) == 0 })
}

// The row of the previous prompt is still found after a subsequent write,
// even when the row arrived after its output frame.
func TestAgySendersOneAfterTheOther(t *testing.T) {
	const id = launch.HostID
	for _, late := range []bool{false, true} {
		f := toldFleet(t)
		a, dir := f.agyAgent(t, "one", thread1)
		f.ready(t, id, a.Agent)
		file := newAgySteps(t, f.s.Home, thread1, "WAL")
		page := f.page(t, a.Agent)
		f.sendsAgy(t, a, "One.")
		until(t, "the first", func() bool { return len(agyHeard(t, dir)) == 1 })
		file.asks(0, "One.")
		if late {
			say(t, dir, agyChunk(thread1, 1, "ready"))
			until(t, "a step", func() bool { return count(t, f.db, "agy_prompts WHERE line IS NULL AND message='step-1'") == 1 })
			f.quiet(id, a.Agent)
		}
		file.says(1, 3, "ready")
		say(t, dir, agyChunk(thread1, 1, "ready"))
		f.endsAgy(t, a, dir)
		f.sendsAgy(t, a, "Two.")
		until(t, "the second", func() bool { return len(agyHeard(t, dir)) == 2 })
		f.links(t, 1)
		page.from(t, 0, "user")
		file.turn++
		file.asks(2, "Two.")
		file.says(3, 3, "yes")
		say(t, dir, agyChunk(thread1, 3, "yes"))
		f.links(t, 2)
		page.from(t, 2, "user")
	}
}

// A turn that ended without a word or a call leads to no row. Its message is the only one that came
// since it was written, and before the next.
func TestAgySendersWithoutAWord(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	boss, _ := f.agyAgent(t, "boss", thread2)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, boss.Agent)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	page := f.page(t, a.Agent)
	idx, sent := 0, 0
	row := func(text string) { t.Helper(); file.turn++; file.asks(idx, text); idx++ }
	// sends waits until the message is written, from the user or the boss.
	sends := func(from, text string) string {
		t.Helper()
		if from == "user" {
			f.sendsAgy(t, a, text)
		} else {
			_, err := f.m.SaveAgentRequest(t.Context(), f.s, AgentRequest{Box: id, Agent: boss.Agent, Run: boss.Run, Key: text, To: a.Agent, Text: text}, func() error { return nil })
			check(t, err)
		}
		sent++
		until(t, "the message", func() bool { return len(agyHeard(t, dir)) == sent })
		return agyHeard(t, dir)[sent-1]
	}
	ends := func() { t.Helper(); f.endsAgy(t, a, dir); f.quiet(id, a.Agent) }

	// What the file had before the second one isn't known, so neither can be told from a terminal's.
	first := sends("user", "First.")
	f.exec(t, "CREATE TEMP TRIGGER blind AFTER INSERT ON main.agy_prompts BEGIN UPDATE agy_prompts SET above=NULL WHERE hub_id=new.hub_id; END")
	f.sendsAgy(t, a, "Second.")
	sent++
	until(t, "the second", func() bool { return len(agyHeard(t, dir)) == sent })
	row(first)
	var firstLine string
	check(t, f.db.DB.QueryRow("SELECT line_id FROM box_requests WHERE job=? AND kind='message' ORDER BY hub_id LIMIT 1", a.Run).Scan(&firstLine))
	say(t, dir, acpReply("session/prompt", firstLine, `{"stopReason":"end_turn"}`))
	f.exec(t, "DROP TRIGGER blind")
	f.quiet(id, a.Agent)
	row("Second.")
	ends()

	// An error, whose step names no turn, and an Interrupt before the first word.
	row(sends("user", "One."))
	file.put(idx, 17, 3, "", proto(24, proto(3, proto(1, "Ended")+proto(2, "Error 429"))))
	file.exec("UPDATE steps SET metadata=? WHERE idx=?", []byte(proto(35, fmt.Sprintf("%032d", idx))), idx)
	idx++
	say(t, dir, agyChunk(thread1, idx-1, "\n⚠ agent executor error: Error 429\n"))
	ends()
	f.links(t, 1)
	page.from(t, 2, "user")
	row(sends(boss.Agent, "Two."))
	ends()
	f.links(t, 2)
	page.from(t, 4, boss.Agent)

	// The next write follows the end immediately.
	three := sends("user", "Three.")
	row(three)
	f.endsAgy(t, a, dir)
	f.sendsAgy(t, a, "Four.")
	sent++
	until(t, "the fourth", func() bool { return len(agyHeard(t, dir)) == sent })
	row("Four.")
	f.links(t, 3)
	page.from(t, 5, "user")
	ends()
	f.links(t, 4)
	page.from(t, 6, "user")

	// A terminal wrote too: beside it, with the same words, or instead of it. The first of two is
	// taken for the message only for a while.
	row(sends("user", "Five."))
	row("Five.")
	page.from(t, 7, "user")
	page.from(t, 8, "unknown")
	ends()
	sends("user", "Six.")
	row("in a terminal")
	page.from(t, 9, "unknown")
	ends()
	row(sends("user", "Seven."))
	ends()
	f.links(t, 5)
	page.from(t, 10, "user")

	// All that came was a late word on the one before.
	row(sends(boss.Agent, "Eight."))
	file.turn--
	file.says(idx, 3, "late")
	file.turn++
	say(t, dir, agyChunk(thread1, idx, "late"))
	until(t, "the late word", func() bool {
		return count(t, f.db, fmt.Sprintf("agy_prompts WHERE line IS NULL AND message='step-%d'", idx)) == 1
	})
	ends()
	f.links(t, 6)
	page.from(t, 11, boss.Agent)
	page.from(t, 10, "user")
	for _, n := range []int64{0, 1, 7, 8, 9} {
		page.from(t, n, "unknown")
	}
}

// A late word on a message that got no answer says nothing of the next one.
func TestAgySendersLateWord(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	boss, _ := f.agyAgent(t, "boss", thread2)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, boss.Agent)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	page := f.page(t, a.Agent)
	for i, second := range []string{boss.Agent, "user"} {
		row, was := 4*i, 2*i
		f.sendsAgy(t, a, "No answer.")
		until(t, "the first", func() bool { return len(agyHeard(t, dir)) == was+1 })
		file.turn++
		file.asks(row, "No answer.")
		f.endsAgy(t, a, dir)
		rid := ""
		if second == "user" {
			rid = f.sendsAgy(t, a, "Two.")
		} else {
			_, err := f.m.SaveAgentRequest(t.Context(), f.s, AgentRequest{Box: id, Agent: boss.Agent, Run: boss.Run, Key: "k", To: a.Agent, Text: "Two."}, func() error { return nil })
			check(t, err)
		}
		until(t, "the second", func() bool { return len(agyHeard(t, dir)) == was+2 })
		file.says(row+1, 3, "late")
		file.turn++
		file.asks(row+2, agyHeard(t, dir)[was+1])
		say(t, dir, agyChunk(thread1, row+1, "late"))
		until(t, "the late word", func() bool {
			return count(t, f.db, fmt.Sprintf("agy_prompts WHERE line IS NULL AND message='step-%d'", row+1)) == 1
		})
		f.quiet(id, a.Agent)
		f.links(t, was+1)
		page.from(t, int64(row), "user")
		page.from(t, int64(row+2), second)
		file.says(row+3, 3, "answer")
		say(t, dir, agyChunk(thread1, row+3, "answer"))
		f.links(t, was+2)
		page.from(t, int64(row+2), second)
		page.from(t, int64(row), "user")
		if uid := page.have[int64(row+3)*4096].Events[0].UID; rid != "" && f.appSays(t, "device")[rid].PromptUID != uid {
			t.Error("the app doesn't find its message")
		}
		f.endsAgy(t, a, dir)
	}
}

// lockedAgy has an agent say a step of its first message's turn while its file can't be read.
func lockedAgy(t *testing.T) (*fleet, StartedAgent, *agySteps) {
	t.Helper()
	const id = launch.HostID
	f := toldFleet(t)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "DELETE")
	f.sendsAgy(t, a, "One.")
	until(t, "the message", func() bool { return len(agyHeard(t, dir)) == 1 })
	file.asks(0, "One.")
	file.says(1, 8, "ready")
	file.exec("BEGIN EXCLUSIVE")
	say(t, dir, agyChunk(thread1, 1, "ready"))
	until(t, "a step", func() bool { return count(t, f.db, "agy_prompts WHERE message='step-1'") == 1 })
	return f, a, file
}

// The hub looks by itself again at a file that it couldn't read.
func TestAgySendersLockedFile(t *testing.T) {
	f, a, file := lockedAgy(t)
	f.quiet(launch.HostID, a.Agent)
	file.exec("COMMIT")
	f.links(t, 1)
	f.page(t, a.Agent).from(t, 0, "user")
}

// However many looks failed, the next one that can read the file finds the row. The log has the
// first of them, and there's a rest after each.
func TestAgySendersLockedForLong(t *testing.T) {
	f, _, file := lockedAgy(t)
	r := f.opened(t, launch.HostID)
	all, err := r.liveAgents(t.Context())
	check(t, err)
	x, a := &liveLoop{router: r, m: f.m}, all[0]
	closeAgyHub(t, f) // whose own loop looks too
	var said logged
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	pass := func() { x.link(t.Context(), a); x.beside.Wait() }
	began := time.Now()
	pass()
	pass()
	pass()
	if took := time.Since(began); took < 3*linkAgain {
		t.Error("three looks took only", took)
	}
	if got := said.String(); strings.Count(got, "the row of message") != 1 {
		t.Errorf("the log says %q", got)
	}
	file.exec("COMMIT")
	pass()
	if count(t, f.db, "agy_prompts WHERE line IS NOT NULL") != 1 {
		t.Error("the row isn't found once the file can be read")
	}
}

func TestAgySteerLinks(t *testing.T) {
	const id = launch.HostID
	f := toldFleet(t)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	send := func(n int, text string) string {
		t.Helper()
		f.sendsAgy(t, a, text)
		until(t, "prompt", func() bool { return len(agyHeard(t, dir)) == n })
		var line string
		check(t, f.db.DB.QueryRow("SELECT turn FROM box_drivers WHERE agent=?", a.Agent).Scan(&line))
		return line
	}
	first := send(1, "one")
	file.asks(0, "one")
	file.says(1, 3, "busy")
	second := send(2, "two")
	say(t, dir, acpReply("session/prompt", first, `{"stopReason":"end_turn"}`))
	third := send(3, "three")
	say(t, dir, acpReply("session/prompt", second, `{"stopReason":"end_turn"}`))
	file.asks(2, "two")
	file.asks(3, "three")
	file.says(4, 3, "final")
	say(t, dir, agyChunk(thread1, 4, "final")+acpReply("session/prompt", third, `{"stopReason":"end_turn"}`))
	f.links(t, 3)
	for idx, want := range map[int]string{0: first, 2: second, 3: third} {
		var got string
		check(t, f.db.DB.QueryRow("SELECT line FROM agy_prompts WHERE idx=?", idx).Scan(&got))
		if got != want {
			t.Errorf("step %d linked to %s, want %s", idx, got, want)
		}
	}
}

// Two writes precede the first row. The driver sees the first reply while
// the second prompt is current, even for two identical messages.
func TestAgyDelayedPrompt(t *testing.T) {
	for _, second := range []string{"two", "one"} {
		t.Run(second, func(t *testing.T) {
			ctx := t.Context()
			p := newAgyPeer(t)
			p.paired(t, "device")
			check(t, p.claim(t, p.k.startKey, thread1))
			p.exec(t, "UPDATE box_processes SET startup='ready'")
			r := router{local: localRecords{db: p.db, id: launch.HostID}, home: t.TempDir()}
			a := liveAgent{child: p.k, session: thread1}
			file := newAgySteps(t, r.home, thread1, "WAL")
			write := func(text string) input {
				t.Helper()
				p.holdFor(t, p.k, "x", text)
				heads, err := p.holdHeads(ctx, p.b)
				check(t, err)
				w, send, err := p.promote(ctx, heads[0], &gate{above: r.agyAbove(ctx, heads[0])})
				if err != nil || !send {
					t.Fatalf("promote %q: %v %v", text, send, err)
				}
				check(t, p.settleInput(ctx, w, client.Written))
				return w
			}
			link := func(w input, look string, want bool) {
				t.Helper()
				found, err := r.linkPrompt(ctx, &a, fmt.Sprint(w.HubID, " ", look))
				if err != nil || found != want {
					t.Fatalf("link %d: %v %v, want %v", w.HubID, found, err, want)
				}
			}
			one, two := write("one"), write(second)
			file.asks(0, "one")
			file.says(1, 3, "busy")
			p.writes(t, p.k, agyChunk(thread1, 1, "busy"))
			if count(t, p.db, "agy_prompts WHERE message='step-1'") != 1 {
				t.Fatal("missing early evidence")
			}
			link(two, "step-1", false)
			p.writes(t, p.k, acpReply("session/prompt", one.LineID, `{"stopReason":"end_turn"}`))
			link(one, "over", false)
			file.turn++
			file.asks(2, second)
			p.writes(t, p.k, acpReply("session/prompt", two.LineID, `{"stopReason":"end_turn"}`))
			// A newer group is in the file before the links are looked up.
			three := write("three")
			file.turn++
			// Even an unambiguous output step must agree with the saved words.
			file.asks(3, "in a terminal")
			file.says(4, 3, "other")
			p.writes(t, p.k, agyChunk(thread1, 4, "other"))
			link(three, "step-4", false)
			link(two, "step-1 over", true)
			link(one, "over", true)
			for idx, want := range map[int]string{0: one.LineID, 2: two.LineID} {
				var got string
				check(t, p.db.DB.QueryRow("SELECT line FROM agy_prompts WHERE idx=?", idx).Scan(&got))
				if got != want {
					t.Fatalf("step %d linked to %s, want %s", idx, got, want)
				}
			}
		})
	}
}
