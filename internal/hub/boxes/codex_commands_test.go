package boxes

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

const tidySkill = `[{"cwd":"/w","skills":[{"name":"tidy","description":"Tidies.","path":"/w/tidy/SKILL.md","scope":"repo","enabled":true}]}]`

func codexCompacts(thread, turn string) string {
	return fmt.Sprintf(`{"method":"item/started","params":{"threadId":%q,"turnId":%q,"item":{"type":"contextCompaction","id":"k"}}}`+"\n", thread, turn)
}

// Which line a message goes as, when, and what is kept of it, is decided where it's made a write.
func TestCodexCommandLines(t *testing.T) {
	p := newCodexPeer(t, "create", "")
	p.paired(t, "device")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.writes(t, p.k, threadReply(thread1), `{"id":"skills/list/0:`+firstLine+`","result":{"data":`+tidySkill+"}}\n")
	next := func() (w input, send bool, err error) {
		t.Helper()
		heads, err := p.holdHeads(t.Context(), p.b)
		check(t, err)
		if len(heads) == 0 {
			t.Fatal("nothing is on hold")
		}
		return p.dispatchHeld(t.Context(), heads[0])
	}
	waits := func(why string) {
		t.Helper()
		if w, send, err := next(); send || err != nil {
			t.Fatalf("%s: sends %s (%v)", why, w.Body, err)
		}
	}
	goes := func(what, method string, has ...string) input {
		t.Helper()
		w, send, err := next()
		check(t, err)
		for _, s := range append(has, `"method":"`+method+`"`) {
			if !send || !strings.Contains(string(w.Body), s) {
				t.Fatalf("%s: sends %v %s, without %s", what, send, w.Body, s)
			}
		}
		return w
	}
	reads := func(what, rid, want string) {
		t.Helper()
		s, ok, err := ReadSend(t.Context(), p.db, "device", rid)
		check(t, err)
		if got := s.State + " " + s.Outcome; !ok || got != want {
			t.Errorf("%s: reads %q, want %q", what, got, want)
		}
	}
	written := func(w input) { t.Helper(); check(t, p.settleInput(t.Context(), w, client.Written)) }
	hold := func(text string) string { t.Helper(); return p.holdFor(t, p.k, "x", text) }
	accepts := func(w input, turn string) {
		t.Helper()
		p.writes(t, p.k, `{"id":"turn/start:`+w.LineID+`","result":{"turn":{"id":"`+turn+`","status":"inProgress"}}}`+"\n", codexTurn(thread1, turn, "inProgress"))
	}
	begun := func(turn string) (saved string) {
		t.Helper()
		check(t, p.db.DB.QueryRow("SELECT coalesce(max(command||' '||line),'') FROM codex_commands WHERE agent='x' AND turn=?", turn).Scan(&saved))
		return saved
	}

	// A command would break off the open turn, also between two steps, where a message goes in.
	p.writes(t, p.k, codexTurn(thread1, "one", "inProgress"), codexWorks("one"))
	compact, after := hold("/compact"), hold("After")
	waits("in a turn")
	p.writes(t, p.k, codexTurn(thread1, "one", "completed"))
	// What the box didn't take is the same command when it goes again.
	w := goes("the first time", "thread/compact/start")
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	reads("not written", compact, "queued ")
	w = goes("again", "thread/compact/start")
	written(w)
	waits("before the answer")
	p.writes(t, p.k, `{"id":"thread/compact/start:`+w.LineID+`","result":{}}`+"\n")
	reads("answered", compact, "sending ")
	waits("after the answer, which names no turn")
	p.writes(t, p.k, codexTurn(thread1, "two", "inProgress"), codexCompacts(thread1, "two"))
	reads("begun", compact, "done delivered")
	p.writes(t, p.k, codexWorks("two"))
	waits("in the compact")
	alone := func(what string, want bool) {
		t.Helper()
		if a, err := readAgent(t.Context(), p.db, p.k.Box, "x"); err != nil || a.TurnAlone != want {
			t.Errorf("%s: the turn takes no message: %v (%v)", what, a.TurnAlone, err)
		}
	}
	alone("in the compact", true)
	if got := begun("two"); got != "compact "+w.LineID {
		t.Errorf("the turn began with %q", got)
	}
	p.writes(t, p.k, codexTurn(thread1, "two", "completed"))
	w = goes("after it", "turn/start", `"text":"After"`)
	written(w)
	accepts(w, "three")
	reads("after it", after, "done delivered")
	alone("in a message's turn", false)
	if got := begun("three"); got != "" {
		t.Errorf("a message's turn began with %q", got)
	}

	// A skill goes into the open turn, and once more with its path if that doesn't take it.
	p.writes(t, p.k, codexWorks("three"))
	const skill = `{"name":"tidy","path":"/w/tidy/SKILL.md","type":"skill"}`
	tidy := hold("/tidy the\nshelf")
	w = goes("a skill", "turn/steer", skill, `/tidy the\nshelf`)
	written(w)
	p.writes(t, p.k, `{"id":"turn/steer:`+w.LineID+`","error":{"code":-32600,"message":"no"}}`+"\n")
	reads("not taken", tidy, "queued ")
	p.writes(t, p.k, codexTurn(thread1, "three", "completed"))
	w = goes("a skill again", "turn/start", skill, `/tidy the\nshelf`)
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	w = goes("a skill, the third time", "turn/start", skill)
	written(w)
	accepts(w, "four")
	p.writes(t, p.k, codexTurn(thread1, "four", "completed"))

	// Of two in a row, the turn of the first isn't the second's, whose answer names none. Nor is that
	// of a message, though it can compact before all else.
	first, second, last := hold("/compact"), hold("/compact"), hold("Last")
	w = goes("the first of two", "thread/compact/start")
	written(w)
	p.writes(t, p.k, `{"id":"thread/compact/start:`+w.LineID+`","result":{}}`+"\n", codexTurn(thread1, "first", "inProgress"),
		codexCompacts(thread1, "first"), codexTurn(thread1, "first", "completed"))
	reads("the first of two", first, "done delivered")
	was := begun("first")
	w = goes("the second of two", "thread/compact/start")
	written(w)
	p.writes(t, p.k, `{"id":"thread/compact/start:`+w.LineID+`","result":{}}`+"\n")
	reads("the second of two, answered", second, "sending ")
	waits("before the second's turn")
	if got := begun("first"); got != was {
		t.Errorf("the first's turn began with %q, then with %q", was, got)
	}
	p.writes(t, p.k, codexTurn(thread1, "second", "inProgress"), codexCompacts(thread1, "second"))
	reads("the second of two", second, "done delivered")
	if got := begun("second"); got != "compact "+w.LineID {
		t.Errorf("the second's turn began with %q", got)
	}
	p.writes(t, p.k, codexTurn(thread1, "second", "completed"))
	w = goes("after both", "turn/start", `"text":"Last"`)
	written(w)
	accepts(w, "last")
	reads("after both", last, "done delivered")
	p.writes(t, p.k, codexCompacts(thread1, "last"), codexTurn(thread1, "last", "completed"))
	third := hold("/compact")
	w = goes("after a turn that compacted", "thread/compact/start")
	written(w)
	p.writes(t, p.k, `{"id":"thread/compact/start:`+w.LineID+`","result":{}}`+"\n")
	reads("after a turn that compacted", third, "sending ")
	if got := begun("last"); got != "" {
		t.Errorf("a message's turn began with %q", got)
	}
	p.writes(t, p.k, codexTurn(thread1, "third", "inProgress"), codexCompacts(thread1, "third"), codexTurn(thread1, "third", "completed"))
	reads("its own turn", third, "done delivered")

	review := hold("/review the\ntests")
	w = goes("a review", "review/start", `"instructions":"the\ntests"`)
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	w = goes("a review again", "review/start", `"instructions":"the\ntests"`)
	written(w)
	p.writes(t, p.k, `{"id":"review/start:`+w.LineID+`","result":{"turn":{"id":"five","status":"inProgress"}}}`+"\n")
	reads("a review", review, "done delivered")
	// Codex would refuse the name that it has told so far.
	ends := func() (input, error) {
		t.Helper()
		s := boxSend{Device: "device", RID: randomRID(), Box: p.k.Box, Agent: "x", Run: p.k.Job, Kind: "interrupt", Turn: p.turnOf(t, p.k.Box, "x")}
		w, _, err := p.admitAtOnce(t.Context(), s, nil, true, true)
		return w, err
	}
	stops := func() bool {
		t.Helper()
		in, err := p.l.outputStart(t.Context(), p.k)
		check(t, err)
		_, ok, err := codecs["codex"].stop(input{child: p.k, request: request{Source: "device", Key: "stop", Kind: "stop"}}, in.Checkpoint, thread1, "five")
		check(t, err)
		return ok
	}
	if w, err := ends(); err != sendError("busy") || stops() {
		t.Errorf("an Interrupt before the turn within: %s (%v), a Stop interrupts %v", w.Body, err, stops())
	}
	p.writes(t, p.k, codexTurn(thread1, "inner", "inProgress"), codexWorks("five"))
	hold("Behind")
	waits("in a review")
	if w, err := ends(); err != nil || !strings.Contains(string(w.Body), `"turnId":"inner"`) || !stops() {
		t.Errorf("an Interrupt of the turn within: %s (%v), a Stop interrupts %v", w.Body, err, stops())
	} else {
		written(w)
	}
	p.reads(t, p.k, thread1, "five", "")
	if got := begun("five"); got != "review "+w.LineID {
		t.Errorf("the turn began with %q", got)
	}
	p.writes(t, p.k, codexTurn(thread1, "five", "completed"))
	turn := 5
	message := func(what, text string) {
		t.Helper()
		w := goes(what, "turn/start", text)
		if strings.Contains(string(w.Body), `"skill"`) {
			t.Errorf("%s: with a skill: %s", what, w.Body)
		}
		written(w)
		turn++
		accepts(w, fmt.Sprint("t", turn))
		p.writes(t, p.k, codexTurn(thread1, fmt.Sprint("t", turn), "completed"))
	}
	message("behind it", "Behind")
	// None of these is a command.
	for _, text := range []string{"/diff", "/home/jo/tidy", "/reviews", "Please /compact"} {
		hold(text)
		message(text, text)
	}
	// An earlier hub told the user that it goes as a message. So it does again if the box didn't take it.
	old := func(text string) {
		t.Helper()
		hold("Old")
		p.exec(t, `UPDATE box_requests SET body=CAST(?||char(10) AS BLOB),line_bytes=? WHERE state='held'`, `"`+text+`"`, len(text)+3)
	}
	old("/compact")
	check(t, p.settleInput(t.Context(), goes("of an earlier hub", "turn/start", `"text":"/compact"`), client.NotWritten))
	message("of an earlier hub, again", `"text":"/compact"`)
	old("/tidy up")
	message("a skill's name of an earlier hub", `"text":"/tidy up"`)
	hold("Work")
	w = goes("a turn", "turn/start")
	written(w)
	accepts(w, "steered")
	p.writes(t, p.k, codexWorks("steered"))
	old("/tidy up")
	w = goes("into the turn", "turn/steer", `"text":"/tidy up"`)
	written(w)
	p.writes(t, p.k, `{"id":"turn/steer:`+w.LineID+`","error":{"code":-32600,"message":"no"}}`+"\n", codexTurn(thread1, "steered", "completed"))
	message("not taken by the turn", `"text":"/tidy up"`)

	// Codex takes no words with it, so the user hears that they were not sent.
	turnedDown := func(what, want string) {
		t.Helper()
		heads, err := p.holdHeads(t.Context(), p.b)
		check(t, err)
		if reason, err := codecs["codex"].turnsDown(t.Context(), p.db.DB, &heads[0]); err != nil || reason != want {
			t.Errorf("%s is turned down with %q (%v), want %q", what, reason, err, want)
		} else if waits(what); reason != "" {
			check(t, p.discardHeld(t.Context(), heads[0], reason))
		}
	}
	words := hold("/compact the API")
	turnedDown("a /compact with words", "takes_no_words")
	reads("a /compact with words", words, "done refused")

	// Once Codex says that its skills changed, a message that may name one waits for the new list.
	asks := func() (n int) {
		t.Helper()
		in, err := p.l.outputStart(t.Context(), p.k)
		check(t, err)
		_, n = codex.Lists(in.Checkpoint.State)
		return n
	}
	answers := func(n int, says string) {
		t.Helper()
		p.writes(t, p.k, fmt.Sprintf(`{"id":"skills/list/%d:%s",%s}`+"\n", n, firstLine, says))
	}
	const changed = `{"method":"skills/changed","params":{}}` + "\n"
	lists := func(skills string) {
		t.Helper()
		answers(asks(), `"result":{"data":`+skills+"}")
	}
	hold("/tidy up")
	p.writes(t, p.k, changed)
	turnedDown("a skill, while that isn't known", "")
	lists(strings.ReplaceAll(tidySkill, "/w/tidy/", "/w/moved/"))
	w = goes("a skill that was moved", "turn/start", `"path":"/w/moved/SKILL.md"`)
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	p.writes(t, p.k, changed)
	lists("[]")
	turnedDown("a skill that went after it was written", "skill_gone")
	went := hold("/tidy up")
	turnedDown("a skill that has gone", "skill_gone")
	reads("a skill that has gone", went, "done refused")
	p.writes(t, p.k, changed)
	lists(tidySkill)
	hold("/tidy up")
	w = goes("a skill that is there again", "turn/start", skill)
	written(w)
	accepts(w, "again")
	p.writes(t, p.k, codexTurn(thread1, "again", "completed"))

	// What a message is was settled when it was held, or by the first list since. A skill that went
	// is refused, however many others there are, and a word that named none stays one.
	taken := func(w input) {
		t.Helper()
		written(w)
		turn++
		accepts(w, fmt.Sprint("t", turn))
		p.writes(t, p.k, codexTurn(thread1, fmt.Sprint("t", turn), "completed"))
	}
	full := strings.Replace(tidySkill, `"enabled":true}`, `"enabled":false}`, 1)
	for i := range 198 {
		full = strings.Replace(full, "]}]", fmt.Sprintf(`,{"name":"s%d","path":"/s/SKILL.md","enabled":true}]}]`, i), 1)
	}
	hold("/tidy up")
	hold("/mend it")
	p.writes(t, p.k, changed)
	lists(full)
	turnedDown("a skill that went as many came", "skill_gone")
	p.writes(t, p.k, changed)
	mends := strings.ReplaceAll(tidySkill, "tidy", "mend")
	lists(mends)
	if w = goes("a word that named no skill", "turn/start", `/mend it`); strings.Contains(string(w.Body), `"skill"`) {
		t.Errorf("it goes with a skill: %s", w.Body)
	}
	taken(w)
	// One that was held while Codex was asked is settled by the answer.
	p.writes(t, p.k, changed)
	hold("/patch it")
	lists(mends)
	p.writes(t, p.k, changed)
	lists(strings.ReplaceAll(tidySkill, "tidy", "patch"))
	if w = goes("a word that the answer had not", "turn/start", `/patch it`); strings.Contains(string(w.Body), `"skill"`) {
		t.Errorf("it goes with a skill: %s", w.Body)
	}
	taken(w)

	hold("/sew it")
	p.writes(t, p.k, changed)
	lists(strings.ReplaceAll(tidySkill, "tidy", "sew"))
	if w = goes("a word that Codex had no skill for as it was held", "turn/start", `/sew it`); strings.Contains(string(w.Body), `"skill"`) {
		t.Errorf("it goes with a skill: %s", w.Body)
	}
	taken(w)
	hold("/sew on")
	p.exec(t, "UPDATE codex_lists SET list='[]'")
	turnedDown("a skill that noclip has nothing of any more", "skill_gone")

	// One that the app may still offer in an open draft is no plain text, however many came and went.
	p.writes(t, p.k, changed)
	lists(tidySkill)
	p.writes(t, p.k, changed)
	lists(full)
	p.writes(t, p.k, changed)
	lists(strings.Replace(mends, "]}]", `,{"name":"sew","path":"/s/SKILL.md","enabled":true},{"name":"patch","path":"/s/SKILL.md","enabled":true}]}]`, 1))
	p.writes(t, p.k, changed)
	lists("[]")
	hold("/tidy up")
	turnedDown("a skill that went before the message came", "skill_gone")

	// Codex can't say what it has now: what noclip had isn't used, nor is a late answer.
	p.writes(t, p.k, changed)
	lists(tidySkill)
	hold("/tidy up")
	p.writes(t, p.k, changed)
	late := asks() - 1
	answers(late, `"result":{"data":`+tidySkill+"}")
	waits("after a late answer")
	for i := range 3 {
		waits(fmt.Sprint("after ", i, " failures"))
		answers(asks(), `"error":{"code":-32603,"message":"no"}`)
	}
	turnedDown("a skill that Codex can't say it has", "skill_gone")

	// Codex refuses one: the message says so, and the next goes.
	refused := hold("/compact")
	w = goes("a refused one", "thread/compact/start")
	written(w)
	p.writes(t, p.k, `{"id":"thread/compact/start:`+w.LineID+`","error":{"code":-32600,"message":"unknown variant"}}`+"\n")
	reads("refused", refused, "done failed")

	// What only a later hub knows is never sent as text, and the user can take it back.
	later := hold("/later")
	behind := hold("Behind it")
	p.exec(t, "UPDATE box_requests SET line_version='noclip-later/1' WHERE state='held' AND hub_id=(SELECT min(hub_id) FROM box_requests WHERE state='held')")
	if w, send, err := next(); send || err == nil {
		t.Errorf("a later hub's: sends %s", w.Body)
	}
	m := &Manager{store: p.db}
	if s, err := m.Cancel(t.Context(), "device", later); err != nil || s.Outcome != "cancelled" {
		t.Errorf("taken back: %+v (%v)", s, err)
	}
	reads("behind it", behind, "queued ")
	message("behind a later hub's", "Behind it")
	if n := count(t, p.db, "box_stream_ranges WHERE kind='fault'"); n != 0 {
		t.Error(n, "faults")
	}
}

// An agent's first message can name a skill: Codex is asked for them before its thread, and lists
// them again at a Resume. /review runs, and an Interrupt of it names the turn within, once
// Codex has told that.
func TestCodexCommands(t *testing.T) {
	noneLost(t)
	withCodex(t)
	f := newPlayers(t)
	const id = launch.HostID
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "skills": tidySkill,
		"says-prompt": codexTurn(thread1, "one", "inProgress") + codexTurn(thread1, "one", "completed"),
		"then-review": "", "says-review": codexTurn(thread1, "inner", "inProgress"),
		"says-interrupt": codexTurn(thread1, "review", "interrupted")}).Requested.Folder
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "k", Box: id, Harness: "codex", Folder: dir, Name: "helper",
		Message: StartMessage{RID: randomRID(), Text: "/tidy up"}})
	check(t, err)
	f.ready(t, id, a.Agent)
	until(t, "the first message", func() bool { return codexSent(t, dir) == upTo["thread"]+" turn/start" })
	in, err := os.ReadFile(dir + "/in")
	check(t, err)
	lines := strings.Split(strings.TrimSpace(string(in)), "\n")
	if s := codex.PromptSkill([]byte(lines[len(lines)-1])); s == nil || s.Path != "/w/tidy/SKILL.md" {
		t.Errorf("goes without its skill: %s", lines[len(lines)-1])
	}
	list, err := f.m.AgentCommands(t.Context(), id, a.Agent)
	// A hub from before Codex's commands offers what is here.
	var old int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM agent_commands WHERE box=? AND agent=?", id, a.Agent).Scan(&old))
	if old != 0 {
		t.Error("an older hub offers Codex's commands")
	}
	var names []string
	for _, c := range list {
		names = append(names, c.Name)
	}
	if err != nil || !slices.Equal(names, []string{"tidy", "compact", "review"}) || !list[0].Own || !list[0].Files || list[2].Files {
		t.Errorf("lists %+v (%v)", list, err)
	}
	until(t, "the turn to end", func() bool { return f.turnOf(t, id, a.Agent) == "" })
	send := func(s Send) SendState {
		t.Helper()
		s.Device, s.RID, s.Box, s.Agent, s.Run = "dev_phone", randomRID(), id, a.Agent, a.Run
		got, err := f.m.Send(t.Context(), s, 1000, 10)
		check(t, err)
		return got
	}
	// Codex says that its skills changed, and is asked again. The message that names one hears it.
	check(t, os.WriteFile(dir+"/skills", []byte("[]"), 0600))
	check(t, os.WriteFile(dir+"/says-prompt2", []byte(codexTurn(thread1, "two", "inProgress")+`{"method":"skills/changed","params":{}}`+"\n"+codexTurn(thread1, "two", "completed")), 0600))
	send(Send{Kind: "text", Text: "Go"})
	until(t, "the skill to go", func() bool {
		list, err := f.m.AgentCommands(t.Context(), id, a.Agent)
		return err == nil && len(list) == 3 && list[2].Name == "tidy" && list[2].Gone
	})
	gone := send(Send{Kind: "text", Text: "/tidy up"})
	until(t, "it to be turned down", func() bool {
		s, _, err := ReadSend(t.Context(), f.db, "dev_phone", gone.RID)
		return err == nil && s.State == "done" && s.Outcome == "refused" && s.Reason == "skill_gone"
	})
	send(Send{Kind: "text", Text: "/review"})
	until(t, "the review", func() bool { return f.turnOf(t, id, a.Agent) != "" })
	go func() {
		time.Sleep(100 * time.Millisecond)
		os.WriteFile(dir+"/go-review", nil, 0600)
	}()
	if s := send(Send{Kind: "interrupt", Turn: f.turnOf(t, id, a.Agent)}); s.Outcome == "refused" {
		t.Errorf("an Interrupt: %+v", s)
	}
	until(t, "the review to end", func() bool { return f.turnOf(t, id, a.Agent) == "" })
	if in, err = os.ReadFile(dir + "/in"); err != nil || !strings.Contains(string(in), `"turnId":"inner"`) {
		t.Errorf("the Interrupt names no inner turn (%v): %s", err, in)
	}
}

// A question for the skills that the box doesn't take is asked again: a message may wait for the
// answer.
func TestSkillsAskedAgain(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	f.codexAgent(t, f.ids[0], "a", map[string]string{"thread": thread1})
	f.ready(t, f.ids[0], "a")
	r := f.opened(t, f.ids[0])
	all, err := r.liveAgents(t.Context())
	check(t, err)
	x, a := &liveLoop{router: r, m: f.m}, all[0]
	a.state, a.Process = nil, 99 // which there isn't
	x.askSkills(a)
	if _, asked := x.skills.Load(a.Run); !asked {
		t.Error("it wasn't asked")
	}
	x.beside.Wait()
	if _, asked := x.skills.Load(a.Run); asked {
		t.Error("the next pass wouldn't ask")
	}
}

// A review goes on under the next hub, whether Codex has begun the turn within it or not, and an
// Interrupt names that turn. A command whose write the box never got goes once, and what waits
// behind it goes after it.
func TestCodexCommandsCut(t *testing.T) {
	noneLost(t)
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	inner, ends := codexTurn(thread1, "inner", "inProgress"), codexTurn(thread1, "review", "interrupted")
	agents := map[string]struct {
		files      map[string]string
		text, then string
	}{
		"before":    {map[string]string{"then-review": "", "says-review": inner, "says-interrupt": ends}, "/review", " review/start turn/interrupt turn/start"},
		"within":    {map[string]string{"says-review": inner, "says-interrupt": ends}, "/review", " review/start turn/interrupt turn/start"},
		"unwritten": {map[string]string{"says-compact": codexTurn(thread1, "c", "inProgress") + codexCompacts(thread1, "c") + codexTurn(thread1, "c", "completed")}, "/compact", " thread/compact/start turn/start"},
	}
	dirs, kids := map[string]string{}, map[string]child{}
	n := 10
	for name, a := range agents {
		n++
		thread := thread1[:len(thread1)-2] + fmt.Sprint(n)
		files := map[string]string{"thread": thread}
		for file, says := range a.files {
			files[file] = strings.ReplaceAll(says, thread1, thread)
		}
		dirs[name] = f.codexAgent(t, id, name, files)
	}
	state := func(name string) (saved []byte) {
		check(t, f.db.DB.QueryRow("SELECT adapter_state FROM box_processes WHERE process=?", kids[name].Process).Scan(&saved))
		return saved
	}
	for name, a := range agents {
		f.ready(t, id, name)
		kids[name] = f.childOf(t, id, name)
		if name == "unwritten" {
			continue
		}
		f.holdFor(t, kids[name], name, a.text)
		f.m.Wake(id)
		until(t, name+" to review", func() bool {
			_, told := codex.OpenTurn(state(name), "review")
			return f.turnOf(t, id, name) != "" && told == (name == "within")
		})
	}
	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("shutdown left a box call behind")
	}
	f.m = nil
	f.holdFor(t, kids["unwritten"], "unwritten", agents["unwritten"].text)
	f.reserves(t, kids["unwritten"])
	for name := range agents {
		f.holdFor(t, kids[name], name, "Behind")
	}
	check(t, os.WriteFile(dirs["before"]+"/go-review", nil, 0600))
	f.hub(t)
	f.hear()
	for name, a := range agents {
		if name != "unwritten" {
			until(t, name+" to be interrupted", func() bool {
				got, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: name, Run: kids[name].Job, Kind: "interrupt", Turn: f.turnOf(t, id, name)}, 1000, 10)
				return err == nil && got.Outcome != "refused"
			})
		}
		until(t, name+" to get what waited", func() bool { return strings.HasSuffix(codexSent(t, dirs[name]), "turn/start") })
		if got := codexSent(t, dirs[name]); got != upTo["thread"]+a.then {
			t.Errorf("%s was sent %s", name, got)
		}
		if in, err := os.ReadFile(dirs[name] + "/in"); err != nil || strings.Contains(string(in), "turn/interrupt") && !strings.Contains(string(in), `"turnId":"inner"`) {
			t.Errorf("%s: an Interrupt of another turn (%v): %s", name, err, in)
		}
	}
	if n := count(t, f.db, "box_stream_ranges WHERE kind='fault'"); n != 0 {
		t.Error(n, "faults")
	}
}

// The app gets at most maxList of a list, with all that the agent has now. The hub refuses a skill
// that went also where the app wasn't told of it.
func TestCodexLongList(t *testing.T) {
	p := newCodexPeer(t, "create", "")
	p.paired(t, "device")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.writes(t, p.k, threadReply(thread1), `{"id":"skills/list/0:`+firstLine+`","result":{"data":`+tidySkill+"}}\n")
	var old, now []codex.SlashCommand
	for i := range 5000 {
		old = append(old, codex.SlashCommand{Name: fmt.Sprintf("gone-%04d", i), Path: "/s"})
	}
	for i := range 50 {
		now = append(now, codex.SlashCommand{Name: fmt.Sprint("now-", i), Path: "/s", Own: true, Files: true, Description: strings.Repeat("d", 200)})
	}
	now = append(now, codex.Commands()...)
	b, err := json.Marshal(codex.KeepGone(old, now))
	check(t, err)
	p.exec(t, "UPDATE codex_lists SET list=?", string(b))

	list, err := (&Manager{store: p.db}).AgentCommands(t.Context(), p.b.ID, "x")
	check(t, err)
	b, err = json.Marshal(list)
	check(t, err)
	if len(b) > 64<<10 || len(b) < 63<<10 {
		t.Errorf("the app gets %d bytes", len(b))
	}
	for i, c := range now {
		if list[i].Name != c.Name || list[i].Gone || list[i].Description != c.Description {
			t.Fatalf("%d is %+v, not %s", i, list[i], c.Name)
		}
	}
	if c := list[len(now)]; c.Name != "gone-0000" || !c.Gone {
		t.Errorf("the first that has gone is %+v", c)
	}
	const unsaid = "gone-4999"
	if slices.ContainsFunc(list, func(c adapter.SlashCommand) bool { return c.Name == unsaid }) {
		t.Fatal("the app gets all")
	}
	p.holdFor(t, p.k, "x", "/"+unsaid+" now")
	heads, err := p.holdHeads(t.Context(), p.b)
	check(t, err)
	if reason, err := codecs["codex"].turnsDown(t.Context(), p.db.DB, &heads[0]); err != nil || reason != noSkill {
		t.Errorf("one that the app wasn't told of is turned down with %q (%v)", reason, err)
	}
	if w, send, err := p.dispatchHeld(t.Context(), heads[0]); err != nil || send {
		t.Errorf("it goes as %s (%v)", w.Body, err)
	}
}

// What the agent has now can be too much by itself.
func TestCutList(t *testing.T) {
	size := func(list []adapter.SlashCommand) int {
		b, err := json.Marshal(list)
		check(t, err)
		return len(b)
	}
	of := func(n, name int) (list []adapter.SlashCommand) {
		for i := range n {
			list = append(list, adapter.SlashCommand{Name: fmt.Sprintf("%0*d", name, i), Description: strings.Repeat("d", 200), Own: true, Files: true})
		}
		return append(list, adapter.SlashCommand{Name: "compact", Description: "D"}, adapter.SlashCommand{Name: "went", Gone: true})
	}
	// Each of these is one byte below, at and above the limit without what has gone.
	for over := -1; over <= 1; over++ {
		list := of(100, 8)
		list = list[:len(list)-1]
		list[0].Hint = strings.Repeat("h", maxList+over-size(list)-len(`"hint":"",`))
		if size(list) != maxList+over {
			t.Fatal(size(list))
		}
		got := cutList(slices.Clone(list))
		if cut := got[99].Description == ""; len(got) != 101 || size(got) > maxList || cut != (over > 0) || got[98].Description == "" {
			t.Errorf("%d over: %d entries, %d bytes, cut %v", over, len(got), size(got), cut)
		}
	}
	// One that has gone fits to the byte, or isn't there.
	for over := range 2 {
		list := of(100, 8)
		list[0].Hint = strings.Repeat("h", maxList+over-size(list)-len(`"hint":"",`))
		if got := cutList(slices.Clone(list)); len(got) != 102-over || size(got) > maxList || got[99].Description == "" {
			t.Errorf("one that has gone, %d over: %d entries, %d bytes", over, len(got), size(got))
		}
	}
	if got := cutList(of(198, 128)); len(got) != 200-1 || size(got) > maxList || got[0].Description == "" || got[197].Description != "" || got[198].Description != "D" {
		t.Errorf("long names: %d entries, %d bytes", len(got), size(got))
	}
	list := of(198, 1000)
	if got := cutList(list); size(got) > maxList || len(got) < 50 || got[len(got)-1].Name != "compact" {
		t.Errorf("no room for all: %d entries, %d bytes, the last %q", len(got), size(got), got[len(got)-1].Name)
	}
}
