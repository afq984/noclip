package boxes

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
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
		// One has 34 MB to be read and saved before it counts as stopped.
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

// keptOutput is what the file that an agent's record of lost stdout names holds.
func keptOutput(t *testing.T, f *fleet, agent string) string {
	t.Helper()
	var reason string
	check(t, f.db.DB.QueryRow(`SELECT r.reason FROM box_stream_ranges r JOIN box_starts s USING(box,instance,process)
		WHERE r.box=? AND s.agent=? AND r.stream='stdout' AND r.kind='loss'`, f.ids[0], agent).Scan(&reason))
	pattern, ok := strings.CutPrefix(reason, "kept in ")
	if !ok {
		t.Fatal(agent, ": the record says ", reason)
	}
	pattern, _, _ = strings.Cut(pattern, ";")
	paths, err := filepath.Glob(pattern)
	check(t, err)
	var all []byte
	for _, path := range paths {
		b, err := os.ReadFile(path)
		check(t, err)
		all = append(all, b...)
	}
	return string(all)
}

// An agent whose unread output can't be saved isn't released until it can be.
func TestFaultedAgentNotReleasedUnsaved(t *testing.T) {
	f, _ := endFaulted(t, time.Second, []faultedAgent{{"crash", `head -c 34000000 /dev/zero | tr '\0' x; echo; echo boom; exit 1`, "output_lost"}},
		func(f *fleet, _ map[string]string) {
			check(t, os.WriteFile(f.db.LostDir(), nil, 0600)) // no folder can be made there
		}, func(f *fleet, _ map[string]string) {
			until(t, "the exit", func() bool { return strings.HasSuffix(f.run(t, f.ids[0], "crash"), " 1 kept live") })
			until(t, "the refusal", func() bool {
				return strings.Contains(log.Writer().(*logged).String(), "not released, as its unread stdout can't be saved")
			})
			if got := f.run(t, f.ids[0], "crash"); !strings.HasSuffix(got, " 1 kept live") {
				t.Fatal("released with its output unsaved:", got)
			}
			check(t, os.Remove(f.db.LostDir()))
		})
	if got := keptOutput(t, f, "crash"); !strings.HasSuffix(got, "x\nboom\n") {
		t.Fatalf("saved %d bytes", len(got))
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
	// What wasn't read is saved, and its record says where: all that follows a
	// line too long, and a half line that something holds open.
	if got := keptOutput(t, f, "sent"); len(got) < 34000000 || !strings.HasSuffix(got, `"command_uuid":"x"}`+"\n") {
		t.Fatalf("saved %d bytes of sent", len(got))
	}
	if got := keptOutput(t, f, "held"); got != `{"type":"assist` {
		t.Fatalf("saved %q of held", got)
	}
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
