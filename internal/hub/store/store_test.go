package store

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/store/storetest"
)

func TestBoxSchemaGolden(t *testing.T) {
	const version1 = "95f86194c66d5b531c197477fe12a1ab9d9f6cd6579c1b893cd8622248187084"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(boxSchema))); got != version1 {
		t.Fatalf("boxes.sql differs from box schema 1. Edit only before the first box-aware deploy. After that, use a separately marked companion table. Got SHA-256 %s", got)
	}
}

func TestPermissionsAndLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := baseWithBoxes(t, dir)
	if other, e := Open(dir); e == nil {
		other.Close()
		t.Fatal("second writer acquired serve.lock")
	}
	for _, name := range []string{"hub.db", "hub.db-wal", "hub.db-shm"} {
		i, e := os.Stat(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if i.Mode().Perm() != 0600 {
			t.Fatalf("%s mode %v", name, i.Mode())
		}
	}
	for pragma, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1", "busy_timeout": "5000", "secure_delete": "1", "temp_store": "2"} {
		var got string
		if e := s.DB.QueryRow("PRAGMA " + pragma).Scan(&got); e != nil || got != want {
			t.Fatalf("%s=%s (%v), want %s", pragma, got, e, want)
		}
	}
}

// What was pushed for a box's agent stays while a hub that doesn't know the table
// writes to the store, so the next one sends nothing again.
func TestExtensionRowsSurviveTheLastGoodHub(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	write := func(open func(string) (*Store, error), query string) {
		t.Helper()
		s, err := open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	write(Open, `INSERT INTO notify_questions VALUES('box:host','a-1','q-1','q-1',1);
		INSERT INTO notifications(machine,terminal,episode,kind,decided_at,result) VALUES('box:host','a-1','q-1','needs_you',1,'sent')`)
	write(openBase, `INSERT INTO meta(k,v) VALUES('written by','the last good hub');
		INSERT INTO notifications(machine,terminal,episode,kind,decided_at,result) VALUES('local','t','b1','needs_you',1,'sent')`)
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got string
	if err := s.DB.QueryRow(`SELECT (SELECT group_concat(machine||' '||agent||' '||episode) FROM notify_questions) || '; ' ||
		(SELECT count(*) FROM notifications)`).Scan(&got); err != nil || got != "box:host a-1 q-1; 2" {
		t.Fatal(got, err)
	}
}

// What is saved of a Codex agent's start stays with its row in box_starts while the
// last good hub has the store, and goes with it.
func TestAgentStartsWithTheLastGoodHub(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := OpenWithBoxes(dir)
	if err != nil {
		t.Fatal(err)
	}
	storetest.PopulateBoxes(t, s.DB)
	rows := `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,outcome)
			VALUES('b','i',8,'codex','agent','device','codex','x','codex',1,'notStarted'),
				('b','i',9,'again','agent','device','again','y','codex',1,'notStarted');
		INSERT INTO agent_starts(box,job,operation,folder,mode,model,starter,stock_version)
			VALUES('b','codex','create','/work','default','default','owner',2),('b','again','create','/work','default','default','owner',2);`
	if _, err := s.DB.Exec(rows); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO agent_starts SELECT 'b','none',operation,NULL,NULL,NULL,folder,mode,model,starter,stock_version,NULL,NULL,NULL FROM agent_starts WHERE job='codex'"); err == nil {
		t.Error("details without a start")
	}
	s.Close()
	if s, err = openBase(dir); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateBoxes(true); err != nil {
		t.Error("the last good hub refuses the box tables:", err)
	}
	if _, err := s.DB.Exec("DELETE FROM box_starts WHERE job='again'"); err != nil {
		t.Error(err)
	}
	s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var left string
	if err := s.DB.QueryRow("SELECT group_concat(job) FROM agent_starts").Scan(&left); err != nil || left != "codex" {
		t.Error(left, err)
	}
}

// A run that a Resume names stays while the Resume's details do.
func TestAgentStartsKeepTheirRuns(t *testing.T) {
	s, err := OpenWithBoxes(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	storetest.PopulateBoxes(t, s.DB)
	if _, err := s.DB.Exec(`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,outcome)
			VALUES('b','i',8,'c1','agent','device','1','x','codex',1,'notStarted'),('b','i',9,'c2','agent','device','2','x','codex',1,'notStarted'),
				('b','i',10,'c3','agent','device','3','x','codex',1,'notStarted');
		INSERT INTO agent_starts(box,job,operation,folder,mode,model,starter,stock_version,expected_job,origin_job)
			VALUES('b','c3','resume','/work','default','default','owner',2,'c2','c1')`); err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"c1", "c2"} {
		if _, err := s.DB.Exec("DELETE FROM box_starts WHERE job=?", job); err == nil {
			t.Errorf("deleted %s, which a Resume names", job)
		}
	}
	if _, err := s.DB.Exec("DELETE FROM box_starts WHERE job IN ('c1','c2','c3')"); err != nil {
		t.Error(err)
	}
}

// An addition whose marker isn't saved isn't made: the next opening would make it again.
func TestExtensionNeedsItsMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	exec := func(open func(string) (*Store, error), query string) {
		t.Helper()
		s, err := open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(openBase, "CREATE TRIGGER skip BEFORE INSERT ON meta WHEN new.k='agent_starts' BEGIN SELECT RAISE(IGNORE); END")
	if s, err := Open(dir); err == nil {
		s.Close()
		t.Error("opened without the marker")
	}
	exec(openBase, "DROP TRIGGER skip")
	exec(Open, "SELECT 1 FROM agent_starts")
}

// An extension reaches a store the last good hub made, and that hub, which knows
// only the base, opens it again afterwards.
func TestExtensionsKeepTheBaseVersion(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for i, open := range []func(string) (*Store, error){openBase, Open, openBase, Open} {
		s, err := open(dir)
		if err != nil {
			t.Fatal(i, err)
		}
		var version, tables int
		err = s.DB.QueryRow("SELECT user_version, (SELECT count(*) FROM sqlite_schema WHERE name='notify_questions') FROM pragma_user_version").Scan(&version, &tables)
		s.Close()
		if err != nil || version != 12 || tables != min(i, 1) {
			t.Fatalf("open %d: version %d, %d tables, %v", i, version, tables, err)
		}
	}
}

func TestNewerBaseRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.DB.Exec("PRAGMA user_version=99"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	if newer, e := Open(dir); e == nil {
		newer.Close()
		t.Fatal("newer schema accepted")
	}
}

func TestAgyPromptExtension(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := OpenWithBoxes(dir)
	if err != nil {
		t.Fatal(err)
	}
	storetest.PopulateBoxes(t, s.DB)
	execSQL(t, s.DB, `INSERT INTO agy_prompts VALUES('b',1,NULL,'step-1',NULL,'s','trajectory','turn',0,'key','line',-1,NULL);
		INSERT INTO agy_prompts(box,hub_id,answer) VALUES('b',3,'ask')`)
	for _, q := range []string{
		"UPDATE agy_prompts SET box='c'",
		"UPDATE agy_prompts SET turn=NULL WHERE hub_id=1",
		"UPDATE agy_prompts SET answer='ask' WHERE hub_id=1",
		"UPDATE agy_prompts SET call='tool' WHERE hub_id=1",
		"INSERT INTO agy_prompts VALUES('b',2,NULL,NULL,'tool','s','trajectory','other',0,'key2','line2',NULL,NULL)",
		"UPDATE agy_prompts SET above=-2",
		"UPDATE agy_prompts SET words=x'00'",
	} {
		if _, err := s.DB.Exec(q); err == nil {
			t.Error("accepted", q)
		}
	}
	s.Close()
	if s, err = openBase(dir); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateBoxes(true); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, "UPDATE boxes SET label='older hub' WHERE id='b'")
	s.Close()
	if s, err = OpenWithBoxes(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.DB.QueryRow("SELECT count(*) FROM agy_prompts WHERE line='line' OR answer='ask'").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	execSQL(t, s.DB, "DELETE FROM box_sends WHERE box='b'; DELETE FROM boxes WHERE id='b'")
	if err := s.DB.QueryRow("SELECT count(*) FROM agy_prompts").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestAgyMarkerRollback(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := openBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, "CREATE TRIGGER skip BEFORE INSERT ON meta WHEN new.k='agy_prompts' BEGIN SELECT RAISE(IGNORE); END")
	s.Close()
	if s, err = Open(dir); err == nil {
		s.Close()
		t.Fatal("missing marker")
	}
	if s, err = openBase(dir); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, "DROP TRIGGER skip")
	s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	execSQL(t, s.DB, "SELECT 1 FROM agy_prompts")
}

// An update starts with the models that agents told before: of Claude Code the latest, and of
// another harness the fullest.
func TestHarnessListsFromBefore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, `DROP TABLE harness_lists; DELETE FROM meta WHERE k='harness_lists';
		INSERT INTO agent_models(box,agent,job,list,model,effort,since,due,message) VALUES
			('one','a','old','["old"]','','',0,0,0),('two','a','new','["new"]','','',0,0,0),('two','b','none','[]','','',0,0,0),('two','c','undated','["undated"]','','',0,0,0);
		INSERT INTO run_starts(box,job,at) VALUES('one','old',1),('two','new',2),('two','none',3);
		INSERT INTO harness_models(box,harness,list) VALUES('one','codex','["a","b"]'),('two','codex','["a"]'),('two','antigravity','["c"]')`)
	s.Close()
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got string
	if err := s.DB.QueryRow("SELECT group_concat(harness||list||asked,' ') FROM harness_lists").Scan(&got); err != nil ||
		got != `antigravity["c"]0 claude["new"]0 codex["a","b"]0` {
		t.Error(got, err)
	}
}

func TestRetainNotificationsAndPairing(t *testing.T) {
	s := baseWithBoxes(t, filepath.Join(t.TempDir(), "state"))
	now := time.Now()
	s.Retention.Notifications = time.Hour
	if _, err := s.DB.Exec("INSERT INTO pairing VALUES(1,x'01',?,5)", now.Add(-time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for i, age := range []time.Duration{2 * time.Hour, time.Minute} {
		if _, err := s.DB.Exec(`INSERT INTO notifications(machine,terminal,episode,kind,decided_at,result)
 VALUES ('box:host','a',?,'finished',?,'sent')`, i, now.Add(-age).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Retain(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	var episodes string
	var codes int
	if err := s.DB.QueryRow("SELECT group_concat(episode), (SELECT count(*) FROM pairing) FROM notifications").Scan(&episodes, &codes); err != nil || episodes != "1" || codes != 0 {
		t.Fatalf("episodes %q, pairing codes %d: %v", episodes, codes, err)
	}
}

func TestBaseLeavesOtherRecordsAlone(t *testing.T) {
	for _, v := range []int{0, 1, 11, 12} {
		dir := filepath.Join(t.TempDir(), "state")
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, s.DB, fmt.Sprintf("CREATE TABLE extra(x TEXT); INSERT INTO extra VALUES ('kept'); PRAGMA user_version=%d", v))
		s.Close()
		s, err = Open(dir)
		if v != 12 {
			if err == nil {
				s.Close()
				t.Fatalf("opened version %d", v)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Retain(t.Context(), time.Now()); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := s.DB.QueryRow("SELECT x FROM extra").Scan(&got); err != nil || got != "kept" {
			t.Fatal(got, err)
		}
		s.Close()
	}
}
