package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// What Codex answers, on one line as it sends it.
const codexModels = `{"data":[` +
	`{"id":"vast-3","model":"vast-3","displayName":"Vast 3.0","description":"For hard work","hidden":false,"isDefault":true,` +
	`"supportedReasoningEfforts":[{"reasoningEffort":"low","description":"Fast"},{"reasoningEffort":"high","description":"Slow"}],"defaultReasoningEffort":"low"},` +
	`{"id":"old","model":"old","displayName":"Old","hidden":true,"supportedReasoningEfforts":[]},` +
	`{"id":"swift-3","model":"swift-3","displayName":"","description":"","hidden":false,"supportedReasoningEfforts":[]}],"nextCursor":null}`

// Codex tells each agent's hub its models, and the next agent can be started with one
// of them. A Resume leaves the thread what it has.
func TestCodexModels(t *testing.T) {
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	lists := func(harness string) string {
		v, err := records{f.db}.view(t.Context(), launch.HostID, nil)
		check(t, err)
		if v.Models != nil {
			t.Error("an app from before takes Codex's for Claude Code's:", v.Models)
		}
		return fmt.Sprint(v.ModelsOf[harness])
	}
	told := make(chan hub.Box, 100)
	f.m.OnChange(func(b hub.Box) {
		if b.ModelsOf["codex"] != nil {
			select {
			case told <- b:
			default:
			}
		}
	})
	check(t, f.m.SetRunning(t.Context(), launch.HostID, f.s, true))
	start := func(key, model, effort string) (agent, folder string, err error) {
		files := map[string]string{"thread": thread1, "models": codexModels, "later-models": ""}
		if own := map[string]string{"y": thread2, "z": thread1[:len(thread1)-1] + "3", "old": thread1[:len(thread1)-1] + "4"}[key]; own != "" {
			files["thread"] = own
		}
		folder = codexIntent(t, key, files).Requested.Folder
		made, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: key, Box: launch.HostID, Harness: "codex", Folder: folder, Model: model, Effort: effort})
		return made.Agent, folder, err
	}
	if _, _, err := start("early", "", "low"); !errors.Is(err, ErrNotOffered) || lists("codex") != "[]" {
		t.Error("before Codex told any:", err, lists("codex"))
	}
	x, folder, err := start("x", "", "")
	check(t, err)
	f.ready(t, launch.HostID, x) // which waits for no list
	if got := lists("codex"); got != "[]" {
		t.Error("has a list already:", got)
	}
	check(t, os.WriteFile(filepath.Join(folder, "go-models"), nil, 0600))
	for places := map[string]bool{}; len(places) < len(f.ids); {
		select {
		case b := <-told:
			places[b.Box] = true
		case <-time.After(20 * time.Second):
			t.Fatal("the app wasn't told of the models")
		}
	}
	if got, want := lists("codex"), "[{vast-3 Vast 3.0 For hard work [low high] low} {swift-3 swift-3  [] }]"; got != want {
		t.Errorf("offers %s, want %s", got, want)
	}
	if p := codexAsked(t, folder, 2); p.Model != "" || p.Config.Effort != "" {
		t.Errorf("nothing was picked, and it was asked for %q %v", p.Model, p.Config)
	}
	f.stopAgent(t, launch.HostID, x)
	f.ended(t, launch.HostID, x)

	for what, pick := range map[string][2]string{"an effort alone": {"", "low"}, "another's effort": {"swift-3", "low"}} {
		if _, _, err := start(what, pick[0], pick[1]); !errors.Is(err, ErrNotOffered) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// Codex has the last word on one that isn't listed, and is told of it as it was picked.
	old, folder, err := start("old", "old", "high")
	check(t, err)
	f.ready(t, launch.HostID, old)
	if p := codexAsked(t, folder, 2); p.Model != "old" || p.Config.Effort != "high" {
		t.Errorf("for one that isn't listed it was asked for %q %v", p.Model, p.Config)
	}
	y, folder, err := start("y", "vast-3", "high")
	check(t, err)
	f.ready(t, launch.HostID, y)
	if p := codexAsked(t, folder, 2); p.Model != "vast-3" || p.Config.Effort != "high" {
		t.Errorf("asked for %q %v", p.Model, p.Config)
	}
	// Without an effort the model has its own default, not the one that config.toml has for another.
	z, folder, err := start("z", "vast-3", "")
	check(t, err)
	f.ready(t, launch.HostID, z)
	if p := codexAsked(t, folder, 2); p.Model != "vast-3" || p.Config.Effort != "low" {
		t.Errorf("without an effort it was asked for %q %v", p.Model, p.Config)
	}
	again, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "z", Box: launch.HostID, Harness: "codex", Folder: folder, Model: "vast-3"})
	if err != nil || again.Agent != z {
		t.Errorf("asked again it's %s, not %s (%v)", again.Agent, z, err)
	}
	if a, err := readAgent(t.Context(), f.db, launch.HostID, y); err != nil || a.Model != "" || a.Effort != "" {
		t.Errorf("Codex hasn't said what it uses, and the app is told of %+v (%v)", a, err)
	}
}

// A harness has one list. So the first Codex agent of a box is offered the models that one on the
// host told, and one that starts without network, with the few built into its program, takes none out.
func TestCodexModelsEverywhere(t *testing.T) {
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	f.exec(t, `UPDATE box_settings SET harnesses='["claude","codex"]' WHERE box=?`, f.ids[0])
	check(t, f.m.SetRunning(t.Context(), launch.HostID, f.s, true))
	few := `{"data":[{"id":"swift-3","model":"swift-3","displayName":"Swift","hidden":false,"supportedReasoningEfforts":[]},` +
		`{"id":"old-2","model":"old-2","displayName":"Old 2","hidden":false,"supportedReasoningEfforts":[]}],"nextCursor":null}`
	offered := func(id string) (all []string) {
		v, err := records{f.db}.view(t.Context(), id, nil)
		check(t, err)
		for _, m := range v.ModelsOf["codex"] {
			all = append(all, m.Value)
		}
		return all
	}
	for i, x := range []struct{ models, want string }{{codexModels, "[vast-3 swift-3]"}, {few, "[vast-3 swift-3 old-2]"}} {
		dir := codexIntent(t, fmt.Sprint(i), map[string]string{"thread": []string{thread1, thread2}[i], "models": x.models}).Requested.Folder
		_, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: fmt.Sprint(i), Box: launch.HostID, Harness: "codex", Folder: dir})
		check(t, err)
		until(t, x.want+" on the host", func() bool { return fmt.Sprint(offered(launch.HostID)) == x.want })
		if got := offered(f.ids[0]); fmt.Sprint(got) != x.want {
			t.Errorf("the box offers %s, want %s", got, x.want)
		}
	}
}

// The app picks another model while an agent works. Its next turn begins with it, also under another
// hub, and Codex keeps it for a Resume.
func TestCodexModelPicked(t *testing.T) {
	const id = launch.HostID
	withCodex(t)
	f := hostFleet(t)
	f.paired(t, "dev_phone")
	told := make(chan string, 100)
	f.m.agents.Changed = func(run AgentRun) {
		if a, err := readAgent(context.Background(), f.db, id, run.Agent); err == nil && a.NextModel != nil {
			select {
			case told <- fmt.Sprint(a.Model, a.Effort, *a.NextModel):
			default:
			}
		}
	}
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	dir := codexIntent(t, "x", map[string]string{"thread": thread1, "models": codexModels, "uses": `,"model":"swift-3","reasoningEffort":null`,
		"says-prompt": codexTurn(thread1, "one", "inProgress"), "until-prompt": "", "ends-prompt": codexTurn(thread1, "one", "completed"),
		"says-prompt2": codexTurn(thread1, "two", "inProgress") + codexTurn(thread1, "two", "completed")}).Requested.Folder
	made, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "x", Box: id, Harness: "codex", Folder: dir,
		Message: StartMessage{RID: randomRID(), Text: "Go."}})
	check(t, err)
	f.ready(t, id, made.Agent)
	turns := func(n int) string {
		t.Helper()
		until(t, fmt.Sprint(n, " turns"), func() bool { return strings.Count(codexSent(t, dir), "turn/start") == n })
		data, err := os.ReadFile(dir + "/in")
		check(t, err)
		var all []string
		for line := range strings.Lines(string(data)) {
			var said struct {
				Method string
				Params struct{ Model, Effort string }
			}
			if check(t, json.Unmarshal([]byte(line), &said)); said.Method == "turn/start" {
				all = append(all, said.Params.Model+" "+said.Params.Effort)
			}
		}
		return strings.Join(all, ",")
	}
	turns(1)
	until(t, "its models", func() bool { return count(t, f.db, "harness_lists") == 1 })
	if got, err := f.m.AgentModels(t.Context(), id, made.Agent); err != nil || got.Value != "swift-3" || got.Effort != "" || len(got.Models) != 2 || got.Next != nil {
		t.Errorf("offers %+v (%v)", got, err)
	}
	q := AgentChoice{Device: "dev_phone", Key: "k", Box: id, Agent: made.Agent, Run: "other", Model: "vast-3"}
	if _, err := f.m.ConfigureAgent(t.Context(), q); err != AgentState("run_changed") {
		t.Error("for another run:", err)
	}
	q.Run = made.Run
	if got, err := f.m.ConfigureAgent(t.Context(), q); err != nil || got.Value != "vast-3" || got.Next == nil || *got.Next != (hub.ModelUse{Model: "Vast 3.0", Effort: "low"}) {
		t.Errorf("then it's %+v (%v)", got, err)
	}
	select {
	case got := <-told:
		if got != "swift-3{Vast 3.0 low}" {
			t.Errorf("the app hears %s", got)
		}
	case <-time.After(20 * time.Second):
		t.Error("the app doesn't hear of it")
	}

	f.hub(t)
	f.opened(t, id)
	_, err = f.m.Send(t.Context(), Send{Device: "dev_phone", RID: randomRID(), Box: id, Agent: made.Agent, Run: made.Run, Kind: "text", Text: "And this."}, 1000, 10)
	check(t, err)
	check(t, os.WriteFile(dir+"/go-prompt", nil, 0600))
	if got := turns(2); got != " ,vast-3 low" {
		t.Errorf("its turns name %q", got)
	}
	reads := func(want string) {
		t.Helper()
		until(t, want, func() bool {
			a, err := readAgent(t.Context(), f.db, id, made.Agent)
			check(t, err)
			return a.Model+" "+a.Effort == want && a.NextModel == nil
		})
	}
	reads("Vast 3.0 low")
	f.stopAgent(t, id, made.Agent)
	f.ended(t, id, made.Agent)
	if _, err := f.m.ConfigureAgent(t.Context(), q); err != AgentState("stopped") {
		t.Error("once it has ended:", err)
	}
	check(t, os.WriteFile(dir+"/uses", []byte(`,"model":"vast-3","reasoningEffort":"high"`), 0600)) // since, in a terminal
	_, err = f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: "again", Box: id, Agent: made.Agent, Run: made.Run})
	check(t, err)
	f.ready(t, id, made.Agent)
	reads("Vast 3.0 high")
}
