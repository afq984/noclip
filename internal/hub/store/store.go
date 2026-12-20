// Package store owns SQLite lifecycle, durable immediate transactions and retention.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql schema.sql
var schema embed.FS

type Retention struct{ Sends, Asks, Notifications time.Duration }

func DefaultRetention() Retention {
	return Retention{90 * 24 * time.Hour, 30 * 24 * time.Hour, 30 * 24 * time.Hour}
}

type Store struct {
	Retention      Retention
	DB             *sql.DB
	dir            string
	lock           *os.File
	mu             sync.Mutex
	lastCheckpoint time.Time
}

func PrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	i, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !i.IsDir() || i.Mode().Perm()&0077 != 0 {
		return errors.New("state directory must be private (0700)")
	}
	return nil
}

func Open(dir string) (*Store, error) {
	s, err := openBase(dir)
	if err != nil {
		return nil, err
	}
	if err = s.migrateBoxes(); err != nil {
		s.Close()
		return nil, fmt.Errorf("box schema: %w", err)
	}
	return s, nil
}

// Rollback tests rely on this path matching the last good hub's Open.
// Keep extension migrations in Open above.
func openBase(dir string) (*Store, error) {
	if err := PrivateDir(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "serve.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("hub is already serving or migrating")
	}
	s := &Store{dir: dir, lock: f, Retention: DefaultRetention()}
	path := filepath.Join(dir, "hub.db")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		s.Close()
		return nil, err
	}
	file.Close()
	if err = os.Chmod(path, 0600); err != nil {
		s.Close()
		return nil, err
	}
	s.DB, err = sql.Open("sqlite", path)
	if err != nil {
		s.Close()
		return nil, err
	}
	s.DB.SetMaxOpenConns(1)
	for _, q := range []string{"journal_mode=WAL", "synchronous=FULL", "foreign_keys=ON", "busy_timeout=5000", "secure_delete=ON", "temp_store=MEMORY"} {
		if _, err = s.DB.Exec("PRAGMA " + q); err != nil {
			s.Close()
			return nil, err
		}
	}
	if err = s.migrate(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error {
	var err error
	if s.DB != nil {
		err = s.DB.Close()
	}
	if s.lock != nil {
		syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		s.lock.Close()
	}
	return err
}

// Tx reserves the single connection before BEGIN IMMEDIATE. Callers must use c,
// never s.DB, inside f. The rollback also covers panics.
func (s *Store) Tx(ctx context.Context, f func(*sql.Conn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err = c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer c.ExecContext(context.Background(), "ROLLBACK")
	if err = f(c); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, "COMMIT")
	return err
}
func Version(ctx context.Context, c *sql.Conn) (int64, error) {
	var v int64
	err := c.QueryRowContext(ctx, "UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='send_version' RETURNING CAST(v AS INTEGER)").Scan(&v)
	return v, err
}

// Keep the update on live rows even when SQLite favors the primary key.
const endSightings = `UPDATE sightings INDEXED BY sightings_live_terminal
	SET ended_at=? WHERE machine=? AND terminal=? AND ended_at IS NULL`

func EndSightings(ctx context.Context, c *sql.Conn, machine, terminal string, at int64) error {
	_, err := c.ExecContext(ctx, endSightings, at, machine, terminal)
	return err
}

func (s *Store) Checkpoint() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.lastCheckpoint) < time.Minute {
		return
	}
	s.lastCheckpoint = time.Now()
	s.DB.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
}

// Additive extensions get their own markers in meta. Advance the base
// user_version only once the last good binary can read the new version.
// Rolling back the hub must never require restoring an older database.
func (s *Store) migrate() error {
	var v int
	if err := s.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	const latest = 12
	if v > latest {
		return errors.New("database schema is newer than this hub")
	}
	if v == latest {
		return nil
	}
	backup := filepath.Join(s.dir, "hub.db.pre-"+strconv.Itoa(v))
	if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
		// Reserve the backup path privately before VACUUM opens it.
		f, e := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		f.Close()
		if _, e = s.DB.Exec("VACUUM INTO ?", backup); e != nil {
			return e
		}
	}
	return s.Tx(context.Background(), func(c *sql.Conn) error {
		for next := v + 1; next <= latest; next++ {
			name := map[int]string{
				1:  "migrations/0001_init.sql",
				2:  "migrations/0002_managed.sql",
				3:  "migrations/0003_channel.sql",
				4:  "migrations/0004_channel_limits.sql",
				5:  "migrations/0005_exact_asks.sql",
				6:  "migrations/0006_chat.sql",
				7:  "migrations/0007_sighting_indexes.sql",
				8:  "migrations/0008_approval_defaults.sql",
				9:  "migrations/0009_chat_conversations.sql",
				10: "migrations/0010_approval_default_values.sql",
				11: "migrations/0011_file_links.sql",
				12: "migrations/0012_managed_managers.sql",
			}[next]
			b, err := schema.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err = c.ExecContext(context.Background(), string(b)); err != nil {
				return err
			}
			if _, err = c.ExecContext(context.Background(), fmt.Sprintf("PRAGMA user_version=%d", next)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Retain excludes open sends: their expiry is performed under sendq's lane locks.
func (s *Store) Retain(ctx context.Context, now time.Time) error {
	err := s.Tx(ctx, func(c *sql.Conn) error {
		for _, x := range []struct {
			q   string
			age time.Duration
		}{
			{"DELETE FROM asks WHERE closed_at < ?", s.Retention.Asks},
			{"DELETE FROM sends WHERE state='done' AND finished_at < ? AND id NOT IN (SELECT spent_by FROM asks WHERE spent_by IS NOT NULL)", s.Retention.Sends},
			{"DELETE FROM notifications WHERE decided_at < ?", s.Retention.Notifications},
			{"DELETE FROM pairing WHERE expires_at < ?", 0},
		} {
			if _, err := c.ExecContext(ctx, x.q, now.Add(-x.age).UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(s.dir, "hub.db.pre-*"))
	if err != nil {
		return err
	}
	for _, p := range paths {
		i, e := os.Stat(p)
		if e != nil {
			return e
		}
		if now.Sub(i.ModTime()) > 24*time.Hour {
			if e = os.Remove(p); e != nil {
				return fmt.Errorf("remove migration backup: %w", e)
			}
		}
	}
	s.Checkpoint()
	return nil
}

func (s *Store) ChatCheckpoint() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastCheckpoint = time.Now()
	s.DB.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
}

func (s *Store) BlobDir() string { return filepath.Join(s.dir, "blobs") }
