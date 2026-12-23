package boxes

import (
	"crypto/rand"
	"encoding/json"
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
	"github.com/afq984/noclip/internal/msgwire"
)

func (f *fleet) tellElsewhere(a AgentRun, now *hub.BoxElsewhere) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.went == nil {
		f.went = make(map[string]string)
	}
	f.went[a.Agent] = "none"
	if now != nil {
		f.went[a.Agent] = fmt.Sprintf("%s terminal=%t pid=%d dated=%t", now.State, now.Terminal, now.PID, now.Since > 0)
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
		f.mu.Lock()
		defer f.mu.Unlock()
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

// files adds a row to a session's file, as said by a program started that way.
func (f *fleet) files(t *testing.T, session, typ, entrypoint, text string) {
	t.Helper()
	path := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(path), 0700))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	check(t, err)
	defer file.Close()
	check(t, json.NewEncoder(file).Encode(map[string]any{"type": typ, "uuid": rand.Text(), "entrypoint": entrypoint, "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": typ, "content": []map[string]string{{"type": "text", "text": text}}}}))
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
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", boss.Agent).Scan(&session))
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
	f.files(t, session, "assistant", "sdk-cli", "by itself")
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

// The pinned Claude Code in a terminal opens the session of an agent that runs.
// Nothing that is said on either side is lost.
func TestRealClaudeElsewhere(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		isolateClaude(t)
		return
	}
	model := &scriptedModel{}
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

	open := func() (keys *os.File, end func()) {
		t.Helper()
		keys, screen := terminal(t)
		cmd := mortal(exec.Command(filepath.Join(f.s.Home, ".local/bin/claude"), "--dangerously-skip-permissions", "--resume", session))
		cmd.Dir, cmd.Env = work, []string{"HOME=" + f.s.Home, "PATH=/usr/bin:/bin", "TERM=xterm-256color", "DISABLE_AUTOUPDATER=1"}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = screen, screen, screen
		cmd.SysProcAttr.Setsid, cmd.SysProcAttr.Setctty = true, true
		check(t, cmd.Start())
		end = func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait() }
		t.Cleanup(end)
		begun := time.Now()
		f.elsewhere(t, agent, fmt.Sprintf("open terminal=true pid=%d dated=true", cmd.Process.Pid))
		t.Logf("noticed %s after its start", time.Since(begun).Round(time.Millisecond))
		return keys, end
	}

	// The terminal only looks.
	_, end := open()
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
	keys, end := open()
	for !model.asked("three badger") { // it takes a moment before it hears its keys
		if _, err := keys.WriteString("\x1b[200~three badger\x1b[201~"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		keys.WriteString("\r")
		time.Sleep(500 * time.Millisecond)
	}
	f.pageShows(t, agent, "three badger")
	time.Sleep(500 * time.Millisecond)
	end()
	f.elsewhere(t, agent, "written terminal=true pid=0 dated=true")
	fourth := say("four lynx")
	time.Sleep(1200 * time.Millisecond)
	if got := f.says(t, launch.HostID, fourth); got != "held - -" || model.asked("four lynx") {
		t.Fatal(got)
	}
	check(t, f.m.StopAgent(t.Context(), AgentStop{"dev_phone", "stop", launch.HostID, agent, started.Run}))
	until(t, "an ended run", func() bool { return read().Driver.Resume })
	_, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "resume", Box: launch.HostID, Agent: agent, Run: started.Run})
	check(t, err)
	until(t, "a live agent", func() bool { return read().Driver.State == "live" })
	say("five marten")
	if got := knew("one heron", "two otter", "three badger", "five marten"); len(got) != 4 {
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
