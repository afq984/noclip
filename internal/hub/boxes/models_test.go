package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"golang.org/x/sys/unix"
)

// offered is what the harness of these tests offers, in its own form.
const offered = `{"models":[` +
	`{"value":"default","resolvedModel":"big-1","displayName":"Default","description":"The default (Big 1.0) · $4","supportedEffortLevels":["low","high"]},` +
	`{"value":"big","resolvedModel":"big-1","displayName":"Big","description":"Big 1.0 · For work","supportedEffortLevels":["low","high"],"more":1},` +
	`{"value":"small","resolvedModel":"small-1","displayName":"Small"},{"value":"closed"},{"displayName":"Nothing to ask for it with"}]}`

// withModels is a harness that tells its models and does what a request or a
// message says of them. To a message @N it answers with N tokens. It keeps what it
// is sent in $1/in, stops reading while $1/deaf is there, removes $1/mute instead of
// telling what it uses, and while $1/old is there can't say where its context is full.
const withModels = `dir=$1 model=big-1 effort=low
	answer() { printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success","response":%s}}\n' "$id" "$1"; }
	word() { to=${line#*\"$1\":\"}; to=${to%%\"*}; }
	while read -r line; do
		printf '%s\n' "$line" >>"$dir/in"
		word request_id; id=$to
		case $line in
		*'"initialize"'* | *'"list_models"'*) answer '` + offered + `';;
		*'"get_settings"'*) [ -e "$dir/mute" ] && rm "$dir/mute" && continue
			answer '{"applied":{"model":"'$model'","effort":"'$effort'","more":1},"effective":{}}';;
		*'"get_context_usage"'*)
			if [ -e "$dir/old" ]; then
				printf '{"type":"control_response","response":{"request_id":"%s","subtype":"error","error":"What?"}}\n' "$id"
			elif [ $model = big-1 ]; then answer '{"model":"big-1","maxTokens":200000,"autoCompactThreshold":167000,"isAutoCompactEnabled":true}'
			else answer '{"model":"small-1","maxTokens":100000,"isAutoCompactEnabled":false}'; fi;;
		*'"model":"closed"'*)
			printf '{"type":"control_response","response":{"request_id":"%s","subtype":"error","error":"Not for you."}}\n' "$id";;
		*'"set_model"'*) word model; case $to in small) model=small-1;; *) model=big-1;; esac; answer '{"model":"'$model'"}';;
		*'"apply_flag_settings"'*) word effortLevel; effort=$to; answer '{}';;
		*'"text":"@'*)
			word uuid; id=$to; word text; to=${to#@}
			printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started"}\n' "$id"
			printf '{"type":"assistant","message":{"model":"%s","usage":{"input_tokens":%s}},"parent_tool_use_id":null}\n' $model "${to%% *}"
			case $line in *' and works on"'*) ;; *) printf '{"type":"result","subtype":"success","is_error":false,"num_turns":1}\n';; esac;;
		*'"text":"/'*)
			case $line in *small*) model=small-1;; *both*) model=big-1;; *max*) effort=max; esac
			word uuid; id=$to; word text; to=${to#/}
			printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started"}\n' "$id"
			printf '{"type":"result","subtype":"success","is_error":false,"num_turns":0,"local_command":"%s"}\n' "${to%% *}";;
		esac
		while [ -e "$dir/deaf" ]; do sleep .02; done
	done`

// withModels starts one, and returns its folder once it has said what it uses.
func (f *fleet) withModels(t *testing.T, id, name string) string {
	t.Helper()
	dir := t.TempDir()
	check(t, startScript(t.Context(), f.opened(t, id), name, withModels, dir))
	f.uses(t, id, name, "Big 1.0 low")
	return dir
}

// uses waits until the record says which model and effort an agent uses.
func (f *fleet) uses(t *testing.T, id, agent, want string) {
	t.Helper()
	var got string
	until(t, want, func() bool {
		a, err := readAgent(t.Context(), f.db, id, agent)
		check(t, err)
		got = strings.TrimSpace(a.Model + " " + a.Effort)
		return got == want
	})
}

// subtypes are the control requests an agent was sent, in order.
func subtypes(t *testing.T, dir string) (all []string) {
	t.Helper()
	data, err := os.ReadFile(path.Join(dir, "in"))
	check(t, err)
	for line := range strings.Lines(string(data)) {
		var l struct{ Request struct{ Subtype string } }
		check(t, json.Unmarshal([]byte(line), &l))
		if l.Request.Subtype != "" {
			all = append(all, l.Request.Subtype)
		}
	}
	return all
}

// An agent's record says which model and effort it uses from its start on, and
// again after a /model. The app's request asks for the list.
func TestAgentModels(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.withModels(t, id, "a")
	if got := subtypes(t, dir); !slices.Equal(got, []string{"initialize", "get_settings"}) {
		t.Fatal("was asked", got)
	}
	want := AgentModels{Value: "default", Name: "Big 1.0", Effort: "low", Models: []claude.Model{
		{Value: "default", Resolved: "big-1", Name: "Default", Description: "The default (Big 1.0) · $4", Efforts: []string{"low", "high"}},
		{Value: "big", Resolved: "big-1", Name: "Big 1.0", Description: "For work", Efforts: []string{"low", "high"}},
		{Value: "small", Resolved: "small-1", Name: "Small"}, {Value: "closed", Name: "closed"}}}
	got, err := f.m.AgentModels(t.Context(), id, "a")
	if check(t, err); string(asJSON(got)) != string(asJSON(want)) {
		t.Fatalf("offers %s", asJSON(got))
	}
	if got := subtypes(t, dir); !slices.Equal(got, []string{"initialize", "get_settings", "list_models", "get_settings"}) {
		t.Fatal("was asked", got)
	}
	f.prompt(t, f.opened(t, id), "a", "/model small")
	f.uses(t, id, "a", "Small") // which has no levels
	got, err = f.m.AgentModels(t.Context(), id, "a")
	if check(t, err); got.Value != "small" || got.Effort != "" {
		t.Errorf("then uses %s", asJSON(got))
	}

	// A Claude Code that forgets the model with a /clear goes back to the default.
	// That is told, but the user hasn't chosen it.
	f.prompt(t, f.opened(t, id), "a", "/new both")
	f.uses(t, id, "a", "Big 1.0 low")
	if got, err := chosen(t.Context(), f.db.DB, id, "a", "model"); err != nil || got != "small-1" {
		t.Errorf("chose %q %v", got, err)
	}

	f.stopAgent(t, id, "a")
	f.ended(t, id, "a")
	f.uses(t, id, "a", "")
	if _, err := f.m.AgentModels(t.Context(), id, "a"); err != AgentState("stopped") {
		t.Error("stopped:", err)
	}
	if _, err := f.m.AgentModels(t.Context(), id, "b"); err != ErrNoAgent {
		t.Error("no such agent:", err)
	}
}

// full waits until an agent's record says how full its context is, "" for nothing.
func (f *fleet) full(t *testing.T, id, agent, want string) {
	t.Helper()
	until(t, "context "+want, func() bool {
		a, err := readAgent(t.Context(), f.db, id, agent)
		check(t, err)
		if a.Context == nil {
			return want == ""
		}
		return fmt.Sprintf("%d of %d", a.Context.Used, a.Context.Limit) == want
	})
}

// An agent is asked where its context is full once it has something in it, and again
// after another model may be in use. A stopped one keeps what it said last.
func TestAgentContext(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.withModels(t, id, "a")
	asked := func(want int) {
		t.Helper()
		f.quiet(id, "a")
		n := 0
		for _, s := range subtypes(t, dir) {
			if s == "get_context_usage" {
				n++
			}
		}
		if n != want {
			t.Fatalf("was asked %d times, want %d", n, want)
		}
	}
	f.full(t, id, "a", "")
	asked(0)
	f.prompt(t, f.opened(t, id), "a", "@30000 and works on")
	f.full(t, id, "a", "30000 of 167000") // which it says during its turn
	f.prompt(t, f.opened(t, id), "a", "@40000")
	f.full(t, id, "a", "40000 of 167000")
	asked(1)
	f.prompt(t, f.opened(t, id), "a", "/model small")
	f.full(t, id, "a", "") // the tokens were the other model's
	f.prompt(t, f.opened(t, id), "a", "@50000")
	f.full(t, id, "a", "50000 of 100000")
	f.stopAgent(t, id, "a")
	f.ended(t, id, "a")
	f.full(t, id, "a", "50000 of 100000")
}

// One that can't say it is asked once, and shows nothing. The hub asks again when the
// box is opened again.
func TestContextUnknown(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.withModels(t, id, "a")
	check(t, os.WriteFile(path.Join(dir, "old"), nil, 0600))
	for _, text := range []string{"@30000", "@40000"} {
		f.prompt(t, f.opened(t, id), "a", text)
		f.quiet(id, "a")
	}
	f.full(t, id, "a", "")
	want := []string{"initialize", "get_settings", "get_context_usage"}
	if got := subtypes(t, dir); !slices.Equal(got, want) {
		t.Fatal("was asked", got)
	}
	check(t, os.Remove(path.Join(dir, "old")))
	f.hub(t)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.full(t, id, "a", "40000 of 167000")

	// What the records have isn't asked again.
	f.hub(t)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.prompt(t, f.opened(t, id), "a", "@50000")
	f.full(t, id, "a", "50000 of 167000")
	if got := subtypes(t, dir); !slices.Equal(got, append(want, "get_context_usage")) {
		t.Error("was asked", got)
	}
}

// What couldn't be asked, as another write stood in the way, is asked again.
func TestModelsAskedAgain(t *testing.T) {
	f := liveFleet(t, 1)
	f.withModels(t, f.ids[0], "a")
	r := f.opened(t, f.ids[0])
	all, err := r.liveAgents(t.Context())
	check(t, err)
	x, a := &liveLoop{router: r, m: f.m}, all[0]
	a.models, a.Process = 1, 99 // which there isn't
	check(t, x.askModels(t.Context(), a))
	x.beside.Wait()
	if _, asked := x.asked.Load(a.Run + " settings"); asked {
		t.Error("the next pass wouldn't ask")
	}
}

// An agent that began under a hub that didn't ask is asked by the next one, once.
// One whose harness lists no models never is.
func TestModelsAfterUpdate(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.withModels(t, id, "a")
	silent := f.agent(t, id, "b", `cat >>"$dir/in"`)
	f.ready(t, id, "b")
	f.hub(t)
	f.exec(t, "DELETE FROM agent_models")
	// The earlier hub saved only the names.
	f.exec(t, `UPDATE box_events SET payload=CAST(json_set(CAST(payload AS TEXT),'$.models',json('["default"]')) AS BLOB)
		WHERE json_type(CAST(payload AS TEXT),'$.models')='array'`)
	f.hear()
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.uses(t, id, "a", "Big 1.0 low")
	f.quiet(id, "a")
	if got := subtypes(t, dir); !slices.Equal(got, []string{"initialize", "get_settings", "list_models", "get_settings"}) {
		t.Error("was asked", got)
	}
	if got := subtypes(t, silent); !slices.Equal(got, []string{"initialize"}) {
		t.Error("without models was asked", got)
	}
}

// A hub that ends before it has written its question leaves it to the next one.
func TestModelsAskedAfterRestart(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.withModels(t, id, "a")
	_, k, _, err := f.m.asks(t.Context(), id, "a")
	check(t, err)
	f.m.Bar()
	f.m.Close()
	f.m = nil
	f.reopen(t)
	f.exec(t, "UPDATE agent_models SET model='small-1',effort=''")
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return modelsDue(t.Context(), c, k, 0) }))
	q := ofHub("settings")
	line, err := claudeLine(claude.ModelLine(claude.LineID(id, q.Source, q.Key), q.Kind, ""))
	check(t, err)
	if _, send, err := (records{f.db}).saveAsk(t.Context(), input{child: k, request: q, inputLine: line, LineBytes: len(line.Body)}, ""); err != nil || !send {
		t.Fatal(send, err)
	}
	f.uses(t, id, "a", "Small")
	f.hub(t)
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.uses(t, id, "a", "Big 1.0 low")
	w, err := loadInput(t.Context(), f.db.DB, k, q)
	if check(t, err); w.Outcome != "notWritten" {
		t.Error("the first question is", w.Outcome)
	}
}

// An agent that doesn't read its input gets the app's request no answer, and
// keeps the box open.
func TestModelsUnread(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	r := f.opened(t, id)
	dir := t.TempDir()
	check(t, startScript(t.Context(), r, "a", `ln -s /proc/$$/fd/0 "$1/input"; `+withModels, dir))
	f.uses(t, id, "a", "Big 1.0 low")

	// Shrink just this agent's pipe so a few requests fill it, whatever
	// the user's remaining pipe budget was when the box made it.
	pipe, err := os.OpenFile(dir+"/input", os.O_RDONLY|unix.O_NONBLOCK, 0)
	check(t, err)
	_, err = unix.FcntlInt(pipe.Fd(), unix.F_SETPIPE_SZ, os.Getpagesize())
	check(t, pipe.Close())
	check(t, err)

	check(t, os.WriteFile(dir+"/deaf", nil, 0600))
	defer os.Remove(dir + "/deaf")
	// It answers the first question, and then reads no more.
	if _, err := f.m.AgentModels(t.Context(), id, "a"); !errors.Is(err, ErrUnknown) {
		t.Error("unread:", err)
	}
	// A prompt waits for its write, and even one may not fit. A settings
	// request returns once saved, so keep asking until the next one times
	// out behind the blocked write.
	_, k, _, err := f.m.asks(t.Context(), id, "a")
	check(t, err)
	ctx := t.Context()
	err = receive(t, attempt(func() error {
		for ctx.Err() == nil {
			if _, err := r.ask(k, ofHub("settings"), ""); err != nil {
				return err
			}
		}
		return ctx.Err()
	}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting behind a write: %v", err)
	}
	var pending int
	check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_inputs WHERE outcome='pending'").Scan(&pending))
	if pending != 1 {
		t.Fatalf("expected a blocked write, got %d pending", pending)
	}
	if _, err := f.m.AgentModels(t.Context(), id, "a"); !errors.Is(err, ErrUnknown) {
		t.Error("behind a write:", err)
	}
	f.withModels(t, id, "b")
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
	}
}

// The time can also run out during a look at the records, which then fails.
func TestAwaited(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	err := awaited(ctx, func() (bool, error) { cancel(); return false, ctx.Err() })
	if !errors.Is(err, ErrUnknown) {
		t.Error(err)
	}
}

// Only the answer to the latest question says what an agent uses.
func TestModelsLateAnswer(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	save := func(kind string, id int64, payload string) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return saveModels(t.Context(), c, k, kind, id, []byte(payload)) }))
	}
	save("settings", 1, `{"applied":{"model":"m"}}`) // of nothing yet
	save("initialize", 2, `{"models":[{"value":"m","name":"M","efforts":["low"]}]}`)
	save("settings", 5, `{"applied":{"model":"m","effort":"low"}}`)
	save("settings", 4, `{"applied":{"model":"n","effort":"high"}}`)
	save("models", 6, `{"models":[{"value":"m","name":"M 2","efforts":["low"]}]}`)
	save("settings", 7, `{}`)
	save("models", 8, `{"models":7}`)
	got, err := readModels(t.Context(), f.db, k.Box, k.Job)
	if check(t, err); fmt.Sprint(got) != "{[{m  M 2  [low] }] m M 2 low <nil>}" {
		t.Error(got)
	}
}
