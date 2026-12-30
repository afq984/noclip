package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/store/storetest"
)

func TestEndSightingsSeeksLiveTerminalIndex(t *testing.T) {
	s := baseWithBoxes(t, filepath.Join(t.TempDir(), "state"))
	row := s.DB.QueryRow("EXPLAIN QUERY PLAN "+endSightings, 5, "remote", "term_1")
	var id, parent, node int
	var detail string
	if err := row.Scan(&id, &parent, &node, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "SEARCH sightings USING INDEX sightings_live_terminal (machine=? AND terminal=?)") {
		t.Fatalf("end sightings query plan: %s", detail)
	}
}

func TestBoxSchemaGolden(t *testing.T) {
	const version1 = "95f86194c66d5b531c197477fe12a1ab9d9f6cd6579c1b893cd8622248187084"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(boxSchema))); got != version1 {
		t.Fatalf("boxes.sql differs from box schema 1. Edit only before the first box-aware deploy. After that, use a separately marked companion table. Got SHA-256 %s", got)
	}
}

func TestMigrationGoldenPermissionsAndLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := baseWithBoxes(t, dir)
	if other, e := Open(dir); e == nil {
		other.Close()
		t.Fatal("second writer acquired serve.lock")
	}
	for _, name := range []string{"hub.db", "hub.db-wal", "hub.db-shm", "hub.db.pre-0"} {
		i, e := os.Stat(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if i.Mode().Perm() != 0600 {
			t.Fatalf("%s mode %v", name, i.Mode())
		}
	}
	golden, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer golden.Close()
	b, e := schema.ReadFile("schema.sql")
	if e != nil {
		t.Fatal(e)
	}
	const version12 = "a7375cf9e67923f0be34d2c498f299b675c6a3883363727fc40589593bb05812"
	if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != version12 {
		t.Fatalf("schema.sql differs from version 12: %s", got)
	}
	if _, e = golden.Exec(string(b)); e != nil {
		t.Fatal(e)
	}
	extract := func(db *sql.DB) []string {
		// Exclude only objects owned by the extension tables. Even
		// a box-prefixed index or trigger on a base table must fail here.
		rows, e := db.Query(`SELECT type||':'||name||':'||COALESCE(sql,'') FROM sqlite_master
			WHERE tbl_name NOT IN ` + boxTables + ` AND tbl_name NOT IN ('notify_questions','notify_turns','elsewhere_said','run_starts','send_files','agent_models','agent_choices','agent_moves','agent_clears','agent_names','agent_commands','send_comments','send_comments_said','agent_starts','harness_models','agy_prompts','turn_models','agy_questions','login_rejections','login_copies','codex_commands','codex_lists','presented_changes','change_revisions','change_diffs','bind_asks','agent_removals') ORDER BY type,name`)
		if e != nil {
			t.Fatal(e)
		}
		defer rows.Close()
		var all []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			all = append(all, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return all
	}
	if !reflect.DeepEqual(extract(s.DB), extract(golden)) {
		t.Fatal("migration differs from golden schema")
	}
	for pragma, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1", "busy_timeout": "5000", "secure_delete": "1", "temp_store": "2"} {
		var got string
		if e = s.DB.QueryRow("PRAGMA " + pragma).Scan(&got); e != nil || got != want {
			t.Fatalf("%s=%s (%v), want %s", pragma, got, e, want)
		}
	}
	if e := s.Retain(context.Background(), time.Now().Add(25*time.Hour)); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(dir, "hub.db.pre-0")); !os.IsNotExist(e) {
		t.Fatal("old migration backup retained")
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

func TestRetainKeepsOldSightings(t *testing.T) {
	s := baseWithBoxes(t, filepath.Join(t.TempDir(), "state"))
	ctx := t.Context()
	now := time.Now()
	old := now.AddDate(-5, 0, 0).UnixMilli()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO sightings(machine,conv_key,kind,terminal,first_seen_at,last_seen_at,ended_at)
		VALUES('local','claude/session','claude','t1',?,?,?)`, old, old, old); err != nil {
		t.Fatal(err)
	}
	if err := s.Retain(ctx, now); err != nil {
		t.Fatal(err)
	}
	var lastSeen int64
	if err := s.DB.QueryRowContext(ctx, "SELECT last_seen_at FROM sightings WHERE machine='local' AND conv_key='claude/session'").
		Scan(&lastSeen); err != nil || lastSeen != old {
		t.Fatalf("old sighting: last_seen_at=%d, err=%v", lastSeen, err)
	}
}

func TestUpgradeVersionOnePreservesDataAndAddsMarks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	v1, err := sql.Open("sqlite", filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	initial, err := schema.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v1.Exec(string(initial) + "\nPRAGMA user_version=1; INSERT INTO meta VALUES('upgrade-proof','kept')"); err != nil {
		t.Fatal(err)
	}
	if err := v1.Close(); err != nil {
		t.Fatal(err)
	}
	s := baseWithBoxes(t, dir)
	var value string
	if err = s.DB.QueryRow("SELECT v FROM meta WHERE k='upgrade-proof'").Scan(&value); err != nil || value != "kept" {
		t.Fatal(value, err)
	}
	if _, err = s.DB.Exec("INSERT INTO managed_agents(machine,terminal,since) VALUES('local','t',1)"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, "hub.db.pre-1")); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeVersionFivePreservesApprovalAndManagementLinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	files, err := schema.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files[:5] {
		migration, err := schema.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.Exec(`PRAGMA user_version=5;
		INSERT INTO asks(id,machine,terminal,block_seq,dialog_hash,kind,opened_at,source,input_sha)
		VALUES('dialog','local','builder',1,'hash','permission',1,'hook',x'0102');
		INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('phone','Phone',X'00',X'00',1,1);
		INSERT INTO approval_holds(machine,terminal,boot_id,agent_pid,agent_start,device_id,since)
		VALUES('local','builder','boot',30,40,'phone',1);
		INSERT INTO managed_agents(machine,terminal,by_machine,by_terminal,since)
		VALUES('local','worker','local','manager',1),('local','anonymous',NULL,NULL,1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s := baseWithBoxes(t, dir)
	var source, digest, value string
	if err := s.DB.QueryRow("SELECT source,hex(input_sha) FROM asks WHERE id='dialog'").Scan(&source, &digest); err != nil || source != "hook" || digest != "0102" {
		t.Fatalf("approval source %q and hash %q: %v", source, digest, err)
	}
	var version, count int
	if err := s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 12 {
		t.Fatalf("user_version %d: %v", version, err)
	}
	if err := s.DB.QueryRow("SELECT terminal || '/' || by_terminal FROM managed_agents").Scan(&value); err != nil || value != "worker/manager" {
		t.Fatalf("unexpected surviving management link %q: %v", value, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM managed_agents").Scan(&count); err != nil || count != 1 {
		t.Fatalf("unexpected number of management links %d: %v", count, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM chat_switch").Scan(&count); err != nil || count != 0 {
		t.Fatalf("chat switch rows %d: %v", count, err)
	}
	var hold bool
	if err := s.DB.QueryRow("SELECT hold FROM approval_holds WHERE terminal='builder'").Scan(&hold); err != nil || !hold {
		t.Fatalf("existing process override lost on upgrade: %t, %v", hold, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM approval_defaults").Scan(&count); err != nil || count != 0 {
		t.Fatalf("upgrade should not create explicit approval defaults: %d, %v", count, err)
	}
}

func TestUpgradeVersionNinePreservesApprovalDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { old.Close() })
	files, err := schema.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files[:9] {
		migration, err := schema.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.Exec("PRAGMA user_version=9; INSERT INTO approval_defaults(harness) VALUES('codex')"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := baseWithBoxes(t, dir)
	var hold bool
	if err := s.DB.QueryRow("SELECT hold FROM approval_defaults WHERE harness='codex'").Scan(&hold); err != nil || !hold {
		t.Fatalf("existing Codex opt-in should remain on: %t, %v", hold, err)
	}
	var count int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM approval_defaults").Scan(&count); err != nil || count != 1 {
		t.Fatalf("migration should preserve the single explicit choice: %d, %v", count, err)
	}
}

func TestUpgradeVersionSixAssignsLegacyConversations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := schema.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files[:6] {
		migration, err := schema.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.Exec(`PRAGMA user_version=6;
		INSERT INTO threads(id,created_by,created_at,owner_of) VALUES
		  ('chat','owner',1,'agent:local/builder'),
		  ('unseen','owner',1,'agent:local/absent'),
		  ('agent-only','agent:local/builder',1,NULL);
		INSERT INTO sightings(machine,conv_key,kind,terminal,first_seen_at,last_seen_at,ended_at)
		  VALUES('local','claude/old','claude','builder',10,20,NULL),
		        ('local','claude/new','claude','builder',40,50,60),
		        ('local','claude/far','claude','builder',900,950,NULL),
		        ('remote','claude/another','claude','builder',32,38,NULL),
		        ('local','claude/wrong-terminal','claude','other',32,38,NULL);
		INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at,slot_key,sender_conv)
		  VALUES('before','chat',1,'owner','Owner',x'','',x'',0,5,99,NULL,NULL),
		        ('inside-open','chat',2,'owner','Owner',x'','',x'',0,15,99,NULL,NULL),
		        ('slot','chat',3,'owner','Owner',x'','',x'',0,16,99,'claude/slot','claude/send'),
		        ('read','chat',4,'owner','Owner',x'','',x'',0,17,99,NULL,'claude/conflict'),
		        ('send','chat',5,'agent:local/builder','Builder',x'','',x'',0,18,99,NULL,'claude/send'),
		        ('gap-near-old','chat',6,'owner','Owner',x'','',x'',0,24,99,NULL,NULL),
		        ('gap-near-new','chat',7,'owner','Owner',x'','',x'',0,35,99,NULL,NULL),
		        ('inside-ended','chat',8,'owner','Owner',x'','',x'',0,55,99,NULL,NULL),
		        ('far-gap','chat',9,'owner','Owner',x'','',x'',0,70,99,NULL,NULL),
		        ('unassigned','unseen',1,'owner','Owner',x'','',x'',0,35,99,NULL,NULL),
		        ('agent-only','agent-only',1,'agent:local/builder','Builder',x'','',x'',0,35,99,NULL,'claude/send');
		INSERT INTO deliveries(msg,recipient,state,read_conv) VALUES
		  ('slot','agent:local/builder','read','claude/read'),
		  ('read','agent:local/builder','read','claude/read');`); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := old.QueryRow("SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version'").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db := baseWithBoxes(t, dir)
	var after int64
	if err := db.DB.QueryRow("SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version'").Scan(&after); err != nil || after != before {
		t.Fatalf("backfill changed chat version from %d to %d: %v", before, after, err)
	}
	for id, want := range map[string]string{
		"before": "claude/old", "inside-open": "claude/old", "slot": "claude/slot", "read": "claude/read", "send": "claude/send",
		"gap-near-old": "claude/old", "gap-near-new": "claude/new", "inside-ended": "claude/new", "far-gap": "claude/new",
		"unassigned": "", "agent-only": "",
	} {
		var got sql.NullString
		if err := db.DB.QueryRow("SELECT chat_conv FROM messages WHERE id=?", id).Scan(&got); err != nil ||
			got.String != want || got.Valid != (want != "") {
			t.Errorf("%s: conversation %+v, want %q, %v", id, got, want, err)
		}
	}
}

func TestUpgradeVersionTenKeepsMessagesAndWipesFileLinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	files, err := schema.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files[:10] {
		migration, err := schema.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(migration)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.Exec(`PRAGMA user_version=10;
		INSERT INTO threads(id,created_by,created_at) VALUES('thread','author',1);
		INSERT INTO messages(id,thread,seq,sender,sender_label,req_sha,body,body_sha,body_bytes,created_at,expires_at)
		VALUES ('msg','thread',1,'author','Author',x'','[sample](note.txt)',x'',18,2,3)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := baseWithBoxes(t, dir)
	var body string
	if err := s.DB.QueryRow("SELECT body FROM messages WHERE id='msg'").Scan(&body); err != nil || body != "[sample](note.txt)" {
		t.Fatal(body, err)
	}
	records := func(want int) {
		t.Helper()
		var count int
		if err := s.DB.QueryRow("SELECT count(*) FROM message_file_links").Scan(&count); err != nil || count != want {
			t.Fatal(count, err)
		}
	}
	records(0)
	if _, err := s.DB.Exec(`INSERT INTO message_file_links(msg,occurrence,digest,machine,path) VALUES
		('msg',0,hex(zeroblob(32)),'fixture','/fixtures/note.txt'), ('msg',1,hex(zeroblob(32)),'fixture','/fixtures/note.txt')`); err != nil {
		t.Fatal(err)
	}
	records(2)
	if _, err := s.DB.Exec("UPDATE messages SET body=NULL,wiped_at=4 WHERE id='msg'"); err != nil {
		t.Fatal(err)
	}
	records(0)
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
