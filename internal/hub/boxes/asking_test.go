package boxes

import (
	"bytes"
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// fakeAsked stands for a harness that's asked for its models. In $t it says what it was given, and
// finds its answers: each is a file named by a word of the line that it answers. Its server tells it
// the models before the first answer if "heard" is there, and after it if "later" is.
const fakeAsked = `#!/bin/sh
t='%s'
echo run >>$t/runs
echo $$ >$t/pid
env >$t/env
pwd >$t/folder
(cd "$HOME" && find . -type f && find . -type f -exec cat {} +) >$t/home
echo made >"$HOME/made"
hears() { mkdir -p "$HOME/.codex"; echo '{"additionalModelOptionsAnsweredAt":1,"models":[]}' >"$HOME/%s"; }
[ ! -e $t/heard ] || hears
while read -r line; do
  [ ! -e $t/hangs ] || { setsid sleep 6 & sleep 1000 & echo $! >$t/child; sleep 1000; }
  for a in $t/answer/*; do
    case $line in *"${a##*/}"*)
      id=${line#*\"%s\":\"}
      sed "s|@ID|${id%%%%\"*}|" "$a" ;;
    esac
  done
  [ ! -e $t/later ] || { sleep .2; hears; } &
done
`

type askedHarness struct {
	t          *testing.T
	m          *Manager
	kind       string
	home, said string
}

// newAsked has a harness in a made-up home with a login. It answers a line that has the name with the text.
func newAsked(t *testing.T, kind, login string, answers map[string]string) *askedHarness {
	t.Helper()
	m, _ := manager(t)
	a := &askedHarness{t, m, kind, t.TempDir(), t.TempDir()}
	check(t, os.Mkdir(a.said+"/answer", 0700))
	for name, text := range answers {
		check(t, os.WriteFile(filepath.Join(a.said, "answer", name), []byte(text+"\n"), 0600))
	}
	id := "id"
	if kind == "claude" {
		id = "request_id"
	}
	program := fmt.Sprintf(fakeAsked, a.said, cmp.Or(codecs[kind].askModels.heard[0], "none"), id)
	entry, _ := harness.Lookup(kind)
	for path, text := range map[string]string{filepath.Join(a.home, entry.Command): program, filepath.Join(a.home, entry.LoginFiles[0]): login} {
		check(t, os.MkdirAll(filepath.Dir(path), 0700))
		check(t, os.WriteFile(path, []byte(text), 0700))
	}
	return a
}

func (a *askedHarness) file(name string) string {
	a.t.Helper()
	b, err := os.ReadFile(filepath.Join(a.said, name))
	check(a.t, err)
	return strings.TrimSpace(string(b))
}

func (a *askedHarness) is(what, want string, server bool) {
	a.t.Helper()
	list, asked, err := readOffered(a.t.Context(), a.m.store.DB, a.kind)
	check(a.t, err)
	var all []string
	for _, m := range list {
		all = append(all, m.Value)
	}
	if got := strings.Join(all, " "); got != want || asked != server {
		a.t.Errorf("%s: offers %q, of its server: %v; want %q, %v", what, got, asked, want, server)
	}
}

// tree is every file below a folder, with its bytes and when it was written.
func tree(t *testing.T, root string) (all []string) {
	t.Helper()
	check(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		i, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		all = append(all, fmt.Sprint(path, i.Mode(), i.ModTime(), string(b)))
		return err
	}))
	return all
}

func claudeLists(models ...string) string {
	all := make([]string, len(models))
	for i, m := range models {
		all[i] = `{"value":"` + m + `","displayName":"` + m + `"}`
	}
	return `{"type":"control_response","response":{"subtype":"success","request_id":"@ID","response":{"models":[` + strings.Join(all, ",") + `]}}}`
}

// Each harness is asked in a home of its own, which has the login and nothing else. Claude Code's and
// Codex's has nothing in it that would renew it. Then that home is gone, and the user's is as it was.
func TestAskModels(t *testing.T) {
	t.Setenv("OF_THE_HUB", "made-up-access")
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	for _, x := range []struct {
		kind, login, copied string
		answers             map[string]string
		told, want, env     string
	}{
		{"claude", `{"claudeAiOauth":{"accessToken":"made-up-access","refreshToken":"made-up-renewal","expiresAt":1893456000000}}`,
			`{"claudeAiOauth":{"accessToken":"made-up-access","expiresAt":1893456000000,"refreshToken":""}}`,
			map[string]string{"initialize": claudeLists("big"), "list_models": claudeLists("big", "new")}, "later", "big new", "ENABLE_CLAUDEAI_MCP_SERVERS=false"},
		{"codex", `{"tokens":{"access_token":"made-up-access","refresh_token":"made-up-renewal"}}`,
			`{"tokens":{"access_token":"made-up-access","refresh_token":""}}`,
			map[string]string{"initialize:": `{"id":"@ID","result":{}}`, "list:": `{"id":"@ID","result":` + codexModels + `}`}, "heard", "vast-3 swift-3", "LANG=C.UTF-8"},
		{"agy", `{"token": {"access_token":"made-up-access","refresh_token":"made-up-renewal"}}`,
			`{"token": {"access_token":"made-up-access","refresh_token":"made-up-renewal"}}`,
			map[string]string{"initialize:": `{"jsonrpc":"2.0","id":"@ID","result":{"protocolVersion":1,"agentCapabilities":{}}}`,
				"new:": `{"jsonrpc":"2.0","id":"@ID","result":{"sessionId":"` + thread1 + `","models":{"availableModels":[{"modelId":"deep","name":"Deep"}]}}}`},
			"", "deep", "AGY_CLI_DISABLE_AUTO_UPDATE=true"},
	} {
		t.Run(x.kind, func(t *testing.T) {
			a := newAsked(t, x.kind, x.login, x.answers)
			if x.told != "" {
				check(t, os.WriteFile(filepath.Join(a.said, x.told), nil, 0600))
			}
			check(t, a.m.store.Tx(t.Context(), func(c *sql.Conn) error {
				return saveOffered(t.Context(), c, x.kind, []adapter.Model{{Value: "gone"}}, false)
			}))
			was := tree(t, a.home)
			check(t, a.m.AskModels(a.home, x.kind))
			a.is("asked", x.want, true)
			if now := tree(t, a.home); !slices.Equal(now, was) {
				t.Errorf("the user's home was\n%s\nand is\n%s", was, now)
			}
			a.gone()
			entry, _ := harness.Lookup(x.kind)
			if got, want := a.file("home"), "./"+entry.LoginFiles[0]+"\n"+x.copied; got != want {
				t.Errorf("its home had\n%s\nwant\n%s", got, want)
			}
			env := strings.Split(a.file("env"), "\n")
			folder := a.file("folder")
			if !slices.Contains(env, x.env) || !slices.Contains(env, "HOME="+filepath.Dir(folder)) || filepath.Dir(filepath.Dir(folder)) != askHomes(a.m.runtime) ||
				strings.Contains(strings.Join(env, " "), "OF_THE_HUB") {
				t.Errorf("it ran in %s with %q", folder, env)
			}

			check(t, a.m.AskModels(a.home, x.kind))
			if runs := a.file("runs"); runs != "run" {
				t.Error("asked again at once:", runs)
			}
			v, _ := a.m.lists.Load(x.kind)
			v.(*lastList).at = time.Now().Add(-listHolds)
			check(t, a.m.AskModels(a.home, x.kind))
			if runs := a.file("runs"); runs != "run\nrun" {
				t.Error("asked after five minutes:", runs)
			}
		})
	}
	if got := logged.String(); strings.Contains(got, "made-up") {
		t.Error("the log has", got)
	}
}

// Claude Code and Codex don't say whether their server answered: without its word in the home, what
// they list is built in. So it takes none out, and they're asked again as soon as somebody wants to know.
func TestAskModelsBuiltIn(t *testing.T) {
	was := hearLimit
	hearLimit = 50 * time.Millisecond
	defer func() { hearLimit = was }()
	for kind, x := range map[string]struct {
		answers map[string]string
		want    string
	}{
		"claude": {map[string]string{"initialize": claudeLists("big"), "list_models": claudeLists("never")}, "big late"},
		"codex":  {map[string]string{"initialize:": `{"id":"@ID","result":{}}`, "list:": `{"id":"@ID","result":` + codexModels + `}`}, "vast-3 swift-3 late"},
	} {
		a := newAsked(t, kind, "{", x.answers)
		check(t, a.m.store.Tx(t.Context(), func(c *sql.Conn) error {
			return saveOffered(t.Context(), c, kind, []adapter.Model{{Value: "late"}}, true)
		}))
		for range 2 {
			check(t, a.m.AskModels(a.home, kind))
			a.is("without its server", x.want, false)
		}
		if runs := a.file("runs"); runs != "run\nrun" {
			t.Error(kind, "was asked", runs)
		}
		if got := a.file("home"); got != "" {
			t.Error("a login that isn't whole was copied:", got)
		}
	}
}

// A harness that doesn't answer is ended with all in its process group, and its home goes. Whoever wanted
// its models meanwhile has that answer too, and the next one has it asked again. The same when the
// hub stops. What one that was killed left is gone once the next one has the folder.
func TestAskModelsEnds(t *testing.T) {
	was := askLimit
	defer func() { askLimit = was }()
	a := newAsked(t, "claude", "{}", map[string]string{"initialize": claudeLists("big")})
	check(t, os.WriteFile(a.said+"/hangs", nil, 0600))
	ended := func() {
		t.Helper()
		a.gone()
		for _, name := range []string{"pid", "child"} {
			pid, err := strconv.Atoi(a.file(name))
			check(t, err)
			until(t, "its "+name+" to end", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
		}
	}
	check(t, a.m.store.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "claude", []adapter.Model{{Value: "big"}}, true)
	}))
	askLimit = time.Second
	began := time.Now()
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() {
			if err := a.m.AskModels(a.home, "claude"); err != ErrNotTold {
				t.Error("asked:", err)
			}
		})
	}
	all.Wait()
	if runs := a.file("runs"); runs != "run" {
		t.Error("three that wanted it at once had it run:", runs)
	}
	if took := time.Since(began); took > 4*time.Second { // one that left its group has the output open
		t.Error("it waited", took)
	}
	a.is("no answer", "big", false)
	ended()

	check(t, os.Remove(a.said+"/child"))
	askLimit = time.Minute
	done := make(chan error)
	go func() { done <- a.m.AskModels(a.home, "claude") }()
	until(t, "it to run", func() bool { _, err := os.Stat(a.said + "/child"); return err == nil && a.file("child") != "" })
	if !a.m.Close() {
		t.Error("the hub waited too long")
	}
	if err := <-done; err != ErrNotTold {
		t.Error("asked as the hub stopped:", err)
	}
	ended()
	if err := a.m.AskModels(a.home, "claude"); err != ErrNotOpen {
		t.Error("asked later:", err)
	}

	left := filepath.Join(askHomes(a.m.runtime), "claude-1", ".claude")
	check(t, os.MkdirAll(left, 0700))
	check(t, os.WriteFile(filepath.Join(left, ".credentials.json"), []byte("made-up"), 0600))
	lockRoot(t, a.m.runtime)
	a.gone()
}

// A model-capable harness without a proactive discovery probe returns ErrNoModels.
func TestAskModelsWithoutProbe(t *testing.T) {
	m, _ := manager(t)
	was := codecs["agy"]
	t.Cleanup(func() { codecs["agy"] = was })
	noProbe := was
	noProbe.askModels = nil
	codecs["agy"] = noProbe
	if !report("agy").Models {
		t.Fatal("expected agy to advertise Models=true")
	}
	if err := m.AskModels(t.TempDir(), "agy"); !errors.Is(err, ErrNoModels) {
		t.Fatalf("AskModels without probe = %v, want ErrNoModels", err)
	}
}

// gone says that no home is left.
func (a *askedHarness) gone() {
	a.t.Helper()
	if left, err := os.ReadDir(askHomes(a.m.runtime)); len(left) > 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
		a.t.Error("left are", left, err)
	}
}
