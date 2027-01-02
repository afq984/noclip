package boxes

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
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

// A Codex that hangs when it's asked doesn't take the time that its start has, and is gone by then.
// A start with too little time doesn't ask.
func TestCodexSuggestHangs(t *testing.T) {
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
			pid := hangingCodex(t, f.s.Home)
			i := codexIntent(t, "x", map[string]string{"thread": thread1})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second) // no more than Codex gets by itself
			defer cancel()
			s, err := r.startCodex(ctx, i, messaging{}, startIn{})
			if err != nil || s.Outcome != "started" {
				t.Fatalf("%+v, %v", s, err)
			}
			f.m.Wake(id)
			f.ready(t, id, "x")
			if args, err := os.ReadFile(filepath.Join(i.Requested.Folder, "args")); err != nil || strings.Contains(string(args), "--disable") {
				t.Errorf("runs with %q, %v", args, err)
			}
			gone(t, pid)

			check(t, os.Remove(pid))
			ctx, cancel = context.WithTimeout(t.Context(), suggestRoom-time.Millisecond)
			defer cancel()
			if r.withoutSuggest(ctx, r.place()) || ctx.Err() != nil {
				t.Error("turned off without an answer:", ctx.Err())
			}
			if _, err := os.Stat(pid); !os.IsNotExist(err) {
				t.Error("asked though the start has little time:", err)
			}
		})
	}
}

// Nothing is left of a Codex that was asked when noclip-ops is killed, even alone.
func TestCodexSuggestKilled(t *testing.T) {
	home := t.TempDir()
	check(t, os.MkdirAll(filepath.Join(home, ".local/bin"), 0700))
	pid := hangingCodex(t, home)
	cmd := exec.Command(testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	cmd.Env = []string{"TMPDIR=" + t.TempDir()}
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"Name":%q,"Home":%q,"Q":{}}`+"\n", codex.WithoutSuggest.Name, home))
	check(t, cmd.Start())
	defer cmd.Wait()
	defer cmd.Process.Kill()
	until(t, "Codex to be asked", func() bool { text, _ := os.ReadFile(pid); return len(text) > 0 })
	check(t, cmd.Process.Kill())
	gone(t, pid)
}

// hangingCodex never answers when it's asked for its features, and leaves its process ID in a file.
func hangingCodex(t *testing.T, home string) (pid string) {
	t.Helper()
	pid = filepath.Join(t.TempDir(), "pid")
	script := strings.Replace(fakeCodex, "#!/bin/sh\n", "#!/bin/sh\nif [ \"$1\" = --disable ]; then echo $$ >"+pid+"; exec sleep 300; fi\n", 1)
	command := filepath.Join(home, ".local/bin/codex")
	check(t, os.WriteFile(command+".new", []byte(script), 0700))
	check(t, os.Rename(command+".new", command))
	return pid
}

// gone waits for the process whose ID is in the file to end.
func gone(t *testing.T, file string) {
	t.Helper()
	text, err := os.ReadFile(file)
	check(t, err)
	id, err := strconv.Atoi(strings.TrimSpace(string(text)))
	check(t, err)
	until(t, "the Codex that was asked to end", func() bool { return syscall.Kill(id, 0) == syscall.ESRCH })
}

// Codex runs no turn to list its models, so it isn't told of a feature there.
func TestCodexAskModelsSuggest(t *testing.T) {
	cmd, _, err := codexAskModels().begin("/home/u", "/work")
	check(t, err)
	if got := strings.Join(cmd.Args, " "); got != "/home/u/.local/bin/codex app-server --stdio" {
		t.Errorf("asks with %q", got)
	}
}
