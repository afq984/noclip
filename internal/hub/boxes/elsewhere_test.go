package boxes

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/msgwire"
)

func (f *fleet) tellElsewhere(a AgentRun, now *hub.BoxElsewhere) {
	f.wentMu.Lock()
	defer f.wentMu.Unlock()
	if f.went == nil {
		f.went = make(map[string]string)
	}
	f.went[a.Agent] = "none"
	if now != nil {
		f.went[a.Agent] = fmt.Sprintf("%s terminal=%t pid=%d dated=%t", now.State, now.Terminal, now.PID, now.Since > 0)
		if now.Both {
			f.went[a.Agent] += " both"
		}
	}
}

// elsewhere waits until the hub says this of another program in an agent's session.
func (f *fleet) elsewhere(t *testing.T, agent, want string) {
	t.Helper()
	var got string
	defer func() {
		if t.Failed() {
			t.Logf("told %q, not %q", got, want)
		}
	}()
	until(t, "another program: "+want, func() bool {
		f.wentMu.Lock()
		defer f.wentMu.Unlock()
		got = f.went[agent]
		return got == want
	})
}

// holder is a live process in the registry of the user's home, as if it were a
// Claude Code with session open.
type holder struct {
	*exec.Cmd
	file  string
	entry []byte
}

func (f *fleet) holds(t *testing.T, session, entrypoint string, change ...func(map[string]any)) holder {
	t.Helper()
	h := holder{Cmd: mortal(exec.Command("/bin/sleep", "600"))}
	check(t, h.Start())
	t.Cleanup(func() { h.ends() })
	pid := h.Process.Pid
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	check(t, err)
	_, after, _ := strings.Cut(string(stat), ") ")
	space, err := os.Readlink("/proc/self/ns/pid")
	check(t, err)
	machine, _ := os.ReadFile("/etc/machine-id") // none in a sandbox
	entry := map[string]any{"pid": pid, "sessionId": session, "procStart": strings.Fields(after)[19], "entrypoint": entrypoint,
		"pidDomain": "linux:" + strings.TrimSpace(string(machine)) + ":" + space, "startedAt": time.Now().UnixMilli()}
	for _, c := range change {
		c(entry)
	}
	h.entry, err = json.Marshal(entry)
	check(t, err)
	h.file = filepath.Join(f.s.Home, ".claude/sessions", fmt.Sprintf("%d.json", pid))
	check(t, os.MkdirAll(filepath.Dir(h.file), 0700))
	check(t, os.WriteFile(h.file, h.entry, 0600))
	return h
}

// ends kills it. Its entry stays, as after any crash.
func (h holder) ends() {
	h.Process.Kill()
	h.Wait()
}

// files adds a row to a session's file, as said by a program started that way. It
// goes on from the row with the ID parent, or else from the last one.
func (f *fleet) files(t *testing.T, session, typ, entrypoint, text string, parent ...string) (id string) {
	t.Helper()
	return f.filesAt(t, time.Now(), session, typ, entrypoint, text, parent...)
}

func (f *fleet) filesAt(t *testing.T, at time.Time, session, typ, entrypoint, text string, parent ...string) (id string) {
	t.Helper()
	path := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	check(t, err)
	defer file.Close()
	on, id := append(parent, f.filed[session])[0], rand.Text()
	check(t, json.NewEncoder(file).Encode(map[string]any{"type": typ, "uuid": id, "parentUuid": on, "entrypoint": entrypoint, "timestamp": at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": typ, "content": []map[string]string{{"type": "text", "text": text}}}}))
	if f.filed == nil {
		f.filed = make(map[string]string)
	}
	f.filed[session] = id
	return id
}

// both is what the records say that an agent doesn't know, and nothing if it does.
func (f *fleet) both(t *testing.T, agent string) (said string) {
	t.Helper()
	all, bad, err := Agents(t.Context(), f.db, launch.HostID, func(string, string) (hub.Agent, bool, bool) { return hub.Agent{}, false, false })
	check(t, errors.Join(bad, err))
	for _, a := range all {
		if a.Term == agent && a.Elsewhere != nil {
			if a.Elsewhere.State != "both" {
				t.Fatalf("%+v", a.Elsewhere)
			}
			said = a.Elsewhere.Said
		}
	}
	return said
}

// pageShows waits until an agent's page has this among its texts.
func (f *fleet) pageShows(t *testing.T, agent, text string) {
	t.Helper()
	r, err := f.m.Converse(launch.HostID, agent)
	check(t, err)
	defer r.Close()
	var all []string
	defer func() {
		if t.Failed() {
			t.Logf("the page has %.500q", all)
		}
	}()
	until(t, "the page to show "+text, func() bool {
		for _, e := range r.Next().Entries {
			for _, event := range e.Events {
				if event.User != nil {
					all = append(all, event.User.Text)
				} else if event.Text != nil {
					all = append(all, event.Text.Text)
				}
			}
		}
		return slices.Contains(all, text)
	})
}

// While another program has a host agent's session, no message goes to the agent,
// from anyone. They go by themselves once it's gone, but if something was said
// there, only a new run gets one.
func TestElsewhere(t *testing.T) {
	f := newPlayers(t)
	boss := f.boss
	session := f.session(t, boss.Agent)
	child := f.start(t, "helper", "hello")
	child = f.up(t, launch.HostID, child.Agent)
	f.turns(t, boss, 1) // the notice of its turn's end
	say := func(text string) (id uint64) {
		t.Helper()
		return f.message(t, "dev_phone", launch.HostID, boss.Agent, text)
	}
	// held gives the hub time for a mistake: it would send at once.
	held := func(ids ...uint64) {
		t.Helper()
		time.Sleep(1200 * time.Millisecond)
		for _, id := range ids {
			if got := f.says(t, launch.HostID, id); got != "held - -" {
				t.Fatalf("message %d reads %s", id, got)
			}
		}
	}

	// What isn't another program in this session changes nothing: the agent's own
	// process, one with another session, one that ended, one whose PID another
	// process has now, and an entry that can't be read.
	own := f.holds(t, session, "sdk-cli")
	f.holds(t, "83dfa1a1-68f1-420b-b258-e1698e6c53cf", "cli")
	f.holds(t, session, "cli").ends()
	f.holds(t, session, "cli", func(e map[string]any) { e["procStart"] = "1" })
	strange := f.holds(t, session, "cli", func(e map[string]any) { delete(e, "pidDomain") })
	time.Sleep(1200 * time.Millisecond)
	say("the first")
	f.heard(t, boss, "the first")
	f.elsewhere(t, boss.Agent, "none")

	// A message right after the terminal came isn't written, though the hub's last
	// look is up to a second old. Another agent's waits too.
	term := f.holds(t, session, "cli")
	second := say("the second")
	if a := f.request(t, launch.HostID, child, msgwire.Request{Op: "send", Key: "up", To: "starter", Text: "the third"}); !a.OK {
		t.Fatal(a)
	}
	open := fmt.Sprintf("open terminal=true pid=%d dated=true", term.Process.Pid)
	f.elsewhere(t, boss.Agent, open)
	// While the entry is written anew, the terminal isn't gone.
	check(t, os.WriteFile(term.file, term.entry[:20], 0600))
	held(second)
	check(t, os.WriteFile(term.file, term.entry, 0600))
	held(second)
	f.elsewhere(t, boss.Agent, open)
	term.ends()
	f.heard(t, boss, "the second")
	f.heard(t, boss, "> the third")
	f.elsewhere(t, boss.Agent, "none")

	// It isn't in a terminal, and nothing can be told of what it said.
	script := f.holds(t, session, "sdk-cli")
	f.elsewhere(t, boss.Agent, fmt.Sprintf("open terminal=false pid=%d dated=true", script.Process.Pid))
	script.ends()
	f.elsewhere(t, boss.Agent, "none")

	// Something was said in the terminal. The next hub finds that too.
	term = f.holds(t, session, "cli")
	f.elsewhere(t, boss.Agent, fmt.Sprintf("open terminal=true pid=%d dated=true", term.Process.Pid))
	r, err := f.m.Converse(launch.HostID, boss.Agent) // the page stays open
	check(t, err)
	defer r.Close()
	f.files(t, session, "user", "cli", "said in the terminal")
	f.pageShows(t, boss.Agent, "said in the terminal")
	f.files(t, session, "assistant", "cli", "and answered")
	term.ends()
	f.pageShows(t, boss.Agent, "and answered")
	f.elsewhere(t, boss.Agent, "written terminal=true pid=0 dated=true")
	fourth := say("the fourth")
	held(fourth)
	f.hub(t)
	f.elsewhere(t, boss.Agent, "written terminal=true pid=0 dated=false")
	held(fourth)
	// The agent had something to say by itself, so a Resume wouldn't know the
	// terminal's words either.
	f.files(t, session, "assistant", "sdk-cli", "by itself", "its last")
	f.heard(t, boss, "the fourth")
	f.elsewhere(t, boss.Agent, "none")

	// The hub comes while a terminal has the session. A Stop goes through and drops
	// what is held; the run after it knows what the terminal said.
	f.m.Bar()
	f.m.Close()
	term = f.holds(t, session, "cli")
	f.hub(t)
	f.elsewhere(t, boss.Agent, fmt.Sprintf("open terminal=true pid=%d dated=false", term.Process.Pid))
	fifth := say("the fifth")
	held(fifth)
	f.files(t, session, "assistant", "cli", "said in the terminal again")
	term.ends()
	f.elsewhere(t, boss.Agent, "written terminal=true pid=0 dated=true")
	f.stop(t, boss)
	if got := f.says(t, launch.HostID, fifth); got != "discarded - agent_gone" {
		t.Fatal(got)
	}
	if got := f.appSays(t, "dev_phone")[f.rid(t, launch.HostID, fifth)]; got.State != "done" || got.Outcome != "refused" || got.Reason != "agent_gone" {
		t.Fatalf("%+v", got)
	}
	own.ends()
	strange.ends() // a Resume would ask the user about it
	boss = f.resume(t, boss)
	f.holds(t, session, "sdk-cli")
	say("the sixth")
	f.heard(t, boss, "the sixth")
	f.elsewhere(t, boss.Agent, "none")
}

func (f *fleet) session(t *testing.T, agent string) (id string) {
	t.Helper()
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", agent).Scan(&id))
	return id
}

func (h holder) open() string {
	return fmt.Sprintf("open terminal=true pid=%d dated=true", h.Process.Pid)
}

// A second terminal that comes and goes without a word doesn't make the first one's
// words known to the agent.
func TestElsewhereAgain(t *testing.T) {
	f := newPlayers(t)
	agent, session := f.boss.Agent, f.session(t, f.boss.Agent)
	f.holds(t, session, "sdk-cli")
	term := f.holds(t, session, "cli")
	f.elsewhere(t, agent, term.open())
	f.files(t, session, "user", "cli", "said there")
	term.ends()
	f.elsewhere(t, agent, "written terminal=true pid=0 dated=true")
	id := f.message(t, "dev_phone", launch.HostID, agent, "later")
	term = f.holds(t, session, "cli")
	f.elsewhere(t, agent, term.open())
	term.ends()
	f.elsewhere(t, agent, "written terminal=true pid=0 dated=true")
	time.Sleep(1200 * time.Millisecond)
	if got := f.says(t, launch.HostID, id); got != "held - -" {
		t.Fatal(got)
	}
}

// The agent goes on while a terminal has its session. It doesn't get to know what
// was said there, so the user is told until they dismiss it, over restarts and
// runs, and no message waits for that.
func TestElsewhereBoth(t *testing.T) {
	f := newPlayers(t)
	agent, session := f.boss.Agent, f.session(t, f.boss.Agent)
	// The user gave this up with /rewind before the agent had the session.
	f.filesAt(t, time.Now().Add(-time.Hour), session, "user", "cli", "given up")
	own := f.holds(t, session, "sdk-cli")
	say := func(text string) uint64 { t.Helper(); return f.message(t, "dev_phone", launch.HostID, agent, text) }
	is := func(want string) {
		t.Helper()
		var got string
		defer func() {
			if t.Failed() {
				t.Logf("the records have %q, not %q", got, want)
			}
		}()
		until(t, "what the agent doesn't know", func() bool { got = f.both(t, agent); return got == want })
	}
	stays := func(want string) {
		t.Helper()
		time.Sleep(1200 * time.Millisecond)
		if got := f.both(t, agent); got != want {
			t.Fatalf("the records have %q, not %q", got, want)
		}
	}

	// It works as the terminal comes.
	f.play(t, "works", opens, "wait done", says("Finished."))
	say("@works now")
	f.open(t, f.boss)
	last := f.files(t, session, "assistant", "sdk-cli", "I'm on it", "")
	term := f.holds(t, session, "cli")
	f.elsewhere(t, agent, term.open()+" both")
	stays("")
	f.files(t, session, "user", "cli", "said there")
	first := f.files(t, session, "assistant", "cli", "and answered")
	is(first) // if the agent ends before the terminal, nobody looks any more
	time.Sleep(10 * time.Millisecond)
	went := time.Now().UnixMilli()
	term.ends()
	f.elsewhere(t, agent, "none")
	is(first)
	if all, err := readSaid(t.Context(), f.db, launch.HostID); err != nil || all[agent].since < went {
		t.Errorf("the terminal went at %d, not %d %v", went, all[agent].since, err)
	}
	id := say("not held")
	until(t, "a message that is on its way", func() bool { return !strings.HasPrefix(f.says(t, launch.HostID, id), "held") })
	f.goOn(t, "done")
	f.turns(t, f.boss, 1)
	last = f.files(t, session, "assistant", "sdk-cli", "Finished.", last)
	f.heard(t, f.boss, "not held")
	stays(first)
	f.hub(t)
	stays(first)
	read := func(said string, want ...claude.Words) {
		t.Helper()
		if got, err := ReadSaid(t.Context(), f.db, launch.HostID, agent, said); err != nil || !slices.Equal(got, want) {
			t.Errorf("%+v %v", got, err)
		}
	}
	read(first, claude.Words{Text: "said there"}, claude.Words{Agent: true, Text: "and answered"})

	// At rest, a Resume would take in what a terminal says, until the agent goes on
	// by itself. What it already doesn't know stays.
	f.turns(t, f.boss, 2)
	term = f.holds(t, session, "cli")
	f.elsewhere(t, agent, term.open())
	second := f.files(t, session, "user", "cli", "said later", last)
	term.ends()
	f.elsewhere(t, agent, "written terminal=true pid=0 dated=true")
	stays(first)
	last = f.files(t, session, "assistant", "sdk-cli", "by itself", last)
	f.elsewhere(t, agent, "none")
	is(second)
	read(second, claude.Words{Text: "said there"}, claude.Words{Agent: true, Text: "and answered"}, claude.Words{Text: "said later"})
	if err := DismissSaid(t.Context(), f.db, launch.HostID, agent, first); err != ErrNotSaid {
		t.Error("the user dismissed what they haven't seen:", err)
	}

	// The app's list has it of an ended agent too, whose records aren't read again.
	f.stop(t, f.boss)
	var list []hub.Agent
	lists := func() (got *hub.BoxElsewhere) {
		t.Helper()
		all, bad, err := Agents(t.Context(), f.db, launch.HostID, func(_, term string) (hub.Agent, bool, bool) {
			i := slices.IndexFunc(list, func(a hub.Agent) bool { return a.Term == term })
			return append(list, hub.Agent{})[max(i, 0)], i >= 0, true
		})
		check(t, errors.Join(bad, err))
		list = all
		return all[slices.IndexFunc(all, func(a hub.Agent) bool { return a.Term == agent })].Elsewhere
	}
	for range 2 {
		if got := lists(); got == nil || got.State != "both" || got.Said != second || !got.Terminal || got.Since == 0 {
			t.Fatalf("%+v", got)
		}
	}
	own.ends()
	boss := f.resume(t, f.boss)
	own = f.holds(t, session, "sdk-cli")
	stays(second)
	third := f.files(t, session, "user", "cli", "in the next run", last)
	f.files(t, session, "assistant", "sdk-cli", "by itself again", last)
	is(third)
	read(third, claude.Words{Text: "said there"}, claude.Words{Agent: true, Text: "and answered"}, claude.Words{Text: "said later"}, claude.Words{Text: "in the next run"})
	f.stop(t, boss)
	own.ends()
	lists()
	for range 2 {
		check(t, DismissSaid(t.Context(), f.db, launch.HostID, agent, third))
	}
	if got := lists(); got != nil {
		t.Fatalf("after the dismissal %+v", got)
	}
	if _, err := ReadSaid(t.Context(), f.db, launch.HostID, agent, third); err != ErrNotSaid {
		t.Error(err)
	}
	boss = f.resume(t, boss)
	f.holds(t, session, "sdk-cli")
	f.hub(t)
	stays("")
	say("the last")
	f.heard(t, boss, "the last")
}

// Words count also while the agent is being stopped, up to its end.
func TestElsewhereStopping(t *testing.T) {
	f := newPlayers(t)
	agent, session := f.boss.Agent, f.session(t, f.boss.Agent)
	own := f.holds(t, session, "sdk-cli")
	f.play(t, "works", opens, "wait done", "exit")
	f.message(t, "dev_phone", launch.HostID, agent, "@works now")
	f.open(t, f.boss)
	last := f.files(t, session, "assistant", "sdk-cli", "I'm on it")
	term := f.holds(t, session, "cli")
	f.elsewhere(t, agent, term.open()+" both")
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop", Box: launch.HostID, Agent: agent, Run: f.boss.Run}))
	f.files(t, session, "user", "cli", "said there", last)
	until(t, "a closed input", func() bool { return strings.Contains(f.run(t, launch.HostID, agent), " clos") })
	f.files(t, session, "assistant", "sdk-cli", "Interrupted", last)
	said := f.files(t, session, "user", "cli", "said at the last moment", last)
	term.ends()
	own.ends()
	f.goOn(t, "done")
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, agent), " ended") })
	if got := f.both(t, agent); got != said {
		t.Errorf("the records have %q, not %q", got, said)
	}
}

// The dismissal holds in the run that it was made in. New words count again, but
// alone, and if a run knows them after all, nobody has to dismiss them.
func TestElsewhereDismissed(t *testing.T) {
	f := newPlayers(t)
	agent, session := f.boss.Agent, f.session(t, f.boss.Agent)
	f.holds(t, session, "sdk-cli")
	is := func(want string) {
		t.Helper()
		until(t, "what the agent doesn't know", func() bool { return f.both(t, agent) == want })
	}
	hello := f.files(t, session, "assistant", "sdk-cli", "Hello")
	term := f.holds(t, session, "cli")
	f.elsewhere(t, agent, term.open())
	f.files(t, session, "assistant", "sdk-cli", "by itself")
	f.elsewhere(t, agent, term.open()+" both") // the terminal doesn't know that
	first := f.files(t, session, "user", "cli", "said there", hello)
	is(first)
	check(t, DismissSaid(t.Context(), f.db, launch.HostID, agent, first))
	time.Sleep(1200 * time.Millisecond)
	is("")
	f.hub(t)
	time.Sleep(1200 * time.Millisecond)
	is("")
	second := f.files(t, session, "user", "cli", "said again", first)
	is(second)
	if got, err := ReadSaid(t.Context(), f.db, launch.HostID, agent, second); err != nil || !slices.Equal(got, []claude.Words{{Text: "said again"}}) {
		t.Errorf("%+v %v", got, err)
	}
	term.ends()
	f.elsewhere(t, agent, "none")
	time.Sleep(lookAfter + time.Second) // the file is still read for this
	is(second)
	f.files(t, session, "assistant", "sdk-cli", "I know", second)
	is("")
}

// A terminal that comes after a Resume's own look, before the new run is ready,
// keeps the first message from it.
func TestElsewhereBeforeReady(t *testing.T) {
	f := newPlayers(t)
	session := f.session(t, f.boss.Agent)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	program, err := os.ReadFile(cli)
	check(t, err)
	slow := filepath.Join(f.said, "slow")
	check(t, os.WriteFile(slow, nil, 0600))
	check(t, os.WriteFile(cli, []byte(strings.Replace(string(program), "#!/bin/sh\n", "#!/bin/sh\nwhile [ -e "+slow+" ]; do /usr/bin/sleep 0.02; done\n", 1)), 0700))
	f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "before")
	f.heard(t, f.boss, "before")
	f.turns(t, f.boss, 1)
	f.stop(t, f.boss)
	run, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: f.boss.Run, Box: launch.HostID, Agent: f.boss.Agent, Run: f.boss.Run})
	check(t, err)
	until(t, "a process", func() bool {
		var n int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_starts WHERE job=? AND process>0", run).Scan(&n))
		return n == 1
	})
	f.holds(t, session, "sdk-cli")
	term := f.holds(t, session, "cli")
	id := f.message(t, "dev_phone", launch.HostID, f.boss.Agent, "first")
	check(t, os.Remove(slow))
	until(t, "a ready run", func() bool { return f.run(t, launch.HostID, f.boss.Agent) == "ready open - kept live" })
	f.elsewhere(t, f.boss.Agent, term.open())
	time.Sleep(1200 * time.Millisecond)
	if got := f.says(t, launch.HostID, id); got != "held - -" {
		t.Fatal(got)
	}
	term.ends()
	f.heard(t, f.boss, "first")
}

// A message waits for another write to its agent, and a terminal comes meanwhile.
// It is looked for once more as the message's turn comes.
func TestElsewhereDuringWrite(t *testing.T) {
	f := newPlayers(t)
	agent, session := f.boss.Agent, f.session(t, f.boss.Agent)
	f.holds(t, session, "sdk-cli")
	f.elsewhere(t, agent, "none")
	r := f.opened(t, launch.HostID)
	var process int
	check(t, f.db.DB.QueryRow("SELECT process FROM box_starts WHERE job=?", f.boss.Run).Scan(&process))
	const written = "written terminal=true pid=0 dated=true"
	for _, name := range []string{"the loop has seen it", "it came just now", "it spoke and went"} {
		other := input{child: child{Process: process}, request: request{Kind: "refuse"}}
		_, release := r.inputSlot(r.writers, &other)
		id := f.message(t, "dev_phone", launch.HostID, agent, name)
		time.Sleep(300 * time.Millisecond) // it waits for the slot
		term := f.holds(t, session, "cli")
		state := term.open()
		switch name {
		case "the loop has seen it":
			f.elsewhere(t, agent, state)
		case "it spoke and went":
			f.elsewhere(t, agent, state)
			f.files(t, session, "user", "cli", "said there")
			term.ends()
			state = written
			f.elsewhere(t, agent, state)
		}
		release()
		f.elsewhere(t, agent, state)
		time.Sleep(1200 * time.Millisecond)
		if got := f.says(t, launch.HostID, id); got != "held - -" {
			t.Fatal(name, got)
		}
		if state != written {
			term.ends()
			f.heard(t, f.boss, name)
			f.elsewhere(t, agent, "none")
		}
	}
}

// What can't be read any more holds messages back for a while, not for good.
func TestElsewhereUnreadable(t *testing.T) {
	home, session := t.TempDir(), "83dfa1a1-68f1-420b-b258-e1698e6c53cf"
	began := time.Now()
	o := &others{home: home, logged: map[string]bool{}}
	own := claude.Holder{PID: 1, Session: session, Entrypoint: "sdk-cli", Started: began.UnixMilli()}
	term := claude.Holder{PID: 2, Session: session, Entrypoint: claude.Terminal}
	at := func(after time.Duration) { o.looked = began.Add(after) }
	looks := func(e *elsewhere, holders ...claude.Holder) {
		was := e.now
		e.look(o, session, holders, nil, false, 1)
		e.judge(&liveAgent{}, &saidRow{}, was, 1)
	}
	state := func(e elsewhere) string {
		if e.now == nil {
			return "none"
		}
		return e.now.State
	}

	// The registry, while a terminal is there.
	e := elsewhere{until: began.Add(lookAfter), sides: claude.Sides{From: -1}}
	at(0)
	if _, _, ok := o.read(); !ok {
		t.Fatal("no registry is an unreadable one")
	}
	looks(&e, own, term)
	check(t, os.MkdirAll(home+"/.claude", 0700))
	check(t, os.WriteFile(home+"/.claude/sessions", nil, 0600)) // no folder
	for after, want := range map[time.Duration]bool{time.Second: false, lookAfter: false, time.Second + lookAfter: true} {
		o.unread = began.Add(time.Second)
		at(after)
		if _, _, ok := o.read(); ok != want {
			t.Errorf("%s: %t", after, ok)
		}
	}
	if o.unread = (time.Time{}); state(e) != "open" {
		t.Fatal(state(e))
	}
	looks(&e)
	if state(e) != "none" {
		t.Error("the registry stays unreadable:", state(e))
	}

	// The session's file, after words in the terminal.
	folder := filepath.Join(home, ".claude/projects/-tmp")
	path := filepath.Join(folder, session+".jsonl")
	row := fmt.Appendf(nil, `{"type":"user","uuid":"a","parentUuid":null,"entrypoint":"cli","timestamp":%q,"message":{"role":"user","content":"said"}}`+"\n", began.Add(time.Second).UTC().Format(time.RFC3339Nano))
	check(t, os.MkdirAll(folder, 0700))
	check(t, os.WriteFile(path, row, 0600))
	for _, step := range []struct {
		after time.Duration
		there bool
		want  string
	}{
		{1, true, "written"}, {2, false, "written"}, {9, false, "written"},
		{10, true, "written"}, {11, false, "written"}, {20, false, "written"}, {21, false, "none"},
	} {
		os.Remove(path)
		if step.there {
			check(t, os.WriteFile(path, row, 0600))
		}
		at(step.after * time.Second)
		if looks(&e, own); state(e) != step.want {
			t.Errorf("after %d s: %s, want %s", step.after, state(e), step.want)
		}
	}
}

// The pinned Claude Code in a terminal opens the session of an agent that runs.
// Nothing that is said on either side is lost while the agent is at rest. Of one
// that works, the hub knows that it won't get to know what the terminal says.
func TestRealClaudeElsewhere(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	tool := filepath.Join(t.TempDir(), "go")
	model := &scriptedModel{act: func(said string) (string, string, map[string]any) {
		if strings.Contains(said, "six stoat") && !strings.Contains(said, "toolu_Bash") {
			return "I will.", "Bash", map[string]any{"command": "until [ -e " + tool + " ]; do sleep 0.1; done", "description": "wait"}
		}
		return "ok", "", nil
	}}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	f := hostFleet(t)
	_, err := f.db.DB.Exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_phone','d',x'00','a',1,1)`)
	check(t, err)
	pointClaude(t, f.s.Home, api.URL)
	work := filepath.Join(f.s.Home, "work")
	check(t, os.MkdirAll(work, 0700))
	config, err := json.Marshal(map[string]any{"hasCompletedOnboarding": true, "theme": "dark", "bypassPermissionsModeAccepted": true,
		"customApiKeyResponses": map[string]any{"approved": []string{"noclip-test-dummy"}, "rejected": []string{}},
		"projects":              map[string]any{work: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}})
	check(t, err)
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".claude.json"), config, 0600))
	check(t, os.MkdirAll(filepath.Join(f.s.Home, ".claude"), 0700))
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".claude/settings.json"), []byte(`{"skipDangerousModePermissionPrompt":true}`), 0600))

	started, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude", Folder: work})
	check(t, err)
	agent := started.Agent
	read := func() hub.Agent {
		a, err := readAgent(t.Context(), f.db, launch.HostID, agent)
		check(t, err)
		return a
	}
	until(t, "a live agent", func() bool { return read().Driver.State == "live" })
	say := func(text string) uint64 { t.Helper(); return f.message(t, "dev_phone", launch.HostID, agent, text) }
	// knew waits for a request with the last of these texts, and says which of the others it had.
	knew := func(texts ...string) (got []string) {
		t.Helper()
		last := texts[len(texts)-1]
		until(t, "the model to be asked "+last, func() bool { return model.asked(last) })
		for _, asked := range model.requests() {
			if strings.Contains(asked, last) {
				got = slices.DeleteFunc(slices.Clone(texts), func(s string) bool { return !strings.Contains(asked, s) })
			}
		}
		return got
	}
	say("one heron")
	knew("one heron")
	until(t, "the turn's end", func() bool { a := read(); return a.Status == "idle" && a.Session != "" })
	session := read().Session

	open := func(more string) (keys *os.File, end func()) {
		t.Helper()
		keys, screen := terminal(t)
		cmd := mortal(exec.Command(filepath.Join(f.s.Home, ".local/bin/claude"), "--dangerously-skip-permissions", "--resume", session))
		cmd.Dir, cmd.Env = work, []string{"HOME=" + f.s.Home, "PATH=/usr/bin:/bin", "TERM=xterm-256color", "DISABLE_AUTOUPDATER=1"}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = screen, screen, screen
		cmd.SysProcAttr.Setsid, cmd.SysProcAttr.Setctty = true, true
		check(t, cmd.Start())
		end = func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() }
		t.Cleanup(end)
		if begun := time.Now(); more != "ended" {
			f.elsewhere(t, agent, fmt.Sprintf("open terminal=true pid=%d dated=true", cmd.Process.Pid)+more)
			t.Logf("noticed %s after its start", time.Since(begun).Round(time.Millisecond))
		}
		return keys, end
	}

	// The terminal only looks.
	_, end := open("")
	second := say("two otter")
	time.Sleep(1200 * time.Millisecond)
	if got := f.says(t, launch.HostID, second); got != "held - -" {
		t.Fatal(got)
	}
	end()
	if got := knew("one heron", "two otter"); len(got) != 2 {
		t.Fatal("the agent knew only", got)
	}
	f.elsewhere(t, agent, "none")
	until(t, "the turn's end", func() bool { return read().Status == "idle" })

	// The user goes on in the terminal.
	types := func(keys *os.File, text string) {
		t.Helper()
		for !model.asked(text) { // it takes a moment before it hears its keys
			if _, err := keys.WriteString("\x1b[200~" + text + "\x1b[201~"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
			keys.WriteString("\r")
			time.Sleep(500 * time.Millisecond)
		}
		f.pageShows(t, agent, text)
	}
	keys, end := open("")
	types(keys, "three badger")
	time.Sleep(500 * time.Millisecond)
	end()
	f.elsewhere(t, agent, "written terminal=true pid=0 dated=true")
	fourth := say("four lynx")
	time.Sleep(1200 * time.Millisecond)
	if got := f.says(t, launch.HostID, fourth); got != "held - -" || model.asked("four lynx") {
		t.Fatal(got)
	}
	run := started.Run
	again := func(meanwhile func()) {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{"dev_phone", "stop" + run, launch.HostID, agent, run}))
		until(t, "an ended run", func() bool { return read().Driver.Resume })
		meanwhile()
		run, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "after" + run, Box: launch.HostID, Agent: agent, Run: run})
		check(t, err)
		until(t, "a live agent", func() bool { a := read(); return a.Driver.State == "live" && a.Driver.Run == run })
	}
	again(func() {})
	say("five marten")
	if got := knew("one heron", "two otter", "three badger", "five marten"); len(got) != 4 {
		t.Fatal("after the Resume the agent knew only", got)
	}
	until(t, "the turn's end", func() bool { return read().Status == "idle" })
	f.elsewhere(t, agent, "none")
	if got := f.both(t, agent); got != "" {
		t.Fatal("it knows all, but not", got)
	}

	// The user goes on in the terminal while the agent has a tool running.
	say("six stoat")
	until(t, "a tool", func() bool { return model.asked("six stoat") && read().Status == "working" })
	time.Sleep(time.Second)
	keys, end = open(" both")
	types(keys, "seven vole")
	time.Sleep(500 * time.Millisecond)
	end()
	f.elsewhere(t, agent, "none")
	said := f.both(t, agent)
	words, err := ReadSaid(t.Context(), f.db, launch.HostID, agent, said)
	if check(t, err); !slices.Equal(words, []claude.Words{{Text: "seven vole"}, {Agent: true, Text: "ok"}}) {
		t.Fatalf("%+v", words)
	}
	check(t, os.WriteFile(tool, nil, 0600))
	until(t, "the turn's end", func() bool { return read().Status == "idle" })
	say("eight weasel")
	if got := knew("five marten", "six stoat", "seven vole", "eight weasel"); !slices.Equal(got, []string{"five marten", "six stoat", "eight weasel"}) {
		t.Fatal("the running agent knew", got)
	}
	until(t, "the turn's end", func() bool { return read().Status == "idle" })
	again(func() {})
	say("nine polecat")
	if got := knew("six stoat", "seven vole", "eight weasel", "nine polecat"); !slices.Equal(got, []string{"six stoat", "eight weasel", "nine polecat"}) {
		t.Fatal("after the Resume the agent knew", got)
	}
	time.Sleep(1200 * time.Millisecond)
	if got := f.both(t, agent); got != said {
		t.Fatalf("the user is told of %q, not %q", got, said)
	}
	until(t, "the turn's end", func() bool { return read().Status == "idle" })

	// The agent has ended, and the user goes on in the terminal. The page, open all
	// the time, shows that, and the next run knows it.
	r, err := f.m.Converse(launch.HostID, agent)
	check(t, err)
	defer r.Close()
	again(func() {
		keys, end = open("ended")
		types(keys, "ten badger")
		time.Sleep(500 * time.Millisecond)
		end()
	})
	say("eleven otter")
	if got := knew("nine polecat", "ten badger", "eleven otter"); len(got) != 3 {
		t.Fatal("after the Resume the agent knew only", got)
	}
}

// terminal is a new pseudo-terminal: where a user types, and what a program has.
func terminal(t *testing.T) (keys, screen *os.File) {
	t.Helper()
	keys, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	check(t, err)
	t.Cleanup(func() { keys.Close() })
	check(t, unix.IoctlSetPointerInt(int(keys.Fd()), unix.TIOCSPTLCK, 0))
	n, err := unix.IoctlGetUint32(int(keys.Fd()), unix.TIOCGPTN)
	check(t, err)
	check(t, unix.IoctlSetWinsize(int(keys.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 50, Col: 160}))
	screen, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|unix.O_NOCTTY, 0)
	check(t, err)
	t.Cleanup(func() { screen.Close() })
	go io.Copy(io.Discard, keys)
	return keys, screen
}
