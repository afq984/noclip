package boxes

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/testbin"
)

// fakeCodex answers the steps of its start, each prompt and an Interrupt, and keeps what it is sent in
// the file in of its folder. There it also finds its thread, what it ends with, and for
// each step what it says after its answer, and whether it exits, or fails (and with what
// words), or waits for a go before the answer (later), after it (then) or after what it says (until), before what
// ends it. The step of its second prompt is prompt2, and so on, and that of a message put
// into a turn is steer, which it may take after its answer (takes). What its thread uses, after a
// comma, is in uses, and the data of its list of skills in skills. A review's turn is review.
const fakeCodex = `#!/bin/sh
printf '%s\n' "$*" >args; env >env
waits() { while [ -e $1-$step ] && [ ! -e go-$step ]; do [ -d "/proc/$PPID" ] && [ -d "$PWD" ] || exit 9; sleep .02; done; }
while read -r line; do
	printf '%s\n' "$line" >>in
	case $line in
	*'"method":"initialize"'*) step=handshake; answer='"result":{}';;
	*'"method":"thread/compact/start"'*) step=compact; answer='"result":{}';;
	*'"method":"review/start"'*) step=review; answer='"result":{"turn":{"id":"review","status":"inProgress"}}';;
	*'"method":"skills/list"'*) step=skills; answer="\"result\":{\"data\":$([ ! -e skills ] && echo [] || cat skills)}";;
	*'"method":"thread/'*) step=thread; answer="\"result\":{\"thread\":{\"id\":\"$(cat thread)\"}$([ ! -e uses ] || cat uses)}";;
	*'"method":"turn/start"'*) n=$((n+1)); step=prompt${n#1}; answer="\"result\":{\"turn\":{\"id\":\"$(echo one two three four | cut -d' ' -f$n)\",\"status\":\"inProgress\"}}";;
	*'"method":"turn/steer"'*) s=$((s+1)); step=steer${s#1}; turn=${line#*'"expectedTurnId":"'}; turn=${turn%%\"*}; answer="\"result\":{\"turnId\":\"$turn\"}";;
	*'"method":"turn/interrupt"'*) step=interrupt; answer='"result":{}';;
	*'"method":"model/list"'*) [ -e models ] || continue; step=models; answer="\"result\":$(cat models)";;
	*) continue;;
	esac
	waits later
	[ ! -e exits-$step ] || break
	[ ! -e fails-$step ] || answer="\"error\":{\"code\":-32600,\"message\":\"$(grep . fails-$step || echo no $step)\"}"
	id=${line#*\"id\":\"}; id=${id%%\"*}
	printf '{"id":"%s",%s}\n' "$id" "$answer"
	waits then
	[ ! -e takes-$step ] || printf '{"method":"item/started","params":{"threadId":"%s","turnId":"%s","item":{"type":"userMessage","id":"u","clientId":"%s"}}}\n' "$(cat thread)" "$turn" "${id#*:}"
	[ ! -e says-$step ] || cat says-$step
	waits until
	[ ! -e ends-$step ] || cat ends-$step
done
[ ! -e ends ] || cat ends
echo bye >&2
`

// withCodex has the hub's own ops program do what Codex's agents need of a home. A fleet
// has fakeCodex in the place of Codex, and reads which ops it has, so this comes before it.
func withCodex(t *testing.T) {
	t.Helper()
	opsAre(t, testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
}

// leavesCodex is a hub that offers no Codex agents, as those of a later harness look to
// this one. It comes before the fleet too.
func leavesCodex(t *testing.T) {
	t.Helper()
	withCodex(t)
	was := codecs["codex"]
	t.Cleanup(func() { codecs["codex"] = was })
	now := was
	now.offered = false
	codecs["codex"] = now
}

// codexIntent is a new agent with its own folder, which has these files.
func codexIntent(t *testing.T, name string, files map[string]string) startIntent {
	t.Helper()
	dir, err := os.MkdirTemp("", "TestCodex")
	check(t, err)
	t.Cleanup(func() { // it may still write there
		until(t, "its folder to go", func() bool { return os.RemoveAll(dir) == nil })
	})
	for file, text := range files {
		check(t, os.WriteFile(filepath.Join(dir, file), []byte(text), 0600))
	}
	return startIntent{Source: "device", Key: name, Kind: "agent", Agent: name, Harness: "codex", Operation: "create", Name: name,
		Requested: startChoices{Folder: dir}}
}

// codexAgent starts one in an open box, and returns its folder. withCodex comes before.
func (f *fleet) codexAgent(t *testing.T, id, name string, files map[string]string) (dir string) {
	t.Helper()
	i := codexIntent(t, name, files)
	s, err := f.opened(t, id).startCodex(t.Context(), i, messaging{}, startIn{})
	check(t, err)
	if s.Outcome != "started" {
		t.Fatalf("%+v", s)
	}
	f.m.Wake(id)
	return i.Requested.Folder
}

// codexSent are the methods that an agent was sent, in order, without the questions for
// its models and skills, and for a refusal the request that it answers.
func codexSent(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "in"))
	if !os.IsNotExist(err) {
		check(t, err)
	}
	var all []string
	for line := range strings.Lines(string(data)) {
		var said struct {
			Method string
			ID     json.RawMessage
			Error  struct{ Code int }
		}
		check(t, json.Unmarshal([]byte(line), &said))
		if said.Error.Code == -32601 {
			said.Method = "refuses:" + string(said.ID)
		}
		if said.Method == "model/list" || said.Method == "skills/list" { // with each thread, see TestCodexModels and TestCodexCommands
			continue
		}
		all = append(all, said.Method)
	}
	return strings.Join(all, " ")
}

// codexHeard are the texts of the messages that an agent was sent, in order.
func codexHeard(t *testing.T, dir string) (all []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "in"))
	check(t, err)
	for line := range strings.Lines(string(data)) {
		if text := codex.PromptText([]byte(line)); text != "" {
			all = append(all, text)
		}
	}
	return all
}

type threadParams struct {
	Cwd, Model, ThreadID, DeveloperInstructions, ApprovalPolicy, Sandbox string
	Config                                                               struct {
		Effort string `json:"model_reasoning_effort"`
	}
}

// codexAsked is what an agent's nth line, which starts or resumes its thread, asks for.
func codexAsked(t *testing.T, dir string, n int) (p threadParams) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "in"))
	check(t, err)
	said := struct{ Params any }{&p}
	lines := slices.DeleteFunc(strings.Split(string(data), "\n"), func(line string) bool {
		return strings.Contains(line, `"model/list"`) || strings.Contains(line, `"skills/list"`)
	})
	check(t, json.Unmarshal([]byte(lines[n]), &said))
	return p
}

// upTo is what an agent was sent once it was sent a step.
var upTo = map[string]string{"handshake": "initialize", "thread": "initialize initialized thread/start"}

// A new Codex agent gets its two steps, is told where it runs, and is ready with the
// thread that Codex gave it. After it ended it goes on with that thread.
func TestCodexStarts(t *testing.T) {
	noneLost(t)
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	i := codexIntent(t, "x", map[string]string{"thread": thread1})
	dir := i.Requested.Folder
	i.Requested.Model, i.Requested.Effort = "Big 1.0", "high"
	i.Requested.Folder = filepath.Join(t.TempDir(), "link")
	check(t, os.Symlink(dir, i.Requested.Folder))
	msg := messaging{key: []byte("key")}
	in := startIn{env: []string{"EXTRA=1"}, folder: dir} // where the link leads

	for name, change := range map[string]func(*startIntent){
		"a mode":          func(i *startIntent) { i.Requested.Mode = "auto" },
		"another harness": func(i *startIntent) { i.Harness = "claude" },
		"no thread":       func(i *startIntent) { i.Operation, i.RequestedSession = "attach", "last" },
	} {
		bad := i
		change(&bad)
		_, err := r.startCodex(t.Context(), bad, msg, in)
		refused(t, name, err)
	}
	f.exec(t, `UPDATE box_settings SET harnesses='["claude"]'`)
	if _, err := r.startCodex(t.Context(), i, msg, in); err == nil || err.Error() != "Codex is disabled in this box" {
		t.Error("starts in a box without Codex:", err)
	}
	f.exec(t, `UPDATE box_settings SET harnesses='["claude","codex"]'`)
	login := filepath.Join(f.s.Home, ".codex/auth.json")
	check(t, os.Rename(login, login+".away"))
	_, err := r.startCodex(t.Context(), i, msg, in)
	if out, ok := errors.AsType[LoggedOut](err); !ok || out.Error() != "box work has no Codex login. Copy it in the box's ⋯." {
		t.Error("starts in a box without a login:", err)
	}
	check(t, os.Rename(login+".away", login))
	command := filepath.Join(f.s.Home, ".local/bin/codex")
	check(t, os.Rename(command, command+".away"))
	_, err = r.startCodex(t.Context(), i, msg, in)
	if old, ok := errors.AsType[NeedsRestart](err); !ok || old.Error() != "Restart box work to use Codex." {
		t.Error("starts in a box without Codex:", err)
	}
	check(t, os.Rename(command+".away", command))
	if n := count(t, f.db, "box_starts"); n != 0 {
		t.Fatal(n, "starts saved")
	}

	s, err := r.startCodex(t.Context(), i, msg, in)
	check(t, err)
	again, err := r.startCodex(t.Context(), i, msg, in)
	if err != nil || again.startKey != s.startKey {
		t.Fatalf("again %+v (%v), first %+v", again, err, s)
	}
	f.m.Wake(id)
	f.ready(t, id, "x")
	d, err := f.loadDriver(t.Context(), id, "x")
	check(t, err)
	if d.Session != thread1 || codexSent(t, dir) != upTo["thread"] {
		t.Errorf("%+v was sent %s", d, codexSent(t, dir))
	}
	first := codexAsked(t, dir, 2)
	if first.Cwd != "" || first.ApprovalPolicy != "never" || first.Sandbox != "danger-full-access" || first.Model != "Big 1.0" || first.Config.Effort != "high" || first.ThreadID != "" ||
		!strings.HasPrefix(first.DeveloperInstructions, "Started by owner in noclip.") || !strings.Contains(first.DeveloperInstructions, "noclip-api send ID") {
		t.Errorf("asks for %+v", first)
	}
	args, err := os.ReadFile(dir + "/args")
	check(t, err)
	env, err := os.ReadFile(dir + "/env")
	check(t, err)
	has := strings.Split(string(env), "\n")
	for _, want := range append(msg.env(id, s.Job, f.dir), "EXTRA=1", "HOME="+f.s.Home, "PATH="+msg.programs(id)+":/usr/local/bin:/usr/bin:/bin") {
		if !slices.Contains(has, want) {
			t.Errorf("has no %q in %q", want, has)
		}
	}
	if string(args) != fmt.Sprintf("app-server --stdio --disable tool_suggest -c projects={%q={trust_level=\"trusted\"}}\n", dir) {
		t.Errorf("runs with %q", args)
	}

	f.stopAgent(t, id, "x")
	f.ended(t, id, "x")
	s, err = r.startCodex(t.Context(), resumeIntent(start{startKey: s.startKey, startIntent: i, Session: thread1}, "more", ""), msg, in)
	check(t, err)
	f.m.Wake(id)
	f.ready(t, id, "x")
	first.ThreadID, first.Cwd, first.Model, first.Config.Effort = thread1, dir, "", "" // the thread has a model and an effort
	if got := codexAsked(t, dir, 5); got != first || codexSent(t, dir) != upTo["thread"]+" initialize initialized thread/resume" {
		t.Errorf("asks for %+v, was sent %s", got, codexSent(t, dir))
	}

	// One that is answered with another thread than it asked for doesn't go on.
	i = codexIntent(t, "y", map[string]string{"thread": thread1})
	i.Operation, i.RequestedSession = "attach", thread2
	_, err = r.startCodex(t.Context(), i, msg, startIn{})
	check(t, err)
	f.m.Wake(id)
	until(t, "changed session", func() bool {
		d := f.driverOf(t, id, "y")
		return d.Reason == "session_moved" || d.CutOff != ""
	})
	if d := f.driverOf(t, id, "y"); d.State != "initializing" || d.CutOff != "" {
		t.Fatalf("expected suspension: %+v", d)
	}
	f.stopAgent(t, id, "y")
	if d := f.ended(t, id, "y"); d.State != "failed" || d.CutOff != "" || !d.UserStopped || codexSent(t, i.Requested.Folder) != "initialize initialized thread/resume" {
		t.Errorf("%+v, was sent %s", d, codexSent(t, i.Requested.Folder))
	}
	if got := codexAsked(t, i.Requested.Folder, 2); got.Model != "" || got.ThreadID != thread2 || got.Cwd != i.Requested.Folder {
		t.Errorf("asks for %+v", got)
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// Whether noclip may have Codex trust the folder is for the settings where Codex runs. The user's
// say no here, and in the box there are none.
func TestCodexTrust(t *testing.T) {
	codexPlaces(t, func(t *testing.T, f *fleet, id string, _ func(string) string) {
		own := filepath.Join(f.s.Home, ".codex")
		check(t, os.MkdirAll(own, 0700))
		check(t, os.WriteFile(filepath.Join(own, "config.toml"), []byte("[projects.\"/\"]\ntrust_level = \"untrusted\"\n"), 0600))
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
		dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1})
		f.ready(t, id, "x")
		args, err := os.ReadFile(filepath.Join(dir, "args"))
		check(t, err)
		if trusts := strings.Contains(string(args), "projects={"); trusts != (id != launch.HostID) {
			t.Errorf("runs with %s", args)
		}
	})
}

// A Codex agent is started and resumed on the host as Claude Code's are, in its folder, with
// what the setup names and with the user's whole access. A thread without a turn is none to
// Codex, so it isn't offered to go on with.
func TestCodexOnHost(t *testing.T) {
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	f.s.Host.Env, f.s.Host.RunKey = []string{"SSH_AUTH_SOCK=/run/agent"}, []byte("key")
	f.hear()
	const id = launch.HostID
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "says-prompt": codexTurn(thread1, "one", "inProgress")}).Requested.Folder
	link := dir + "/link"
	check(t, os.Symlink(".", link))
	check(t, os.Remove(filepath.Join(f.s.Home, ".codex/auth.json"))) // on the host that's Codex's to say
	asks := AgentStart{Device: "dev_phone", Key: "one", Box: id, Harness: "codex", Folder: link, Name: "helper",
		Message: StartMessage{RID: testRID(1), Text: "Look."}}
	a, err := f.m.StartAgent(t.Context(), f.s, asks)
	check(t, err)
	if again, err := f.m.StartAgent(t.Context(), f.s, asks); err != nil || again != a {
		t.Errorf("once more: %+v (%v), want %+v", again, err, a)
	}
	f.ready(t, id, a.Agent)
	until(t, "a turn", func() bool { return f.appSays(t, "dev_phone")[testRID(1)].Outcome == "delivered" })
	if got := codexHeard(t, dir); !slices.Equal(got, []string{"Look."}) {
		t.Errorf("heard %q", got)
	}
	env, err := os.ReadFile(dir + "/env")
	check(t, err)
	if all := strings.Split(string(env), "\n"); !slices.Contains(all, "SSH_AUTH_SOCK=/run/agent") ||
		!slices.ContainsFunc(all, func(v string) bool { return strings.HasPrefix(v, msgwire.TokenEnv+"=") }) {
		t.Errorf("runs with %q", all)
	}

	stop := func(agent, run string) hub.Driver {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop/" + run, Box: id, Agent: agent, Run: run}))
		return f.ended(t, id, agent)
	}
	resume := func(a StartedAgent, key string) (string, error) {
		t.Helper()
		stop(a.Agent, a.Run)
		return f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: key, Box: id, Agent: a.Agent, Run: a.Run})
	}
	run, err := resume(a, "again")
	if err != nil || run == a.Run {
		t.Fatal(run, err)
	}
	f.ready(t, id, a.Agent)
	if sent := codexSent(t, dir); sent != upTo["thread"]+" turn/start turn/interrupt initialize initialized thread/resume" {
		t.Error("was sent", sent)
	}
	// A start that named the folder would have Codex trust it.
	for n, folder := range map[int]string{2: "", 7: dir} {
		if got := codexAsked(t, dir, n); got.ApprovalPolicy != "never" || got.Sandbox != "danger-full-access" || got.Cwd != folder {
			t.Errorf("line %d asks for %+v", n, got)
		}
	}
	if !stop(a.Agent, run).Resume {
		t.Error("once resumed, it isn't again")
	}

	check(t, os.WriteFile(dir+"/thread", []byte(thread2), 0600))
	asks.Key, asks.Message = "two", StartMessage{}
	b, err := f.m.StartAgent(t.Context(), f.s, asks)
	check(t, err)
	f.ready(t, id, b.Agent)
	if _, err := resume(b, "idle"); !errors.Is(err, AgentState("stopped")) {
		t.Error("a thread without a turn:", err)
	}
}

// Codex agents start only where the hub offers them and the box has it, and only as Codex
// itself is set up: with no mode, model or conversation chosen here.
func TestCodexStartRefused(t *testing.T) {
	t.Run("not offered", func(t *testing.T) {
		leavesCodex(t)
		codexRefused(t, []string{"claude", "agy"}, map[string]func(*AgentStart){"a hub that doesn't offer it": func(*AgentStart) {}})
	})
	t.Run("offered", func(t *testing.T) {
		withCodex(t)
		codexRefused(t, []string{"claude", "codex", "agy"}, map[string]func(*AgentStart){
			"a box without":  func(q *AgentStart) { q.Box = "" },
			"a mode":         func(q *AgentStart) { q.Mode = ClaudeModes[0] },
			"an effort":      func(q *AgentStart) { q.Effort = "low" },
			"a conversation": func(q *AgentStart) { q.Session = thread1 },
		})
	})
}

// In a box it's started and resumed too, if the box has it. It's told of the harnesses that the box
// has, and of the folders that are bind-mounted there.
func TestCodexInBox(t *testing.T) {
	withCodex(t)
	f := newFleet(t, 1)
	f.paired(t, "dev_phone")
	id := f.ids[0]
	f.exec(t, `UPDATE box_settings SET harnesses='["claude","codex"]' WHERE box=?`, id)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.opened(t, id)
	f.reportBinds(t, id, f.m.invocation(id), givenBind("/home/me/a"))
	dir := filepath.Join(f.s.Home, "x")
	check(t, os.Mkdir(dir, 0700))
	for file, text := range map[string]string{"thread": thread1, "says-prompt": codexTurn(thread1, "one", "inProgress")} {
		check(t, os.WriteFile(filepath.Join(dir, file), []byte(text), 0600))
	}
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "one", Box: id, Harness: "codex", Folder: "x", Name: "helper",
		Message: StartMessage{RID: testRID(1), Text: "Look."}})
	check(t, err)
	f.ready(t, id, a.Agent)
	until(t, "a turn", func() bool { return f.appSays(t, "dev_phone")[testRID(1)].Outcome == "delivered" })
	if text := codexAsked(t, dir, 2).DeveloperInstructions; !strings.Contains(text, "starts an agent like you, or with `--harness claude` a Claude Code agent, and") ||
		!strings.HasSuffix(text, " Bind mounts of the user's folders: "+bindDir+"/home/me/a (read-only).") {
		t.Errorf("is told %q", text)
	}
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: "stop", Box: id, Agent: a.Agent, Run: a.Run}))
	if d := f.ended(t, id, a.Agent); !d.Resume {
		t.Errorf("can't go on: %+v", d)
	}
	// Without a login a message resumes nothing, and isn't kept.
	login := filepath.Join(f.s.Home, ".codex/auth.json")
	check(t, os.Rename(login, login+".away"))
	_, err = f.m.Send(t.Context(), Send{Device: "dev_phone", RID: testRID(2), Box: id, Agent: a.Agent, Run: a.Run, Kind: "text", Text: "And now?",
		Resume: func(ctx context.Context, q AgentResume) (string, error) { return f.m.ResumeAgent(ctx, f.s, q) }}, 1<<10, 8)
	if _, ok := errors.AsType[LoggedOut](err); !ok || f.driverOf(t, id, a.Agent).Run != a.Run || f.appSays(t, "dev_phone")[testRID(2)].State != "" {
		t.Errorf("without a login a message is answered with %v", err)
	}
	check(t, os.Rename(login+".away", login))
	// Nor in a box that began before Codex was where the hub starts it.
	command := filepath.Join(f.s.Home, ".local/bin/codex")
	check(t, os.Rename(command, command+".away"))
	_, err = f.m.Send(t.Context(), Send{Device: "dev_phone", RID: testRID(3), Box: id, Agent: a.Agent, Run: a.Run, Kind: "text", Text: "And now?",
		Resume: func(ctx context.Context, q AgentResume) (string, error) { return f.m.ResumeAgent(ctx, f.s, q) }}, 1<<10, 8)
	if _, ok := errors.AsType[NeedsRestart](err); !ok || f.driverOf(t, id, a.Agent).Run != a.Run || f.appSays(t, "dev_phone")[testRID(3)].State != "" {
		t.Errorf("without Codex a message is answered with %v", err)
	}
	if _, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "early", Box: id, Agent: a.Agent, Run: a.Run}); !errors.As(err, new(NeedsRestart)) {
		t.Errorf("without Codex it's resumed: %v", err)
	}
	check(t, os.Rename(command+".away", command))
	if _, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "again", Box: id, Agent: a.Agent, Run: a.Run}); err != nil {
		t.Fatal(err)
	}
	f.ready(t, id, a.Agent)
	if sent := codexSent(t, dir); sent != upTo["thread"]+" turn/start turn/interrupt initialize initialized thread/resume" {
		t.Error("was sent", sent)
	}
}

func codexRefused(t *testing.T, has []string, starts map[string]func(*AgentStart)) {
	t.Helper()
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	f.exec(t, `UPDATE box_settings SET harnesses='["claude"]' WHERE box=?`, f.ids[0])
	check(t, f.m.SetRunning(t.Context(), f.ids[0], f.s, true))
	check(t, f.m.SetRunning(t.Context(), launch.HostID, f.s, true))
	// What Claude Code offers is nothing to Codex.
	f.exec(t, `INSERT INTO harness_lists VALUES('claude','[{"value":"default","name":"Default","efforts":["low"]}]',0)`)
	v, err := (records{f.db}).view(t.Context(), launch.HostID, nil)
	if err != nil || !slices.Equal(v.Harnesses, has) {
		t.Errorf("the host has %q (%v), want %q", v.Harnesses, err, has)
	}
	for what, change := range starts {
		q := AgentStart{Device: "dev_phone", Key: what, Box: launch.HostID, Harness: "codex", Folder: f.s.Home}
		change(&q)
		q.Box = cmp.Or(q.Box, f.ids[0])
		if _, err := f.m.StartAgent(t.Context(), f.s, q); !errors.Is(err, ErrNotOffered) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if n := count(t, f.db, "box_starts"); n != 0 {
		t.Error(n, "starts")
	}
}

// The hub can end anywhere in the starts of Codex agents. The next one goes on with each,
// writes nothing twice and gives up one whose write was saved and never made. Neither
// holds up a Claude Code agent in their box.
func TestCodexStartCut(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	other := f.agent(t, id, "a", `wait one; say 1; wait quit`)
	f.ready(t, id, "a")
	// An agent HOW-STEP is cut off in that step.
	f.exec(t, `CREATE TEMP TRIGGER cut BEFORE INSERT ON main.box_requests WHEN (SELECT agent FROM box_starts WHERE box=new.box AND job=new.job)
		IN ('unsaved-'||new.kind,'unwritten-'||new.kind,CASE new.kind WHEN 'thread' THEN 'unsettled-handshake' END) BEGIN SELECT RAISE(ABORT,'cut'); END`)
	dirs, want := map[string]string{}, map[string]string{}
	for i, step := range []string{"handshake", "thread"} {
		for j, how := range []string{"unsaved", "unwritten", "unsettled", "unanswered", "unread"} {
			files := map[string]string{"thread": fmt.Sprintf("10000000-0000-4000-8000-0000000001%d%d", i, j)}
			if how == "unanswered" || how == "unread" {
				files["later-"+step] = ""
			}
			dirs[how+"-"+step] = f.codexAgent(t, id, how+"-"+step, files)
			want[how+"-"+step] = files["thread"]
		}
	}
	sent := func(name string) string { return codexSent(t, dirs[name]) }
	for name := range dirs {
		how, step, _ := strings.Cut(name, "-")
		until(t, name, func() bool {
			switch how {
			case "unsaved", "unwritten":
				return step == "handshake" || sent(name) == "initialize"
			case "unsettled":
				var outcome string
				check(t, f.db.DB.QueryRow(`SELECT coalesce(max(i.outcome),'') FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
					WHERE r.job=? AND r.kind=?`, f.childOf(t, id, name).Job, step).Scan(&outcome))
				return outcome == "written" && (step == "handshake" || f.run(t, id, name) == "ready open - kept live")
			}
			return sent(name) == upTo[step]
		})
	}

	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("shutdown left a box call behind")
	}
	f.m = nil
	for step := range upTo {
		// A hub can end between a save and its write, and before it has the outcome.
		k := f.childOf(t, id, "unwritten-"+step)
		f.exec(t, "DROP TRIGGER IF EXISTS cut")
		f.saveStep(t, k, step)
		k = f.childOf(t, id, "unsettled-"+step)
		f.exec(t, "UPDATE box_inputs SET outcome='pending' WHERE request_key=?", step+":"+k.Job)
		f.exec(t, "UPDATE box_requests SET body=CAST(printf('%.*c',line_bytes-1,'x')||char(10) AS BLOB) WHERE request_key=?", step+":"+k.Job)
		f.exec(t, "UPDATE box_processes SET startup='waiting' WHERE process=?", k.Process)
		check(t, os.WriteFile(dirs["unread-"+step]+"/go-"+step, nil, 0600))
	}

	f.hub(t)
	f.hear()
	r := f.opened(t, id)
	check(t, os.WriteFile(other+"/one", nil, 0600))
	until(t, "the other agent", func() bool { return slices.Contains(f.told(id, "a"), `{"type":"assistant","n":"1"}`+"\n") })
	for step := range upTo {
		check(t, os.WriteFile(dirs["unanswered-"+step]+"/go-"+step, nil, 0600))
	}
	for name, dir := range dirs {
		how, step, _ := strings.Cut(name, "-")
		if how != "unwritten" {
			f.ready(t, id, name)
			if d, err := f.loadDriver(t.Context(), id, name); err != nil || d.Session != want[name] || sent(name) != upTo["thread"] {
				t.Errorf("%s: %+v (%v), was sent %s", name, d, err, codexSent(t, dir))
			}
			continue
		}
		before := map[string]string{"handshake": "", "thread": "initialize"}[step]
		if d := f.ended(t, id, name); d.State != "failed" || d.Resume || sent(name) != before {
			t.Errorf("%s: %+v, was sent %s", name, d, sent(name))
		}
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// saveStep reserves the write of a step, as a hub does before it writes.
func (f *fixture) saveStep(t *testing.T, k child, step string) input {
	t.Helper()
	w, send, err := f.saveLine(t.Context(), k, stepOf(k, step), nil, func() (inputLine, error) { return stepLine(step) })
	if err != nil || !send {
		t.Fatal(step, "not saved", err)
	}
	return w
}

func stepOf(k child, step string) request {
	return request{Source: "hub", Key: step + ":" + k.Job, Kind: step}
}

func stepLine(step string) (inputLine, error) {
	line, err := codex.InitializeLine(firstLine)
	if step == "thread" {
		line, err = codex.ThreadLine(secondLine, codex.Start{Folder: "/work"})
		skills, _ := codex.SkillsLine(firstLine, "/work", 0)
		list, _ := codex.ModelsLine(firstLine)
		line.Bytes = slices.Concat(line.Bytes, skills.Bytes, list.Bytes)
	}
	return inputLine{LineID: line.ID, LineVersion: codex.LineVersion, Body: line.Bytes}, err
}

func (f *fixture) childOf(t *testing.T, box, agent string) (k child) {
	t.Helper()
	k.Box = box
	check(t, f.db.DB.QueryRow("SELECT job,instance,start_id,process FROM box_starts WHERE box=? AND agent=?", box, agent).
		Scan(&k.Job, &k.Instance, &k.ID, &k.Process))
	return k
}

func (f *fixture) folderOf(t *testing.T, box, agent string) (dir string) {
	t.Helper()
	check(t, f.db.DB.QueryRow("SELECT a.folder FROM agent_starts a JOIN box_starts USING(box,job) WHERE box=? AND agent=?", box, agent).Scan(&dir))
	return dir
}

// A Resume that Codex refuses after the handshake leaves what there is to resume, with
// the turn that was cut off. One that it takes replaces that.
func TestCodexResumeRefused(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress")})
	reads := func(want driver) {
		t.Helper()
		if got, err := f.loadDriver(t.Context(), id, "x"); err != nil || got.Job != want.Job || got.Session != thread1 ||
			got.Disposition != want.Disposition || got.ResumeJob != want.ResumeJob || got.ResumeTurn != want.ResumeTurn {
			t.Errorf("reads %+v (%v), want %+v", got, err, want)
		}
	}
	until(t, "a turn", func() bool { d, err := f.loadDriver(t.Context(), id, "x"); return err == nil && d.Turn == "one" })
	first := f.childOf(t, id, "x").Job
	stop := func(key string) {
		t.Helper()
		check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: key, Box: id, Agent: "x", Run: f.driverOf(t, id, "x").Run}))
		f.ended(t, id, "x")
	}
	stop("one")
	reads(driver{startKey: startKey{Job: first}, Disposition: "ended", ResumeJob: first, ResumeTurn: "one"})
	resumes := func(after string) string {
		t.Helper()
		i := startIntent{Source: "device", Key: "after " + after, Kind: "agent", Agent: "x", Harness: "codex", Operation: "resume",
			RequestedSession: thread1, ExpectedJob: after, OriginJob: first, OriginTurn: "one"}
		s, err := r.startCodex(t.Context(), i, messaging{}, startIn{})
		check(t, err)
		f.m.Wake(id)
		return s.Job
	}

	check(t, os.Remove(dir+"/says-thread"))
	check(t, os.WriteFile(dir+"/fails-thread", nil, 0600))
	second := resumes(first)
	if d := f.ended(t, id, "x"); d.Error != "no thread\nbye" || d.Original != "" {
		t.Errorf("a reason of Codex's own: %+v", d)
	}
	reads(driver{startKey: startKey{Job: second}, Disposition: "ended", ResumeJob: first, ResumeTurn: "one"})

	open := "thread " + thread1 + " already has an active writer"
	check(t, os.WriteFile(dir+"/fails-thread", []byte(open), 0600))
	third := resumes(second)
	if d := f.ended(t, id, "x"); d.State != "failed" || d.Original != open+"\nbye" ||
		d.Error != "Codex still has this conversation open. If you've closed its terminal, try again in a minute." {
		t.Errorf("while a terminal has the thread: %+v", d)
	}
	check(t, os.Remove(dir+"/fails-thread"))
	fourth := resumes(third)
	until(t, "the thread", func() bool { return f.driverOf(t, id, "x").State == "live" })
	reads(driver{startKey: startKey{Job: fourth}, Disposition: "live"})
	if d := f.driverOf(t, id, "x"); d.Error+d.Original != "" {
		t.Errorf("once it goes on: %+v", d)
	}
}

// Nothing asks a Codex agent for its models in Claude Code's words, or sends it any line
// but Codex's.
func TestCodexSentNoClaude(t *testing.T) {
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.codexAgent(t, id, "x", map[string]string{"thread": thread1, "says-thread": codexTurn(thread1, "one", "inProgress")})
	until(t, "a turn", func() bool { return f.driverOf(t, id, "x").State == "live" })
	k := f.childOf(t, id, "x")
	if _, err := f.m.AgentModels(t.Context(), id, "x"); !errors.Is(err, ErrNoModels) {
		t.Error("its models:", err)
	}
	if _, err := f.m.ConfigureAgent(t.Context(), AgentChoice{Device: "dev_phone", Key: "k", Box: id, Agent: "x", Run: k.Job, Model: "opus"}); !errors.Is(err, ErrNoModels) {
		t.Error("another model:", err)
	}
	if _, err := f.opened(t, id).ask(k, ofHub("models"), ""); !errors.Is(err, errStale) {
		t.Error("a question to it:", err)
	}
	if sent := codexSent(t, dir); sent != upTo["thread"] || count(t, f.db, "box_inputs") != 2 {
		t.Error("was sent", sent)
	}
}

// A Codex agent that refuses a step, ends in it or is stopped there has failed, and is
// sent no more. Its box stays open.
func TestCodexStartFails(t *testing.T) {
	grace := stopGrace
	stopGrace = time.Second
	t.Cleanup(func() { stopGrace = grace })
	withCodex(t)
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	for _, step := range []string{"handshake", "thread"} {
		for _, how := range []string{"fails-", "exits-", "later-"} {
			f.codexAgent(t, id, how+step, map[string]string{"thread": thread1, how + step: ""})
		}
		until(t, "the step", func() bool { return codexSent(t, f.folderOf(t, id, "later-"+step)) == upTo[step] })
		f.quiet(id, "later-"+step) // it isn't sent the next one before it answers
		f.stopAgent(t, id, "later-"+step)
		// The first one says why, and the last one takes a signal.
		for how, said := range map[string]string{"fails-": "no " + step + "\nbye", "exits-": "bye", "later-": ""} {
			d := f.ended(t, id, how+step)
			if d.State != "failed" || d.UserStopped != (how == "later-") || d.Error != said || d.Resume {
				t.Errorf("%s%s: %+v", how, step, d)
			}
			var saved int64
			check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_requests WHERE job=? AND kind IN ('handshake','thread')", d.Run).Scan(&saved))
			if sent := codexSent(t, f.folderOf(t, id, how+step)); sent != upTo[step] || saved != startSteps[step].after+1 {
				t.Errorf("%s%s was sent %s, and %d steps are saved", how, step, sent, saved)
			}
		}
	}
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// A step goes once, in its order and in its own form. An answer that names no thread leaves
// the agent waiting, and is no error, which would close its box.
func TestCodexSteps(t *testing.T) {
	p := newCodexPeer(t, "create", "")
	for _, step := range []string{"handshake", "thread"} {
		other := map[string]string{"handshake": "thread", "thread": "handshake"}[step]
		for name, bad := range map[string]struct {
			request
			line string
		}{
			"the other step":        {stepOf(p.k, other), other},
			"the other step's line": {stepOf(p.k, step), other},
			"the other step's key":  {request{Source: "hub", Key: other + ":" + p.k.Job, Kind: step}, step},
			"one of the user's":     {request{Source: "device", Key: step + ":" + p.k.Job, Kind: step}, step},
		} {
			_, send, err := p.saveLine(t.Context(), p.k, bad.request, nil, func() (inputLine, error) { return stepLine(bad.line) })
			if err == nil && send {
				t.Fatalf("%s: writes %s", step, name)
			}
		}
		w := p.saveStep(t, p.k, step)
		if _, send, err := p.saveLine(t.Context(), p.k, w.request, nil, func() (inputLine, error) { return stepLine(step) }); send || err != nil {
			t.Error("a second time:", send, err)
		}
		check(t, p.settleInput(t.Context(), w, client.Written))
		p.status(t, p.k, "waiting/open")
		p.writes(t, p.k, `{"id":"initialize:`+w.LineID+`","result":{}}`+"\n")
		p.status(t, p.k, "waiting/open")
	}
	p.reads(t, p.k, "", "", "")

	// The answer to its last step counts only for the run that it was resumed from.
	p = newCodexPeer(t, "attach", thread1)
	for _, step := range []string{"handshake", "thread"} {
		check(t, p.settleInput(t.Context(), p.saveStep(t, p.k, step), client.Written))
	}
	p.exec(t, "UPDATE box_drivers SET resume_job=job")
	p.writes(t, p.k, strings.Replace(threadReply(thread1), firstLine, secondLine, 1))
	p.reads(t, p.k, thread1, "", "resume_conflict")
	p.status(t, p.k, "waiting/open")
}

// Once the save of a step has begun it is saved and written, though the hub ends.
func TestCodexStepCut(t *testing.T) {
	p := newOutputPeer(t)
	admit(p.r)
	s := p.codexStart(t, p.b, "create", "", 2)
	check(t, p.settleStart(t.Context(), s.startKey, "started", 2))
	p.k = child{s.startKey, 2}
	p.exec(t, "UPDATE box_processes SET last_input_id=1 WHERE process=2")
	line, err := stepLine("thread")
	check(t, err)
	done := attempt(func() error {
		_, err := p.r.issueInput(t.Context(), input{child: p.k, request: stepOf(p.k, "thread")}, nil, func(ctx context.Context, db records) (input, bool, error) {
			p.r.stop()
			return db.saveLine(ctx, p.k, stepOf(p.k, "thread"), nil, func() (inputLine, error) { return line, nil })
		})
		return err
	})
	c := startPeer(t, p.l, p.b.Instance)
	inputFrame(t, c, "write", p.k, 2, line.Body)
	check(t, wire.Write(c, wire.Reply{Outcome: string(client.Written)}))
	check(t, receive(t, done))
	if got := p.outcome(t); got != "written" {
		t.Error("saved as", got)
	}
}
