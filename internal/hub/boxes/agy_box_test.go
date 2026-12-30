package boxes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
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

// A box agent's refused login is said until a turn of it is done, as another harness's is. Its
// conversation has the refusal, and the app is told once that's read. On the host nothing is said.
func TestAgyLoginRefused(t *testing.T) {
	was, reads := codecs["agy"], new(sync.RWMutex)
	t.Cleanup(func() { codecs["agy"] = was })
	c := was
	c.loginRefused = func(ctx context.Context, place ops.Place, session string, result []byte) (bool, error) {
		reads.RLock()
		defer reads.RUnlock()
		return was.loginRefused(ctx, place, session, result)
	}
	codecs["agy"] = c
	agyPlaces(t, func(t *testing.T, f *fleet, id string) { agyLoginRefused(t, f, id, reads) })
}

func agyLoginRefused(t *testing.T, f *fleet, id string, reads *sync.RWMutex) {
	a, dir := f.agyAgent(t, "one", thread1)
	f.ready(t, id, a.Agent)
	file := newAgySteps(t, f.s.Home, thread1, "WAL")
	is := func() hub.Agent {
		t.Helper()
		is, err := readAgent(t.Context(), f.db, id, a.Agent)
		check(t, err)
		return is
	}
	var changes, told atomic.Int64 // told is the last refusal that the app knew of when it was told of a change
	f.events.Store(&AgentEvents{Changed: func(AgentRun) {
		changes.Add(1)
		if a, err := readAgent(context.Background(), f.db, id, a.Agent); err == nil && a.LoginRejectedAt != 0 {
			told.Store(a.LoginRejectedAt)
		}
	}})
	turns := 0
	turn := func(code int) {
		t.Helper()
		turns++
		text := fmt.Sprintf("Message %d.", turns)
		f.sendsAgy(t, a, text)
		until(t, "the message", func() bool { return len(agyHeard(t, dir)) == turns })
		file.turn++
		file.asks(2*turns, text)
		if code == 0 {
			file.says(2*turns+1, 3, "Done.")
			say(t, dir, agyChunk(thread1, 2*turns+1, "Done."))
		} else {
			file.put(2*turns+1, 17, 3, "", proto(24, proto(3, proto(2, "Refused.")+proto(7, code))))
			say(t, dir, agyChunk(thread1, 2*turns+1, "\n⚠ Refused.\n"))
		}
		f.endsAgy(t, a, dir)
	}
	turn(503)
	reads.Lock()
	turn(401)
	for n := int64(-1); n != changes.Load(); time.Sleep(300 * time.Millisecond) { // what else the turn changed is told
		n = changes.Load()
	}
	reads.Unlock()
	if id == launch.HostID {
		turn(0) // by then the refusal would have been read
		if n := count(t, f.db, "login_rejections"); n != 0 || is().LoginRejectedAt != 0 {
			t.Error("the host's login is said to be refused")
		}
		return
	}
	until(t, "the refusal", func() bool { return told.Load() != 0 })
	first := is()
	if first.LoginRejectedSince != first.LoginRejectedAt || first.LoginRejectedAt != told.Load() || first.Status != "idle" {
		t.Errorf("after the first refusal: %s", asJSON(first))
	}
	turn(503) // says nothing about it
	turn(16)
	until(t, "the second refusal", func() bool { return is().LoginRejectedAt > first.LoginRejectedAt })
	if is().LoginRejectedSince != first.LoginRejectedAt {
		t.Errorf("after the second refusal: %s", asJSON(is()))
	}
	turn(0)
	if got := is(); got.LoginRejectedAt != 0 {
		t.Errorf("after a turn that was done: %s", asJSON(got))
	}

	// A refusal that is read only after a later turn was done isn't said.
	reads.Lock()
	turn(401)
	turn(0)
	from := time.Now().UnixMilli()
	reads.Unlock()
	turn(401)
	until(t, "the third refusal", func() bool { return is().LoginRejectedAt >= from })
	if got := is(); got.LoginRejectedSince != got.LoginRejectedAt {
		t.Errorf("the refusal before a good turn is said: %s", asJSON(got))
	}
}
