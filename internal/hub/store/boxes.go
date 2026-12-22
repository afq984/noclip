package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
)

// First box-aware deployment freezes the version 1 definitions. On reopen we compare the
// stored SQL, including the text of each constraint and index predicate.
// Advance box_schema only when the last good binary can read the new
// version. Until then, give each additive extension its own marker.
//
//go:embed boxes.sql
var boxSchema string

// Run after the base migration on every open, including version 12.
// A missing marker is safe to initialise only in an empty box namespace.
func (s *Store) migrateBoxes(install bool) error {
	ctx := context.Background()
	return s.Tx(ctx, func(c *sql.Conn) error {
		var version any
		err := c.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='box_schema'").Scan(&version)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		fresh := err == sql.ErrNoRows
		if !fresh && version != "1" {
			v, _ := version.(string)
			if n, err := strconv.Atoi(v); err == nil && n > 1 && v == strconv.Itoa(n) {
				return fmt.Errorf("version %d is newer than this hub", n)
			}
			return errors.New("unsupported version")
		}
		got, err := boxObjects(ctx, c)
		if err != nil {
			return err
		}
		if fresh {
			if len(got) != 0 {
				return errors.New("box objects without a version")
			}
			if !install {
				return nil
			}
			if _, err := c.ExecContext(ctx, boxSchema); err != nil {
				return err
			}
			return c.QueryRowContext(ctx, "INSERT INTO meta(k,v) VALUES('box_schema','1') RETURNING v").Scan(&version)
		}
		want, err := expectedBoxObjects()
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) {
			return errors.New("incomplete or conflicting definitions for version 1")
		}
		return nil
	})
}

type boxObject struct{ kind, name, definition string }

// Reserve boxes and box_* including indexes and triggers on those tables.
func boxObjects(ctx context.Context, c *sql.Conn) ([]boxObject, error) {
	rows, err := c.QueryContext(ctx, `SELECT type, name, coalesce(sql,'') FROM sqlite_schema
		WHERE lower(name) = 'boxes' OR lower(name) GLOB 'box_*'
		   OR lower(tbl_name) = 'boxes' OR lower(tbl_name) GLOB 'box_*'
		ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var objects []boxObject
	for rows.Next() {
		var obj boxObject
		if err := rows.Scan(&obj.kind, &obj.name, &obj.definition); err != nil {
			return nil, err
		}
		objects = append(objects, obj)
	}
	return objects, rows.Err()
}

// SQLite stores the text inside each CREATE statement verbatim, including
// comments. Load the frozen SQL once to get the exact definitions to compare.
var expectedBoxObjects = sync.OnceValues(func() ([]boxObject, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, boxSchema); err != nil {
		return nil, err
	}
	return boxObjects(ctx, c)
})
