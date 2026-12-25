package boxes

import (
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/msgwire"
)

const (
	clearFrame     = `{"type":"conversation_reset","trigger":"clear","user_message_uuid":"` + secondLine + `"}` + "\n"
	clearDoneFrame = `{"type":"result","subtype":"success","num_turns":0,"local_command":"clear"}` + "\n"
)

// sessions is the sessions that a run had, the present one last, as each record has it.
func (f *fixture) sessions(t *testing.T, box, job string) string {
	t.Helper()
	var start, driver string
	check(t, f.db.DB.QueryRow("SELECT s.session,d.session FROM box_starts s JOIN box_drivers d USING(box,job) WHERE box=? AND job=?", box, job).Scan(&start, &driver))
	rows, err := f.db.DB.Query("SELECT before,session FROM agent_moves WHERE box=? AND job=? ORDER BY n", box, job)
	check(t, err)
	defer rows.Close()
	var all []string
	for rows.Next() {
		var before, session string
		check(t, rows.Scan(&before, &session))
		if len(all) > 0 && all[len(all)-1] != before {
			t.Fatal(all, "then from", before)
		}
		if len(all) == 0 {
			all = append(all, before)
		}
		all = append(all, session)
	}
	check(t, rows.Err())
	if len(all) == 0 {
		all = []string{start}
	}
	if start != driver || all[len(all)-1] != start {
		t.Fatalf("the start has %s, the driver %s, the moves %q", start, driver, all)
	}
	return strings.Join(all, " ")
}

// A run goes on in the session that Claude Code names after a /clear. That is saved
// with the frame that says so, or not at all, wherever the hub ends in between.
func TestMoveSaved(t *testing.T) {
	next := claude.LineID("box", "session", "next")
	frames := []string{startedFrame, clearFrame, sessionFrame(next)}
	for before := range len(frames) + 1 { // saved by an earlier hub
		p := newOutputPeer(t)
		p.exec(t, "UPDATE box_processes SET startup='ready'")
		if before > 0 {
			p.feed(t, strings.Join(frames[:before], ""))
		}
		p.restart(t)
		if before < len(frames) {
			if got := p.sessions(t, p.b.ID, p.k.Job); got != firstLine {
				t.Fatal(before, got)
			}
			in, d := p.decode(t, strings.Join(frames[before:], "")+clearDoneFrame+streamText, "")
			if n := len(strings.Join(frames[before:], "")); d.Stdout != int64(n) {
				t.Fatalf("%d: read %d, want %d", before, d.Stdout, n)
			}
			p.exec(t, "CREATE TRIGGER blocked BEFORE UPDATE OF stdout_consumed ON box_processes BEGIN SELECT RAISE(IGNORE); END")
			refused(t, "a save that fails", p.commit(t.Context(), p.k, in, d))
			if got := p.sessions(t, p.b.ID, p.k.Job); got != firstLine {
				t.Fatal(before, "a part was saved:", got)
			}
			p.exec(t, "DROP TRIGGER blocked")
			check(t, p.commit(t.Context(), p.k, in, d))
			p.restart(t)
			check(t, p.commit(t.Context(), p.k, in, d)) // a repeat changes nothing
		}
		if got := p.sessions(t, p.b.ID, p.k.Job); got != firstLine+" "+next {
			t.Fatal(before, got)
		}
		in, d := p.decode(t, clearDoneFrame, "")
		in.Session = next
		check(t, p.commit(t.Context(), p.k, in, d))
		var turn string
		var completions int
		check(t, p.db.DB.QueryRow("SELECT coalesce(turn,''),completions FROM box_drivers").Scan(&turn, &completions))
		if turn != "" || completions != 0 {
			t.Fatal(before, turn, completions)
		}
		var faults int
		check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges").Scan(&faults))
		if faults != 0 {
			t.Fatal(before, "faulted")
		}
	}
}

// A repeat of the request that began a run finds it, though its session is another
// one by now. The run's Resume goes on from that, and from the first one if Claude
// Code ended before it had named another.
func TestStartsAfterMove(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	s := f.original(t, b, "a", "attach", 1, 7)
	asked := s.startIntent
	k := child{startKey: s.startKey, Process: 7}
	move := func(from, to string) {
		t.Helper()
		check(t, f.db.Tx(ctx, func(c *sql.Conn) error { return moveSession(ctx, c, k, from, to) }))
	}
	move(s.Session, "second")
	move("second", "third")
	f.reopen(t)
	if got := f.sessions(t, b.ID, s.Job); got != s.Session+" second third" {
		t.Fatal(got)
	}
	again, err := f.planStart(ctx, b, asked)
	check(t, err)
	if again.Job != s.Job || again.Session != "third" || again.RequestedSession != asked.RequestedSession {
		t.Fatalf("%+v", again)
	}
	for _, session := range []string{"second", "third"} {
		other := asked
		other.RequestedSession = session
		_, err = f.planStart(ctx, b, other)
		refused(t, "the key with "+session, err)
	}
	// Another agent may go on with the first one.
	i := agentIntent("other", "other", asked.RequestedSession)
	i.Harness, i.Operation = "claude", "attach"
	o := f.plan(t, b, i, 2)
	o.Starter, o.StockVersion, o.SnapshotPolicy, o.Resolved = s.Starter, s.StockVersion, s.SnapshotPolicy, s.Resolved
	check(t, f.saveStart(ctx, o, o.Pending))
	check(t, f.settleStart(ctx, o.startKey, "notStarted", 0))

	f.exit(t, s, 7)
	f.exec(t, "UPDATE box_drivers SET resume_job=job WHERE agent='a'")
	s.Session = "third"
	resumed := f.save(t, b, resumeIntent(s, "resume", ""), 3)
	if resumed.Session != "third" || resumed.Job == s.Job {
		t.Fatalf("%+v", resumed)
	}
	if again, err := f.planStart(ctx, b, resumeIntent(s, "resume", "")); err != nil || again.Job != resumed.Job {
		t.Fatal(again, err)
	}
}

// The agent takes its messages in the new session, over a new hub and a Resume. Its
// starter doesn't hear of a turn's end, for there was no work.
func TestClear(t *testing.T) {
	f := newPlayers(t)
	who := f.up(t, launch.HostID, f.start(t, "helper", "hello").Agent)
	f.heard(t, f.boss, "ended its turn: "+who.Agent)
	f.turns(t, who, 1)
	first := f.session(t, who.Agent)
	clear := func(from string) (session string) {
		t.Helper()
		f.message(t, "dev_phone", launch.HostID, who.Agent, "/clear")
		until(t, "another session", func() bool { session = f.session(t, who.Agent); return session != from })
		return session
	}
	second := clear(first)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "one")
	f.heard(t, who, "one")
	f.turns(t, who, 2)
	a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
	check(t, err)
	if a.Conv.Key != "claude/"+second || a.Session != second || a.Driver.State != "live" || a.Driver.Reason != "" || a.CompletionSeq != 2 {
		t.Errorf("%+v %+v %+v", a, a.Conv, a.Driver)
	}
	f.hub(t)
	f.opened(t, launch.HostID)
	third := clear(second)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "two")
	f.heard(t, who, "two")
	if a := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "send", Key: "after", To: who.Agent, Text: "three"}); !a.OK {
		t.Fatal(a)
	}
	f.heard(t, who, "> three")
	f.turns(t, who, 4)
	if got := f.notices(t, who); got != "ended ended" { // the first, and that of its own message
		t.Error(got)
	}
	if got := f.sessions(t, launch.HostID, who.Run); got != strings.Join([]string{first, second, third}, " ") {
		t.Error(got)
	}
	f.stop(t, who)
	who = f.resume(t, who)
	if got := f.session(t, who.Agent); got != third {
		t.Errorf("resumed in %s, not %s", got, third)
	}
	fourth := clear(third)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "four")
	f.heard(t, who, "four")
	if got := f.sessions(t, launch.HostID, who.Run); got != third+" "+fourth {
		t.Error(got)
	}
}

// Claude Code can end after it has reported a /clear and before it has said which
// session it goes on with. A Resume then goes on with the old one.
func TestClearCutOff(t *testing.T) {
	for _, how := range []string{"stop", "exit", "hub"} {
		t.Run(how, func(t *testing.T) {
			f := newPlayers(t)
			first := f.session(t, f.boss.Agent)
			then := "wait never"
			if how == "exit" {
				then = "exit"
			}
			f.play(t, "clear", resets, then)
			f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "/clear")
			until(t, "the report", func() bool {
				var n int
				check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE kind='reset'").Scan(&n))
				return n == 1
			})
			if how == "hub" { // the next one knows of the report
				f.hub(t)
				f.opened(t, launch.HostID)
			}
			if how != "exit" {
				f.stop(t, f.boss)
			}
			d := f.ended(t, launch.HostID, f.boss.Agent)
			if d.State != "stopped" || d.Reason != "" || !d.Resume {
				t.Fatalf("%+v", d)
			}
			who := f.resume(t, f.boss)
			if got := f.session(t, who.Agent); got != first {
				t.Errorf("resumed in %s, not %s", got, first)
			}
			f.message(t, "dev_phone", launch.HostID, who.Agent, "after")
			f.heard(t, who, "after")
		})
	}
}

// An agent that says it went on in another one's session is at fault by itself: the
// others of the box, that one among them, go on.
func TestClearIntoTakenSession(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	taken := claude.LineID(id, "session", "b")
	moves := fmt.Sprintf("say 1; wait go; printf '%%s\\n' '%s' '%s' '%s'; say 2; ", strings.TrimSpace(clearFrame), strings.TrimSpace(sessionFrame(taken)), strings.TrimSpace(clearDoneFrame))
	a, b := f.agent(t, id, "a", moves+idles+"exit 0"), f.agent(t, id, "b", "say 1; wait go; say 2; "+idles+"exit 0")
	f.ready(t, id, "a")
	f.ready(t, id, "b")
	r := f.opened(t, id)
	check(t, os.WriteFile(a+"/go", nil, 0600))
	until(t, "a's fault", func() bool { return f.driverOf(t, id, "a").Reason == "session_moved" })
	check(t, os.WriteFile(b+"/go", nil, 0600))
	until(t, "b to go on", func() bool {
		return slices.ContainsFunc(f.told(id, "b"), func(s string) bool { return strings.Contains(s, `"n":"2"`) })
	})
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
	f.stopAgent(t, id, "a")
	if d := f.ended(t, id, "a"); d.State != "stopped" || d.Reason != "session_moved" {
		t.Errorf("a: %+v", d)
	}
	if d := f.driverOf(t, id, "b"); d.State != "live" || d.Reason != "" {
		t.Errorf("b: %+v", d)
	}
	var moved int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM agent_moves").Scan(&moved))
	if moved != 0 {
		t.Error(moved, "moves saved")
	}
}

// What another program does in the old session isn't about the agent any more.
func TestElsewhereAfterClear(t *testing.T) {
	f := newPlayers(t)
	agent, first := f.boss.Agent, f.session(t, f.boss.Agent)
	f.message(t, "dev_phone", launch.HostID, agent, "hello")
	f.heard(t, f.boss, "hello")
	f.play(t, "clear", "wait cleared", resets, "new session", opens, cleared)
	f.holds(t, first, "sdk-cli")
	f.message(t, "dev_phone", launch.HostID, agent, "/clear")
	f.open(t, f.boss)
	term := f.holds(t, first, "cli")
	f.elsewhere(t, agent, term.open()+" both")
	f.files(t, first, "user", "cli", "said in the terminal")
	until(t, "what the agent doesn't know", func() bool { return f.both(t, agent) != "" })
	f.goOn(t, "cleared")
	f.elsewhere(t, agent, "none")
	if got := f.both(t, agent); got != "" {
		t.Error("the agent doesn't know", got)
	}
	f.message(t, "dev_phone", launch.HostID, agent, "in the new one")
	f.heard(t, f.boss, "in the new one")
	// Another program in the new session counts as before.
	next := f.session(t, agent)
	f.holds(t, next, "sdk-cli")
	term = f.holds(t, next, "cli")
	f.elsewhere(t, agent, term.open())
}
