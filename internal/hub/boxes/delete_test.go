package boxes

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

func deletionSetup(b box) Setup {
	s := Setup{Home: b.Home, ConfigHome: b.ConfigHome, DataHome: b.DataHome, RuntimeDir: b.RuntimeDir}
	s.Settings.State = b.StateDir
	s.Unit = func(context.Context, string, string) (string, error) { return "", nil }
	return s
}

func deletionFixture(t *testing.T) (*fixture, box, []string) {
	t.Helper()
	f, b, home := eraseFixture(t)
	f.exec(t, "UPDATE boxes SET phase='creating'")
	b.Phase = "creating"
	s := settings("v1")
	s.State = b.StateDir
	check(t, f.configure(t.Context(), b, s))
	b = f.want(t, b.ID, "stopped", 1, 0, "")
	names := b.targets()
	names[savedOutput] = strings.TrimSuffix(names[savedOutput], "*") + "piece"
	for i, name := range names {
		if i >= journalDir {
			name += "/file"
		}
		check(t, os.MkdirAll(filepath.Dir(name), 0700))
		check(t, os.WriteFile(name, nil, 0600))
	}
	check(t, os.Rename(names[dataDir]+"/file", home+"/login"))
	return f, b, names
}

func waitDeleted(t *testing.T, f *fixture, id string) {
	t.Helper()
	until(t, "deletion", func() bool { _, err := f.load(t.Context(), id); return errors.Is(err, sql.ErrNoRows) })
}

func TestDeleteCrash(t *testing.T) {
	if cut := os.Getenv("NOCLIP_DELETE_CUT"); cut != "" {
		db, err := store.Open(os.Getenv("NOCLIP_DELETE_STORE"))
		check(t, err)
		b, err := (records{db}).load(t.Context(), os.Getenv("NOCLIP_DELETE_ID"))
		check(t, err)
		m := lockRoot(t, b.RuntimeDir)
		check(t, m.Attach(db))
		if cut == "home" {
			// Stop the write after the filesystem step. The trigger vanishes on restart.
			_, err := db.DB.Exec(`CREATE TEMP TRIGGER cut BEFORE DELETE ON box_folders
				WHEN OLD.role='home' BEGIN SELECT RAISE(ABORT,'cut'); END`)
			check(t, err)
		}
		kill := func(stage string) {
			if cut == stage {
				syscall.Kill(os.Getpid(), syscall.SIGKILL)
			}
		}
		m.OnChange(func(v hub.Box) {
			if v.Deletion != nil {
				if v.Reason == "delete_files" {
					kill("home")
				}
				kill("files")
				t.Errorf("unexpected block: %+v", v)
			}
			kill(v.Phase)
		})
		s := deletionSetup(b)
		s.Unit = func(_ context.Context, _ string, op string) (string, error) { kill(op); return "", nil }
		s.Drain = func() { kill("records") }
		check(t, m.Delete(b.ID, s, false))
		time.Sleep(5 * time.Second)
		t.Fatal("missed cut")
	}
	for _, cut := range []string{"deleting", "stop", "show", "reset-failed", "output", "journal", "runtime", "home", "records", "removed"} {
		t.Run(cut, func(t *testing.T) {
			f, b, names := deletionFixture(t)
			check(t, f.starting(t.Context(), b))
			check(t, f.running(t.Context(), f.want(t, b.ID, "starting", 1, 1, ""), "same", 1))
			f.withWork(t, f.want(t, b.ID, "running", 1, 1, "same"))
			outside := t.TempDir()
			check(t, os.WriteFile(outside+"/keep", nil, 0600))
			// Make the next step fail, then kill the worker at publication.
			stage := cut
			next, block := map[string]int{"output": journalDir, "journal": runtimeDir, "runtime": dataDir}[cut]
			if block {
				stage = "files"
				check(t, os.Rename(names[next], names[next]+".saved"))
				check(t, os.Symlink(outside, names[next]))
			}
			check(t, f.db.Close())
			cmd := exec.Command(os.Args[0], "-test.run=^TestDeleteCrash$")
			cmd.Env = append(os.Environ(), "NOCLIP_DELETE_STORE="+f.dir, "NOCLIP_DELETE_ID="+b.ID, "NOCLIP_DELETE_CUT="+stage)
			out, err := cmd.CombinedOutput()
			if err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("cut: %v %s", err, out)
			}
			if block {
				if _, err := os.Stat(names[next-1]); !os.IsNotExist(err) {
					t.Fatal("missed preceding step", err)
				}
				check(t, os.Remove(names[next]))
				check(t, os.Rename(names[next]+".saved", names[next]))
			}
			f.db = nil
			f.reopen(t)
			if cut == "home" || cut == "records" {
				if _, err := os.Stat(names[dataDir]); !os.IsNotExist(err) {
					t.Fatal("box directory still present", err)
				}
				var recorded bool
				check(t, f.db.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM box_folders WHERE box=? AND role='home')", b.ID).Scan(&recorded))
				if recorded != (cut == "home") {
					t.Fatal("unexpected home record", recorded)
				}
			}
			m := lockRoot(t, b.RuntimeDir)
			check(t, m.Attach(f.db))
			check(t, m.Supervise(t.Context(), deletionSetup(b)))
			if cut == "home" {
				until(t, "restart asks about missing home", func() bool { return m.last(b.ID, "delete_files") })
				check(t, m.Delete(b.ID, deletionSetup(b), true))
			}
			waitDeleted(t, f, b.ID)
			for _, n := range names {
				if _, err := os.Lstat(n); !os.IsNotExist(err) {
					t.Fatalf("left %s", n)
				}
			}
			_, err = os.Stat(outside + "/keep")
			check(t, err)
		})
	}
}

func TestDeleteSafety(t *testing.T) {
	f, b, names := deletionFixture(t)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	list := make(chan hub.Box, 20)
	m.OnChange(func(v hub.Box) { list <- v })
	s := deletionSetup(b)
	var ops []string
	s.Unit = func(_ context.Context, id, op string) (string, error) {
		if id != b.ID {
			t.Errorf("wrong unit %s", id)
		}
		if _, err := os.Stat(names[0]); !os.IsNotExist(err) {
			t.Error("settings remain")
		}
		ops = append(ops, op)
		return "busy", nil
	}
	for _, id := range []string{"host", "../x", "b-bad"} {
		if m.Delete(id, s, false) == nil {
			t.Fatal(id)
		}
	}
	if m.Delete(b.ID, s, true) == nil {
		t.Fatal("skipped cleanup")
	}
	wrong := s
	wrong.ConfigHome = t.TempDir()
	expect := func(reason string) *hub.Deletion {
		t.Helper()
		if v := <-list; v.Phase != "deleting" || v.Deletion != nil {
			t.Fatal(v)
		}
		v := <-list
		if v.Reason != reason || v.Deletion == nil {
			t.Fatal(v)
		}
		return v.Deletion
	}
	check(t, m.Delete(b.ID, wrong, false))
	expect("delete_stop")
	if len(ops) != 0 {
		t.Fatal(ops)
	}
	check(t, m.Delete(b.ID, s, false))
	expect("delete_stop")
	if !slices.Equal(ops, []string{"stop", "show"}) {
		t.Fatal(ops)
	}
	if m.Delete(b.ID, s, true) == nil {
		t.Fatal("skipped stop proof")
	}
	for _, n := range names[1:] {
		_, err := os.Stat(n)
		check(t, err)
	}
	check(t, os.Rename(names[dataDir]+"/home", names[dataDir]+"/original"))
	check(t, os.Mkdir(names[dataDir]+"/home", 0700))
	s = deletionSetup(b)
	check(t, m.Delete(b.ID, s, false))
	if d := expect("delete_files"); !slices.Equal(d.Left, []string{names[dataDir]}) {
		t.Fatal(d)
	}
	check(t, m.Delete(b.ID, s, true))
	waitDeleted(t, f, b.ID)
	_, err := os.Stat(names[dataDir] + "/original/login")
	check(t, err)
	m.changed(b.ID, &found{Reason: "check_failed"})
	if v := <-list; v.Phase != "deleting" {
		t.Fatal(v)
	}
	for len(list) > 0 {
		if v := <-list; v.Phase != "removed" {
			t.Fatal(v)
		}
	}
}

func TestDeleteMissingData(t *testing.T) {
	f, b, names := deletionFixture(t)
	disk := t.TempDir() + "/disk"
	check(t, os.Rename(b.DataHome, disk))
	check(t, os.Symlink(disk+"-offline", b.DataHome))
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	updates := make(chan hub.Box, 8)
	m.OnChange(func(v hub.Box) { updates <- v })
	s := deletionSetup(b)
	check(t, m.Delete(b.ID, s, false))
	<-updates
	v := <-updates
	if v.Reason != "delete_files" || v.Deletion == nil || !strings.Contains(v.Deletion.Why, "data folder") ||
		!slices.Equal(v.Deletion.Left, []string{names[dataDir]}) {
		t.Fatalf("missing data folder: %s %+v", v.Reason, v.Deletion)
	}
	// New box or Start can recreate these parents while the disk is offline.
	check(t, os.MkdirAll(disk+"-offline/noclip/boxes", 0700))
	check(t, m.Delete(b.ID, s, false))
	<-updates
	if v := <-updates; v.Reason != "delete_files" || v.Deletion == nil ||
		!slices.Equal(v.Deletion.Left, []string{names[dataDir]}) {
		t.Fatalf("empty boxes folder: %s %+v", v.Reason, v.Deletion)
	}
	check(t, m.Delete(b.ID, s, true))
	waitDeleted(t, f, b.ID)
	_, err := os.Stat(disk + "/noclip/boxes/" + b.ID + "/home/login")
	check(t, err)
}

// Nothing is left of why the box's last start failed, and nothing comes after it.
func TestDeleteForgetsWhy(t *testing.T) {
	f, b, _ := deletionFixture(t)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	check(t, launch.ExpectStart(b.RuntimeDir, b.ID))
	fails := func() string {
		launch.StartFailed(b.RuntimeDir, b.ID, errors.New("no program")) // as long as there is a file to say it in
		return launch.WhyFailed(b.RuntimeDir, b.ID)
	}
	if got := fails(); got != "no program" {
		t.Fatal(got)
	}
	check(t, m.Delete(b.ID, deletionSetup(b), false))
	waitDeleted(t, f, b.ID)
	if got := fails(); got != "" {
		t.Error("left:", got)
	}
}

func TestDeleteTwice(t *testing.T) {
	f, b, _ := deletionFixture(t)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	s := deletionSetup(b)
	// Hold the first request before the transaction until the second
	// is waiting for its turn on the same box.
	wait, release := context.WithCancel(t.Context())
	defer release()
	s.Drain = func() { <-wait.Done() }
	check(t, m.Delete(b.ID, s, false))
	second := make(chan error, 1)
	go func() { second <- m.Delete(b.ID, s, false) }()
	until(t, "second delete", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.requests[b.ID]) == 2
	})
	release()
	check(t, <-second)
	waitDeleted(t, f, b.ID)
}

func TestDeleteAgainstStart(t *testing.T) {
	f, b, _ := deletionFixture(t)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	s := deletionSetup(b)
	starting := make(chan struct{})
	s.Unit = func(ctx context.Context, _ string, op string) (string, error) {
		if op == "start" {
			close(starting)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "", nil
	}
	s.Settings = settings("v1")
	s.Settings.State = b.StateDir
	s.Republish = func(string, launch.Settings, SaveFolder) error { return nil }
	started := make(chan error, 1)
	go func() { started <- m.SetRunning(t.Context(), b.ID, s, true) }()
	select {
	case <-starting:
	case err := <-started:
		t.Fatal(err)
	}
	check(t, m.Delete(b.ID, s, false))
	if <-started == nil {
		t.Fatal("started")
	}
	if m.SetRunning(t.Context(), b.ID, s, true) == nil {
		t.Fatal("restarted")
	}
	waitDeleted(t, f, b.ID)
	until(t, "supervisor to leave", func() bool { return m.supervised() == 0 })
}

func TestDeleteTransaction(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	msg := prompt(b, k)
	f.admitted(t, msg)
	extra := map[string]string{
		"agent_models":     "?,'one','a','[]','','',0,0,0",
		"run_starts":       "?,'a',1",
		"agent_choices":    "?,'one','model',1,'x',1",
		"agent_clears":     "?,1",
		"login_rejections": "?,'one',1,2",
		"login_copies":     "?,'claude',1",
		"agent_names":      "?,'one','name','user'",
		"agent_commands":   "?,'one','[]'",
		"agent_moves":      "?,'a',1,'s','before',1,0,'words'",
		"send_files":       "?,'one','r',1,'x','a','x',2,0,0",
		"send_comments":    "?,'one','r',x'12','words','[]'",
		"elsewhere_said":   "?,'one','s','x','x',1,2,0,0,0",
		"notify_questions": "?,'one','a','[]',0",
		"notify_turns":     "?,'one',0,'',0,0,'',0,0",
		"notifications":    "?,'','e','stopped','',1,'sent',1",
		"harness_models":   "?,'codex','[]'",
		"codex_commands":   "?,'one','t','l','review'",
		"codex_lists":      "?,'one','[]'",
		"bind_asks":        "?,'[]'",
		"agent_removals":   "?,'one','a'",
		"turn_models":      "?,'one','big','',NULL,NULL,'',0,NULL,NULL",
	}
	// Whatever has a box's ID and doesn't go with its records has to be listed in remove.
	rows, err := f.db.DB.Query(`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type='table' AND c.name='box' AND m.name<>'box_sends'
			AND NOT EXISTS (SELECT 1 FROM pragma_foreign_key_list(m.name) WHERE on_delete='CASCADE')`)
	check(t, err)
	for rows.Next() {
		var table string
		check(t, rows.Scan(&table))
		if extra[table] == "" {
			t.Errorf("deleting a box leaves its rows in %s, or this test doesn't try them", table)
		}
	}
	check(t, rows.Err())
	for table, values := range extra {
		for _, id := range []string{b.ID, "host", b.ID + "2"} {
			if strings.HasPrefix(table, "notif") {
				id = "box:" + id
			}
			f.exec(t, "INSERT OR REPLACE INTO "+table+" VALUES("+values+")", id)
		}
	}
	check(t, f.deleting(ctx, b))
	b.Phase = "deleting"
	f.exec(t, "CREATE TEMP TRIGGER cut BEFORE DELETE ON boxes BEGIN SELECT RAISE(ABORT,'cut'); END")
	if err := f.remove(ctx, b, true); err == nil {
		t.Fatal("missing rollback")
	}
	if _, ok, err := ReadSend(ctx, f.db, msg.Device, msg.RID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.exec(t, "DROP TRIGGER cut")
	check(t, f.remove(ctx, b, true))
	if _, err := f.admit(ctx, msg, false, limits); err != sendError("not_found") {
		t.Fatal(err)
	}
	if _, ok, err := ReadSend(ctx, f.db, msg.Device, msg.RID); ok || err != nil {
		t.Fatal(ok, err)
	}
	for table := range extra {
		col, id := "box", b.ID
		if strings.HasPrefix(table, "notif") {
			col, id = "machine", "box:"+id
		}
		var mine, others int
		check(t, f.db.DB.QueryRow("SELECT sum("+col+"=?),sum("+col+"<>?) FROM "+table, id, id).Scan(&mine, &others))
		if mine != 0 || others != 2 {
			t.Errorf("%s: %d deleted box, %d others", table, mine, others)
		}
	}
}
