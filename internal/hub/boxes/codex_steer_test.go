package boxes

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

func codexItem(what, turn, item string) string {
	return fmt.Sprintf(`{"method":"item/%s","params":{"threadId":%q,"turnId":%q,"item":%s}}`+"\n", what, thread1, turn, item)
}

// codexWorks is what Codex says of a step that uses a tool, up to its end.
func codexWorks(turn string) string {
	const command = `{"type":"commandExecution","id":"c"}`
	return codexItem("started", turn, command) + codexItem("completed", turn, command) +
		fmt.Sprintf(`{"method":"thread/tokenUsage/updated","params":{"threadId":%q,"turnId":%q}}`+"\n", thread1, turn)
}

// A message for an agent that works goes into its turn once a step's tools have ended, and not
// while the model writes. Several go one at a time and in their order: one that the turn
// doesn't take keeps its place, and is the next prompt.
func TestCodexSteered(t *testing.T) {
	noneLost(t)
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	ends := codexTurn(thread1, "one", "completed")
	dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1,
		"says-prompt":  codexTurn(thread1, "one", "inProgress") + codexItem("started", "one", `{"type":"agentMessage","id":"m"}`),
		"until-prompt": "", "ends-prompt": codexWorks("one"),
		"then-steer": "", "takes-steer": "",
		"fails-steer2": "", "until-steer2": "", "ends-steer2": ends,
		"says-prompt2": codexTurn(thread1, "two", "inProgress") + codexWorks("two"),
		"takes-steer3": "", "says-steer3": strings.Replace(ends, `"one"`, `"two"`, 1)})
	f.ready(t, id, "x")
	run := f.childOf(t, id, "x").Job
	sends := func(text string) string {
		t.Helper()
		s := Send{Device: "device", RID: randomRID(), Box: id, Agent: "x", Run: run, Kind: "text", Text: text}
		_, err := f.m.Send(t.Context(), s, 1000, 10)
		check(t, err)
		return s.RID
	}
	var sent string
	gets := func(what string) {
		t.Helper()
		sent += what
		until(t, "it to be sent"+sent, func() bool { return codexSent(t, dir) == upTo["thread"]+sent })
		f.m.Wake(id)
		f.quiet(id, "x")
		if got := codexSent(t, dir); got != upTo["thread"]+sent {
			t.Fatalf("was sent %s, want%s", got, sent)
		}
	}
	reads := func(rid, want string) {
		t.Helper()
		until(t, want, func() bool { s := f.appSays(t, "device")[rid]; return s.State+" "+s.Outcome == want })
	}
	goes := func(step string) {
		t.Helper()
		check(t, os.WriteFile(dir+"/go-"+step, nil, 0600))
	}
	sends("Go.")
	gets(" turn/start")
	a, b, c := sends("A"), sends("B"), sends("C")
	gets("")
	f.receiptState(t, id, a, "queued")
	reads(a, "queued ") // while the model writes, though Codex wouldn't have read it yet
	goes("prompt")
	gets(" turn/steer")
	reads(a, "sending ")
	reads(b, "queued ")
	goes("steer")
	gets(" turn/steer") // refused, and the turn goes on
	reads(a, "done delivered")
	reads(b, "queued ")
	reads(c, "queued ")
	f.receiptState(t, id, a, "running")
	f.receiptState(t, id, b, "queued")
	goes("steer2")
	gets(" turn/start turn/steer")
	reads(b, "done delivered")
	reads(c, "done delivered")
	for _, rid := range []string{a, b, c} {
		f.receiptState(t, id, rid, "completed")
	}
	if got := codexHeard(t, dir); !slices.Equal(got, []string{"Go.", "A", "B", "B", "C"}) {
		t.Errorf("heard %q", got)
	}
}

// Nothing goes into a turn that the user has interrupted, though a step of it ends before Codex
// ends it. What waits is the next prompt.
func TestCodexSteersNoInterrupted(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-prompt": codexTurn(thread1, "one", "inProgress"),
		"says-interrupt": codexWorks("one"), "until-interrupt": "", "ends-interrupt": codexTurn(thread1, "one", "interrupted")})
	f.ready(t, id, "x")
	run := f.childOf(t, id, "x").Job
	sends := func(s Send) {
		t.Helper()
		s.Device, s.RID, s.Box, s.Agent, s.Run = "device", randomRID(), id, "x", run
		got, err := f.m.Send(t.Context(), s, 1000, 10)
		check(t, err)
		if got.Outcome == "refused" {
			t.Fatalf("%+v", got)
		}
	}
	sends(Send{Kind: "text", Text: "Go."})
	until(t, "a turn", func() bool { return codexSent(t, dir) == upTo["thread"]+" turn/start" && f.turnOf(t, id, "x") != "" })
	sends(Send{Kind: "text", Text: "Next."})
	sends(Send{Kind: "interrupt", Turn: f.turnOf(t, id, "x")})
	until(t, "the step to end", func() (between bool) {
		var state []byte
		check(t, f.db.DB.QueryRow("SELECT coalesce(adapter_state,x'') FROM box_processes WHERE box=?", id).Scan(&state))
		return codex.BetweenSteps(state)
	})
	f.m.Wake(id)
	f.quiet(id, "x")
	if got := codexSent(t, dir); got != upTo["thread"]+" turn/start turn/interrupt" {
		t.Errorf("after the Interrupt it was sent %s", got)
	}
	check(t, os.WriteFile(dir+"/go-interrupt", nil, 0600))
	until(t, "the next turn", func() bool { return codexSent(t, dir) == upTo["thread"]+" turn/start turn/interrupt turn/start" })
	if got := codexHeard(t, dir); !slices.Equal(got, []string{"Go.", "Next."}) {
		t.Errorf("heard %q", got)
	}
}

// The write's outcome, Codex's answer, and what became of the message can be saved in any
// order. Only all of them settle a message for the open turn. Not taken, it goes back in its
// place, and no turn is tried twice.
func TestCodexSteerOrders(t *testing.T) {
	p := newCodexPeer(t, "create", "")
	p.paired(t, "device")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	next := func() (input, bool) {
		t.Helper()
		heads, err := p.holdHeads(t.Context(), p.b)
		check(t, err)
		if len(heads) == 0 {
			return input{}, false
		}
		w, send, err := p.dispatchHeld(t.Context(), heads[0])
		check(t, err)
		return w, send
	}
	n, turn := 0, ""
	begins := func() {
		t.Helper()
		n++
		turn = fmt.Sprint("turn", n)
		p.writes(t, p.k, codexTurn(thread1, turn, "inProgress"), codexWorks(turn))
	}
	reads := func(what, rid, want string) {
		t.Helper()
		s, ok, err := ReadSend(t.Context(), p.db, "device", rid)
		check(t, err)
		if got := s.State + " " + s.Outcome; !ok || got != want {
			t.Errorf("%s: reads %q, want %q", what, got, want)
		}
	}
	keeps := func(w input) (body string) {
		t.Helper()
		check(t, p.db.DB.QueryRow("SELECT coalesce(CAST(body AS TEXT),'') FROM box_requests WHERE box=? AND hub_id=?", w.Box, w.HubID).Scan(&body))
		return body
	}
	// steers sends the message on hold into the open turn.
	steers := func(what, text string) input {
		t.Helper()
		w, send := next()
		if !send || !codex.Steers(w.Body) || codex.PromptText(w.Body) != text || !strings.Contains(string(w.Body), `"expectedTurnId":"`+turn+`"`) {
			t.Fatalf("%s: sends %v %q", what, send, w.Body)
		}
		return w
	}
	does := func(w input, step rune) {
		t.Helper()
		switch step {
		case 'W':
			check(t, p.settleInput(t.Context(), w, client.Written))
		case 'A':
			p.writes(t, p.k, `{"id":"turn/steer:`+w.LineID+`","result":{"turnId":"`+turn+`"}}`+"\n")
		case 'R':
			p.writes(t, p.k, `{"id":"turn/steer:`+w.LineID+`","error":{"code":-32600,"message":"no"}}`+"\n")
		case 'T':
			p.writes(t, p.k, codexItem("started", turn, `{"type":"userMessage","id":"u","clientId":"`+w.LineID+`"}`))
		case 'E':
			p.writes(t, p.k, codexTurn(thread1, turn, "completed"))
		}
	}
	p.writes(t, p.k, threadReply(thread1))
	begins()

	for _, order := range []string{"WAT", "AWT", "ATW", "WTA", "TWA", "TAW"} {
		rid, after := p.holdFor(t, p.k, "x", "A "+order), p.holdFor(t, p.k, "x", "B "+order)
		w := steers(order, "A "+order)
		for _, step := range order {
			reads(order, rid, "sending ")
			if _, send := next(); send {
				t.Errorf("%s: the next one goes before %c", order, step)
			}
			does(w, step)
		}
		reads(order, rid, "done delivered")
		if left := keeps(w); left != "" {
			t.Errorf("%s: keeps %s", order, left)
		}
		w = steers(order, "B "+order)
		for _, step := range "WAT" {
			does(w, step)
		}
		reads(order, after, "done delivered")
	}

	for _, order := range []string{"WR", "RW", "WAE", "AWE", "AEW", "WEA", "EWA", "EAW"} {
		rid, after := p.holdFor(t, p.k, "x", "A "+order), p.holdFor(t, p.k, "x", "B "+order)
		w := steers(order, "A "+order)
		if order == "WR" {
			// A later hub may use a different line version when it settles this write.
			p.exec(t, "UPDATE box_requests SET line_version='earlier' WHERE hub_id=?", w.HubID)
		}
		for _, step := range order {
			reads(order, rid, "sending ")
			does(w, step)
		}
		reads(order, rid, "queued ")
		if left := keeps(w); (inputLine{LineVersion: textVersion, Body: []byte(left)}).heldText() != "A "+order || codex.Steers([]byte(left)) {
			t.Errorf("%s: keeps %s", order, left)
		}
		if !strings.Contains(order, "E") {
			if w, send := next(); send {
				t.Errorf("%s: the turn that refused it, or the one after it, gets %q", order, w.Body)
			}
			does(w, 'E')
		}
		again, send := next()
		if !send || again.HubID != w.HubID || codex.Steers(again.Body) || codex.PromptText(again.Body) != "A "+order {
			t.Fatalf("%s: then sends %v %q", order, send, again.Body)
		}
		does(again, 'W')
		p.writes(t, p.k, fmt.Sprintf(`{"id":"turn/start:%s","result":{"turn":{"id":"turn%d"}}}`+"\n", w.LineID, n+1))
		reads(order, rid, "done delivered")
		begins()
		w = steers(order, "B "+order)
		for _, step := range "WAT" {
			does(w, step)
		}
		reads(order, after, "done delivered")
	}

	// One that the box never wrote can still go into the turn.
	rid := p.holdFor(t, p.k, "x", "C")
	check(t, p.settleInput(t.Context(), steers("unwritten", "C"), client.NotWritten))
	reads("unwritten", rid, "queued ")
	w := steers("unwritten", "C")
	for _, step := range "WAT" {
		does(w, step)
	}
	reads("unwritten", rid, "done delivered")
}

// A hub ends when Codex has accepted a message and not said whether the turn takes it. The
// next one goes by what Codex says then, or once the process is gone by the file of its
// thread. Only without that it's unconfirmed, and nothing is sent twice.
func TestCodexSteerCut(t *testing.T) { codexPlaces(t, codexSteerCut) }

func codexSteerCut(t *testing.T, f *fleet, id string, rollout func(string) string) {
	noneLost(t)
	grace := stopGrace
	stopGrace = time.Second
	t.Cleanup(func() { stopGrace = grace })
	f.paired(t, "dev_phone")
	f.hear()
	begins, works := codexTurn(thread1, "one", "inProgress"), codexWorks("one")
	const file = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"one"}}` + "\n"
	const later = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"two"}}` + "\n" // the user's, in a terminal
	const row = file + `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"one","item":{"type":"UserMessage","client_id":"LINE","content":[]}}}` + "\n"
	type steered struct {
		files      map[string]string // beside its thread and first turn
		filed      string            // what its thread's file has at the end
		want, sent string

		dir, agent, rid, thread string
	}
	agents := map[string]*steered{
		"taken": {files: map[string]string{"takes-steer": ""}, want: "done delivered", sent: " turn/start turn/steer"},
		"not taken": {files: map[string]string{"says-steer": codexTurn(thread1, "one", "completed"),
			"says-prompt2": codexTurn(thread1, "two", "inProgress") + codexTurn(thread1, "two", "completed")}, want: "done delivered", sent: " turn/start turn/steer turn/start"},
		"filed":              {filed: row + later, want: "done delivered", sent: " turn/start turn/steer"},
		"not filed":          {filed: file + later, want: "done refused", sent: " turn/start turn/steer"},
		"no file":            {want: "done unconfirmed", sent: " turn/start turn/steer"},
		"another turn":       {filed: later, want: "done unconfirmed", sent: " turn/start turn/steer"},
		"crashed, filed":     {filed: row, want: "done delivered", sent: " turn/start turn/steer"},
		"crashed, not filed": {filed: file, want: "done refused", sent: " turn/start turn/steer"},
	}
	if id != launch.HostID { // its files can't be read once it has ended
		for _, name := range []string{"crashed, filed", "crashed, not filed"} {
			agents[name].want = "done unconfirmed"
		}
	}
	n := 10
	reads := func(a *steered) string { s := f.appSays(t, "dev_phone")[a.rid]; return s.State + " " + s.Outcome }
	for name, a := range agents {
		n++
		a.thread = thread1[:len(thread1)-2] + fmt.Sprint(n)
		files := map[string]string{"thread": a.thread, "says-prompt": strings.ReplaceAll(begins+works, thread1, a.thread), "then-steer": ""}
		for step, says := range a.files {
			files[step] = strings.ReplaceAll(says, thread1, a.thread)
		}
		a.dir = codexIntent(t, name, files).Requested.Folder
		started, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: name, Box: id, Harness: "codex", Folder: a.dir, Name: "helper",
			Message: StartMessage{RID: randomRID(), Text: "Go."}})
		check(t, err)
		a.agent = started.Agent
		f.ready(t, id, a.agent)
		s := Send{Device: "dev_phone", RID: randomRID(), Box: id, Agent: a.agent, Run: started.Run, Kind: "text", Text: "And this."}
		a.rid = s.RID
		_, err = f.m.Send(t.Context(), s, 1<<10, 8)
		check(t, err)
		until(t, name+" to accept it", func() (accepted bool) {
			check(t, f.db.DB.QueryRow(`SELECT instr(CAST(coalesce(p.adapter_state,'') AS TEXT),'"Steered"')>0 FROM box_starts s JOIN box_processes p USING(box,instance,process)
				WHERE s.box=? AND s.agent=?`, id, a.agent).Scan(&accepted))
			return accepted
		})
		if got := reads(a); got != "sending " {
			t.Errorf("%s: once accepted it reads %q", name, got)
		}
		if a.filed != "" {
			var line string
			check(t, f.db.DB.QueryRow("SELECT line_id FROM box_requests WHERE request_key=?", "send/"+a.rid).Scan(&line))
			check(t, os.WriteFile(rollout(a.thread), []byte(strings.Replace(a.filed, "LINE", line, 1)), 0600))
		}
	}

	f.hub(t)
	f.hear()
	f.opened(t, id)
	for name, a := range agents {
		if got := reads(a); got != "sending " {
			t.Errorf("%s: the next hub says %q", name, got)
		}
		if a.files != nil {
			check(t, os.WriteFile(a.dir+"/go-steer", nil, 0600))
		} else if !strings.HasPrefix(name, "crashed") {
			f.stopAgent(t, id, a.agent)
			f.ended(t, id, a.agent)
		}
	}
	for name, a := range agents {
		if !strings.HasPrefix(name, "crashed") {
			until(t, name+" to read "+a.want, func() bool { return reads(a) == a.want })
		}
	}
	_, err := f.unit(id, "stop") // it kills the program
	check(t, err)
	for name, a := range agents {
		until(t, name+" to read "+a.want+" at last", func() bool { return reads(a) == a.want })
		if got := codexSent(t, a.dir); got != upTo["thread"]+a.sent {
			t.Errorf("%s: was sent %s", name, got)
		}
		var left int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE request_key=? AND body IS NOT NULL", "send/"+a.rid).Scan(&left))
		if left != 0 {
			t.Errorf("%s: its text is kept", name)
		}
	}
}
