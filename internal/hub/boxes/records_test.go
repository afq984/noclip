package boxes

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
)

type fixture struct {
	records
	dir string
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: filepath.Join(t.TempDir(), "state")}
	f.reopen(t)
	t.Cleanup(func() { f.db.Close() })
	return f
}

func (f *fixture) reopen(t *testing.T) {
	t.Helper()
	if f.db != nil {
		check(t, f.db.Close())
	}
	db, err := store.OpenWithBoxes(f.dir)
	check(t, err)
	f.db = db
}

func (f *fixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.db.DB.Exec(query, args...)
	check(t, err)
}

func (f *fixture) want(t *testing.T, id, phase string, desired, launch int64, instance string) box {
	t.Helper()
	b, err := f.load(t.Context(), id)
	check(t, err)
	if b.ID != id || b.Phase != phase || b.Desired != desired || b.Launch != launch || b.Instance != instance {
		t.Fatalf("unexpected record %+v, want %s, revisions %d/%d, instance %q", b, phase, desired, launch, instance)
	}
	if instance != "" && (b.Protocol != 1 || b.FirstSeenAt <= 0) || instance == "" && (b.Protocol != 0 || b.FirstSeenAt != 0) {
		t.Fatalf("bad handshake record %+v", b)
	}
	return b
}

var paths = roots{Home: "/home/me", ConfigHome: "/config", DataHome: "/data", RuntimeDir: "/run/me", StateDir: "/my state"}

func settings(program string) launch.Settings {
	return launch.Settings{Program: program, Harnesses: []string{"codex", "agy"}, Picks: []string{}, State: paths.StateDir, Protect: []string{"/config", "/some dir/\nagent.sock"}}
}

// list is every box record, and fails on any bad one.
func (r records) list(ctx context.Context) ([]box, error) {
	rows, err := r.db.DB.QueryContext(ctx, selectBox+" ORDER BY b.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []box
	for rows.Next() {
		b, err := scanBox(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, b)
	}
	return all, rows.Err()
}

func (f *fixture) stopped(t *testing.T) box {
	t.Helper()
	b, _, err := f.create(t.Context(), CreateRequest{"device", rand.Text(), "label", settings("v1").Harnesses, nil, nil}, paths)
	check(t, err)
	check(t, f.configure(t.Context(), b, settings("v1")))
	return f.want(t, b.ID, "stopped", 1, 0, "")
}

func (f *fixture) live(t *testing.T, instance string) box {
	t.Helper()
	b := f.stopped(t)
	check(t, f.starting(t.Context(), b))
	b = f.want(t, b.ID, "starting", 1, 1, "")
	check(t, f.running(t.Context(), b, instance, 1))
	return f.want(t, b.ID, "running", 1, 1, instance)
}

func TestRevisionSelection(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, _, err := f.create(ctx, CreateRequest{Device: "device", Key: rand.Text(), Label: "my box"}, paths)
	check(t, err)
	if !launch.ValidID(b.ID) || !strings.HasPrefix(b.ID, "b-") || b.CreatedAt <= 0 || b.Label != "my box" || b.roots != paths {
		t.Fatalf("new box %+v", b)
	}
	f.reopen(t)
	if got := f.want(t, b.ID, "creating", 0, 0, ""); got != b {
		t.Fatalf("changed on reopen: %+v", got)
	}
	s := settings("v1")
	check(t, f.configure(ctx, b, s))
	s.Harnesses[0] = "changed"
	s.Protect[0] = "/changed"
	b = f.want(t, b.ID, "stopped", 1, 0, "")
	check(t, f.starting(ctx, b))
	start := f.want(t, b.ID, "starting", 1, 1, "")
	check(t, f.configure(ctx, start, settings("v2")))
	if err := f.running(ctx, start, "early", 1); !errors.Is(err, errStale) {
		t.Fatalf("stale bind: %v", err)
	}
	start = f.want(t, b.ID, "starting", 2, 1, "")
	const token = "../peer/\x00Case"
	check(t, f.running(ctx, start, token, 1))
	b = f.want(t, b.ID, "running", 2, 1, token)
	check(t, f.configure(ctx, b, launch.Settings{Program: "v3", State: paths.StateDir}))
	f.reopen(t)
	b = f.want(t, b.ID, "running", 3, 1, token)
	for rev, want := range map[int64]launch.Settings{
		1: settings("v1"),
		3: {Program: "v3", State: paths.StateDir, Harnesses: []string{}, Picks: []string{}, Protect: []string{}},
	} {
		got, err := f.settings(ctx, b.ID, rev)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("revision %d: %+v, %v", rev, got, err)
		}
	}
	if _, err := f.settings(ctx, b.ID, 2); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("superseded settings: %v", err)
	}
	check(t, f.rename(ctx, b, "renamed"))
	b = f.want(t, b.ID, "running", 3, 1, token)
	if b.Label != "renamed" {
		t.Fatal(b)
	}
	check(t, f.stopping(ctx, b))
	stop := f.want(t, b.ID, "stopping", 3, 1, token)
	if err := f.ended(ctx, stop, "replaced", true); !errors.Is(err, errStale) {
		t.Fatalf("replacement while stopping: %v", err)
	}
	f.want(t, b.ID, "stopping", 3, 1, token)
	check(t, f.ended(ctx, stop, "stopped", false))
	f.reopen(t)
	b = f.want(t, b.ID, "stopped", 3, 0, "")
	if _, err := f.settings(ctx, b.ID, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("retired settings: %v", err)
	}
	check(t, f.starting(ctx, b))
	start = f.want(t, b.ID, "starting", 3, 3, "")
	if err := f.running(ctx, start, token, 1); err == nil {
		t.Fatal("reused retired token")
	}
	check(t, f.running(ctx, start, strings.ToLower(token), 1))
	f.want(t, b.ID, "running", 3, 3, strings.ToLower(token))
	if err := f.ended(ctx, stop, "late exit", false); !errors.Is(err, errStale) {
		t.Fatalf("late retirement: %v", err)
	}
}

func TestInvalidSettingsAndTransitions(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	bad := paths
	bad.Home = "relative"
	if _, _, err := f.create(ctx, CreateRequest{Device: "device", Key: rand.Text(), Label: "bad"}, bad); err == nil {
		t.Fatal("relative root")
	}
	b := f.stopped(t)
	for _, edit := range []func(*launch.Settings){
		func(s *launch.Settings) { s.Program = "" },
		func(s *launch.Settings) { s.Program = "." },
		func(s *launch.Settings) { s.Program = ".." },
		func(s *launch.Settings) { s.Program = "../hub" },
		func(s *launch.Settings) { s.State = "/bad/../dir" },
		func(s *launch.Settings) { s.Protect = []string{"/\xff"} },
		func(s *launch.Settings) { s.Picks = []string{"/picked"} },
		func(s *launch.Settings) { s.Harnesses = []string{"unknown"} },
		func(s *launch.Settings) { s.Harnesses = []string{"claude", "claude"} },
	} {
		s := settings("bad")
		edit(&s)
		if f.configure(ctx, b, s) == nil {
			t.Fatalf("accepted %#v", s)
		}
	}
	if f.stopping(ctx, b) == nil || f.running(ctx, b, "unexpected", 1) == nil || f.ended(ctx, b, "exit", false) == nil || f.remove(ctx, b, false) == nil {
		t.Fatal("invalid transition from stopped")
	}
	check(t, f.starting(ctx, b))
	b = f.want(t, b.ID, "starting", 1, 1, "")
	if f.running(ctx, b, "", 1) == nil || f.running(ctx, b, "i", 0) == nil || f.starting(ctx, b) == nil {
		t.Fatal("invalid start")
	}
	check(t, f.stopping(ctx, b))
	b = f.want(t, b.ID, "stopping", 1, 1, "")
	check(t, f.ended(ctx, b, "failed launch", false))
	b = f.want(t, b.ID, "stopped", 1, 0, "")
	f.exec(t, `INSERT INTO box_settings VALUES(?,?,'last','[]','[]','/s','[]')`, b.ID, math.MaxInt64)
	f.exec(t, "UPDATE boxes SET desired_revision=?", math.MaxInt64)
	b = f.want(t, b.ID, "stopped", math.MaxInt64, 0, "")
	if !errors.Is(f.configure(ctx, b, settings("overflow")), errStale) {
		t.Fatal("revision counter wrapped")
	}
}

func TestCompetingChanges(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.stopped(t)
	race := func(a, b func() error) {
		t.Helper()
		begin, done := make(chan struct{}), make(chan error, 2)
		for _, op := range []func() error{a, b} {
			go func() { <-begin; done <- op() }()
		}
		close(begin)
		first, second := <-done, <-done
		if first != nil {
			first, second = second, first
		}
		if first != nil || !errors.Is(second, errStale) {
			t.Fatalf("want one winner, got %v, %v", first, second)
		}
	}
	race(func() error { return f.configure(ctx, b, settings("one")) }, func() error { return f.configure(ctx, b, settings("two")) })
	b = f.want(t, b.ID, "stopped", 2, 0, "")
	race(func() error { return f.starting(ctx, b) }, func() error { return f.starting(ctx, b) })
	b = f.want(t, b.ID, "starting", 2, 2, "")
	race(func() error { return f.running(ctx, b, "one", 1) }, func() error { return f.running(ctx, b, "two", 1) })
	b, err := f.load(ctx, b.ID)
	check(t, err)
	if b.Instance != "one" && b.Instance != "two" {
		t.Fatal(b)
	}
	race(func() error { return f.stopping(ctx, b) }, func() error { return f.ended(ctx, b, "lost", true) })
}

func TestAtomicChanges(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.stopped(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.starting(cancelled, b); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	f.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE ON boxes BEGIN SELECT RAISE(IGNORE); END`)
	if err := f.configure(ctx, b, settings("v2")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ignored update: %v", err)
	}
	f.exec(t, "DROP TRIGGER interrupt")
	check(t, f.configure(ctx, b, settings("v2")))
	b = f.want(t, b.ID, "stopped", 2, 0, "")
	check(t, f.starting(ctx, b))
	b = f.want(t, b.ID, "starting", 2, 2, "")
	f.exec(t, `CREATE TRIGGER interrupt BEFORE INSERT ON box_instances BEGIN SELECT RAISE(IGNORE); END`)
	if err := f.running(ctx, b, "i", 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ignored binding: %v", err)
	}
	f.exec(t, "DROP TRIGGER interrupt")
	check(t, f.running(ctx, b, "i", 1))
	f.want(t, b.ID, "running", 2, 2, "i")
}

// Exercise retirement with work already on the wire. The two boxes use
// the same keys everywhere below box ID, including the instance token.
func (f *fixture) busy(t *testing.T) box {
	t.Helper()
	b := f.live(t, "same")
	f.withWork(t, b)
	return b
}

func (f *fixture) withWork(t *testing.T, b box) {
	t.Helper()
	for _, q := range []string{
		`UPDATE box_instances SET last_start_id=4 WHERE box=?`,
		`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision,outcome,process)
			VALUES(?1,'` + b.Instance + `',1,'work','agent','user','a','test',1,'started',1),
			      (?1,'` + b.Instance + `',2,'done','agent','user','b','test',1,'started',2),
			      (?1,'` + b.Instance + `',3,'idle','agent','user','c','test',1,'started',3),
			      (?1,'` + b.Instance + `',4,'helper','login','user','d','test',1,'pending',NULL)`,
		`INSERT INTO box_drivers(box,agent,job,harness,session,turn,disposition) VALUES(?1,'a','work','test','active','turn','live'),
			(?1,'b','done','test','finished','turn','ended'),(?1,'c','idle','test','idle',NULL,'live'),
			(?1,'d','helper','test',NULL,NULL,'starting')`,
		`INSERT INTO box_processes(box,instance,process,last_input_id,stdout_consumed,stderr_consumed,exit_code)
			VALUES(?1,'` + b.Instance + `',1,2,42,8,NULL),(?1,'` + b.Instance + `',2,0,18,0,0),(?1,'` + b.Instance + `',3,0,0,0,NULL)`,
		`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha)
			VALUES(?1,1,'user','first','work','message','dispatched',zeroblob(32)),
			      (?1,2,'user','second','work','message','dispatched',zeroblob(32))`,
		`INSERT INTO box_inputs VALUES(?1,'` + b.Instance + `',1,1,'user','first','written'),(?1,'` + b.Instance + `',1,2,'user','second','pending')`,
		`INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,version,payload,decision)
			VALUES(?1,'` + b.Instance + `',1,'stdout',42,0,'question',1,x'42','applied'),
			      (?1,'` + b.Instance + `',2,'stdout',18,0,'result',1,x'66756c6c','applied')`,
	} {
		f.exec(t, q, b.ID)
	}
}

func (f *fixture) history(t *testing.T, b box, reason string) {
	t.Helper()
	var got, exits string
	err := f.db.DB.QueryRow(`SELECT
		(SELECT coalesce(retired_reason,'-') || '/' || last_start_id FROM box_instances WHERE box=?1 AND instance='`+b.Instance+`') || '/' ||
		(SELECT group_concat(outcome,',' ORDER BY start_id) FROM box_starts WHERE box=?1) || '/' ||
		(SELECT group_concat(outcome,',' ORDER BY input_id) FROM box_inputs WHERE box=?1) || '/' ||
		(SELECT group_concat(disposition,',' ORDER BY agent) FROM box_drivers WHERE box=?1) || '/' ||
		(SELECT stdout_consumed || ',' || stderr_consumed FROM box_processes WHERE box=?1 AND process=1) || '/' ||
		(SELECT group_concat(kind||':'||hex(payload),',' ORDER BY process) FROM box_events WHERE box=?1),
		(SELECT group_concat(coalesce(exit_code,'-') || ':' || exit_unknown, ',' ORDER BY process)
		 FROM box_processes WHERE box=?1 AND instance='`+b.Instance+`')`, b.ID).Scan(&got, &exits)
	check(t, err)
	want := "-/4/started,started,started,pending/written,pending/live,ended,live,starting/42,8/question:42,result:66756C6C"
	wantExits := "-:0,0:0,-:0"
	if reason != "" {
		want = reason + "/4/started,started,started,unknown/written,unknown/ended,ended,ended,ended/42,8/question:42,result:66756C6C"
		wantExits = "-:1,0:0,-:1"
	}
	if got != want {
		t.Fatalf("history of %s: got %q, want %q", b.ID, got, want)
	}
	if exits != wantExits {
		t.Fatalf("process exits of %s: got %q, want %q", b.ID, exits, wantExits)
	}
}

func TestRetirementAndReplacement(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	a, b := f.busy(t), f.busy(t)
	check(t, f.configure(ctx, a, settings("next")))
	a = f.want(t, a.ID, "running", 2, 1, "same")
	if _, err := f.settings(ctx, b.ID, 2); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("selected another box's settings: %v", err)
	}
	if err := f.ended(ctx, a, "", false); !errors.Is(err, errStale) {
		t.Fatalf("empty retirement reason: %v", err)
	}
	for _, table := range []string{"box_instances", "box_starts", "box_inputs", "box_processes", "box_drivers", "boxes"} {
		f.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE ON `+table+` BEGIN SELECT RAISE(ABORT,'interrupted'); END`)
		if err := f.ended(ctx, a, "replaced", true); err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("interrupted at %s: %v", table, err)
		}
		f.exec(t, "DROP TRIGGER interrupt")
		f.want(t, a.ID, "running", 2, 1, "same")
		f.history(t, a, "")
	}
	check(t, f.ended(ctx, a, "replaced", true))
	f.reopen(t)
	start := f.want(t, a.ID, "starting", 2, 1, "")
	f.history(t, a, "replaced")
	f.history(t, b, "")
	check(t, f.running(ctx, start, "new", 1))
	current := f.want(t, a.ID, "running", 2, 1, "new")
	if err := f.ended(ctx, a, "late", false); !errors.Is(err, errStale) {
		t.Fatalf("stale instance: %v", err)
	}
	var last int64
	check(t, f.db.DB.QueryRow("SELECT last_start_id FROM box_instances WHERE box=? AND instance='new'", a.ID).Scan(&last))
	if last != 0 {
		t.Fatal("inherited start IDs")
	}
	check(t, f.ended(ctx, current, "exit", false))
	f.want(t, a.ID, "stopped", 2, 0, "")
	f.history(t, a, "replaced")
	f.history(t, b, "")
}

func TestInterruptedDeletion(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	a, b := f.busy(t), f.busy(t)
	check(t, f.deleting(ctx, a))
	f.reopen(t)
	deleting := f.want(t, a.ID, "deleting", 1, 1, "same")
	refused := func(op string, err error) {
		t.Helper()
		if !errors.Is(err, errStale) {
			t.Fatalf("%s while deleting: %v", op, err)
		}
		f.want(t, a.ID, "deleting", 1, 1, "same")
	}
	refused("start", f.starting(ctx, deleting))
	refused("stop", f.stopping(ctx, deleting))
	refused("bind", f.running(ctx, deleting, "new", 1))
	refused("replacement", f.ended(ctx, deleting, "replaced", true))
	refused("repeat deletion", f.deleting(ctx, deleting))
	all, err := f.list(ctx)
	check(t, err)
	if len(all) != 2 || !(all[0] == deleting && all[1] == b || all[0] == b && all[1] == deleting) {
		t.Fatalf("recovery list: %+v", all)
	}
	if f.remove(ctx, deleting, false) == nil || f.configure(ctx, deleting, settings("bad")) == nil || f.rename(ctx, deleting, "bad") == nil {
		t.Fatal("allowed deletion before exit or edited deleting box")
	}
	if _, err := f.settings(ctx, a.ID, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("selected deleting box: %v", err)
	}
	check(t, f.ended(ctx, deleting, "deleted", false))
	f.reopen(t)
	ready := f.want(t, a.ID, "deleting", 1, 0, "")
	if err := f.starting(ctx, ready); !errors.Is(err, errStale) {
		t.Fatalf("restart during cleanup: %v", err)
	}
	f.want(t, a.ID, "deleting", 1, 0, "")
	f.history(t, a, "deleted")
	if f.remove(ctx, deleting, false) == nil {
		t.Fatal("accepted stale cleanup")
	}
	f.exec(t, `CREATE TRIGGER interrupt BEFORE DELETE ON box_events BEGIN SELECT RAISE(ABORT,'interrupted'); END`)
	if err := f.remove(ctx, ready, false); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("interrupted deletion: %v", err)
	}
	f.exec(t, "DROP TRIGGER interrupt")
	f.history(t, a, "deleted")
	check(t, f.remove(ctx, ready, false))
	f.reopen(t)
	if _, err := f.load(ctx, a.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("box survived: %v", err)
	}
	for _, table := range []string{"box_settings", "box_instances", "box_starts", "box_processes", "box_requests", "box_inputs", "box_events", "box_stream_ranges", "box_drivers"} {
		var count int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM "+table+" WHERE box=?", a.ID).Scan(&count))
		if count != 0 {
			t.Errorf("%d orphan rows in %s", count, table)
		}
	}
	f.want(t, b.ID, "running", 1, 1, "same")
	f.history(t, b, "")
}

func TestDeleteDuringLaunch(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.stopped(t)
	check(t, f.starting(ctx, b))
	check(t, f.deleting(ctx, f.want(t, b.ID, "starting", 1, 1, "")))
	b = f.want(t, b.ID, "deleting", 1, 1, "")
	if f.remove(ctx, b, false) == nil {
		t.Fatal("deleted unconfirmed launch")
	}
	check(t, f.ended(ctx, b, "stopped before handshake", false))
	check(t, f.remove(ctx, f.want(t, b.ID, "deleting", 1, 0, ""), false))
	c, _, err := f.create(ctx, CreateRequest{Device: "device", Key: rand.Text(), Label: "incomplete"}, paths)
	check(t, err)
	check(t, f.deleting(ctx, c))
	check(t, f.remove(ctx, f.want(t, c.ID, "deleting", 0, 0, ""), false))
}

func TestRepeatedLaunch(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.stopped(t)
	check(t, f.starting(ctx, b))
	first := f.want(t, b.ID, "starting", 1, 1, "")
	check(t, f.running(ctx, first, "original", 1))
	b = f.want(t, b.ID, "running", 1, 1, "original")
	check(t, f.ended(ctx, b, "replaced", true))
	f.reopen(t)
	if err := f.ended(ctx, first, "late launch failure", false); !errors.Is(err, errStale) {
		t.Fatalf("accepted stale launch after retirement: %v", err)
	}
	replacement := f.want(t, b.ID, "starting", 1, 1, "")
	check(t, f.running(ctx, replacement, "replacement", 1))
	f.want(t, b.ID, "running", 1, 1, "replacement")
}

func TestRecoveryRejectsWrongInstanceRevision(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "old")
	check(t, f.configure(ctx, b, settings("v2")))
	f.exec(t, `UPDATE box_instances SET revision=2 WHERE box=?`, b.ID)
	if _, err := f.list(ctx); err == nil {
		t.Fatal("recovered wrong revision")
	}
	f.exec(t, `UPDATE box_instances SET retired_at=10,retired_reason='exit' WHERE box=?`, b.ID)
	if _, err := f.load(ctx, b.ID); err == nil {
		t.Fatal("running without instance")
	}
}
