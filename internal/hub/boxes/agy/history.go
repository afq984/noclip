package agy

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const (
	readFor    = 5 * time.Second
	maxRow     = 8 << 20
	batchBytes = 4 << 20
	maxRows    = 64
	endStep    = 1 << 40 // leave space between steps within a browser's exact integers
)

// Stored is a conversation where this program runs, in a box too. Running includes a live process
// between prompts, even while it has nothing to say.
type Stored struct {
	Home, Session string
	Running       bool
	// Others is for one that isn't an agent of the hub's: whether a process has it open is known
	// only from File, and may have changed since Running was set by it.
	Others bool
}

// record is a row of the conversation. Its fields are named for the answer from a box.
type record struct {
	Idx, Kind, Status, Format int64
	Metadata, Detail, Body    []byte
	Large                     bool
}

type batch struct {
	Trajectory string
	Rows       []record // newest first
	Top        bool
}

var (
	ErrNotReady = errors.New("agy: conversation not created yet")
	ErrReplaced = errors.New("agy: conversation changed")
)

func (s Stored) path() string {
	return filepath.Join(s.Home, Folder, s.Session+".db")
}

// HasRecord checks for the conversation without opening the database.
func (s Stored) HasRecord() (bool, error) {
	if !directory(s.Home) || !uuid.MatchString(s.Session) {
		return false, ErrInput
	}
	info, err := os.Stat(s.path())
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil && info.Mode().IsRegular() && info.Size() > 0, err
}

func (s Stored) open() (*sql.DB, error) {
	if !directory(s.Home) || !uuid.MatchString(s.Session) {
		return nil, ErrInput
	}
	// Never open the database ourselves. Even closing an unrelated
	// descriptor can release SQLite's locks in this process.
	path := s.path()
	info, err := os.Stat(path)
	if os.IsNotExist(err) && s.Running {
		return nil, ErrNotReady
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrInput
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(50)"}
	if !s.Running || s.Others {
		// A plain read-only open in WAL mode can leave two side files.
		// A killed writer's WAL, on the other hand, can hold the last reply.
		if _, err := os.Stat(path + "-wal"); os.IsNotExist(err) {
			u.RawQuery += "&immutable=1"
		}
	}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxIdleConns(0)
	}
	return db, err
}

// The column references check the schema, including on an empty table.
// Guard the blobs in SQLite, before any can reach the driver.
const stepsSQL = `
SELECT idx,
       CASE WHEN typeof(step_type)='integer' THEN step_type ELSE -1 END,
       CASE WHEN typeof(status)='integer' THEN status ELSE -1 END,
       CASE WHEN typeof(step_format)='integer' THEN step_format ELSE -1 END, n > ?1,
       CASE WHEN n <= ?1 THEN metadata END,
       CASE WHEN n <= ?1 THEN error_details END,
       CASE WHEN n <= ?1 THEN step_payload END
FROM (SELECT idx, step_type, status, step_format, metadata, error_details, step_payload,
             coalesce(octet_length(metadata),0) + coalesce(octet_length(error_details),0) +
             coalesce(octet_length(step_payload),0) AS n
      FROM steps WHERE idx >= ?2 AND idx < ?3) ORDER BY idx DESC LIMIT ?4`

// End is the last step in the file, or -1 if there's none yet.
func (s Stored) End(ctx context.Context) (int64, error) {
	db, err := s.open()
	if errors.Is(err, ErrNotReady) {
		return -1, nil
	} else if err != nil {
		return 0, err
	}
	defer db.Close()
	var ready bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='steps')`).Scan(&ready); err != nil || !ready {
		return -1, err
	}
	end := int64(-1)
	return end, db.QueryRowContext(ctx, "SELECT coalesce(max(idx),-1) FROM steps").Scan(&end)
}

// copy reads [lo, hi). Only copied bytes escape this transaction. In
// particular even a slow decoder can't pin agy's WAL during shutdown.
func (s Stored) copy(ctx context.Context, lo, hi int64) (batch, error) {
	var b batch
	if err := ctx.Err(); err != nil {
		return b, err
	}
	db, err := s.open()
	if err != nil {
		return b, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return b, err
	}
	defer tx.Rollback()
	if s.Running {
		var ready bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='steps')`).Scan(&ready); err != nil {
			return b, err
		}
		if !ready {
			return b, ErrNotReady
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN cascade_id=? AND length(trajectory_id)=36
		THEN trajectory_id ELSE '' END FROM trajectory_meta`, s.Session).Scan(&b.Trajectory)
	if errors.Is(err, sql.ErrNoRows) && s.Running {
		return b, ErrNotReady
	}
	if err != nil {
		return b, err
	}
	if !uuid.MatchString(b.Trajectory) {
		return b, ErrReplaced
	}
	rows, err := tx.QueryContext(ctx, stepsSQL, maxRow, lo, hi, maxRows)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.Idx, &r.Kind, &r.Status, &r.Format, &r.Large, &r.Metadata, &r.Detail, &r.Body); err != nil {
			return b, err
		}
		b.Rows = append(b.Rows, r)
		size += len(r.Metadata) + len(r.Detail) + len(r.Body)
		if size >= batchBytes {
			break
		}
	}
	b.Top = len(b.Rows) < maxRows && size < batchBytes || len(b.Rows) > 0 && b.Rows[len(b.Rows)-1].Idx == 0
	return b, rows.Err()
}
