package boxes

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/history"
)

// The lines that the app shows under "Continue in a terminal", each for an
// agent's folder. web/acceptance/terminal.spec.ts holds the app to them.
const (
	terminalLines       = "../../../web/lit/testdata/terminal-lines.json"
	terminalLinesInside = "/opt/terminal-lines.json" // for a test that isolateClaude reruns
)

// readTerminalLines gives the lines by folder, for this session.
func readTerminalLines(t *testing.T, path, session string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	check(t, err)
	var all []struct{ Cwd, Command string }
	check(t, json.Unmarshal(b, &all))
	lines := map[string]string{}
	for _, l := range all {
		lines[l.Cwd] = strings.ReplaceAll(l.Command, "SESSION", session)
	}
	return lines
}

// Each shell that is installed takes the app's line as it's meant: Claude Code
// starts in the agent's folder and is given its session.
func TestTerminalLines(t *testing.T) {
	const session = "11111111-2222-4333-8444-555555555555"
	home, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	bin := filepath.Join(home, "bin")
	check(t, os.Mkdir(bin, 0700))
	check(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\npwd\nprintf '%s\\n' \"$@\"\n"), 0700))
	for _, shell := range []string{"bash", "zsh", "fish"} {
		program, err := exec.LookPath(shell)
		if err != nil && shell != "bash" {
			t.Log("not installed here: ", shell)
			continue
		}
		check(t, err)
		for cwd, line := range readTerminalLines(t, terminalLines, session) {
			rest, ok := strings.CutPrefix(cwd, "~")
			if !ok {
				continue // this test makes no folder outside its home
			}
			check(t, os.MkdirAll(home+rest, 0700))
			cmd := exec.Command(program, "-c", line)
			cmd.Dir, cmd.Env = "/", []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "LANG=C.UTF-8"}
			out, err := cmd.CombinedOutput()
			if want := home + rest + "\n--resume\n" + session + "\n"; err != nil || string(out) != want {
				t.Errorf("%s takes %s as %q, not %q: %v", shell, line, out, want, err)
			}
		}
	}
}

// The user's own conversation in a terminal goes on in noclip ("Continue
// here"), then in a terminal with the line that the app shows, and in noclip
// again. Claude Code knows all that was said before, each time, in one file. It's
// the same whether a terminal was left, closed or killed.
func TestRealClaudeBothWays(t *testing.T) {
	if os.Getenv(insideReal) == "" {
		lines, err := filepath.Abs(terminalLines)
		check(t, err)
		isolateClaude(t, "--ro-bind", lines, terminalLinesInside)
		return
	}
	for name, c := range map[string]struct {
		cwd           string
		first, second func(*terminalUser)
	}{
		"left, then closed": {"~/a/it's $HOME; `x`", (*terminalUser).leave, (*terminalUser).close},
		"killed":            {"~/données/été", (*terminalUser).kill, (*terminalUser).kill},
	} {
		t.Run(name, func(t *testing.T) { bothWays(t, c.cwd, c.first, c.second) })
	}
}

func bothWays(t *testing.T, cwd string, first, second func(*terminalUser)) {
	model := &scriptedModel{}
	api := httptest.NewServer(model)
	t.Cleanup(func() { api.CloseClientConnections(); api.Close() })
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	pointClaude(t, f.s.Home, api.URL)
	folder := f.s.Home + strings.TrimPrefix(cwd, "~")
	check(t, os.MkdirAll(folder, 0700))
	config, err := json.Marshal(map[string]any{"hasCompletedOnboarding": true, "theme": "dark",
		"customApiKeyResponses": map[string]any{"approved": []string{"noclip-test-dummy"}, "rejected": []string{}},
		"projects":              map[string]any{folder: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}}})
	check(t, err)
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".claude.json"), config, 0600))
	// said waits until the model is asked the last of these, and wants it told the others too.
	said := func(texts ...string) {
		t.Helper()
		last := texts[len(texts)-1]
		until(t, "the model to be asked "+last, func() bool { return model.asked(last) })
		for _, text := range texts {
			if !slices.ContainsFunc(model.requests(), func(asked string) bool { return strings.Contains(asked, text) && strings.Contains(asked, last) }) {
				t.Errorf("with %q, the model wasn't told %q", last, text)
			}
		}
	}

	// The user's own, before noclip. The same line without its end starts it.
	line, ok := readTerminalLines(t, terminalLinesInside, "")[cwd]
	if !ok {
		t.Fatal("no line for ", cwd)
	}
	user := f.atTerminal(t, model, strings.TrimSuffix(line, " --resume "))
	user.types("one heron")
	user.types("two otter")

	// As the app lists it, and then takes it over.
	computer := history.New(f.s.Home)
	list := computer.Sessions()
	if len(list) != 1 {
		t.Fatalf("listed %+v", list)
	}
	session := strings.TrimPrefix(list[0].Key, "claude/")
	q := AgentStart{Device: "dev_phone", Key: "one", Box: launch.HostID, Harness: "claude", Session: session,
		Conversation: func() (string, string, bool) {
			head, ok := computer.Head(computer.Sessions()[0])
			return head.Cwd, head.Title, ok
		}}
	until(t, "the host to open", func() bool {
		_, err = f.m.StartAgent(t.Context(), f.s, q)
		return !errors.Is(err, ErrNotOpen)
	})
	if !errors.Is(err, Refusal("session_held")) {
		t.Fatal("while the terminal has it: ", err)
	}
	first(user)
	started, err := f.m.StartAgent(t.Context(), f.s, q)
	check(t, err)
	agent, run := started.Agent, started.Run
	read := func() hub.Agent {
		a, err := readAgent(t.Context(), f.db, launch.HostID, agent)
		check(t, err)
		return a
	}
	live := func() {
		t.Helper()
		until(t, "a live agent", func() bool { a := read(); return a.Driver.State == "live" && a.Driver.Run == run })
	}
	live()
	if a := read(); a.Session != session || a.Name != "one heron" || a.Cwd != cwd {
		t.Fatalf("taken over as %q, %q in %q", a.Session, a.Name, a.Cwd)
	}
	f.pageShows(t, agent, "one heron")
	f.pageShows(t, agent, "two otter")
	f.message(t, "dev_phone", launch.HostID, agent, "three badger")
	said("one heron", "two otter", "three badger")
	until(t, "the turn's end", func() bool { return read().Status == "idle" })

	// Back to a terminal, with what the app now has to show the line from.
	check(t, f.m.StopAgent(t.Context(), AgentStop{"dev_phone", "stop", launch.HostID, agent, run}))
	until(t, "an ended run", func() bool { return read().Driver.Resume })
	now := read()
	user = f.atTerminal(t, model, readTerminalLines(t, terminalLinesInside, now.Session)[now.Cwd])
	user.types("four lynx")
	said("one heron", "two otter", "three badger", "four lynx")
	f.pageShows(t, agent, "four lynx")
	second(user)

	// And here again.
	run, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "again", Box: launch.HostID, Agent: agent, Run: run})
	check(t, err)
	live()
	f.message(t, "dev_phone", launch.HostID, agent, "five marten")
	said("one heron", "two otter", "three badger", "four lynx", "five marten")
	until(t, "the turn's end", func() bool { return read().Status == "idle" })
	if a := read(); a.Elsewhere != nil || a.Session != session {
		t.Errorf("in the end it's session %q, and elsewhere %+v", a.Session, a.Elsewhere)
	}
	if list := computer.Sessions(); len(list) != 1 {
		t.Errorf("it went on in another file: %+v", list)
	}
}

// terminalUser is at a terminal in which a shell runs one line.
type terminalUser struct {
	t     *testing.T
	home  string
	model *scriptedModel
	keys  *os.File
	shell int // the process group of all that the line runs
}

func (f *fleet) atTerminal(t *testing.T, model *scriptedModel, line string) *terminalUser {
	t.Helper()
	keys, screen := terminal(t)
	cmd := mortal(exec.Command("/bin/bash", "-c", line))
	cmd.Dir, cmd.Env = "/", []string{"HOME=" + f.s.Home, "PATH=" + f.s.Home + "/.local/bin:/usr/bin:/bin",
		"TERM=xterm-256color", "LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = screen, screen, screen
	cmd.SysProcAttr.Setsid, cmd.SysProcAttr.Setctty = true, true
	check(t, cmd.Start())
	go cmd.Wait()
	u := &terminalUser{t, f.s.Home, model, keys, cmd.Process.Pid}
	t.Cleanup(u.kill)
	return u
}

// types sends one message, and waits until it and its answer are in the
// session's file: what isn't there is lost with a terminal that's killed.
func (u *terminalUser) types(text string) {
	u.t.Helper()
	for begun := time.Now(); !u.model.asked(text); { // it takes a moment before it hears its keys
		if time.Since(begun) > 20*time.Second {
			u.t.Fatal("the terminal never took ", text)
		}
		u.enter(text)
	}
	until(u.t, "the answer to be saved: "+text, func() bool {
		files, _ := filepath.Glob(u.home + "/.claude/projects/*/*.jsonl")
		return slices.ContainsFunc(files, func(name string) bool {
			b, _ := os.ReadFile(name)
			_, after, _ := strings.Cut(string(b), text)
			return strings.Contains(after, `"type":"assistant"`)
		})
	})
}

func (u *terminalUser) enter(text string) {
	u.keys.WriteString("\x1b[200~" + text + "\x1b[201~")
	time.Sleep(500 * time.Millisecond)
	u.keys.WriteString("\r")
	time.Sleep(500 * time.Millisecond)
}

func (u *terminalUser) leave() { u.enter("/exit"); u.gone() }
func (u *terminalUser) close() { u.signal(syscall.SIGHUP) }
func (u *terminalUser) kill()  { u.signal(syscall.SIGKILL) }

func (u *terminalUser) signal(s syscall.Signal) {
	syscall.Kill(-u.shell, s)
	u.gone()
}

// gone waits for the shell and what it ran.
func (u *terminalUser) gone() {
	u.t.Helper()
	until(u.t, "the terminal's programs to end", func() bool { return syscall.Kill(-u.shell, 0) != nil })
}
