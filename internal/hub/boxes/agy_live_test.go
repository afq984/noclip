package boxes

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/testbin"
)

// Each process runs in its own folder. It can wait at a step, ask even
// before replying to initialize, or end with half a line still in the pipe.
const fakeAgy = `#!/bin/sh
printf '%s\n' "$*" >args; env >env
waits() { while [ -e "wait-$1" ] && [ ! -e "go-$1" ]; do [ -d "$PWD" ] || exit 9; sleep .02; done; }
ask() {
	printf '{"jsonrpc":"2.0","id":%s,"method":"unknown","params":{"sessionId":"foreign"}}\n' "$1"
	read -r reply || exit 1
	printf '%s\n' "$reply" >>in
	case "$reply" in *'-32601'*) ;; *) exit 2 ;; esac
}
while read -r line; do
	printf '%s\n' "$line" >>in
	id=${line#*\"id\":\"}; id=${id%%\"*}
	case "$line" in
	*'"method":"initialize"'*)
		step=handshake
		if [ -e early ]; then ask 1; ask '"1"'; fi
		answer='"result":` + acpCaps + `'
		[ ! -e limited ] || answer='"result":{"protocolVersion":1}'
		;;
	*'"method":"session/new"'*|*'"method":"session/resume"'*)
		step=session
		answer="\"result\":{\"sessionId\":\"$(cat session)\"$([ ! -e models ] || cat models)}"
		;;
	*'"method":"session/set_model"'*)
		step=model
		answer='"result":{}'
		;;
	*'"method":"session/prompt"'*)
		step=prompt
		[ ! -e asks ] || ask 1
		call() { printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"%s","update":{"sessionUpdate":"%s","toolCallId":"which","name":"ask_question","status":"%s"}}}\n' "$(cat session)" "$1" "$2"; }
		if [ -e open ]; then rm open; call tool_call_update completed; fi
		if [ -e question ]; then mv question open; call tool_call in_progress; call tool_call_update pending; fi
		[ ! -e die ] || { printf '{"jsonrpc":'; kill -9 $$; }
		answer='"result":{"stopReason":"end_turn"}'
		if [ -e until-cancel ]; then
			read -r line || exit 0
			printf '%s\n' "$line" >>in
			case "$line" in *'"method":"session/cancel"'*) answer='"result":{"stopReason":"cancelled"}' ;; esac
		fi
		;;
	*) continue;;
	esac
	waits "$step"
	[ ! -e "fails-$step" ] || answer='"error":{"code":-1,"message":"failed"}'
	printf '{"jsonrpc":"2.0","id":"%s",%s}\n' "$id" "$answer"
	if [ "$step" = session ] && [ -e early ]; then ask 1; fi
	if [ "$step" = prompt ]; then
		printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"%s","update":{"sessionUpdate":"agent_message_chunk","messageId":"step-3","content":{"type":"text","text":"late"}}}}\n' "$(cat session)"
	fi
done
`

func offerAgy(on bool) {
	codec := codecs["agy"]
	codec.offered = on
	codecs["agy"] = codec
}

// hidesAgy is a hub that offers no Antigravity agents. It comes before the fleet.
func hidesAgy(t *testing.T) {
	t.Helper()
	offerAgy(false)
	t.Cleanup(func() { offerAgy(true) })
}

func agyFleet(t *testing.T) *fleet {
	t.Helper()
	t.Cleanup(func() { offerAgy(true) }) // a test may hide it
	f := hostFleet(t)
	f.s.Host.RunKey = []byte("stand-in")
	f.paired(t, "device")
	f.hasAgy(t)
	return f
}

// agyPlaces runs a test of agents on the host, and then in a box, where noclip-ops reads their files
// and has to be told apart from the hub. f.agents says where they are.
func agyPlaces(t *testing.T, test func(t *testing.T, f *fleet, id string)) {
	t.Run("host", func(t *testing.T) { test(t, toldFleet(t), launch.HostID) })
	t.Run("box", func(t *testing.T) {
		f := toldFleet(t)
		f.agyBox(t)
		test(t, f, f.ids[0])
	})
}

// agyBox has the agents of the test in a box, with a made-up login of Antigravity's.
func (f *fleet) agyBox(t *testing.T) {
	t.Helper()
	opsAre(t, testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	f.agents = f.ids[0]
	f.exec(t, `UPDATE box_settings SET harnesses='["claude","agy"]' WHERE box=?`, f.agents)
	f.agyLogin(t, true)
	check(t, f.m.SetRunning(t.Context(), f.agents, f.s, true))
	f.opened(t, f.agents)
}

func (f *fleet) agyLogin(t *testing.T, on bool) {
	t.Helper()
	file := filepath.Join(f.s.Home, ".gemini/antigravity-cli/antigravity-oauth-token")
	if !on {
		check(t, os.Remove(file))
		return
	}
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, []byte("{}"), 0600))
}

func (f *fleet) hasAgy(t *testing.T) {
	t.Helper()
	cli := filepath.Join(f.s.Home, ".local/bin/agy")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte(fakeAgy), 0700))
}

func (f *fleet) agyAgent(t *testing.T, name, session string, flags ...string) (StartedAgent, string) {
	t.Helper()
	dir := t.TempDir()
	if f.agents != "" { // a box has only what is in its home
		dir = filepath.Join(f.s.Home, "of-"+name)
		check(t, os.Mkdir(dir, 0700))
	}
	check(t, os.WriteFile(dir+"/session", []byte(session), 0600))
	for _, flag := range flags {
		check(t, os.WriteFile(dir+"/"+flag, nil, 0600))
	}
	a, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "device", Key: name, Box: cmp.Or(f.agents, launch.HostID), Harness: "agy", Folder: dir, Name: name})
	check(t, err)
	return a, dir
}

func closeAgyHub(t *testing.T, f *fleet) {
	t.Helper()
	f.m.Bar()
	if !f.m.Close() {
		t.Fatal("hub did not close")
	}
	f.m = nil
}

// Leave settlement to the next hub, as if the writing hub died just after Write.
func sendAgy(t *testing.T, f *fleet, k child, session string) input {
	t.Helper()
	return sendAgyText(t, f, k, session, message("from-later-hub-"+k.Job), "hello")
}

// sendAgyText waits its turn, as the hub's own writes do: the agent can have a refusal before the
// hub has saved that it was written.
func sendAgyText(t *testing.T, f *fleet, k child, session string, q request, text string) input {
	t.Helper()
	r := f.opened(t, k.Box)
	slot, release := r.inputSlot(r.writers, &input{child: k})
	defer release()
	_, done, err := r.turn(t.Context(), slot.turn, false)
	check(t, err)
	defer done()
	w := reserveAgyText(t, f.fixture, k, session, q, text)
	got, err := r.client.Write(t.Context(), k.Process, w.InputID, w.Body)
	if err != nil || got != client.Written {
		t.Fatal(got, err)
	}
	return w
}

func TestAgyHost(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "early", "wait-prompt", "asks")
	f.ready(t, id, a.Agent)
	const steps = `initialize refuses:1 refuses:"1" session/new refuses:1`
	until(t, "reused ID to be refused", func() bool { return codexSent(t, dir) == steps })
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(dir + "/" + name)
		check(t, err)
		return string(b)
	}
	if read("args") != "acp --stdio --dangerously-skip-permissions\n" || !strings.Contains(read("env"), msgwire.TokenEnv+"=") ||
		strings.Contains(read("env"), "AGY_CLI_DISABLE_AUTO_UPDATE") || // the host's own updates itself
		strings.Count(read("in"), "Started by owner") != 1 || strings.Contains(read("in"), "elicitation") {
		t.Fatal("wrong command or instructions")
	}
	k := f.childOf(t, id, a.Agent)
	f.exec(t, `CREATE TEMP TRIGGER wait BEFORE INSERT ON main.box_requests WHEN new.kind='refuse' BEGIN SELECT RAISE(ABORT,'cut'); END`)
	w := sendAgy(t, f, k, thread1)
	until(t, "saved request", func() bool { return count(t, f.db, "box_events WHERE kind='permission'") == 4 })
	closeAgyHub(t, f)
	// Restore the cut at the write even if the live loop already settled it.
	f.exec(t, "UPDATE box_inputs SET outcome='pending' WHERE input_id=? AND process=?", w.InputID, k.Process)
	f.exec(t, "UPDATE box_requests SET body=? WHERE hub_id=?", w.Body, w.HubID)
	rid := f.holdFor(t, k, a.Agent, "from a previous tab")
	offerAgy(false)
	f.hub(t)
	f.hear()
	f.opened(t, id)
	until(t, "owed refusal", func() bool { return codexSent(t, dir) == steps+" session/prompt refuses:1" })
	got, err := readAgent(t.Context(), f.db, id, a.Agent)
	check(t, err)
	if got.Status != "working" || got.Transcript || got.Turn != turnHandle(k.Job, int64(w.InputID)) || got.HarnessName != "Antigravity" {
		t.Fatal(got)
	}
	if _, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "device", Key: "no", Box: id, Harness: "agy"}); !errors.Is(err, ErrNotOffered) {
		t.Fatal(err)
	}
	allow := func() error { return nil }
	child := AgentRequest{Box: id, Agent: a.Agent, Run: k.Job, Harness: "agy", Key: "child", Text: "no"}
	if _, err := f.m.SaveAgentRequest(t.Context(), f.s, child, allow); !errors.Is(err, ErrNotOffered) {
		t.Fatal(err)
	}
	f.agent(t, id, "caller", idles)
	f.ready(t, id, "caller")
	msg := AgentRequest{Box: id, Agent: "caller", Run: f.childOf(t, id, "caller").Job, To: a.Agent, Key: "msg", Text: "no"}
	if _, err := f.m.SaveAgentRequest(t.Context(), f.s, msg, allow); !errors.Is(err, ErrNotRunning) {
		t.Fatal(err)
	}
	for _, kind := range []string{"text", "interrupt"} {
		s := Send{Device: "device", RID: randomRID(), Box: id, Agent: a.Agent, Run: k.Job, Kind: kind}
		if kind == "text" {
			s.Text = "no"
		} else {
			s.Turn = got.Turn
		}
		if got, err := f.m.Send(t.Context(), s, 1000, 10); err != nil || got.Reason != "not_supported" {
			t.Fatal(got, err)
		}
	}
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	until(t, "late work", func() bool { return strings.Contains(strings.Join(f.told(id, a.Agent), ""), "late") })
	f.hub(t)
	f.opened(t, id)
	f.ready(t, id, a.Agent)
	if got := f.appSays(t, "device")[rid]; got.State != "queued" {
		t.Fatal(got)
	}
	if got, err := f.m.Cancel(t.Context(), "device", rid); err != nil || got.Outcome != "cancelled" {
		t.Fatal(got, err)
	}
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	if codexSent(t, dir) != steps+" session/prompt refuses:1" || count(t, f.db, "box_events WHERE kind='result' AND decision='applied'") != 1 {
		t.Fatal(read("in"))
	}
	q := AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run}
	if _, err := f.m.ResumeAgent(t.Context(), f.s, q); !errors.Is(err, ErrNotOffered) {
		t.Fatal(err)
	}
	closeAgyHub(t, f)
	offerAgy(true)
	f.hub(t)
	f.opened(t, id)
	_, err = f.m.ResumeAgent(t.Context(), f.s, q)
	check(t, err)
	f.ready(t, id, a.Agent)
	if strings.Count(read("in"), "Started by owner") != 1 || !strings.Contains(read("in"), `"sessionId":"`+thread1+`"`) || !strings.Contains(read("in"), "session/resume") {
		t.Fatal(read("in"))
	}
}

func TestAgyNeighbours(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, dir := f.agyAgent(t, "one", thread1, "wait-session", "die")
	b, other := f.agyAgent(t, "two", thread2)
	f.ready(t, id, b.Agent)
	until(t, "first session request", func() bool { return codexSent(t, dir) == "initialize session/new" })
	check(t, os.WriteFile(dir+"/go-session", nil, 0600))
	f.ready(t, id, a.Agent)
	w := sendAgy(t, f, f.childOf(t, id, a.Agent), thread1)
	if got := f.ended(t, id, a.Agent); got.CutOff != "" || got.UserStopped || got.Reason != "output_lost" {
		t.Fatal(got)
	}
	d, err := f.loadDriver(t.Context(), id, a.Agent)
	if err != nil || d.ResumeTurn != w.LineID {
		t.Fatal(d, err)
	}
	sendAgy(t, f, f.childOf(t, id, b.Agent), thread2)
	until(t, "neighbour's answer", func() bool { return count(t, f.db, "box_events WHERE kind='result' AND decision='applied'") == 1 })
	f.stopAgent(t, id, b.Agent)
	f.ended(t, id, b.Agent)
	if got := codexSent(t, other); got != "initialize session/new session/prompt" {
		t.Fatal(got)
	}
	for flag, why := range map[string]string{"fails-handshake": "failed", "fails-session": "failed", "limited": ""} {
		bad, _ := f.agyAgent(t, flag, thread1, flag)
		if d := f.ended(t, id, bad.Agent); d.State != "failed" || d.Error != why {
			t.Errorf("%s: %+v", flag, d)
		}
	}
}

func TestAgyResume(t *testing.T) {
	const id = launch.HostID
	ctx, f := t.Context(), agyFleet(t)
	a, dir := f.agyAgent(t, "original", thread1, "die")
	f.ready(t, id, a.Agent)
	dup, _ := f.agyAgent(t, "collision", thread1)
	if d := f.ended(t, id, dup.Agent); d.State != "failed" {
		t.Fatal(d)
	}
	w := sendAgy(t, f, f.childOf(t, id, a.Agent), thread1)
	f.ended(t, id, a.Agent)
	record := filepath.Join(f.s.Home, ".gemini/antigravity-cli/conversations", thread1+".db")
	check(t, os.MkdirAll(filepath.Dir(record), 0700))
	check(t, os.WriteFile(record, []byte("stand-in"), 0600))
	run := a.Run
	for _, failure := range []string{"limited", "fails-session", "wrong", ""} {
		session := thread1
		if failure == "wrong" {
			session = thread2
		} else if failure != "" {
			check(t, os.WriteFile(dir+"/"+failure, nil, 0600))
		}
		check(t, os.WriteFile(dir+"/session", []byte(session), 0600))
		next, err := f.m.ResumeAgent(ctx, f.s, AgentResume{Device: "device", Key: "resume-" + failure, Box: id, Agent: a.Agent, Run: run})
		check(t, err)
		if failure == "" {
			f.ready(t, id, a.Agent)
		} else {
			f.ended(t, id, a.Agent)
			if failure != "wrong" {
				check(t, os.Remove(dir+"/"+failure))
			}
		}
		d, err := f.loadDriver(ctx, id, a.Agent)
		check(t, err)
		if d.Session != thread1 || d.Job != next || failure != "" && (d.ResumeJob != a.Run || d.ResumeTurn != w.LineID) ||
			failure == "" && (d.ResumeJob != "" || d.ResumeTurn != "") {
			t.Fatal(failure, d)
		}
		run = next
	}
	// The turn that the first run was cut off in is still the last work.
	if got, err := readAgent(ctx, f.db, id, a.Agent); err != nil || got.Interrupted != "itself" {
		t.Fatalf("interrupted %q, %v", got.Interrupted, err)
	}
	if got := codexSent(t, dir); got != "initialize session/new session/prompt initialize initialize session/resume initialize session/resume initialize session/resume" {
		t.Fatal(got)
	}
}

// Until Antigravity has listed its models, it judges the one that another agent names. One that it
// refuses leaves the message unsent.
func TestAgyModel(t *testing.T) {
	f := newPlayers(t)
	f.hasAgy(t)
	dir := t.TempDir()
	check(t, os.WriteFile(dir+"/session", []byte(thread1), 0600))
	start := func(model string) msgwire.Answer {
		return f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Key: "k" + model, Name: "helper", Harness: "agy", Folder: dir, Model: model, Text: "Look."})
	}
	check(t, os.WriteFile(dir+"/fails-model", nil, 0600))
	a := start("vast-9")
	if !a.OK {
		t.Fatalf("with a model: %+v", a)
	}
	f.ready(t, launch.HostID, a.Agent)
	until(t, "the message to be let go", func() bool { return count(t, f.db, "box_requests WHERE kind='message' AND state='discarded'") == 1 })
	if got := agySent(t, dir); got != "model:vast-9" {
		t.Errorf("sent %s", got)
	}
	if _, err := f.m.AgentModels(t.Context(), launch.HostID, a.Agent); err != ErrNoModels {
		t.Error("asked which it offers:", err)
	}
	check(t, os.WriteFile(dir+"/session", []byte(thread2), 0600))
	if a := start(""); !a.OK {
		t.Fatalf("without one: %+v", a)
	}
	until(t, "a message without a model", func() bool { return strings.HasSuffix(agySent(t, dir), " text") })
}

// The start itself refuses each choice that it wouldn't keep to, whoever asks.
func TestAgyStartChoices(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	a, _ := f.agyAgent(t, "opens-the-host", thread1)
	f.ready(t, id, a.Agent)
	r := f.opened(t, id)
	for i, asked := range []startChoices{{Mode: "default"}, {Mode: "fullAccess"}, {}, {Model: "swift-3", Effort: "low"}} {
		dir := t.TempDir()
		check(t, os.WriteFile(dir+"/session", []byte(thread2[:len(thread2)-1]+fmt.Sprint(i+3)), 0600))
		agent := fmt.Sprint("a", i)
		_, err := r.startAgy(t.Context(), startIntent{Source: "device", Key: agent, Kind: "agent", Agent: agent, Harness: "agy",
			Operation: "create", Requested: asked}, nil, messaging{f.s.RunKey, f.s.DataHome}, startIn{folder: dir})
		if asked.Mode != "default" {
			check(t, err)
			f.ready(t, id, agent)
			if model := cmp.Or(asked.Model, "default"); count(t, f.db, "agent_starts a JOIN box_starts s USING(box,job) WHERE s.agent='"+agent+"' AND a.mode='fullAccess' AND a.model='"+model+"'") != 1 {
				t.Errorf("%+v isn't saved so", asked)
			}
		} else if _, ran := os.Stat(dir + "/args"); !errors.Is(err, agy.ErrInput) || !os.IsNotExist(ran) || count(t, f.db, "agent_starts") != 1 {
			t.Errorf("%+v: %v, launched: %v", asked, err, ran == nil)
		}
	}
}

// A new agent has full access. One that an earlier hub saved as "default" never gains it: simulate
// its record, then reopen the store and check both the command and the next run's record.
func TestAgySavedMode(t *testing.T) {
	const id = launch.HostID
	for _, mode := range []string{"default", "fullAccess", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			ctx, f := t.Context(), agyFleet(t)
			a, dir := f.agyAgent(t, "original", thread1)
			f.ready(t, id, a.Agent)
			saved := func(run string) string {
				t.Helper()
				var got string
				check(t, f.db.DB.QueryRow("SELECT mode FROM agent_starts WHERE box=? AND job=?", id, run).Scan(&got))
				return got
			}
			ran := func() string {
				t.Helper()
				b, err := os.ReadFile(dir + "/args")
				check(t, err)
				return string(b)
			}
			const full = "acp --stdio --dangerously-skip-permissions\n"
			if got := saved(a.Run); got != "fullAccess" || ran() != full {
				t.Fatalf("new agent saved as %s, run with %q", got, ran())
			}
			_, err := f.m.StartAgent(ctx, f.s, AgentStart{Device: "device", Key: "new", Box: id, Harness: "agy", Folder: dir, Mode: "default"})
			if !errors.Is(err, ErrNotOffered) {
				t.Fatal("one that asks", err)
			}
			f.stopAgent(t, id, a.Agent)
			f.ended(t, id, a.Agent)
			closeAgyHub(t, f)
			check(t, os.Remove(dir+"/args"))
			f.exec(t, "UPDATE agent_starts SET mode=? WHERE box=? AND job=?", mode, id, a.Run)
			f.hub(t)
			f.opened(t, id)
			next, err := f.m.ResumeAgent(ctx, f.s, AgentResume{Device: "device", Key: "again", Box: id, Agent: a.Agent, Run: a.Run})
			if mode == "unknown" {
				if !errors.Is(err, Refusal("mode_unknown")) || next != "" || count(t, f.db, "agent_starts") != 1 {
					t.Fatal("unrecognized mode", next, err)
				}
				// The start itself refuses it too.
				_, err := f.opened(t, id).startAgy(ctx, startIntent{Source: "device", Key: "itself", Kind: "agent", Agent: a.Agent, Harness: "agy",
					Operation: "resume", RequestedSession: thread1, ExpectedJob: a.Run, OriginJob: a.Run}, nil, messaging{f.s.RunKey, f.s.DataHome}, startIn{folder: dir})
				if !errors.Is(err, agy.ErrInput) || count(t, f.db, "agent_starts") != 1 {
					t.Fatal("started in an unrecognized mode", err)
				}
				if _, err := os.Stat(dir + "/args"); !os.IsNotExist(err) {
					t.Fatal("unexpected launch", err)
				}
				return
			}
			check(t, err)
			f.ready(t, id, a.Agent)
			want := "acp --stdio\n"
			if mode == "fullAccess" {
				want = full
			}
			if got := saved(next); got != mode || ran() != want {
				t.Fatalf("resumed %s as %s with %q", mode, got, ran())
			}
		})
	}
}

func TestAgyFutureStopReason(t *testing.T) {
	f := agyFleet(t)
	check(t, os.WriteFile(filepath.Join(f.s.Home, ".local/bin/agy"), []byte(strings.Replace(fakeAgy, "end_turn", "budget_reached", 1)), 0700))
	a, _ := f.agyAgent(t, "future", thread1)
	f.ready(t, launch.HostID, a.Agent)
	sendAgy(t, f, f.childOf(t, launch.HostID, a.Agent), thread1)
	suspendedTurn(t, f, launch.HostID, a.Agent)
}
