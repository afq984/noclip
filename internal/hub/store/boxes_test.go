package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/store/storetest"
)

const boxTables = `('boxes','box_folders','box_settings','box_instances','box_starts','box_processes',
	'box_requests','box_sends','box_inputs','box_events','box_drivers','box_stream_ranges')`

const createBox = `INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
	create_device,create_key,create_label,create_harnesses)
	VALUES(?1, 'saved', 1, 'creating', '/home', '/config', '/data', '/run', '/state','dev',?1,'saved','[]')`

func execSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func checkBoxSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	const want = "box_active_instance,box_event_match,box_event_turn,box_expected_job,box_final_interrupt,box_origin_job,box_pending_input," +
		"box_pending_start,box_question_claim,box_request_held,box_request_job,box_request_line,box_resume_job,box_send_sync,box_session_driver," +
		"box_drivers,box_events,box_folders,box_inputs,box_instances,box_processes,box_requests,box_sends,box_settings,box_starts,box_stream_ranges,boxes,box_result_count"
	var base int
	var marker, names string
	err := db.QueryRow(`SELECT user_version, (SELECT quote(v) FROM meta WHERE k='box_schema'),
		(SELECT group_concat(name ORDER BY type,name) FROM sqlite_schema
		 WHERE tbl_name IN `+boxTables+` AND sql IS NOT NULL)
		FROM pragma_user_version`).Scan(&base, &marker, &names)
	if err != nil || base != 12 || marker != "'1'" || names != want {
		t.Fatalf("want base 12 and box schema 1, got %d and %s, objects %q: %v", base, marker, names, err)
	}
}

func TestOpenAcrossBoxDrafts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	original := boxSchema
	defer func() { boxSchema = original }()
	// Neither ordinary open should install its embedded draft. Only
	// the later draft should reach the store when explicitly requested.
	for i, draft := range []string{original, original + "\nCREATE TABLE box_later(id INTEGER PRIMARY KEY);"} {
		boxSchema = draft
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			execSQL(t, s.DB, "INSERT INTO meta VALUES('saved','kept')")
		}
		var kept string
		var count int
		err = s.DB.QueryRow(`SELECT v, (SELECT count(*) FROM meta WHERE k='box_schema') +
			(SELECT count(*) FROM sqlite_schema WHERE name='boxes' OR name GLOB 'box_*')
			FROM meta WHERE k='saved'`).Scan(&kept, &count)
		if err != nil || kept != "kept" || count != 0 {
			t.Fatalf("draft %d: %q, %d box objects or markers: %v", i, kept, count, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s, err := OpenWithBoxes(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	execSQL(t, s.DB, "INSERT INTO box_later DEFAULT VALUES")
}

// Exercise the pre-box open path and the original store operations on a
// database already migrated by OpenWithBoxes, including upgrades from older fixtures.
func baseWithBoxes(t *testing.T, dir string) *Store {
	t.Helper()
	first, err := OpenWithBoxes(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkBoxSchema(t, first.DB)
	check := storetest.PopulateBoxes(t, first.DB)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		checkBoxSchema(t, s.DB)
		check(s.DB)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		last, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer last.Close()
		checkBoxSchema(t, last.DB)
		check(last.DB)
	})
	checkBoxSchema(t, s.DB)
	return s
}

func TestBoxMigrationInterrupted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := openBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A version-12 store with legacy data. Abort the last statement after
	// all the DDL has run, leaving rollback to the migration transaction.
	execSQL(t, s.DB, `INSERT INTO meta VALUES('legacy','kept');
		CREATE TRIGGER interrupt BEFORE INSERT ON meta WHEN NEW.k='box_schema'
		BEGIN SELECT RAISE(ABORT, 'interrupted'); END`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenWithBoxes(dir); err == nil {
		got.Close()
		t.Fatal("migration ignored the interruption")
	} else if !strings.Contains(err.Error(), "interrupted") {
		t.Fatal(err)
	}

	s, err = openBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	var partial int
	if err := s.DB.QueryRow(`SELECT (SELECT count(*) FROM meta WHERE k='box_schema') +
		(SELECT count(*) FROM sqlite_schema WHERE tbl_name IN ` + boxTables + `)`).Scan(&partial); err != nil || partial != 0 {
		t.Fatalf("partial box migration: %d, %v", partial, err)
	}
	execSQL(t, s.DB, "DROP TRIGGER interrupt")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Retry, then reopen the committed store. No replay or replacement.
	var generation int
	for attempt := range 2 {
		s, err := OpenWithBoxes(dir)
		if err != nil {
			t.Fatal(err)
		}
		checkBoxSchema(t, s.DB)
		var value string
		if err := s.DB.QueryRow("SELECT v FROM meta WHERE k='legacy'").Scan(&value); err != nil || value != "kept" {
			t.Fatalf("legacy data %q: %v", value, err)
		}
		var current int
		if err := s.DB.QueryRow("PRAGMA schema_version").Scan(&current); err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			generation = current
			execSQL(t, s.DB, createBox, "b-saved")
		} else if current != generation {
			t.Fatalf("schema rewritten on reopen: %d -> %d", generation, current)
		} else if err := s.DB.QueryRow("SELECT label FROM boxes WHERE id='b-saved'").Scan(&value); err != nil || value != "saved" {
			t.Fatalf("saved box %q: %v", value, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBoxSchemaRefusal(t *testing.T) {
	for name, change := range map[string]string{
		"future":        `UPDATE meta SET v='2' WHERE k='box_schema'`,
		"empty":         `UPDATE meta SET v='' WHERE k='box_schema'`,
		"noncanonical":  `UPDATE meta SET v='01' WHERE k='box_schema'`,
		"blob":          `UPDATE meta SET v=x'31' WHERE k='box_schema'`,
		"lost marker":   `DELETE FROM meta WHERE k='box_schema'`,
		"lost table":    `DROP TABLE box_events`,
		"lost index":    `DROP INDEX box_pending_start`,
		"wrong index":   `DROP INDEX box_pending_start; CREATE INDEX box_pending_start ON box_starts(box)`,
		"wrong table":   `ALTER TABLE box_events ADD COLUMN unexpected INTEGER`,
		"extra object":  `CREATE VIEW box_unknown AS SELECT 1`,
		"extra index":   `CREATE INDEX by_label ON boxes(label)`,
		"extra trigger": `CREATE TRIGGER audit AFTER DELETE ON box_events BEGIN SELECT 1; END`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s, err := OpenWithBoxes(dir)
			if err != nil {
				t.Fatal(err)
			}
			execSQL(t, s.DB, createBox, "b-saved")
			execSQL(t, s.DB, change)
			snapshot := func(s *Store) string {
				t.Helper()
				defer s.Close()
				var got string
				err := s.DB.QueryRow(`SELECT schema_version || '/' || user_version || '/' ||
					quote((SELECT v FROM meta WHERE k='box_schema')) || '/' || label
					FROM pragma_schema_version, pragma_user_version, boxes WHERE id='b-saved'`).Scan(&got)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			before := snapshot(s)
			for _, openStore := range []func(string) (*Store, error){Open, OpenWithBoxes} {
				if got, err := openStore(dir); err == nil {
					got.Close()
					t.Fatal("accepted incompatible box schema")
				} else if name == "future" && !strings.Contains(err.Error(), "version 2 is newer than this hub") {
					t.Fatalf("missing version in diagnostic: %v", err)
				} else if !strings.Contains(err.Error(), "box schema") {
					t.Fatal(err)
				}
			}
			// The base-only reader can still open the unchanged database.
			s, err = openBase(dir)
			if err != nil {
				t.Fatal(err)
			}
			if after := snapshot(s); after != before {
				t.Fatalf("modified rejected store: %s -> %s", before, after)
			}
		})
	}
}

func TestBoxMigrationNeedsEmptyNamespace(t *testing.T) {
	for name, change := range map[string]string{
		"unmarked object": `CREATE VIEW BOX_unrelated AS SELECT 1`,
		"marker alone":    `INSERT INTO meta VALUES('box_schema','1')`,
		"skipped marker":  `CREATE TRIGGER skip BEFORE INSERT ON meta WHEN NEW.k='box_schema' BEGIN SELECT RAISE(IGNORE); END`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s, err := openBase(dir)
			if err != nil {
				t.Fatal(err)
			}
			execSQL(t, s.DB, change)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if got, err := OpenWithBoxes(dir); err == nil {
				got.Close()
				t.Fatal("accepted incomplete box schema")
			} else if !strings.Contains(err.Error(), "box schema") {
				t.Fatal(err)
			}
			s, err = openBase(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var count int
			if err := s.DB.QueryRow("SELECT count(*) FROM sqlite_schema WHERE tbl_name IN " + boxTables).Scan(&count); err != nil || count != 0 {
				t.Fatalf("created %d box objects: %v", count, err)
			}
		})
	}
}

func TestBoxSendRecords(t *testing.T) {
	s := baseWithBoxes(t, filepath.Join(t.TempDir(), "state"))
	db, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Rollback()
	reject := func(query, want string) {
		t.Helper()
		if _, err := db.Exec(query); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want %q, got %v", query, want, err)
		}
	}
	// A refusal has an address but need not have a parent. Future kinds fit.
	if _, err := db.Exec(`UPDATE box_sends SET kind='answer' WHERE box='missing'`); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		"device_id=''", "rid=substr(rid,1,64)", "rid=rid||'0'", "rid='c'||substr(rid,2)",
		"rid=substr(rid,1,64)||'F'", "rid=substr(rid,1,63)||char(0)||'1'",
		"req_sha=NULL", "req_sha=zeroblob(31)", "box=''", "box=NULL", "agent=NULL", "agent=''",
		"kind=NULL", "kind=''", "reason=NULL", "reason=''", "reason=printf('%065d',0)",
		"accepted_at=NULL", "version=0",
	} {
		reject("UPDATE box_sends SET "+change+" WHERE box='missing'", "CHECK constraint failed")
	}
	for _, change := range []string{
		"req_sha=zeroblob(32)", "agent='a'", "kind='answer'", "reason='expired'", "accepted_at=1",
	} {
		reject("UPDATE box_sends SET "+change+" WHERE box IS NULL", "CHECK constraint failed")
	}
	reject(`UPDATE box_sends SET device_id='device' WHERE device_id='phone'`, "UNIQUE constraint failed: box_sends.device_id, box_sends.rid")
	reject(`UPDATE box_sends SET hub_id=1 WHERE hub_id=3`, "UNIQUE constraint failed: box_sends.box, box_sends.hub_id")
	reject(`UPDATE box_sends SET box='c' WHERE hub_id=3`, "FOREIGN KEY constraint failed")
	reject(`DELETE FROM boxes WHERE id='b'`, "FOREIGN KEY constraint failed")
	// Deletion can keep the keys without keeping the box or any send details.
	if _, err := db.Exec(`UPDATE box_sends SET box=NULL,agent=NULL,kind=NULL,req_sha=NULL,hub_id=NULL,
		reason=NULL,accepted_at=NULL WHERE box='b';
		DELETE FROM boxes WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	var spent int
	if err := db.QueryRow("SELECT count(*) FROM box_sends WHERE box IS NULL").Scan(&spent); err != nil || spent != 3 {
		t.Fatalf("spent keys after deletion: %d, %v", spent, err)
	}
	reject(`INSERT INTO box_sends(device_id,rid,at,version) VALUES('device',printf('b%064x',3),10,5)`,
		"UNIQUE constraint failed: box_sends.device_id, box_sends.rid")
}

func TestBoxSendFallback(t *testing.T) {
	s := baseWithBoxes(t, filepath.Join(t.TempDir(), "state"))
	ctx := t.Context()
	var next int64
	if err := s.Tx(ctx, func(c *sql.Conn) error {
		var err error
		next, err = Version(ctx, c)
		return err
	}); err != nil || next != 5 {
		t.Fatalf("next version after box sends: %d, %v", next, err)
	}
	execSQL(t, s.DB, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at)
		VALUES('device','owner',x'01',x'02',1,2)`)
	const terminal = `INSERT INTO sends(device_id,rid,req_sha,machine,terminal,kind,aim,state,client_at,accepted_at,version)
		VALUES('device',?,zeroblob(32),'local','t','text','{}','queued',1,2,?)`
	rid := "b" + strings.Repeat("0", 63) + "1"
	if _, err := s.DB.Exec(terminal, rid, next); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed: length(rid)") {
		t.Fatalf("terminal queue accepted a box RID or failed for another reason: %v", err)
	}
	execSQL(t, s.DB, terminal, rid[:64], next)
	var open int
	if err := s.DB.QueryRow("SELECT count(*) FROM sends WHERE state<>'done'").Scan(&open); err != nil || open != 1 {
		t.Fatalf("fallback sees %d open sends, %v", open, err)
	}
}

func TestBoxRecordsStayLocal(t *testing.T) {
	s, err := OpenWithBoxes(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB
	// Both boxes use the same instance, process, jobs, IDs and session.
	for _, box := range []string{"a", "b"} {
		execSQL(t, db, createBox, box)
		execSQL(t, db, `INSERT INTO box_folders VALUES(?,'home',123,456,789)`, box)
		execSQL(t, db, `INSERT INTO box_settings VALUES(?,1,'program','[]','[]','/state','[]')`, box)
		execSQL(t, db, `UPDATE boxes SET desired_revision=1, launch_revision=1, phase='running' WHERE id=?`, box)
		execSQL(t, db, `INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at,last_start_id)
			VALUES(?,'i',1,1,5,2)`, box)
		execSQL(t, db, `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision)
			VALUES(?,'i',1,'job','agent','user','start','test',1)`, box)
		execSQL(t, db, `UPDATE box_starts SET outcome='started',process=7 WHERE box=? AND start_id=1`, box)
		execSQL(t, db, `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision)
			VALUES(?,'i',2,'next','agent','user','copy','test',1)`, box)
		execSQL(t, db, `INSERT INTO box_processes(box,instance,process,last_input_id) VALUES(?,'i',7,1)`, box)
		execSQL(t, db, `INSERT INTO box_drivers(box,agent,job,harness,session,turn,disposition) VALUES(?,'agent','job','test','session','turn','unknown')`, box)
		execSQL(t, db, `INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,turn,question,claimed,state)
			VALUES(?,1,'user','reply','job','answer','turn','q',1,'dispatched')`, box)
		execSQL(t, db, `INSERT INTO box_inputs(box,instance,process,input_id,source,request_key)
			VALUES(?,'i',7,1,'user','reply')`, box)
		execSQL(t, db, `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,version,payload,decision)
			VALUES(?,'i',7,'stdout',10,0,'ask',1,x'01','recorded')`, box)
	}

	execSQL(t, db, `INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha)
		VALUES('a',2,'user','extra','job','message','held',zeroblob(32)),('b',2,'user','b-only','job','message','held',zeroblob(32))`)
	// Repeat each contested operation after its owner releases the slot.
	const (
		newInstance = `INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('a','new',1,1,6)`
		// A different source may use the same request key.
		newStart = `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision)
			VALUES('a','i',3,'other','agent','another','start','test',1)`
		newInput = `INSERT INTO box_inputs VALUES('a','i',7,2,'user','extra','pending')`
		newClaim = `UPDATE box_requests SET kind='answer',turn='turn',question='q',claimed=1,state='dispatched'
			WHERE box='a' AND request_key='extra'`
		newDriver = `INSERT INTO box_drivers(box,agent,job,harness,session,turn,disposition) VALUES('a','other','next','test','session',NULL,'starting')`
		unique    = "UNIQUE constraint failed: "
		check     = "CHECK constraint failed: "
		fk        = "FOREIGN KEY constraint failed"
	)
	for _, tc := range []struct{ name, query, want string }{
		{"folder role", `UPDATE box_folders SET role='other' WHERE box='b'`, check + "role IN"},
		{"folder box", `INSERT INTO box_folders VALUES('missing','data',3,0,0)`, fk},
		{"folder twice", `INSERT INTO box_folders VALUES('a','home',3,0,0)`, unique + "box_folders.box, box_folders.role"},
		{"folder inode", `UPDATE box_folders SET inode=0`, check + "inode"},
		{"folder birth", `UPDATE box_folders SET birth_nsec=1000000000`, check + "birth_nsec"},
		{"creation key", `UPDATE boxes SET create_key='a' WHERE id='b'`, unique + "boxes.create_device, boxes.create_key"},
		{"missing creator", `UPDATE boxes SET create_device=''`, check + "create_device"},
		{"empty creation key", `UPDATE boxes SET create_key='' WHERE id='a'`, check + "length"},
		{"long creation key", `UPDATE boxes SET create_key=substr(hex(zeroblob(33)),1,65) WHERE id='a'`, check + "length"},
		{"malformed creation key", `UPDATE boxes SET create_key='x/y' WHERE id='a'`, check + "length(CAST(create_key AS BLOB))"},
		{"NUL in creation key", `UPDATE boxes SET create_key='a'||char(0)||'b' WHERE id='a'`, check + "length(CAST(create_key AS BLOB))"},
		{"initial harnesses", `UPDATE boxes SET create_harnesses='{}'`, check + "json_type(create_harnesses)"},
		{"active instance", newInstance, unique + "box_instances.box"},
		{"pending start", newStart, unique + "box_starts.box, box_starts.instance"},
		{"pending input", newInput, unique + "box_inputs.box, box_inputs.instance, box_inputs.process"},
		{"second answer", newClaim, unique + "box_requests.box, box_requests.job, box_requests.turn, box_requests.question"},
		{"driver in doubt", newDriver, unique + "box_drivers.box, box_drivers.harness, box_drivers.session"},
		{"start key", `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision,outcome)
			VALUES('a','i',3,'other','agent','user','start','test',1,'notStarted')`,
			unique + "box_starts.box, box_starts.source, box_starts.request_key"},
		{"driver job", `INSERT INTO box_drivers(box,agent,job,harness,session,turn,disposition) VALUES('a','another','job','test','another',NULL,'starting')`,
			unique + "box_drivers.box, box_drivers.job"},
		{"reused request", `INSERT INTO box_inputs VALUES('a','i',7,2,'user','reply','written')`,
			unique + "box_inputs.box, box_inputs.source, box_inputs.request_key"},
		{"foreign request", `INSERT INTO box_inputs VALUES('a','i',7,2,'user','b-only','written')`, fk},
		{"unstarted process", `INSERT INTO box_processes(box,instance,process) VALUES('a','i',8)`, fk},
		{"missing instance", `UPDATE box_starts SET instance='absent' WHERE job='next'`, fk},
		{"desired revision", `UPDATE boxes SET desired_revision=2`, fk},
		{"missing desired revision", `UPDATE boxes SET phase='stopped',desired_revision=NULL`, check + "desired_revision IS NOT NULL"},
		{"phase", `UPDATE boxes SET phase='unknown'`, check + "phase IN"},
		{"starting revision", `UPDATE boxes SET phase='starting',launch_revision=NULL`, check + "launch_revision IS NOT NULL"},
		{"running revision", `UPDATE boxes SET launch_revision=NULL`, check + "launch_revision IS NOT NULL"},
		{"stopping revision", `UPDATE boxes SET phase='stopping',launch_revision=NULL`, check + "launch_revision IS NOT NULL"},
		{"picks", `UPDATE box_settings SET picks='[1]'`, check + "picks = '[]'"},
		{"retirement", `UPDATE box_instances SET retired_at=6`, check + "(retired_at IS NULL) = (retired_reason IS NULL)"},
		{"no process", `UPDATE box_starts SET outcome='started' WHERE job='next'`, check + "(outcome = 'started')"},
		{"unknown process", `UPDATE box_starts SET outcome='unknown', process=8 WHERE job='next'`, check + "(outcome = 'started')"},
		{"zero process", `UPDATE box_starts SET outcome='started',process=0 WHERE job='next'`, check + "process > 0"},
		{"negative offset", `UPDATE box_processes SET stderr_consumed=-1`, check + "stderr_consumed >= 0"},
		{"adapter version", `UPDATE box_processes SET adapter_state=x'01'`, check + "(adapter_version IS NULL) = (adapter_state IS NULL)"},
		{"adapter size", `UPDATE box_processes SET adapter_version=1,adapter_state=zeroblob(20971521)`, check + "length(adapter_state)"},
		{"event size", `UPDATE box_events SET payload=zeroblob(20971521)`, check + "length(payload)"},
		{"zero ID", `UPDATE box_inputs SET input_id=0`, check + "input_id > 0"},
		{"login bytes", `UPDATE box_requests SET kind='login', body=x'01',body_sha=NULL WHERE request_key='extra'`, check + "kind <> 'login'"},
		{"login digest", `UPDATE box_requests SET kind='login', body_sha=x'02' WHERE request_key='extra'`, check + "kind <> 'login'"},
	} {
		if _, err := db.Exec(tc.query); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.want, err)
		}
	}
	execSQL(t, db, `UPDATE box_inputs SET outcome='notWritten' WHERE box='a'`)
	execSQL(t, db, `UPDATE box_requests SET claimed=0 WHERE box='a'`)
	execSQL(t, db, newClaim)
	execSQL(t, db, newInput)
	execSQL(t, db, `UPDATE box_inputs SET outcome='written' WHERE box='a' AND input_id=2`)
	execSQL(t, db, `INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha)
		VALUES('a',3,'user','later','job','message','dispatched',zeroblob(32))`)
	execSQL(t, db, `INSERT INTO box_inputs VALUES('a','i',7,3,'user','later','pending')`)
	execSQL(t, db, `UPDATE box_drivers SET disposition='ended' WHERE box='a'`)
	execSQL(t, db, newDriver)
	execSQL(t, db, `UPDATE box_starts SET outcome='notStarted' WHERE box='a' AND job='next'`)
	execSQL(t, db, newStart)
	execSQL(t, db, `UPDATE box_instances SET retired_at=6,retired_reason='stopped' WHERE box='a'`)
	execSQL(t, db, newInstance)
	execSQL(t, db, `DELETE FROM boxes WHERE id='a'`)
	for table, want := range map[string]int{
		"boxes": 1, "box_folders": 1, "box_settings": 1, "box_instances": 1, "box_starts": 2, "box_processes": 1,
		"box_requests": 2, "box_inputs": 1, "box_events": 1, "box_drivers": 1,
	} {
		key := "box"
		if table == "boxes" {
			key = "id"
		}
		var total, survivors int
		query := "SELECT count(*), count(*) FILTER (WHERE " + key + "='b') FROM " + table
		if err := db.QueryRow(query).Scan(&total, &survivors); err != nil || total != want || survivors != want {
			t.Errorf("%s: %d rows, %d in b: %v", table, total, survivors, err)
		}
	}
}

func TestBoxRevisionHistory(t *testing.T) {
	s, err := OpenWithBoxes(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB
	execSQL(t, db, createBox, "a")
	for revision := 1; revision <= 4; revision++ {
		execSQL(t, db, `INSERT INTO box_settings VALUES('a',?,'program','[]','[]','/state','[]')`, revision)
	}
	// Use distinct revisions so each foreign key has to protect its own history.
	execSQL(t, db, `UPDATE boxes SET desired_revision=4,launch_revision=3,phase='running' WHERE id='a'`)
	execSQL(t, db, `INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at)
		VALUES('a','i',1,1,5)`)
	execSQL(t, db, `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision)
		VALUES('a','i',1,'job','agent','user','start','test',2)`)
	for _, revision := range []int{1, 2, 3, 4} {
		_, err := db.Exec(`DELETE FROM box_settings WHERE box='a' AND revision=?`, revision)
		if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
			t.Fatalf("revision %d: want history to block deletion, got %v", revision, err)
		}
	}
}

// The box host's home is the user's own, so no record may lead to deleting it,
// filling it or copying a login into it. Every other box may.
func TestHostBoxRules(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.migrateBoxes(true); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, "PRAGMA foreign_keys=0") // only the rules of one row are under test
	for _, id := range []string{"host", "b-1"} {
		execSQL(t, s.DB, createBox, id)
		for _, q := range []string{
			`UPDATE boxes SET phase='deleting' WHERE id=?1`,
			`INSERT INTO box_folders VALUES(?1,'home',1,1,1)`,
			`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,harness,revision)
				VALUES(?1,'i',1,'j','login','dev','k','claude',1)`,
			`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state) VALUES(?1,1,'dev','k','j','login','held')`,
		} {
			_, err := s.DB.Exec(q, id)
			if refused := err != nil && strings.Contains(err.Error(), "CHECK constraint"); refused != (id == "host") || id != "host" && err != nil {
				t.Errorf("%s: %s: %v", id, q, err)
			}
		}
	}
}

// Install on a base-only database, then remove a box through a connection
// that knows nothing of this extension. No explicit cleanup on downgrade.
func TestPresentedChangesRollback(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.InstallBoxes(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		execSQL(t, s.DB, createBox, id)
		execSQL(t, s.DB, "INSERT INTO presented_changes(box,number) VALUES(?,1)", id)
		execSQL(t, s.DB, `INSERT INTO change_revisions(box,number,revision,agent,run,harness,request_key,digest,title,at,files,added,removed,bytes,parser)
		 VALUES(?,1,1,'a','r','codex','k',zeroblob(32),'t',1,1,1,0,3,1)`, id)
		execSQL(t, s.DB, "INSERT INTO change_diffs VALUES(last_insert_rowid(),x'010203')")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openBase(dir)
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.DB, "DELETE FROM boxes WHERE id='a'")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenWithBoxes(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, table := range []string{"presented_changes", "change_revisions", "change_diffs"} {
		var n int
		if err := s.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 1 {
			t.Fatal(table, n, err)
		}
	}
}
