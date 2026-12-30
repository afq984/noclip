package boxes

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// In a box an agent starts with full access, is told of the box's other harness, and doesn't update
// the host's program. Without a login neither a start nor a Resume begins.
func TestAgyInBox(t *testing.T) {
	f := toldFleet(t)
	f.agyBox(t)
	id := f.agents
	refused := func(err error) {
		t.Helper()
		if out, ok := errors.AsType[LoggedOut](err); !ok || out.Error() != "box work has no Antigravity login. Copy it in the box's ⋯." {
			t.Fatal(err)
		}
	}
	f.agyLogin(t, false)
	_, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "device", Key: "none", Box: id, Harness: "agy", Folder: "~", Name: "none"})
	refused(err)
	f.agyLogin(t, true)

	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	read := func(file string) string {
		t.Helper()
		b, err := os.ReadFile(dir + "/" + file)
		check(t, err)
		return string(b)
	}
	if env := strings.Split(read("env"), "\n"); read("args") != "acp --stdio --dangerously-skip-permissions\n" ||
		!slices.Contains(env, "HOME="+f.s.Home) || !slices.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
		t.Errorf("was started with %q, %q", read("args"), env)
	}
	if in := read("in"); !strings.Contains(in, "starts an agent like you, or with `--harness claude` a Claude Code agent, and") || strings.Contains(in, "Codex") {
		t.Errorf("is told %s", in)
	}

	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	f.sendsAgy(t, a, "Look.")
	until(t, "the message", func() bool { return slices.Equal(agyHeard(t, dir), []string{"Look."}) })
	file.asks(0, "Look.")
	file.says(1, 3, "Seen.")
	say(t, dir, agyChunk(thread1, 1, "Seen."))
	f.endsAgy(t, a, dir)
	stop := func(key, run string) {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: key, Box: id, Agent: a.Agent, Run: run}))
		if d := f.ended(t, id, a.Agent); !d.Resume || !d.UserStopped {
			t.Errorf("can't go on: %+v", d)
		}
	}
	stop("stop", a.Run)
	resume := AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run}
	f.agyLogin(t, false)
	_, err = f.m.ResumeAgent(t.Context(), f.s, resume)
	refused(err)
	f.agyLogin(t, true)
	check(t, os.Truncate(dir+"/says", 0)) // the stand-in would say it all again
	resume.Key = "with a login"
	_, err = f.m.ResumeAgent(t.Context(), f.s, resume)
	check(t, err)
	f.ready(t, id, a.Agent)
	if in := read("in"); strings.Count(in, `"session/resume"`) != 1 || len(agyHeard(t, dir)) != 1 {
		t.Errorf("was sent %s", in)
	}
	f.page(t, a.Agent).is(t, "the same page", "user Look.", "text Seen.")
}
