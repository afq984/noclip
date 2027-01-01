package boxes

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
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
	// Only the app's start in ~/work has it made, and only one that's saved.
	var worked []string
	f.s.MakeWork = func(id string) error { worked = append(worked, id); return errors.New("full") }
	refuses(ErrNotOpen, func(q *AgentStart) { q.Folder = "work" }) // the box is stopped
	check(t, f.m.SetRunning(t.Context(), made.ID, f.s, true))
	f.opened(t, made.ID)

	refuses(ErrNotOffered, func(q *AgentStart) { q.Harness = "codex" })
	refuses(ErrNotOffered, func(q *AgentStart) { q.Mode = "default" }) // Claude Code's own, which asks
	refuses(ErrNotOffered, func(q *AgentStart) { q.Effort, q.Folder = "another", "work" })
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
	changed.Key, changed.Mode = "two", "bypassPermissions"
	changed.Name = "" // none given, none made up
	if len(worked) != 0 {
		t.Fatal(worked)
	}
	f.s.MakeWork = func(id string) error {
		worked = append(worked, id)
		return os.Mkdir(filepath.Join(f.s.Home, "work"), 0700)
	}
	second, err := start(changed)
	check(t, err)
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if a := agents[1]; a.Driver.State == "failed" || !slices.Equal(worked, []string{made.ID}) {
		t.Fatal(*a.Driver, worked)
	}
	if strings.Compare(second.Agent, first.Agent) <= 0 || saved() != 2 {
		t.Fatal(first.Agent, second.Agent)
	}
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if agents[1].Name != "" {
		t.Fatal(agents[1].Name)
	}
	// A folder the box doesn't have is named, and no agent is saved.
	file, shut := filepath.Join(f.s.Home, "file"), filepath.Join(f.s.Home, "shut")
	check(t, os.WriteFile(file, nil, 0600))
	check(t, os.Mkdir(shut, 0))
	for folder, want := range map[string]FolderError{
		"a/b":                        {Why: "missing", Folder: "~/a/b"},
		"~/a":                        {Why: "missing", Folder: "~/a"},
		"/tmp/noclip-no-such-folder": {Why: "missing", Folder: "/tmp/noclip-no-such-folder"},
		"file":                       {Why: "not_folder", Folder: "~/file"},
		shut:                         {Why: "no_access", Folder: "~/shut"},
	} {
		refuses(ErrFolder, func(q *AgentStart) { q.Folder = folder })
		other := ask
		other.Key, other.Folder = "gone", folder
		if _, err := start(other); err == nil || err.(*FolderError) == nil || *err.(*FolderError) != want {
			t.Errorf("%s: %v", folder, err)
		}
	}
	// A start that fails is a failed agent, which a repeat gives again.
	check(t, os.Rename(cli, cli+".away"))
	gone := ask
	gone.Key = "three"
	failed, err := start(gone)
	check(t, err)
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if a := agents[2]; a.Term != failed.Agent || a.Driver.State != "failed" {
		t.Fatal(a, *a.Driver)
	}
	if got, err := start(gone); err != nil || got != failed {
		t.Fatal(got, err)
	}
	check(t, os.Rename(cli+".away", cli))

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

	// A repeat has it made no second time, nor does an agent that starts another.
	if got, err := start(changed); err != nil || got != second {
		t.Fatal(got, err)
	}
	byAgent := changed
	byAgent.Key, byAgent.asked = "asked", &asked{}
	start(byAgent)
	if len(worked) != 1 {
		t.Fatal(worked)
	}
	// Where it can't be made, the start fails.
	check(t, os.RemoveAll(filepath.Join(f.s.Home, "work")))
	f.s.MakeWork = func(string) error { return errors.New("full") }
	changed.Key = "full"
	failed, err = start(changed)
	check(t, err)
	agents, _, err = Agents(t.Context(), f.db, made.ID, untold)
	check(t, err)
	if a := agents[len(agents)-1]; a.Term != failed.Agent || a.Driver.State != "failed" {
		t.Fatal(a, *a.Driver)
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

// A first message is saved with its start, as admission saves a held one, or
// neither is.
func TestStartAgentWithMessage(t *testing.T) {
	f := newFleet(t, 1)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexec /bin/cat >/dev/null\n"), 0700))
	q := creation()
	q.Key, q.Harnesses = "Claude-1", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	f.ids = append(f.ids, made.ID)
	check(t, f.m.SetRunning(t.Context(), made.ID, f.s, true))
	f.opened(t, made.ID)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := f.db.DB.Exec(query, args...)
		check(t, err)
	}
	exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_phone','d',x'00','a',1,1)`)
	rid := func(c string) string { return "b" + strings.Repeat(c, 64) }
	ask := AgentStart{Device: "dev_phone", Key: "one", Box: made.ID, Harness: "claude", Message: StartMessage{RID: rid("1"), Text: "fix the test"}}
	start := func(q AgentStart) (StartedAgent, error) { return f.m.StartAgent(t.Context(), f.s, q) }
	saved := func() (got [3]int) {
		for i, table := range []string{"box_drivers", "box_sends", "box_requests WHERE kind='message'"} {
			got[i] = count(t, f.db, table)
		}
		return got
	}
	refuses := func(want error, change func(*AgentStart)) {
		t.Helper()
		other, before := ask, saved()
		change(&other)
		if got, err := start(other); err == nil || want != nil && !errors.Is(err, want) || got != (StartedAgent{}) || saved() != before {
			t.Fatal(got, err, before, saved())
		}
	}

	// A write that fails, and a revoked device, leave nothing of the start.
	exec("CREATE TRIGGER no BEFORE INSERT ON box_sends BEGIN SELECT RAISE(ABORT,'full'); END")
	refuses(ErrNotOpen, func(*AgentStart) {})
	exec("DROP TRIGGER no")
	exec("UPDATE devices SET revoked_at=1")
	refuses(ErrNotOpen, func(*AgentStart) {})
	exec("UPDATE devices SET revoked_at=NULL")

	first, err := start(ask)
	check(t, err)
	if got := saved(); got != [3]int{1, 1, 1} {
		t.Fatal(got)
	}
	// A box.send of it would be the same message: it waits, for this run.
	message := boxSend{Device: "dev_phone", RID: ask.Message.RID, Box: made.ID, Agent: first.Agent, Kind: "text", Run: first.Run, Text: ask.Message.Text}
	sent, err := f.m.send(t.Context(), message, sendLimits{16 << 10, 8, nil})
	check(t, err)
	var state, job string
	var body []byte
	check(t, f.db.DB.QueryRow("SELECT state,job,body FROM box_requests WHERE hub_id=? AND source='dev_phone' AND request_key=?",
		sent.HubID, "send/"+ask.Message.RID).Scan(&state, &job, &body))
	if sent.Reason != "" || sent.Version == 0 || state != "held" || job != first.Run || !strings.Contains(string(body), ask.Message.Text) {
		t.Fatal(sent, state, job, string(body))
	}
	if _, err := (records{f.db}).openInputs(t.Context(), box{ID: made.ID, Instance: instanceOf(t, f, made.ID)}); err != nil {
		t.Fatal(err)
	}

	if got, err := start(ask); err != nil || got != first || saved() != [3]int{1, 1, 1} {
		t.Fatal(got, err, saved())
	}
	for _, change := range []func(*AgentStart){
		func(q *AgentStart) { q.Message.Text = "another" },
		func(q *AgentStart) { q.Message.RID = rid("2") },
		func(q *AgentStart) { q.Message = StartMessage{} },
		func(q *AgentStart) { q.Key = "two" }, // the rid is another message's
		func(q *AgentStart) { q.Key, q.Message.Text = "two", "another" },
	} {
		refuses(ErrKeyReused, change)
	}

	// Without a message nothing is written, and a repeat can't add one.
	plain := AgentStart{Device: "dev_phone", Key: "plain", Box: made.ID, Harness: "claude"}
	_, err = start(plain)
	check(t, err)
	if got := saved(); got != [3]int{2, 1, 1} {
		t.Fatal(got)
	}
	plain.Message = StartMessage{RID: rid("3"), Text: "late"}
	if _, err := start(plain); !errors.Is(err, ErrKeyReused) {
		t.Fatal(err)
	}

	// A folder the box doesn't have leaves the message to be sent again.
	refuses(ErrFolder, func(q *AgentStart) { q.Key, q.Folder, q.Message.RID = "gone", "gone", rid("4") })

	// A start that fails, here for a harness that isn't there, discards the
	// message in the step that records it.
	check(t, os.Remove(cli))
	gone := ask
	gone.Key, gone.Message.RID = "gone", rid("4")
	failed, err := start(gone)
	check(t, err)
	before := saved()
	message = boxSend{Device: "dev_phone", RID: rid("4"), Box: made.ID, Agent: failed.Agent, Kind: "text",
		Run: failed.Run, Text: gone.Message.Text}
	sent, err = f.m.send(t.Context(), message, sendLimits{16 << 10, 8, nil})
	check(t, err)
	check(t, f.db.DB.QueryRow("SELECT state,job,body FROM box_requests WHERE hub_id=? AND source='dev_phone' AND request_key=?",
		sent.HubID, "send/"+rid("4")).Scan(&state, &job, &body))
	if sent.Reason != "not_written" || state != "discarded" || job != failed.Run || body != nil {
		t.Fatal(sent, state, job, string(body))
	}
	if got, err := start(gone); err != nil || got != failed || saved() != before {
		t.Fatal(got, err, before, saved())
	}
}

func instanceOf(t *testing.T, f *fleet, box string) (instance string) {
	t.Helper()
	check(t, f.db.DB.QueryRow("SELECT instance FROM box_instances WHERE box=? AND retired_at IS NULL", box).Scan(&instance))
	return instance
}

// Only a box that says so has no such folder. Without an answer the start goes on.
func TestLook(t *testing.T) {
	can := []string{wire.CanAttach}
	for _, c := range []struct {
		name, refused, says, real, why string
		can                            []string
	}{
		{"there", "", "/srv/a b\n", "/srv/a b", "", can},
		{"missing", "", "missing\n", "", "missing", can},
		{"nothing said", "", "", "", "", can},
		{"something else", "", "sh: not found\n", "", "", can},
		{"too much", "", "/" + strings.Repeat("a", 1<<14), "", "", can},
		{"busy", wire.AttachBusy, "", "", "", can},
		{"an older box", "", "", "", "", nil},
	} {
		r, _ := attachBox(t, c.can, c.refused, "", c.says)
		r.home = "/home/u"
		real, err := r.look(t.Context(), "/home/u/a")
		e, refused := errors.AsType[*FolderError](err)
		if real != c.real || refused != (c.why != "") || refused && (e.Why != c.why || e.Folder != "~/a") || err != nil && !refused {
			t.Errorf("%s: %q, %v", c.name, real, err)
		}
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
