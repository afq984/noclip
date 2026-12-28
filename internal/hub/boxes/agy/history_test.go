package agy

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t testing.TB, db *sql.DB, names ...string) {
	t.Helper()
	for _, name := range names {
		b, err := os.ReadFile("testdata/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, db, string(b))
	}
}

func execSQL(t testing.TB, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func database(t testing.TB, names ...string) (Source, *sql.DB) {
	t.Helper()
	s := Source{Home: t.TempDir(), Session: session, Running: true}
	if err := os.MkdirAll(filepath.Dir(s.path()), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	fixture(t, db, names...)
	return s, db
}

func TestWAL(t *testing.T) {
	s, db := database(t, "schema", "steps")
	// A committed update that's still only in the WAL.
	execSQL(t, db, "UPDATE steps SET status=8 WHERE idx=25")
	for _, running := range []bool{true, false} {
		s.Running = running
		b, err := s.copy(t.Context(), 0, endStep)
		if err != nil || len(b.rows) != 26 || !b.top || b.rows[0].status != 8 || b.rows[25].idx != 0 {
			t.Fatal(err, len(b.rows))
		}
	}
	// The last writer can checkpoint and remove both side files.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		dir, err := os.ReadDir(filepath.Dir(s.path()))
		if err != nil || len(dir) != 1 {
			t.Fatal(err, dir)
		}
		b, err := s.copy(t.Context(), 25, 26)
		if err != nil || len(b.rows) != 1 || b.rows[0].status != 8 {
			t.Fatal(err, b)
		}
	}
}

func TestEnd(t *testing.T) {
	s, db := database(t)
	ends := func(want int64, bad bool) {
		t.Helper()
		if got, err := s.End(t.Context()); (err != nil) != bad || !bad && got != want {
			t.Fatal(got, err)
		}
	}
	ends(-1, false)
	execSQL(t, db, "PRAGMA user_version=1") // file exists, still no tables
	ends(-1, false)
	fixture(t, db, "schema")
	ends(-1, false)
	fixture(t, db, "steps")
	ends(25, false)
	execSQL(t, db, "PRAGMA journal_mode=DELETE; PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE")
	ends(0, true)
	s.Session = id(9)
	ends(-1, false)
}

func TestSchema(t *testing.T) {
	s, db := database(t)
	check := func(want error) {
		t.Helper()
		_, err := s.copy(t.Context(), 0, endStep)
		if !errors.Is(err, want) {
			t.Fatalf("got %v want %v", err, want)
		}
	}
	check(ErrNotReady)
	execSQL(t, db, "PRAGMA user_version=1") // file exists, still no tables
	check(ErrNotReady)
	fixture(t, db, "schema")
	execSQL(t, db, `ALTER TABLE steps ADD COLUMN unrelated INT; PRAGMA user_version=42`)
	check(nil)
	execSQL(t, db, "UPDATE trajectory_meta SET cascade_id='wrong'")
	check(ErrReplaced)
	execSQL(t, db, "UPDATE trajectory_meta SET cascade_id=?", session)
	execSQL(t, db, `ALTER TABLE steps RENAME COLUMN metadata TO missing`)
	if _, err := s.copy(t.Context(), 0, endStep); err == nil {
		t.Fatal("missing column accepted")
	}
	s.Session = "../other"
	check(ErrInput)
	s.Session = id(9)
	check(ErrNotReady)
	s.Running = false
	check(os.ErrNotExist)
}

func TestBatch(t *testing.T) {
	s, db := database(t, "schema")
	execSQL(t, db, `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<100)
		INSERT INTO steps(idx,metadata,step_payload) SELECT i,X'01',zeroblob(CASE i WHEN 100 THEN ? ELSE 100 END) FROM n`, maxRow)
	b, err := s.copy(t.Context(), 0, endStep)
	if err != nil || b.top || len(b.rows) != 64 || !b.rows[0].large || b.rows[0].body != nil || b.rows[63].idx != 37 {
		t.Fatal(err, len(b.rows))
	}
	b, err = s.copy(t.Context(), 0, 37)
	if err != nil || !b.top || len(b.rows) != 37 {
		t.Fatal(err, len(b.rows))
	}
}

func TestNoIdleConnection(t *testing.T) {
	s, _ := database(t, "schema")
	db, err := s.open()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if stats := db.Stats(); stats.OpenConnections != 0 {
		t.Fatal("reader kept SQLite open", stats)
	}
}

func TestBatchByteLimit(t *testing.T) {
	s, db := database(t, "schema")
	execSQL(t, db, `INSERT INTO steps(idx, metadata, step_payload)
		VALUES (0,NULL,X'01'), (1,zeroblob(1048576),zeroblob(1048576)),
		(2,zeroblob(1048576),zeroblob(1048576))`)
	b, err := s.copy(t.Context(), 0, endStep)
	if err != nil || b.top || len(b.rows) != 2 || b.rows[1].idx != 1 {
		t.Fatal(err, b.top, len(b.rows))
	}
}
