package boxes

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// An agent started in an open box, with the real box program and a stand-in for
// the CLI. A repeat is the same agent, and a refusal saves nothing.
func TestStartAgent(t *testing.T) {
	f := newFleet(t, 1)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexec /bin/cat >/dev/null\n"), 0700))
	q := creation()
	q.Key, q.Harnesses = "Claude-1", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	f.ids = append(f.ids, made.ID)
	ask := AgentStart{Device: "dev_phone", Key: "one", Box: made.ID, Harness: "claude", Name: "Fix the build"}
	start := func(q AgentStart) (StartedAgent, error) { return f.m.StartAgent(t.Context(), f.s, q) }
	saved := func() (n int) {
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_drivers").Scan(&n))
		return n
	}
	refuses := func(want error, change func(*AgentStart)) {
		t.Helper()
		other, before := ask, saved()
		other.Key = "refused"
		change(&other)
		if got, err := start(other); !errors.Is(err, want) || got != (StartedAgent{}) || saved() != before {
			t.Fatal(got, err, saved()-before)
		}
	}
	refuses(ErrNotOpen, func(*AgentStart) {}) // the box is stopped
	check(t, f.m.SetRunning(t.Context(), made.ID, f.s, true))
	f.opened(t, made.ID)

	refuses(ErrNotOffered, func(q *AgentStart) { q.Harness = "codex" })
	refuses(ErrNotOffered, func(q *AgentStart) { q.Mode = "default" }) // Claude Code's own, which asks
	refuses(ErrNotOffered, func(q *AgentStart) { q.Model = "another" })
	for _, outside := range []string{"/srv", "/home", "/run/x"} {
		refuses(ErrFolder, func(q *AgentStart) { q.Folder = outside })
	}

	// An agent that starts one doesn't come through the app's API.
	hidden, before := ask, saved()
	hidden.Key, hidden.Name = "hidden", "a\u202eb"
	if got, err := start(hidden); err == nil || got != (StartedAgent{}) || saved() != before {
		t.Fatal(got, err, saved()-before)
	}

	var same [4]StartedAgent
	var calls sync.WaitGroup
	for i := range same {
		calls.Go(func() {
			got, err := start(ask)
			if err != nil {
				t.Error(err)
			}
			same[i] = got
		})
	}
	calls.Wait()
	first := same[0]
	if first.Agent == "" || first.Run == "" || same != [4]StartedAgent{first, first, first, first} || saved() != 1 {
		t.Fatal(same, saved())
	}
	agents, bad, err := Agents(t.Context(), f.db, made.ID, untold)
	check(t, errors.Join(bad, err))
	if a := agents[0]; a.Term != first.Agent || a.Driver.Run != first.Run || a.Cwd != "~" || a.Driver.State != "initializing" ||
		a.Name != "Fix the build" || a.StartedBy != "" {
		t.Fatal(a, *a.Driver)
	}
	// The record says who started it, and only an agent is named.
	_, err = f.db.DB.Exec("UPDATE box_starts SET starter='a-other' WHERE job=?", first.Run)
	check(t, err)
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if by := agents[0].StartedBy; by != "a-other" {
		t.Fatal(by)
	}
	changed := ask
	changed.Name = "Another"
	if _, err := start(changed); !errors.Is(err, ErrKeyReused) {
		t.Fatal(err)
	}
	changed = ask
	changed.Folder = "work"
	if _, err := start(changed); !errors.Is(err, ErrKeyReused) {
		t.Fatal(err)
	}

	// A later agent sorts after an earlier one, also in a folder under the home.
	changed.Key, changed.Mode, changed.Model = "two", "bypassPermissions", "default"
	changed.Name = "" // none given, none made up
	check(t, os.Mkdir(filepath.Join(f.s.Home, "work"), 0700))
	second, err := start(changed)
	check(t, err)
	if strings.Compare(second.Agent, first.Agent) <= 0 || saved() != 2 {
		t.Fatal(first.Agent, second.Agent)
	}
	// A folder the box doesn't have is a failed agent, which a repeat gives again.
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if agents[1].Name != "" {
		t.Fatal(agents[1].Name)
	}
	gone := ask
	gone.Key, gone.Folder = "three", "/tmp/noclip-no-such-folder"
	failed, err := start(gone)
	check(t, err)
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if a := agents[2]; a.Term != failed.Agent || a.Driver.State != "failed" {
		t.Fatal(a, *a.Driver)
	}

	// ~ is the box's home, also beside a folder really named ~.
	check(t, os.MkdirAll(filepath.Join(f.s.Home, "~", "work"), 0700))
	for asked, want := range map[string]string{"~": f.s.Home, "~/work": filepath.Join(f.s.Home, "work")} {
		home := ask
		home.Key, home.Folder = "home "+asked, asked
		made, err := start(home)
		check(t, err)
		var folder string
		check(t, f.db.DB.QueryRow("SELECT folder FROM box_starts WHERE job=?", made.Run).Scan(&folder))
		if folder != want {
			t.Errorf("%s started in %s, not %s", asked, folder, want)
		}
	}

	// What is saved is answered whatever the box does now.
	check(t, f.m.SetRunning(t.Context(), made.ID, f.s, false))
	if got, err := start(ask); err != nil || got != first {
		t.Fatal(got, err)
	}
	refuses(ErrNotOpen, func(*AgentStart) {})
	// Only records that answer can say that nothing is saved.
	_, err = f.db.DB.Exec("ALTER TABLE box_starts RENAME TO gone")
	check(t, err)
	if _, err := start(ask); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}

// IDs begin with the time, and follow the newest even when the clock went back.
func TestAgentID(t *testing.T) {
	now := time.UnixMilli(0x1234)
	first := agentID("", now)
	later := agentID(first, now.Add(-time.Minute))
	if !strings.HasPrefix(first, "a-000000001234-") || !strings.HasPrefix(later, "a-000000001235-") ||
		!addressable(first) || !strings.HasPrefix(agentID("a", now), "a-000000001234-") {
		t.Fatal(first, later)
	}
}

// A box has the user's home, its own /tmp and the system folders.
func TestMounted(t *testing.T) {
	for folder, want := range map[string]bool{
		"/": true, "work": true, "a/b": true, "/home/u": true, "/home/u/work": true, "/tmp": true, "/tmp/x": true,
		"/usr/share": true, "/etc": true,
		"/home": false, "/home/u-other": false, "/srv": false, "/run/x": false, "/tmpx": false, "/var/tmp": false, "../v": false,
	} {
		if got := mounted("/home/u", folder); got != want {
			t.Error(folder, got)
		}
	}
}
