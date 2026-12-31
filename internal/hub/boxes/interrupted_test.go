package boxes

import (
	"slices"
	"strconv"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// What cut off an agent's last work is told until a turn ends, over stops and
// resumes in which none did.
func TestInterrupted(t *testing.T) {
	f := newPlayers(t)
	// As Claude Code does: it answers the interrupt, of a Stop or the user's, and
	// ends the turn. "silent" is one that goes without a word.
	f.play(t, "busy", opens, "hear interrupt", abortedAt)
	f.play(t, "silent", opens, "wait never")
	f.play(t, "late", opens, "hear interrupt", says("done"))
	f.play(t, "failed", opens, `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["no"],"terminal_reason":"api_error","session_id":"SID"}`)
	f.play(t, "dies", opens, "exit")
	f.play(t, "bad", opens, "not JSON")
	for i, box := range []string{launch.HostID, f.made} {
		t.Run(box, func(t *testing.T) {
			a := f.owner(t, box, "cut"+strconv.Itoa(i))
			now := func() string {
				t.Helper()
				got, err := readAgent(t.Context(), f.db, box, a.Agent)
				check(t, err)
				return got.Interrupted
			}
			want := func(by, when string) {
				t.Helper()
				if got := now(); got != by {
					t.Fatalf("%s: %q, want %q", when, got, by)
				}
			}
			send := func(text string) {
				t.Helper()
				s, err := f.m.Send(t.Context(), Send{Device: "dev_phone", RID: randomRID(), Box: box, Agent: a.Agent,
					Run: f.driverOf(t, box, a.Agent).Run, Kind: "text", Text: text}, 1<<10, 8)
				check(t, err)
				if s.Reason != "" {
					t.Fatal(s.Reason)
				}
			}
			busy := func() {
				t.Helper()
				send("@busy")
				until(t, "an open turn", func() bool {
					got, err := readAgent(t.Context(), f.db, box, a.Agent)
					return err == nil && got.Turn != ""
				})
			}
			stop := func() {
				t.Helper()
				run := f.driverOf(t, box, a.Agent).Run
				check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + run, Box: box, Agent: a.Agent, Run: run}))
				f.ended(t, box, a.Agent)
			}
			resume := func() {
				t.Helper()
				run := f.current(t, box, a.Agent).Run
				_, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "again/" + run, Box: box, Agent: a.Agent, Run: run})
				check(t, err)
				a = f.up(t, box, a.Agent)
			}
			turn := func() {
				t.Helper()
				send("go on")
				until(t, "the turn to end", func() bool {
					got, err := readAgent(t.Context(), f.db, box, a.Agent)
					return err == nil && got.Turn == "" && got.Interrupted == ""
				})
			}
			want("", "a new agent")
			turn()
			stop()
			want("", "stopped between turns")
			resume()
			busy()
			want("", "at work")
			stop()
			want("user", "stopped at work")
			resume()
			want("user", "resumed")
			stop()
			want("user", "stopped again with no turn")
			resume()
			want("user", "resumed again")
			turn()
			stop()
			resume()
			want("", "after a turn has ended")

			busy()
			check(t, f.m.SetRunning(t.Context(), box, f.s, false))
			want("user", "the box stopped")
			check(t, f.m.SetRunning(t.Context(), box, f.s, true))
			f.opened(t, box)
			resume()
			want("user", "resumed after the box")
			turn()

			send("@dies")
			f.ended(t, box, a.Agent)
			want("itself", "a program that exits")
			resume()
			want("itself", "resumed after it")
			turn()

			send("@bad")
			f.ended(t, box, a.Agent)
			want("noclip", "output that noclip stops")

			// Each message says what was cut off before it, where it's the first of its run.
			var ids []string
			sent, err := f.db.DB.QueryContext(t.Context(), `SELECT r.line_id FROM box_requests r JOIN box_starts s USING(box,job)
				WHERE r.box=? AND s.agent=? AND r.kind='message' ORDER BY r.hub_id`, box, a.Agent)
			check(t, err)
			defer sent.Close()
			for sent.Next() {
				var id string
				check(t, sent.Scan(&id))
				ids = append(ids, id)
			}
			check(t, sent.Err())
			records, err := f.m.promptRecords(t.Context(), box, ids)
			check(t, err)
			var said []string
			for _, id := range ids {
				said = append(said, records[id].interrupted)
			}
			// go on, @busy, go on, @busy, go on, @dies, go on, @bad
			if lines := []string{"", "", "user", "", "user", "", "itself", ""}; !slices.Equal(said, lines) {
				t.Fatalf("%q, want %q", said, lines)
			}
			page := []conv.Entry{{Events: []transcript.Event{{Kind: "user", User: &transcript.UserMsg{Sends: ids[2:3]}}}}}
			f.m.markAgents(viewKey{box: box, agent: a.Agent}, page, map[string]promptRecord{})
			if got := page[0].Events[0].User.Interrupted; got != "user" {
				t.Fatalf("a reader's message: %q", got)
			}
			// As Claude Code files a command, under the ID that it was sent with.
			row, err := transcript.Decode([]byte(`{"type":"user","uuid":"` + ids[2] + `","message":{"role":"user","content":` +
				`"<command-name>/compact</command-name>\n <command-message>compact</command-message>\n <command-args></command-args>"}}`))
			check(t, err)
			command := []conv.Entry{{Events: rows.Parse(row, transcript.Context{})}}
			f.m.markAgents(viewKey{box: box, agent: a.Agent}, command, map[string]promptRecord{})
			if u := command[0].Events[0].User; u == nil || u.Source != "command" || u.Interrupted != "user" {
				t.Fatalf("a command: %+v", u)
			}
		})
	}
}

// Codex's turns are cut off as the others are.
func TestInterruptedCodex(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	f.agent(t, id, "a", idles)
	f.ready(t, id, "a")
	i := codexIntent(t, "x", map[string]string{"thread": thread1, "says-prompt": codexTurn(thread1, "one", "inProgress"), "until-prompt": "", "says-interrupt": codexTurn(thread1, "one", "interrupted")})
	first := StartMessage{RID: randomRID(), Text: "Go."}
	i.Source, i.Message = agentSource+"a", first.digest()
	by := AgentRequest{Box: id, Agent: "a", Run: f.childOf(t, id, "a").Job}
	_, err := f.opened(t, id).startCodex(t.Context(), i, messaging{}, startIn{first: first, asked: &asked{by, heading("the agent that started you", "a", ""), ""}})
	check(t, err)
	f.m.Wake(id)
	until(t, "an open turn", func() bool {
		got, err := readAgent(t.Context(), f.db, id, "x")
		return err == nil && got.Turn != ""
	})
	f.stopAgent(t, id, "x")
	f.ended(t, id, "x")
	got, err := readAgent(t.Context(), f.db, id, "x")
	check(t, err)
	if got.Interrupted != "user" {
		t.Fatalf("interrupted %q", got.Interrupted)
	}
}

// A Stop cuts off the turn that it ends. One that completed as the Stop came, and
// one that ended before it, weren't cut.
func TestStopInTurn(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "busy", opens, "hear interrupt", abortedAt)
	f.play(t, "silent", opens, "wait never")
	f.play(t, "late", opens, "hear interrupt", says("done"))
	f.play(t, "unsent", opens, "hear eof", abortedAt)
	f.play(t, "failed", opens, `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["no"],"terminal_reason":"api_error","session_id":"SID"}`)
	for name, c := range map[string]struct {
		text      string
		interrupt bool // the user's, which ends the turn before the Stop
		busy      bool // another write is under way, so the Stop sends nothing
		want      string
	}{
		"answered":    {"@busy", false, false, "user"},
		"silent":      {"@silent", false, false, "user"},
		"completed":   {"@late", false, false, ""},
		"failed":      {"@failed", false, false, ""},
		"interrupted": {"@busy", true, false, ""},
		"unsent":      {"@unsent", false, true, "user"},
	} {
		t.Run(name, func(t *testing.T) {
			id := launch.HostID
			a := f.owner(t, id, name)
			send := func(q Send) {
				t.Helper()
				q.Device, q.RID, q.Box, q.Agent, q.Run = "dev_phone", randomRID(), id, a.Agent, f.driverOf(t, id, a.Agent).Run
				s, err := f.m.Send(t.Context(), q, 1<<10, 8)
				check(t, err)
				if s.Reason != "" {
					t.Fatal(s.Reason)
				}
			}
			read := func() (turn, interrupted string) {
				t.Helper()
				got, err := readAgent(t.Context(), f.db, id, a.Agent)
				check(t, err)
				return got.Turn, got.Interrupted
			}
			send(Send{Kind: "text", Text: c.text})
			if c.text == "@failed" {
				until(t, "the turn to fail", func() bool {
					return count(t, f.db, "box_events WHERE kind='result' AND CAST(payload AS TEXT)->>'terminal'='api_error'") > 0
				})
			} else {
				until(t, "an open turn", func() bool { turn, _ := read(); return turn != "" })
			}
			if c.interrupt {
				turn, _ := read()
				send(Send{Kind: "interrupt", Turn: turn})
			}
			if c.interrupt || c.text == "@failed" {
				until(t, "no open turn", func() bool { turn, _ := read(); return turn == "" })
			}
			if c.busy {
				r, k := f.opened(t, id), f.childOf(t, id, a.Agent)
				slot, release := r.inputSlot(r.writers, &input{child: k})
				slot.turn <- struct{}{}
				defer func() { <-slot.turn; release() }()
			}
			check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + name, Box: id, Agent: a.Agent, Run: f.driverOf(t, id, a.Agent).Run}))
			f.ended(t, id, a.Agent)
			if _, got := read(); got != c.want {
				t.Fatalf("interrupted %q, want %q", got, c.want)
			}
		})
	}
}

// Antigravity's turns are cut off as the others are, in a box too, where its Stop
// only closes the input.
func TestInterruptedAgyInBox(t *testing.T) {
	f := toldFleet(t)
	f.agyBox(t)
	id := f.agents
	f.agyLogin(t, true)
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	read := func() hub.Agent {
		t.Helper()
		got, err := readAgent(t.Context(), f.db, id, a.Agent)
		check(t, err)
		return got
	}
	f.sendsAgy(t, a, "Look.")
	until(t, "the message", func() bool { return slices.Equal(agyHeard(t, dir), []string{"Look."}) })
	until(t, "an open turn", func() bool { return read().Turn != "" })
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: "stop", Box: id, Agent: a.Agent, Run: a.Run}))
	f.ended(t, id, a.Agent)
	if got := read().Interrupted; got != "user" {
		t.Fatalf("stopped in a turn: %q", got)
	}
}
