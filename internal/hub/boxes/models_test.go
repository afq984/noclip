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
)

// offered is what the harness of these tests offers, in its own form.
const offered = `{"models":[` +
	`{"value":"default","resolvedModel":"big-1","displayName":"Default","description":"The default (Big 1.0) · $4","supportedEffortLevels":["low","high"]},` +
	`{"value":"big","resolvedModel":"big-1","displayName":"Big","description":"Big 1.0 · For work","supportedEffortLevels":["low","high"],"more":1},` +
	`{"value":"small","resolvedModel":"small-1","displayName":"Small"},{"value":"closed"},{"displayName":"Nothing to ask for it with"}]}`

// withModels is a harness that tells its models and does what a request or a
// message says of them. It keeps what it is sent in $1/in, and stops reading while
// $1/deaf is there.
const withModels = `dir=$1 model=big-1 effort=low
	answer() { printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success","response":%s}}\n' "$id" "$1"; }
	word() { to=${line#*\"$1\":\"}; to=${to%%\"*}; }
	while read -r line; do
		printf '%s\n' "$line" >>"$dir/in"
		word request_id; id=$to
		case $line in
		*'"initialize"'* | *'"list_models"'*) answer '` + offered + `';;
		*'"get_settings"'*) answer '{"applied":{"model":"'$model'","effort":"'$effort'","more":1},"effective":{}}';;
		*'"model":"closed"'*)
			printf '{"type":"control_response","response":{"request_id":"%s","subtype":"error","error":"Not for you."}}\n' "$id";;
		*'"set_model"'*) word model; case $to in small) model=small-1;; *) model=big-1;; esac; answer '{}';;
		*'"apply_flag_settings"'*) word effortLevel; effort=$to; answer '{}';;
		*'"text":"/model'*)
			case $line in *small*) model=small-1; esac
			word uuid
			printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started"}\n' "$to"
			printf '{"type":"result","subtype":"success","is_error":false,"num_turns":0,"local_command":"model"}\n';;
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

// An agent that doesn't read its input gets the app's request no answer, and
// keeps the box open.
func TestModelsUnread(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	dir := f.withModels(t, id, "a")
	r := f.opened(t, id)
	check(t, os.WriteFile(dir+"/deaf", nil, 0600))
	// It answers the first question, and then reads no more.
	if _, err := f.m.AgentModels(t.Context(), id, "a"); !errors.Is(err, ErrUnknown) {
		t.Error("unread:", err)
	}
	// Once the pipe is full, too, a write waits, and the next one for that.
	defer os.Remove(dir + "/deaf")
	f.prompt(t, r, "a", strings.Repeat("x", 56<<10)) // most of what a pipe holds
	_, k, err := f.m.asks(t.Context(), id, "a")
	check(t, err)
	for err == nil {
		_, err = r.ask(k, ofHub("settings"), "")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := f.m.AgentModels(t.Context(), id, "a"); !errors.Is(err, ErrUnknown) {
		t.Error("behind a write:", err)
	}
	f.withModels(t, id, "b")
	if f.opened(t, id) != r {
		t.Error("the box was opened again")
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
	if check(t, err); fmt.Sprint(got) != "{[{m  M 2  [low]}] m M 2 low}" {
		t.Error(got)
	}
}
