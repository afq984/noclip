package boxes

import (
	"bytes"
	"log"
	"os"

	"strings"
	"sync"
	"testing"
	"time"
)

// logged is a log that can be read while it's written.
type logged struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// faultedAgent is one whose script leaves its output unreadable, or ends it.
type faultedAgent struct{ name, script, reason string }

// endFaulted runs the agents until each is stopped and can be resumed, with the
// reason it should have. ready is called once all are ready, and acted once they
// may act. It returns what the hub logged.
func endFaulted(t *testing.T, grace time.Duration, agents []faultedAgent, ready, acted func(*fleet, map[string]string)) (*fleet, string) {
	was := stopGrace
	stopGrace = grace
	t.Cleanup(func() { stopGrace = was })
	var said logged
	log.SetOutput(&said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newFleet(t, 1)
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	dirs := map[string]string{}
	for _, a := range agents {
		dirs[a.name] = f.agent(t, id, a.name, "wait go; "+a.script)
		until(t, a.name+" to be ready", func() bool { return f.run(t, id, a.name) == "ready open - kept live" })
	}
	ready(f, dirs)
	for _, a := range agents {
		check(t, os.WriteFile(dirs[a.name]+"/go", nil, 0600))
	}
	acted(f, dirs)
	for _, a := range agents {
		// One has a full line to be read before it counts as stopped.
		within(t, 2*time.Minute, a.name+" to be stopped", func() bool {
			got, err := readAgent(t.Context(), f.db, id, a.name)
			check(t, err)
			return got.Driver.State == "stopped" && got.Driver.Resume
		})
		got, err := readAgent(t.Context(), f.db, id, a.name)
		check(t, err)
		if got.Driver.Reason != a.reason {
			t.Fatal(a.name, ": reason ", got.Driver.Reason)
		}
	}
	return f, said.String()
}

func wantLogged(t *testing.T, said string, all ...string) {
	t.Helper()
	for _, want := range all {
		if !strings.Contains(said, want) {
			t.Fatal("not logged: ", want, "\n", said)
		}
	}
}

// An ended agent whose output can't be read is stopped and can be resumed, at
// once when both streams have ended. Its reason says why, and the log keeps what
// it said.
func TestFaultedAgentEnds(t *testing.T) {
	const other = `echo '{"type":"system","subtype":"init","session_id":"11111111-2222-4333-8444-555555555555"}'; `
	nothing := func(*fleet, map[string]string) {}
	_, said := endFaulted(t, time.Hour, []faultedAgent{
		{"crash", `printf 'Fatal: \033[31mboom\n'; exit 1`, "output_lost"},
		{"long", `head -c 2000 /dev/zero | tr '\0' x; echo; exit 1`, "output_lost"},
		{"cut", `printf '{"type":"assistant","text":"private words'; exit 1`, "output_lost"},
		{"broken", `echo ' ["private list",'; exit 1`, "output_lost"},
		{"quoted", `echo '"private string"'; exit 1`, "output_lost"},
		{"error", `printf 'Error: no such model'; exit 1`, "output_lost"},
		// Something printed without a line end, run into a frame.
		{"run-in", `printf 'done'; echo '{"type":"assistant","text":"private reply"}'; exit 1`, "output_lost"},
		{"colored", `printf '\033[0m'; echo '{"type":"assistant","text":"private answer"}'; exit 1`, "output_lost"},
		{"moved", other + `exit 1`, "session_moved"},
		{"cleared", `echo '{"type":"conversation_reset","new_conversation_id":"11111111-2222-4333-8444-555555555555"}'; exit 1`, "session_moved"},
		{"stderr", `echo boom >&2; exit 1`, ""},
	}, nothing, nothing)
	wantLogged(t, said, `: "Fatal: \x1b[31mboom"`, `"`+strings.Repeat("x", 500)+`"`,
		`: "Error: no such model"`, ": 41 bytes so far", `: "done"`, `: "\x1b[0m"`,
		"(session_change)", "(reset)", "gave up stdout from byte")
	for _, kept := range []string{"private", "11111111-2222", "new_conversation_id"} {
		if strings.Contains(said, kept) {
			t.Fatal("logged: ", kept, "\n", said)
		}
	}
}

// A message an ended agent was written never reads as not sent, though its
// receipt may be among what wasn't read. A Stop ends one that hangs on half a
// line too.
func TestFaultedAgentStillOpen(t *testing.T) {
	var sent input
	f, said := endFaulted(t, time.Second, []faultedAgent{
		// The receipt of the message it took is behind a line too long to read.
		{"sent", `read -r got; head -c 34000000 /dev/zero | tr '\0' x; echo
			printf '{"type":"command_lifecycle","state":"started","command_uuid":"x"}\n'; exit 1`, "output_lost"},
		// Half a line, with something left behind holding the output.
		{"held", `/usr/bin/setsid sh -c 'while [ -d "$0" ]; do sleep .05; done' "$dir" & printf '{"type":"assist'; exit 1`,
			"output_lost"},
		{"deaf", `trap '' TERM; printf '{"type":"assist'; : >"$dir/half"
			while needed; do sleep .02; done`, "output_lost"},
	}, func(f *fleet, _ map[string]string) {
		all, err := f.opened(t, f.ids[0]).liveAgents(t.Context())
		check(t, err)
		for _, a := range all {
			if a.Agent == "sent" {
				sent, err = f.opened(t, f.ids[0]).dispatchPrompt(t.Context(), f.hold(t, a.child, "one", firstLine), allowPrompt)
				check(t, err)
			}
		}
	}, func(f *fleet, dirs map[string]string) {
		until(t, "half a line", func() bool { _, err := os.Stat(dirs["deaf"] + "/half"); return err == nil })
		var job string
		check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent='deaf'", f.ids[0]).Scan(&job))
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop", Box: f.ids[0], Agent: "deaf", Run: job}))
	})
	// It was written, and nothing says more: unconfirmed, not refused or dropped.
	var state, outcome string
	check(t, f.db.DB.QueryRow(`SELECT r.state,i.outcome FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
		WHERE r.box=? AND r.line_id=?`, f.ids[0], sent.LineID).Scan(&state, &outcome))
	if state != "dispatched" || outcome != "written" {
		t.Fatal(state, outcome)
	}
	wantLogged(t, said, "(oversized)")

}

func TestAutomaticStop(t *testing.T) {
	old := stopGrace
	stopGrace = 150 * time.Millisecond
	t.Cleanup(func() { stopGrace = old })
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.agent(t, id, "bad", `trap '' TERM; echo '{"type":"future","extra":true}'; wait go; echo broken; echo later; while needed; do sleep .03; done`)
	f.ready(t, id, "bad")
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	d := f.ended(t, id, "bad")
	if d.CutOff != "protocol" || d.UserStopped || d.BadLine == nil || d.BadLine.Prefix != "broken" || !d.Resume {
		t.Fatalf("%+v line %+v", d, d.BadLine)
	}
}

func TestAutomaticCodex(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress") + "broken\n"})
	d := f.ended(t, id, "x")
	if d.CutOff != "protocol" || d.UserStopped || d.BadLine == nil || d.BadLine.Prefix != "broken" {
		t.Fatalf("%+v line %+v", d, d.BadLine)
	}
}

func TestAutomaticQuestion(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	askLine := strings.Replace(ask(requestID(1), "AskUserQuestion", `,"requires_user_interaction":true`), `"input":{}`, `"input":`+twoQuestions, 1)
	dir := f.agent(t, id, "q", "printf '%s' '"+startedFrame+"'; "+askLine+"wait go; echo broken; "+idles)
	until(t, "open question", func() bool {
		a, err := readAgent(t.Context(), f.db, id, "q")
		return err == nil && len(a.Questions) == 1
	})
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	d := f.ended(t, id, "q")
	if d.CutOff != "protocol" || len(d.ClosedQuestions) != 1 || len(d.ClosedQuestions[0].Parts) != 2 {
		t.Fatal(d)
	}
}

// The hub opens an older checkpoint after the box has already retired
// the acknowledged output. The discrepancy belongs to the hub.
func TestOlderOutputCheckpoint(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	for _, name := range []string{"a", "b", "c"} {
		f.agent(t, id, name, `say 1; say 2; `+idles)
		f.ready(t, id, name)
		until(t, "second message", func() bool { return heardFrom(f, name, "2") })
	}
	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("hub didn't close")
	}
	f.m = nil
	f.exec(t, `UPDATE box_processes SET stdout_consumed=0,adapter_version=NULL,adapter_state=NULL WHERE box=?`, id)
	f.hub(t)
	f.opened(t, id)
	for _, name := range []string{"a", "b", "c"} {
		until(t, "gap", func() bool { d := f.driverOf(t, id, name); return d.CutOff != "" || d.Reason == "stalled" })
		if d := f.driverOf(t, id, name); d.State != "live" || d.CutOff != "" {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestCodexFutureStatus(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.codexAgent(t, id, "future", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress") + codexTurn(thread1, "one", "budgetReached")})
	suspendedTurn(t, f, id, "future")
}

func suspendedTurn(t *testing.T, f *fleet, id, name string) {
	t.Helper()
	until(t, "unknown turn outcome", func() bool { d := f.driverOf(t, id, name); return d.CutOff != "" || d.Reason == "output_unusable" })
	if d := f.driverOf(t, id, name); d.State != "live" || d.CutOff != "" || f.turnOf(t, id, name) == "" {
		t.Fatalf("%+v", d)
	}
	f.stopAgent(t, id, name)
	f.ended(t, id, name)
}
