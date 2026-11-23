package codexinstall

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTrustHash(t *testing.T) {
	const command = "/agent-bin/noclip hook codex Stop"
	fixture := `{"event_name":"stop","hooks":[{"async":false,"command":"/agent-bin/noclip hook codex Stop","timeout":10,"type":"command"}]}`
	want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(fixture)))
	if got := trustHash(event{"Stop", "stop", 10}, command); got != want {
		t.Fatal(got, want)
	}
}

func TestConfigEdits(t *testing.T) {
	const hooksPath = "/config/hooks.json"
	const launcher = "/agent-bin/noclip"
	original := []byte("# settings\ndaemon_auto_start = true # root\n[features] # flags\nhooks = false # hooks\nother = true\n[profiles.work]\ndaemon_auto_start = true # profile\n")
	hooks, config, own, err := Edit(nil, original, hooksPath, launcher, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "# settings\ndaemon_auto_start = true # root\n[features] # flags\nhooks = true # hooks\nother = true\n[profiles.work]\ndaemon_auto_start = true # profile\n"
	if !strings.HasPrefix(string(config), prefix) || !strings.Contains(string(config), `[hooks.state."/config/hooks.json:stop:0:0"]`) {
		t.Fatal(string(config))
	}
	againHooks, againConfig, againOwn, err := Edit(hooks, config, hooksPath, launcher, true, own)
	if err != nil || !bytes.Equal(hooks, againHooks) || !bytes.Equal(config, againConfig) || !bytes.Equal(own, againOwn) {
		t.Fatal(err, string(againHooks), string(againConfig), string(againOwn))
	}
	_, removed, _, err := Edit(hooks, config, hooksPath, launcher, false, own)
	if err != nil || strings.TrimSpace(string(removed)) != strings.TrimSpace(string(original)) {
		t.Fatal(err, string(removed))
	}
	for _, invalid := range []string{"features = { hooks = false }", "features.hooks = false"} {
		if _, _, _, err := Edit(nil, []byte(invalid), hooksPath, launcher, true, nil); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}

func TestConfigAddsFeaturesAndMovesTrust(t *testing.T) {
	const path = "/config/hooks.json"
	const launcher = "/agent-bin/noclip"
	hooks, config, own, err := Edit(nil, nil, path, launcher, true, nil)
	if err != nil || !strings.HasPrefix(string(config), "\n[features]\nhooks = true\n") {
		t.Fatal(err, string(config))
	}
	hooks = bytes.Replace(hooks, []byte(`"Stop": [`), []byte(`"Stop": [{"hooks":[{"type":"command","command":"foreign"}]},`), 1)
	_, conf, _, err := Edit(hooks, config, path, launcher, true, own)
	if err != nil || strings.Contains(string(conf), "stop:0:0") || !strings.Contains(string(conf), "stop:1:0") {
		t.Fatal(err, string(conf))
	}
}

func TestMovedHookKeepsForeignTrustAtOldIndex(t *testing.T) {
	const path = "/config/hooks.json"
	const launcher = "/agent-bin/noclip"
	hooks, config, own, err := Edit(nil, nil, path, launcher, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	hooks = bytes.Replace(hooks, []byte(`"Stop": [`), []byte(`"Stop": [{"hooks":[{"type":"command","command":"foreign"}]},`), 1)
	oldHash := trustHash(event{"Stop", "stop", 10}, launcher+" hook codex Stop")
	config = bytes.Replace(config, []byte(oldHash), []byte("sha256:foreign"), 1)
	_, conf, _, err := Edit(hooks, config, path, launcher, true, own)
	if err != nil || !strings.Contains(string(conf), "stop:0:0\"]\ntrusted_hash = \"sha256:foreign") ||
		!strings.Contains(string(conf), "stop:1:0\"]\ntrusted_hash = \""+oldHash) {
		t.Fatal(err, string(conf))
	}
}

func TestLegacyDaemonSettingIsRestoredOnlyOnUninstall(t *testing.T) {
	const path, launcher = "/config/hooks.json", "/agent-bin/noclip"
	prior := json.RawMessage(`{"installed":true,"embedded":true,"daemon":"true"}`)
	original := []byte("daemon_auto_start = false # retained\nmodel = 'user edit'\n")
	hooks, config, state, err := Edit(nil, original, path, launcher, true, prior)
	if err != nil || !bytes.HasPrefix(config, original) || bytes.Contains(state, []byte(`"embedded"`)) {
		t.Fatal(err, string(config), string(state))
	}
	_, restored, _, err := Edit(hooks, config, path, launcher, false, state)
	if err != nil || !bytes.HasPrefix(restored, []byte("daemon_auto_start = true # retained\nmodel = 'user edit'\n")) {
		t.Fatal(err, string(restored))
	}
	_, restored, _, err = Edit(nil, original, path, launcher, false, json.RawMessage(`{"installed":true,"embedded":true}`))
	if err != nil || !bytes.Equal(restored, []byte("# retained\nmodel = 'user edit'\n")) {
		t.Fatal(err, string(restored))
	}
}

func TestForeignHookBytesSurviveInstallAndUninstall(t *testing.T) {
	const foreign = `{ "matcher" : "Bash", "hooks" : [ { "type": "command", "command": "echo a && echo b > /tmp/out", "timeout": 7 } ] }`
	before := []byte(`{"z-first":null,"hooks":{"Stop":[` + foreign + `]},"a-last":true}`)
	const path, launcher = "/config/hooks.json", "/agent-bin/noclip"
	installed, config, state, err := Edit(before, nil, path, launcher, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	removed, _, _, err := Edit(installed, config, path, launcher, false, state)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range [][]byte{installed, removed} {
		first, hooks, last := bytes.Index(file, []byte(`"z-first"`)), bytes.Index(file, []byte(foreign)), bytes.Index(file, []byte(`"a-last"`))
		if first < 0 || hooks <= first || last <= hooks || bytes.Contains(file, []byte(`\u0026`)) {
			t.Fatal(string(file))
		}
	}
}

func TestUninstallEmptyFeaturesParentKeepsSubtable(t *testing.T) {
	const path, launcher = "/config/hooks.json", "/agent-bin/noclip"
	original := []byte("[features.experimental]\nother = true\n")
	hooks, config, own, err := Edit(nil, original, path, launcher, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, removed, _, err := Edit(hooks, config, path, launcher, false, own)
	if err != nil || strings.TrimSpace(string(removed)) != strings.TrimSpace(string(original)) {
		t.Fatalf("uninstall: %v, config %q", err, removed)
	}
}
