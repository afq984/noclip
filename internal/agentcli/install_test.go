package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

func TestSettingsGolden(t *testing.T) {
	golden := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile("testdata/settings." + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const launcher = "/data/noclip/agent-bin/noclip"
	original, want := golden("foreign"), golden("installed")
	installed, err := editSettings(original, launcher, true, true)
	if err != nil || !bytes.Equal(want, installed) {
		t.Fatalf("%v\n%s", err, installed)
	}
	again, err := editSettings(installed, launcher, true, true)
	if err != nil || !bytes.Equal(again, installed) {
		t.Fatal(err, string(again))
	}
	removed, err := editSettings(installed, launcher, false, false)
	if err != nil || !bytes.Equal(removed, original) {
		t.Fatal(err, string(removed))
	}
}

func TestIntegrationFiles(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "runtime } $ \""))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	t.Setenv("NOCLIP_AGENT_SOCK", "")
	bin := filepath.Join(root, "binary 'example'")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s' \"$1\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "settings.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0640); err != nil {
		t.Fatal(err)
	}
	var diff bytes.Buffer
	run := func(op string, dry bool) {
		t.Helper()
		if err := integrations(t.Context(), op, bin, dry, &diff, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	run("install", true)
	if _, err := os.Stat(agentwire.Launcher()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if !strings.Contains(diff.String(), "asyncRewake") ||
		!strings.Contains(diff.String(), "create "+agentwire.Launcher()+" (mode 0755,") {
		t.Fatal(diff.String())
	}
	run("install", false)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatal(info, err)
	}
	info, err = os.Stat(agentwire.Launcher())
	if err != nil || info.Mode().Perm() != 0755 {
		t.Fatal(info, err)
	}
	out, err := exec.Command(agentwire.Launcher(), "test argument").CombinedOutput()
	if err != nil || string(out) != "test argument" {
		t.Fatal(string(out), err)
	}
	backups, err := filepath.Glob(path + ".noclip-backup-*")
	if err != nil || len(backups) != 1 {
		t.Fatal(backups, err)
	}
	info, err = os.Stat(backups[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	diff.Reset()
	run("install", false)
	if diff.Len() != 0 {
		t.Fatal(diff.String())
	}
	run("uninstall", false)
	if _, err = os.Stat(agentwire.Launcher()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil || string(data) != "{}\n" {
		t.Fatal(string(data), err)
	}
}

func TestClaudeWakeTimeoutUpgrade(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	path := filepath.Join(root, "settings.json")
	recordPath := filepath.Join(root, "data", "noclip", "integrations.json")
	run := func(op string) string {
		t.Helper()
		var out bytes.Buffer
		if err := integrations(t.Context(), op, "/bin/true", false, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	run("install")
	current := read(path)
	old := bytes.ReplaceAll(current, []byte(`"timeout": 2000000`), []byte(`"timeout": 86400`))
	if bytes.Equal(old, current) {
		t.Fatal("installer omitted the long wake timeout")
	}
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	if got := run("status"); !strings.Contains(got, path+": modified") {
		t.Fatalf("timeout drift: %s", got)
	}
	var saved manifest
	if err := json.Unmarshal(read(recordPath), &saved); err != nil {
		t.Fatal(err)
	}
	record := saved.file(path)
	record.After = sum(old)
	saved.setFile(record)
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if got := run("status"); !strings.Contains(got, path+": stale") {
		t.Fatalf("old install: %s", got)
	}
	run("install")
	if got := run("status"); !strings.Contains(got, path+": current") || !bytes.Equal(read(path), current) {
		t.Fatalf("upgraded install: %s", got)
	}
}

func integrationFixture(t *testing.T, version string) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "runtime"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	t.Setenv("PATH", root)
	if err := os.WriteFile(filepath.Join(root, "claude"), []byte("#!/bin/sh\nprintf '%s\\n' '"+version+" (Claude Code)'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestForeignHandlerBytesAndCorruptManifest(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	path := filepath.Join(root, "settings.json")
	foreign := "{ \"type\" : \"command\", \"command\" : \"echo & < >  \" }"
	original := []byte(" { \"hooks\": {\"Stop\":[{\"hooks\":[" + foreign + "]}],\"PreToolUse\":[]}}  \n\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(op string) {
		t.Helper()
		if err := integrations(t.Context(), op, "/bin/true", false, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	run("install")
	if !bytes.Contains(read(), []byte(foreign)) {
		t.Fatalf("foreign handler changed: %s", read())
	}
	run("uninstall")
	if !bytes.Equal(read(), original) {
		t.Fatalf("round trip changed bytes: %q", read())
	}
	run("install")
	manifest := filepath.Join(root, "data", "noclip", "integrations.json")
	if err := os.WriteFile(manifest, []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := integrations(t.Context(), "uninstall", "", false, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), agentwire.Launcher()) {
		t.Fatalf("expected refusal with a launcher and a corrupt manifest: %v", err)
	}
	if err := os.Remove(agentwire.Launcher()); err != nil {
		t.Fatal(err)
	}
	run("uninstall")
	data := read()
	if !bytes.Contains(data, []byte(foreign)) || bytes.Contains(data, []byte("asyncRewake")) {
		t.Fatal(string(data))
	}
}

type writeCallback func()

func (fn writeCallback) Write(b []byte) (int, error) { fn(); return len(b), nil }

func TestInstallerRejectsConcurrentSettingsEdit(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	path := filepath.Join(root, "settings.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	edited := []byte("{\"theme\":\"changed concurrently\"}\n")
	diff := writeCallback(func() {
		if err := os.WriteFile(path, edited, 0600); err != nil {
			t.Fatal(err)
		}
	})
	err := integrations(t.Context(), "install", "/bin/true", false, diff, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "changed during integration update") {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, edited) {
		t.Fatal(string(data), err)
	}
	if _, err = os.Stat(agentwire.Launcher()); !os.IsNotExist(err) {
		t.Fatal(err)
	}

	dir := filepath.Dir(filepath.Dir(agentwire.Launcher()))
	lock, err := lockIntegrations(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	if err = integrations(ctx, "install", "/bin/true", false, io.Discard, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestIntegrationVersionWarningAndStatus(t *testing.T) {
	root := integrationFixture(t, "3.0.0")
	var out, warnings bytes.Buffer
	for _, op := range []string{"install", "status"} {
		out.Reset()
		warnings.Reset()
		if err := integrations(t.Context(), op, "/bin/true", false, &out, &warnings); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(warnings.String(), "warning: Claude Code 3.0.0") {
			t.Fatal(warnings.String())
		}
		if data, err := os.ReadFile(filepath.Join(root, "settings.json")); err != nil || bytes.Contains(data, []byte("--wake")) {
			t.Fatal(string(data), err)
		}
		if strings.Contains(out.String(), "claude-mcp.json") {
			t.Fatal(out.String())
		}
	}
}

func TestInstallerLeavesHubBinaryInBin(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	bin := filepath.Join(root, "data", "noclip", "bin", "hub")
	executable := []byte("\x7fELF\x00fixture binary")
	writeIntegrationFixture(t, bin, executable, 0755)

	for _, op := range []string{"install", "uninstall"} {
		if err := integrations(t.Context(), op, bin, false, io.Discard, io.Discard); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		actual, err := os.ReadFile(bin)
		if err != nil || !bytes.Equal(actual, executable) {
			t.Fatalf("%s changed the executable: %q, %v", op, actual, err)
		}
	}
}

func TestInstallerRefusesForeignArtifacts(t *testing.T) {
	for _, artifact := range []string{"launcher", "mcp"} {
		for _, op := range []string{"install", "uninstall"} {
			t.Run(artifact+"/"+op, func(t *testing.T) {
				root := integrationFixture(t, claudeVersion)
				settings := filepath.Join(root, "settings.json")
				original := []byte("{\"theme\":\"dark\"}\n")
				writeIntegrationFixture(t, settings, original, 0600)
				path := agentwire.Launcher()
				if artifact == "mcp" {
					path = filepath.Join(root, "data", "noclip", "claude-mcp.json")
				}
				foreign := []byte("\x7fELF\x00foreign file")
				writeIntegrationFixture(t, path, foreign, 0755)
				err := integrations(t.Context(), op, "/bin/true", false, io.Discard, io.Discard)
				if err == nil || !strings.Contains(err.Error(), path) {
					t.Fatalf("expected refusal naming %s: %v", path, err)
				}
				for path, want := range map[string][]byte{path: foreign, settings: original} {
					got, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(got, want) {
						t.Fatalf("%s changed: %q, %v", path, got, err)
					}
				}
				dir := filepath.Join(root, "data", "noclip")
				for _, name := range []string{"integrations.json", "integrations.lock"} {
					if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
						t.Fatalf("unexpected %s: %v", name, err)
					}
				}
			})
		}
	}
}

func writeIntegrationFixture(t *testing.T, path string, contents []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, mode); err != nil {
		t.Fatal(err)
	}
}

func TestInstallerRefusesLauncherAsBinary(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	launcher := agentwire.Launcher()
	check := func(bin string) {
		t.Helper()
		err := integrations(t.Context(), "install", bin, false, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "resolves to the launcher at "+launcher) {
			t.Fatalf("expected self-exec refusal: %v", err)
		}
	}
	check(launcher)
	writeIntegrationFixture(t, launcher, []byte("#!/bin/sh\nexit 0\n"), 0755)
	alias := filepath.Join(root, "launcher-alias")
	if err := os.Symlink(launcher, alias); err != nil {
		t.Fatal(err)
	}
	check(alias)
	if _, err := os.Stat(filepath.Join(root, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("self-exec refusal changed settings: %v", err)
	}
}

func TestInstallerRefusesRunningLauncher(t *testing.T) {
	const child = "NOCLIP_TEST_RUNNING_LAUNCHER"
	if os.Getenv(child) == "1" {
		err := integrations(t.Context(), "install", "/bin/true", true, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "resolves to the launcher at "+agentwire.Launcher()) {
			t.Fatalf("expected refusal for the running launcher: %v", err)
		}
		return
	}
	root := integrationFixture(t, claudeVersion)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	writeIntegrationFixture(t, agentwire.Launcher(), data, 0700)
	alias := filepath.Join(root, "launcher-alias")
	if err := os.Symlink(agentwire.Launcher(), alias); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(alias, "-test.run=^TestInstallerRefusesRunningLauncher$")
	cmd.Env = append(os.Environ(), child+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher process: %v\n%s", err, out)
	}
}

func TestLauncherGuardsRetargetedBinary(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	bin := filepath.Join(root, "binary")
	if err := os.Symlink("/bin/true", bin); err != nil {
		t.Fatal(err)
	}
	if err := integrations(t.Context(), "install", bin, false, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(agentwire.Launcher(), bin); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, agentwire.Launcher(), "whoami").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "points to itself") {
		t.Fatalf("expected immediate launcher refusal: %v, %q", err, out)
	}
	if out, err = exec.CommandContext(ctx, agentwire.Launcher(), "hook", "claude", "Stop", "--wake").CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("hook did not fail open: %v, %q", err, out)
	}
}

func TestInstallerRefusesChangedOwnedLauncher(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	if err := integrations(t.Context(), "install", "/bin/true", false, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	launcher := agentwire.Launcher()
	writeIntegrationFixture(t, launcher, []byte("changed after install"), 0755)
	snapshot := func() map[string][]byte {
		t.Helper()
		files := make(map[string][]byte)
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			files[path], err = os.ReadFile(path)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := snapshot()
	for _, op := range []string{"install", "uninstall"} {
		for _, dryRun := range []bool{false, true} {
			err := integrations(t.Context(), op, "/bin/true", dryRun, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), launcher) {
				t.Fatalf("%s dry=%t changed launcher: %v", op, dryRun, err)
			}
			after := snapshot()
			if len(after) != len(before) {
				t.Fatalf("unexpected files after %s: %v", op, after)
			}
			for path, data := range before {
				if !bytes.Equal(data, after[path]) {
					t.Fatalf("%s changed %s", op, path)
				}
			}
		}
	}
}

func TestIntegrationDryRunPreviewsCreatesAndRemovals(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	launcher := agentwire.Launcher()
	settings := filepath.Join(root, "settings.json")
	dir := filepath.Join(root, "data", "noclip")
	manifest := filepath.Join(dir, "integrations.json")
	var output bytes.Buffer
	if code := Integrations(t.Context(), []string{"install", "--claude", "--bin", "/bin/true", "--dry-run"}, &output, io.Discard); code != 0 {
		t.Fatalf("install preview exit %d", code)
	}
	for _, path := range []string{settings, launcher, manifest, filepath.Join(dir, "integrations.lock")} {
		if !strings.Contains(output.String(), "create "+path+" (mode ") {
			t.Fatalf("missing creation of %s in %s", path, output.String())
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("dry run wrote %s: %v", path, err)
		}
	}

	if err := integrations(t.Context(), "install", "/bin/true", false, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if code := Integrations(t.Context(), []string{"uninstall", "--claude", "--dry-run"}, &output, io.Discard); code != 0 {
		t.Fatalf("uninstall preview exit %d", code)
	}
	for _, text := range []string{"remove " + launcher + " (mode 0755,", "--- " + settings + "\n+++ /dev/null", "--- " + manifest + "\n+++ /dev/null", launcher + ".noclip-backup-"} {
		if !strings.Contains(output.String(), text) {
			t.Fatalf("missing %q in %s", text, output.String())
		}
	}
	for _, path := range []string{settings, launcher, manifest} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("dry run removed %s: %v", path, err)
		}
	}
}

func TestInstallerMigratesRecordedLegacyHooks(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	dir := filepath.Join(root, "data", "noclip")
	legacy := filepath.Join(dir, "bin", "hub")
	bin := []byte("\x7fELF\x00replacement executable")
	writeIntegrationFixture(t, legacy, bin, 0755)
	settings := filepath.Join(root, "settings.json")
	oldSettings, err := editSettings([]byte("{}\n"), legacy, true, true)
	if err != nil {
		t.Fatal(err)
	}
	writeIntegrationFixture(t, settings, oldSettings, 0600)
	m, err := json.Marshal(manifest{Files: []fileRecord{
		{Path: settings, After: sum(oldSettings)},
		{Path: legacy, After: sum([]byte("#!/bin/sh\nexec '/bin/true' \"$@\"\n"))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeIntegrationFixture(t, filepath.Join(dir, "integrations.json"), m, 0600)
	if err = integrations(t.Context(), "install", legacy, false, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(settings)
	if err != nil || bytes.Count(got, []byte(agentwire.Launcher())) != 7 || bytes.Contains(got, []byte(legacy)) {
		t.Fatalf("legacy hooks did not migrate: %s, %v", got, err)
	}
	if actual, err := os.ReadFile(legacy); err != nil || !bytes.Equal(actual, bin) {
		t.Fatalf("legacy location changed: %q, %v", actual, err)
	}
}

func TestInstallPreviewSummarizesBinaryRemoval(t *testing.T) {
	root := integrationFixture(t, claudeVersion)
	dir := filepath.Join(root, "data", "noclip")
	mcp := filepath.Join(dir, "claude-mcp.json")
	fixture := []byte("\x7fELF\x00binary fixture")
	writeIntegrationFixture(t, mcp, fixture, 0600)
	data, err := json.Marshal(manifest{Files: []fileRecord{{Path: mcp, After: sum(fixture)}}})
	if err != nil {
		t.Fatal(err)
	}
	writeIntegrationFixture(t, filepath.Join(dir, "integrations.json"), data, 0600)
	var output bytes.Buffer
	if err := integrations(t.Context(), "install", "/bin/true", true, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "remove "+mcp+" (mode 0600, 19 bytes)") || bytes.Contains(output.Bytes(), fixture) {
		t.Fatal(output.String())
	}
	if got, err := os.ReadFile(mcp); err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("dry run changed the file: %q, %v", got, err)
	}
}

func TestAgyHookEditing(t *testing.T) {
	const launcher = "/data/noclip/agent-bin/noclip"
	const foreign = `{"Stop": [ {"command": "preserve \\t spacing"} ]}`
	original := []byte("\xef\xbb\xbf{\"other\":" + foreign + "}\n")
	data, err := editAgyHooks(original, launcher, true)
	if err != nil || !json.Valid(data) || !bytes.Contains(data, []byte(foreign)) {
		t.Fatalf("install: %s, %v", data, err)
	}
	var hooks map[string]map[string][]struct {
		Command string
		Timeout int
	}
	if err := json.Unmarshal(data, &hooks); err != nil {
		t.Fatal(err)
	}
	for event, timeout := range map[string]int{"SessionStart": 5, "PreInvocation": 2, "Stop": 10} {
		got := hooks["noclip"][event]
		if len(got) != 1 || got[0].Command != launcher+" hook agy "+event || got[0].Timeout != timeout {
			t.Fatal(event, got)
		}
	}
	again, err := editAgyHooks(data, launcher, true)
	if err != nil || !bytes.Equal(data, again) {
		t.Fatalf("reinstall: %s, %v", again, err)
	}
	removed, err := editAgyHooks(data, launcher, false)
	if err != nil || bytes.Contains(removed, []byte("\"noclip\"")) || !bytes.Contains(removed, []byte(foreign)) {
		t.Fatalf("uninstall: %s, %v", removed, err)
	}
	data, err = editAgyHooks(nil, launcher, true)
	if err != nil {
		t.Fatal(err)
	}
	if removed, err = editAgyHooks(data, launcher, false); err != nil || removed != nil {
		t.Fatalf("ours alone: %s, %v", removed, err)
	}
}

func TestAgyInstallation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "runtime"))
	t.Setenv("NOCLIP_AGENT_SOCK", "")
	t.Setenv("PATH", root)
	if err := os.WriteFile(filepath.Join(root, "agy"), []byte("#!/bin/sh\nprintf '1.5.14\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) (string, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		if rc := Integrations(t.Context(), args, &out, &stderr); rc != want {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, rc, out.String(), stderr.String())
		}
		return out.String(), stderr.String()
	}
	path := filepath.Join(root, ".gemini", "config", "hooks.json")
	if out, _ := run(0, "status", "--agy"); !strings.Contains(out, path+": absent") {
		t.Fatal(out)
	}
	original := []byte("\xef\xbb\xbf{\"unrelated\":{\"enabled\":true}}\n")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	run(0, "install", "--agy")
	if out, warning := run(0, "status", "--agy"); !strings.Contains(out, path+": current") || !strings.Contains(warning, "expected 1.5.13") {
		t.Fatal(out, warning)
	}
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append(installed, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if out, _ := run(0, "status", "--agy"); !strings.Contains(out, path+": modified") {
		t.Fatal(out)
	}
	if err = os.WriteFile(path, installed, 0600); err != nil {
		t.Fatal(err)
	}
	run(0, "uninstall", "--agy")
	if restored, err := os.ReadFile(path); err != nil || !bytes.Equal(restored, original) {
		t.Fatal(string(restored), err)
	}
	if err := os.Rename(filepath.Join(root, "agy"), filepath.Join(root, "antigravity")); err != nil {
		t.Fatal(err)
	}
	run(0, "install")
	if out, _ := run(0, "status"); !strings.Contains(out, "agy: 1.5.14 (expected 1.5.13)") ||
		!strings.Contains(out, path+": current") {
		t.Fatal(out)
	}
	run(0, "uninstall")
	for _, tc := range []struct{ name, original string }{
		{"empty object", "{}\n"},
		{"BOM empty object", "\xef\xbb\xbf{}\n"},
		{"user noclip key", `{"noclip":{"user":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.original), 0600); err != nil {
				t.Fatal(err)
			}
			run(0, "install", "--agy")
			run(0, "uninstall", "--agy")
			restored, err := os.ReadFile(path)
			if err != nil || string(restored) != tc.original {
				t.Fatalf("restored %q: %v", restored, err)
			}
		})
	}
	for _, disallowed := range []string{"path with spaces", "path+plus", "path%percent", "路", "with\nnewline"} {
		t.Setenv("XDG_DATA_HOME", filepath.Join(root, disallowed))
		if _, warning := run(2, "install", "--agy"); !strings.Contains(warning, "bad_path") {
			t.Fatal(warning)
		}
	}
}
