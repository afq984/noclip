package boxes

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/testbin"
)

// An agent starts and resumes without Codex's suggestions if the Codex where it runs can turn them
// off. One that can't, or doesn't say, starts all the same. Each Codex is asked once.
func TestCodexWithoutSuggest(t *testing.T) {
	for _, where := range []string{"host", "box"} {
		t.Run(where, func(t *testing.T) {
			withCodex(t)
			var f *fleet
			id := launch.HostID
			if where == "host" {
				f = hostFleet(t)
			} else {
				f = newFleet(t, 1)
				id = f.ids[0]
			}
			check(t, f.m.SetRunning(t.Context(), id, f.s, true))
			r := f.opened(t, id)
			command, log := filepath.Join(f.s.Home, ".local/bin/codex"), filepath.Join(t.TempDir(), "asked")
			put := func(says string) { // what it says when it's asked
				t.Helper()
				script := strings.Replace(fakeCodex, "#!/bin/sh\n", "#!/bin/sh\nif [ \"$1\" = --disable ]; then echo >>"+log+"; "+says+"; fi\n", 1)
				check(t, os.WriteFile(command+".new", []byte(script), 0700))
				check(t, os.Rename(command+".new", command))
			}
			agents := 0
			// runs starts an agent and resumes it. By then Codex was asked so often.
			runs := func(what string, off bool, asked ...int64) {
				t.Helper()
				agents++
				name, thread := fmt.Sprint("x", agents), fmt.Sprintf("00000000-0000-4000-8000-%012d", agents)
				i := codexIntent(t, name, map[string]string{"thread": thread})
				args := filepath.Join(i.Requested.Folder, "args")
				s, err := r.startCodex(t.Context(), i, messaging{}, startIn{})
				for n, when := range []string{"new", "resumed"} {
					check(t, err)
					f.m.Wake(id)
					f.ready(t, id, name)
					got, err := os.ReadFile(args)
					check(t, err)
					want := "app-server --stdio "
					if off {
						want += "--disable tool_suggest "
					}
					if !strings.HasPrefix(string(got), want+"-c projects") {
						t.Errorf("%s, %s: runs with %q", what, when, got)
					}
					size := int64(0) // each time is an empty line
					if info, err := os.Stat(log); err == nil {
						size = info.Size()
					}
					if size != asked[n] {
						t.Errorf("%s, %s: Codex was asked %d times, want %d", what, when, size, asked[n])
					}
					if n == 0 {
						check(t, os.Remove(args))
						f.stopAgent(t, id, name)
						f.ended(t, id, name)
						_, err = r.startCodex(t.Context(), resumeIntent(start{startKey: s.startKey, startIntent: i, Session: thread}, "more"+name, ""), messaging{}, startIn{})
						check(t, err)
					}
				}
			}
			put("exit 0")
			runs("one that can", true, 1, 1)
			runs("the same one", true, 1, 1)
			put("exit 1")
			runs("one that can't", false, 2, 2)
			put("exit 0")
			runs("one that can again", true, 3, 3)
			put("kill -9 $$")
			runs("one that doesn't say", false, 4, 5)
			if where == "box" {
				put("exit 0")
				ops := filepath.Join(t.TempDir(), "ops")
				check(t, os.WriteFile(ops, []byte("#!/bin/sh\nread -r q\ncase $q in *withoutSuggest*) echo '{\"Failed\":\"not one of this program'\"'\"'s\"}'; exit;; esac\n"+
					"printf '%s\\n' \"$q\" | "+testbin.RequireBinary(t, "NOCLIP_OPS_BIN")+"\n"), 0700))
				opsAre(t, ops)
				runs("a box that can't ask", false, 5, 5)
			}
		})
	}
}

// Codex runs no turn to list its models, so it isn't told of a feature there.
func TestCodexAskModelsSuggest(t *testing.T) {
	cmd, _, err := codexAskModels().begin("/home/u", "/work")
	check(t, err)
	if got := strings.Join(cmd.Args, " "); got != "/home/u/.local/bin/codex app-server --stdio" {
		t.Errorf("asks with %q", got)
	}
}
