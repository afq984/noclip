// Package agytest writes conversations as Antigravity does, for the tests of those that read them.
package agytest

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
)

// Conversation is one that a process has open, until Close.
type Conversation struct {
	*sql.DB
	t    testing.TB
	next int
}

// New is an empty one below a user's home. folder is where it was started, or "" for one that
// doesn't say it.
func New(t testing.TB, home, session, folder string) *Conversation {
	t.Helper()
	path := filepath.Join(home, agy.Folder, session+".db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	c := &Conversation{DB: db, t: t}
	c.Run("PRAGMA journal_mode=WAL")
	c.Run("CREATE TABLE trajectory_meta (trajectory_id text PRIMARY KEY, cascade_id text)")
	c.Run("CREATE TABLE trajectory_metadata_blob (id text PRIMARY KEY, data blob)")
	c.Run(`CREATE TABLE steps (idx integer PRIMARY KEY, step_type integer, status integer, metadata blob,
		error_details blob, step_payload blob, step_format integer NOT NULL DEFAULT 0)`)
	c.Run("INSERT INTO trajectory_meta VALUES ('30000000-0000-4000-8000-000000000001',?)", session)
	if folder != "" {
		c.Run("INSERT INTO trajectory_metadata_blob VALUES ('main',?)", Field(7, "file://"+folder))
	}
	return c
}

func (c *Conversation) Run(query string, args ...any) {
	c.t.Helper()
	if _, err := c.Exec(query, args...); err != nil {
		c.t.Fatal(err)
	}
}

// Asks adds a message of the user's.
func (c *Conversation) Asks(text string) {
	c.t.Helper()
	c.Step(14, 3, Field(19, string(Field(2, text))))
}

// Told adds words that aren't the user's: what another agent or Antigravity itself has to say. A
// subagent's conversation starts with its task as one of these.
func (c *Conversation) Told(text string) {
	c.t.Helper()
	c.Step(101, 3, Field(114, string(Field(4, string(Field(4, text))))))
}

// Says adds an answer, whole or still being written.
func (c *Conversation) Says(text string, whole bool) {
	c.t.Helper()
	status := 8
	if whole {
		status = 3
	}
	c.Step(15, status, Field(20, string(Field(1, text))))
}

// Step adds one of a kind.
func (c *Conversation) Step(kind, status int, body []byte) {
	c.t.Helper()
	meta := append(Field(12, "40000000-0000-4000-8000-000000000001"), Field(35, fmt.Sprintf("%032d", c.next))...)
	payload := binary.AppendUvarint([]byte{1 << 3}, uint64(kind))
	payload = append(payload, 4<<3, byte(status))
	c.Run("INSERT INTO steps(idx,step_type,status,metadata,step_payload) VALUES(?,?,?,?,?)",
		c.next, kind, status, meta, append(payload, body...))
	c.next++
}

// Field is a protobuf field that holds bytes.
func Field(number uint64, data string) []byte {
	b := binary.AppendUvarint(nil, number<<3|2)
	return append(binary.AppendUvarint(b, uint64(len(data))), data...)
}
