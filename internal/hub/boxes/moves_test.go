package boxes

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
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
	next := adapter.LineID("box", "session", "next")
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

// A move has Claude Code's time of the /clear, however late the hub reads of it, or
// without a good one the hub's.
func TestMoveTime(t *testing.T) {
	for said, want := range map[string]int64{
		`,"timestamp":"2026-03-04T05:06:07.089Z"`: 1772600767089,
		`,"timestamp":"2996-03-04T05:06:07.089Z"`: 0,
		`,"timestamp":"1926-03-04T05:06:07.089Z"`: 0,
		`,"timestamp":7`: 0,
		``:               0,
	} {
		p := newOutputPeer(t)
		p.exec(t, "UPDATE box_processes SET startup='ready'")
		since := time.Now().UnixMilli()
		p.feed(t, startedFrame+strings.Replace(clearFrame, `"}`, `"`+said+`}`, 1))
		p.restart(t)
		p.feed(t, sessionFrame(adapter.LineID("box", "session", "next")))
		var at int64
		check(t, p.db.DB.QueryRow("SELECT at FROM agent_moves").Scan(&at))
		if want != 0 && at != want || want == 0 && (at < since || at > time.Now().UnixMilli()) {
			t.Errorf("%s: %d", said, at)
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
		check(t, f.db.Tx(ctx, func(c *sql.Conn) error { return moveSession(ctx, c, k, from, to, nil) }))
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

	// What can be read of it later, as a box's are listed, from the host's records. The one
	// between two of the commands has a file, with only the command that began it.
	clear(clear(fourth))
	past, err := clearedBut(t.Context(), f.db, "no box")
	check(t, err)
	var left []string
	for _, p := range past {
		if p.Agent == who.Agent {
			left = append(left, fmt.Sprint(p.Session, p.Said))
		}
	}
	fifth := f.sessions(t, launch.HostID, who.Run)
	want := []string{first + "true", second + "true", third + "true", fourth + "true",
		strings.Fields(fifth)[2] + "false"}
	if !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
}

// What is sent behind a /clear waits until that is done, and so goes to the new session,
// whoever sent it and over a new hub. A /clear waits for the turn before it. A command
// of the user's own with the name moves nothing, and what follows goes on after it.
func TestBehindClear(t *testing.T) {
	f := newPlayers(t)
	who := f.up(t, launch.HostID, f.start(t, "helper", "hello").Agent)
	f.turns(t, who, 1)
	f.turns(t, f.boss, 1) // the notice of that
	first, own := f.session(t, who.Agent), f.session(t, f.boss.Agent)
	f.play(t, "long", opens, "wait over", says("done"))
	f.play(t, "clear", "wait asked", resets, "new session", opens, "wait cleared", cleared)
	heard := func(session string) string {
		b, _ := os.ReadFile(filepath.Join(f.said, "heard-"+session))
		return string(b)
	}
	held := func(want int) {
		t.Helper()
		var n int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE state='held' AND job=(SELECT job FROM box_drivers WHERE agent=?)", who.Agent).Scan(&n))
		if n != want {
			t.Errorf("%d messages wait, want %d", n, want)
		}
	}
	quiet := func() { // the loop looks a few times
		for range 3 {
			f.m.Wake(launch.HostID)
			time.Sleep(100 * time.Millisecond)
		}
	}
	f.message(t, "dev_phone", launch.HostID, who.Agent, "@long")
	f.open(t, who)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "/clear")
	f.message(t, "dev_phone", launch.HostID, who.Agent, "the user's")
	f.send(t, who, "the boss's")
	quiet()
	held(3)
	f.goOn(t, "over")
	f.heard(t, who, "/clear")
	quiet()
	held(2)
	f.hub(t)
	f.opened(t, launch.HostID)
	quiet()
	held(2)
	f.goOn(t, "asked")
	until(t, "another session", func() bool { return f.session(t, who.Agent) != first })
	quiet()
	held(2) // the turn goes on
	f.goOn(t, "cleared")
	f.heard(t, who, "the user's")
	f.heard(t, who, "the boss's")
	if got := heard(first); strings.Contains(got, "the user's") || strings.Contains(got, "the boss's") {
		t.Error("the first session heard", got)
	}

	// The user's own /new, a skill.
	f.play(t, "clear", opens, "wait worked", says("skill"))
	f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "/new page")
	f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "after the skill")
	f.heard(t, f.boss, "/new page")
	quiet()
	if strings.Contains(heard(own), "after the skill") {
		t.Error("it didn't wait")
	}
	f.goOn(t, "worked")
	f.heard(t, f.boss, "after the skill")
	if got := f.session(t, f.boss.Agent); got != own {
		t.Error("moved to", got)
	}
}

// A /clear that waits for a turn can be taken back, and what waited behind it goes into
// that turn. An Interrupt ends the turn, and the /clear goes. A Stop drops it, and the
// Resume goes on in the same session.
func TestClearWaits(t *testing.T) {
	f := newPlayers(t)
	who, first := f.boss, f.session(t, f.boss.Agent)
	reads := func(id uint64) SendState {
		t.Helper()
		var rid string
		check(t, f.db.DB.QueryRow("SELECT rid FROM box_sends WHERE hub_id=? AND box='host'", id).Scan(&rid))
		s, _, err := ReadSend(t.Context(), f.db, "dev_phone", rid)
		check(t, err)
		return s
	}
	f.play(t, "long", opens, "wait over", says("done"))
	say := func(text string) uint64 { t.Helper(); return f.message(t, "dev_phone", launch.HostID, who.Agent, text) }
	say("@long")
	f.open(t, who)
	clear := say("/clear")
	after := say("after")
	if s := reads(clear); s.State != "queued" {
		t.Fatalf("%+v", s)
	}
	_, err := f.m.Cancel(t.Context(), "dev_phone", reads(clear).RID)
	check(t, err)
	until(t, "it to go into the turn", func() bool { return reads(after).State != "queued" })
	f.goOn(t, "over")
	f.heard(t, who, "after")
	if got := f.session(t, who.Agent); got != first {
		t.Error("cleared all the same:", got)
	}

	f.play(t, "long", opens, "wait never", says("done"))
	say("@long")
	f.open(t, who)
	clear = say("/clear")
	f.stop(t, who)
	if s := reads(clear); s.State != "done" || s.Outcome != "refused" || s.Reason != "agent_gone" {
		t.Errorf("after a Stop: %+v", s)
	}
	who = f.resume(t, who)
	say("on with it")
	f.heard(t, who, "on with it")
	if got := f.session(t, who.Agent); got != first {
		t.Error("cleared after the Resume:", got)
	}
}

// The first message that the user sends after a /clear gives their agent its name, as
// the first of all did. One that an agent started keeps its own.
func TestNameAfterClear(t *testing.T) {
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	helper := f.up(t, launch.HostID, f.start(t, "helper", "hello").Agent)
	named := func(who StartedAgent, want string) {
		t.Helper()
		a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
		check(t, err)
		if a.Name != want {
			t.Errorf("%s is called %q, want %q", who.Agent, a.Name, want)
		}
	}
	say := func(who StartedAgent, text string) {
		t.Helper()
		f.message(t, "dev_phone", launch.HostID, who.Agent, text)
		f.heard(t, who, text)
	}
	comment := func(who StartedAgent, words, text string) {
		t.Helper()
		_, err := f.m.Send(t.Context(), Send{Device: "dev_phone", RID: randomRID(), Box: launch.HostID, Agent: who.Agent, Kind: "text", Run: who.Run, Text: words,
			Comments: asJSON([]transcript.Comment{{Path: "/f", Line: 1, Lines: []string{"x"}, SeenAt: 1, Text: text}})}, 1<<10, 8)
		check(t, err)
		f.heard(t, who, text)
	}
	clear := func(who StartedAgent, text string) {
		t.Helper()
		from := f.session(t, who.Agent)
		f.message(t, "dev_phone", launch.HostID, who.Agent, text)
		until(t, "another session", func() bool { return f.session(t, who.Agent) != from })
	}
	f.exec(t, "UPDATE box_drivers SET name='the first' WHERE agent='"+f.boss.Agent+"'")
	say(f.boss, "no /clear yet")
	named(f.boss, "the first")
	clear(f.boss, "/clear old one")
	named(f.boss, "the first")
	if a := f.request(t, launch.HostID, helper, msgwire.Request{Op: "send", Key: "up", To: "starter", Text: "an agent's"}); !a.OK {
		t.Fatal(a)
	}
	f.heard(t, f.boss, "an agent's")
	named(f.boss, "the first")
	clear(f.boss, "/reset")
	f.stop(t, f.boss)
	f.boss = f.resume(t, f.boss)
	say(f.boss, "/compact the rest")
	say(f.boss, attachedNote+"\n> /home/me/shot.png")
	comment(f.boss, "", "of the comment")
	named(f.boss, "the first")
	say(f.boss, "\n Fix the\tlogin \nand more\n\n"+attachedNote+"\n> /home/me/shot.png")
	named(f.boss, "Fix the login")
	say(f.boss, "the next")
	named(f.boss, "Fix the login")
	clear(f.boss, "/new")
	say(f.boss, "/tmp/log is full")
	named(f.boss, "/tmp/log is full")
	clear(f.boss, "/clear")
	comment(f.boss, "look", "again")
	named(f.boss, "look")

	// A name that was given since the start stays, over the new one.
	check(t, f.m.Rename(t.Context(), launch.HostID, f.boss.Agent, "mine", ByUser))
	clear(f.boss, "/clear")
	named(f.boss, "mine")
	say(f.boss, "something else")
	named(f.boss, "mine")
	check(t, f.m.Rename(t.Context(), launch.HostID, f.boss.Agent, "", ByUser))
	named(f.boss, "something else")

	clear(helper, "/clear")
	say(helper, "from the user")
	named(helper, "helper")
}

// A hub that ends after the move is saved, with the /clear's turn still open, leaves the
// next one to wait for that result too: what the user and another agent had waiting then
// reaches the new session, each message once.
func TestClearRestartAfterMove(t *testing.T) {
	f := newPlayers(t)
	who := f.up(t, launch.HostID, f.start(t, "helper", "hello").Agent)
	f.turns(t, who, 1)
	f.turns(t, f.boss, 1) // the notice of that
	first := f.session(t, who.Agent)
	f.play(t, "clear", "wait asked", resets, "new session", opens, "wait cleared", cleared)
	waiting := func(when string) {
		t.Helper()
		for range 3 { // the loop looks a few times
			f.m.Wake(launch.HostID)
			time.Sleep(100 * time.Millisecond)
		}
		var n int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE state='held' AND job=(SELECT job FROM box_drivers WHERE agent=?)", who.Agent).Scan(&n))
		if n != 2 {
			t.Fatalf("%s %d messages wait, want 2", when, n)
		}
	}
	f.message(t, "dev_phone", launch.HostID, who.Agent, "/clear")
	f.heard(t, who, "/clear")
	f.message(t, "dev_phone", launch.HostID, who.Agent, "the user's")
	f.send(t, who, "the boss's")
	waiting("before the move")
	f.goOn(t, "asked")
	var second string
	until(t, "another session", func() bool { second = f.session(t, who.Agent); return second != first })
	waiting("after the move")
	f.hub(t)
	f.opened(t, launch.HostID)
	waiting("after the restart")
	f.goOn(t, "cleared")
	f.heard(t, who, "the user's")
	f.heard(t, who, "the boss's")
	f.turns(t, who, 3) // one of each message
	for range 3 {
		f.m.Wake(launch.HostID)
		time.Sleep(100 * time.Millisecond)
	}
	for _, text := range []string{"the user's", "the boss's"} {
		for _, c := range []struct {
			session string
			want    int
		}{{first, 0}, {second, 1}} {
			b, err := os.ReadFile(filepath.Join(f.said, "heard-"+c.session))
			check(t, err)
			if n := strings.Count(string(b), text); n != c.want {
				t.Errorf("session %s heard %q %d times, want %d", c.session, text, n, c.want)
			}
		}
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
// others of the box, that one among them, go on. One that has ended has its session too.
func TestClearIntoTakenSession(t *testing.T) {
	t.Run("live", func(t *testing.T) { clearIntoTaken(t, false) })
	t.Run("ended", func(t *testing.T) { clearIntoTaken(t, true) })
}

func clearIntoTaken(t *testing.T, ended bool) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	taken := adapter.LineID(id, "session", "b")
	moves := fmt.Sprintf("say 1; wait go; printf '%%s\\n' '%s' '%s' '%s'; say 2; ", strings.TrimSpace(clearFrame), strings.TrimSpace(sessionFrame(taken)), strings.TrimSpace(clearDoneFrame))
	a, b := f.agent(t, id, "a", moves+idles+"exit 0"), f.agent(t, id, "b", "say 1; wait go; say 2; "+idles+"exit 0")
	f.ready(t, id, "a")
	f.ready(t, id, "b")
	r := f.opened(t, id)
	if ended {
		f.stopAgent(t, id, "b")
		f.ended(t, id, "b")
	}
	check(t, os.WriteFile(a+"/go", nil, 0600))
	until(t, "changed session", func() bool {
		d := f.driverOf(t, id, "a")
		return d.Reason == "session_moved" || d.CutOff != ""
	})
	if d := f.driverOf(t, id, "a"); d.State != "live" || d.CutOff != "" {
		t.Fatalf("expected suspension: %+v", d)
	}
	if !ended {
		check(t, os.WriteFile(b+"/go", nil, 0600))
		until(t, "b to go on", func() bool {
			return slices.ContainsFunc(f.told(id, "b"), func(s string) bool { return strings.Contains(s, `"n":"2"`) })
		})
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
	f.stopAgent(t, id, "a")
	if d := f.ended(t, id, "a"); d.State != "stopped" || d.Reason != "session_moved" || d.CutOff != "" || !d.UserStopped {
		t.Errorf("a: %+v", d)
	}
	if d := f.driverOf(t, id, "b"); !ended && d.State != "live" || d.Reason != "" {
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

// written is what Cleared would list of the host's agent, each with whether it was written to.
func (f *players) written(t *testing.T, agent string) (out []string) {
	t.Helper()
	past, err := clearedBut(t.Context(), f.db, "no box")
	check(t, err)
	for _, p := range past {
		if p.Agent == agent {
			out = append(out, fmt.Sprint(p.Session, " ", p.Said))
		}
	}
	return out
}

// A command of the user's own with a /clear's name moves nothing, and what it wrote can be
// read after the /clear that does.
func TestLeftAfterOwnCommand(t *testing.T) {
	f := newPlayers(t)
	who := f.boss
	path := filepath.Join(f.said, "clear")
	usual, err := os.ReadFile(path)
	check(t, err)
	f.play(t, "clear", opens, says("skill"))
	first := f.session(t, who.Agent)
	f.message(t, "dev_phone", launch.HostID, who.Agent, "/new page")
	f.turns(t, who, 1)
	check(t, os.WriteFile(path, usual, 0600))
	f.message(t, "dev_phone", launch.HostID, who.Agent, "/clear")
	until(t, "another session", func() bool { return f.session(t, who.Agent) != first })
	if got, want := f.written(t, who.Agent), []string{first + " true"}; !slices.Equal(got, want) {
		t.Errorf("left %q, want %q", got, want)
	}
}

// A /clear that a Stop cut off moved nothing: no later conversation with words is left out
// for it.
func TestLeftAfterClearCutOff(t *testing.T) {
	f := newPlayers(t)
	who := f.boss
	say := func(text string) {
		t.Helper()
		f.message(t, "dev_phone", launch.HostID, who.Agent, text)
		f.heard(t, who, text)
	}
	clear := func() {
		t.Helper()
		from := f.session(t, who.Agent)
		f.message(t, "dev_phone", launch.HostID, who.Agent, "/clear")
		until(t, "another session", func() bool { return f.session(t, who.Agent) != from })
	}
	path := filepath.Join(f.said, "clear")
	usual, err := os.ReadFile(path)
	check(t, err)
	f.play(t, "clear", "wait never")
	say("/clear")
	f.stop(t, who)
	check(t, os.WriteFile(path, usual, 0600))
	who = f.resume(t, who)
	var want []string
	left := func(said bool) { want = append(want, fmt.Sprint(f.session(t, who.Agent), " ", said)) }
	say("one")
	left(true)
	clear()
	say("two")
	left(true)
	clear()
	left(true) // empty, and listed: one too many, as the pairs aren't known
	clear()
	say("three")
	left(true)
	clear()
	if got := f.written(t, who.Agent); !slices.Equal(got, want) {
		t.Errorf("left %q, want %q", got, want)
	}
}

// Of what an agent began with, the words are those of the message that started it, where
// that was the user's: one that another agent started was given a name instead. Of a later
// one they're what the user wrote first in it, whoever started the agent.
func TestLeftFirstWords(t *testing.T) {
	f := newPlayers(t)
	mine, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "mine", Box: launch.HostID, Harness: "claude",
		Name: "Mend the login page", Message: StartMessage{RID: testRID(1), Text: "Mend the login page"}})
	check(t, err)
	theirs := f.start(t, "helper", "look at the logs")
	for _, c := range []struct {
		made  StartedAgent
		first string
	}{{mine, "Mend the login page"}, {theirs, ""}} {
		who := f.up(t, launch.HostID, c.made.Agent)
		clear := func() {
			t.Helper()
			from := f.session(t, who.Agent)
			f.message(t, "dev_phone", launch.HostID, who.Agent, "/clear")
			until(t, "another session", func() bool { return f.session(t, who.Agent) != from })
		}
		say := func(text string) {
			t.Helper()
			f.message(t, "dev_phone", launch.HostID, who.Agent, text)
			f.heard(t, who, text)
		}
		clear()
		say("Now the settings")
		say("and their tests")
		clear()
		clear()
		if got, want := f.words(t, who.Agent), []string{c.first, "Now the settings", ""}; !slices.Equal(got, want) {
			t.Errorf("the words are %q, want %q", got, want)
		}
	}
}

// words is the first words of each conversation that Cleared would list of the host's agent.
func (f *players) words(t *testing.T, agent string) (out []string) {
	t.Helper()
	past, err := clearedBut(t.Context(), f.db, "no box")
	check(t, err)
	for _, p := range past {
		if p.Agent == agent {
			out = append(out, p.Words)
		}
	}
	return out
}
