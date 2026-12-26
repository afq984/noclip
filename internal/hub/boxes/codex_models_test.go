package boxes

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
		if own := map[string]string{"y": thread2, "z": thread1[:len(thread1)-1] + "3"}[key]; own != "" {
			files["thread"] = own
		}
		folder = codexIntent(t, key, files).Requested.Folder
		made, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: key, Box: launch.HostID, Harness: "codex", Folder: folder, Model: model, Effort: effort})
		return made.Agent, folder, err
	}
	if _, _, err := start("early", "vast-3", ""); !errors.Is(err, ErrNotOffered) || lists("codex") != "[]" {
		t.Error("before Codex told any:", err, lists("codex"))
	}
	x, folder, err := start("x", "", "")
	check(t, err)
	f.ready(t, launch.HostID, x) // which waits for no list
	if got := lists("codex"); got != "[]" {
		t.Error("has a list already:", got)
	}
	check(t, os.WriteFile(filepath.Join(folder, "go-models"), nil, 0600))
	select {
	case b := <-told:
		if b.Box != launch.HostID {
			t.Error("told of", b.Box)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the app wasn't told of the models")
	}
	if got, want := lists("codex"), "[{vast-3 Vast 3.0 For hard work [low high] low} {swift-3 swift-3  [] }]"; got != want {
		t.Errorf("offers %s, want %s", got, want)
	}
	if p := codexAsked(t, folder, 2); p.Model != "" || p.Config.Effort != "" {
		t.Errorf("nothing was picked, and it was asked for %q %v", p.Model, p.Config)
	}
	f.stopAgent(t, launch.HostID, x)
	f.ended(t, launch.HostID, x)

	for what, pick := range map[string][2]string{"hidden": {"old", ""}, "not listed": {"default", ""}, "an effort alone": {"", "low"},
		"another's effort": {"swift-3", "low"}} {
		if _, _, err := start(what, pick[0], pick[1]); !errors.Is(err, ErrNotOffered) {
			t.Errorf("%s: %v", what, err)
		}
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
		t.Errorf("the app would offer another model for %+v (%v)", a, err)
	}
}
