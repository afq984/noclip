package agy

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Folder has a database for each conversation, named by its session. It is below the user's home.
const Folder = ".gemini/antigravity-cli/conversations"

// File is a conversation's database as it lies there.
type File struct {
	At   time.Time // the last write
	Size int64
	// InUse says that a process has it open, or was killed before it could put everything in its
	// place. SQLite's side file is there for that long.
	InUse bool
}

func (s Stored) File() (f File, err error) {
	if !directory(s.Home) || !uuid.MatchString(s.Session) {
		return f, ErrInput
	}
	for _, suffix := range []string{"", "-wal"} {
		info, err := os.Stat(s.path() + suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return f, err
		}
		if !info.Mode().IsRegular() {
			return f, ErrInput
		}
		if f.Size += info.Size(); info.ModTime().After(f.At) {
			f.At = info.ModTime()
		}
		f.InUse = suffix != ""
	}
	return f, nil
}

// Head is the first of the user's messages that title makes something of, and the folder that the
// conversation was started in. A subagent's has no message of the user's: its task is a step of
// another type, 101.
func (s Stored) Head(ctx context.Context, title func(string) string) (name, folder string, err error) {
	db, err := s.open()
	if err != nil {
		return "", "", err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT step_payload FROM steps
		WHERE step_type=14 AND idx<1000 AND octet_length(step_payload)<=? ORDER BY idx LIMIT 20`, maxRow)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for name == "" && rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return "", "", err
		}
		name = title(strings.TrimSpace(unpack(body).text(19, 2)))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || name == "" {
		return "", "", err
	}
	var known bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='trajectory_metadata_blob')").Scan(&known); err != nil || !known {
		return name, "", err
	}
	var data []byte
	err = db.QueryRowContext(ctx, "SELECT data FROM trajectory_metadata_blob WHERE id='main' AND octet_length(data)<=?", maxRow).Scan(&data)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return name, "", err
	}
	said := unpack(data)
	for _, uri := range []string{said.text(7), said.text(1, 1)} {
		if u, err := url.Parse(uri); err == nil && u.Scheme == "file" && filepath.IsAbs(u.Path) {
			return name, filepath.Clean(u.Path), nil
		}
	}
	return name, "", nil
}
