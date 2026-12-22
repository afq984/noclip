package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// inside runs in the middle of any statement that calls test_inside().
var inside func()

func init() {
	sqlite.MustRegisterScalarFunction("test_inside", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		inside()
		return int64(1), nil
	})
}

// cancelStore is a store whose writes are remembered, to be found again
// after it is reopened. Its driver is the registered one, for test_inside.
type cancelStore struct {
	*Store
	dir  string
	n    int
	want map[string]bool // each key, and whether it was saved
}

func openCancel(t *testing.T) *cancelStore {
	t.Helper()
	db, err := sql.Open("sqlite", "")
	if err != nil {
		t.Fatal(err)
	}
	old := engine
	engine = db.Driver()
	db.Close()
	t.Cleanup(func() { engine = old })
	c := &cancelStore{dir: t.TempDir() + "/state", want: map[string]bool{}}
	if c.Store, err = Open(c.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func (c *cancelStore) key() string { c.n++; return fmt.Sprintf("test-%d", c.n) }

func (c *cancelStore) count(t *testing.T, key string) (n int) {
	t.Helper()
	if err := c.DB.QueryRow("SELECT count(*) FROM meta WHERE k=? OR k=?||'b'", key, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// healthy fails unless the connection has every setting, nothing holds a
// lock, and a transaction and a direct write both go through.
func (c *cancelStore) healthy(t *testing.T, after string) {
	t.Helper()
	for pragma, want := range map[string]string{"foreign_keys": "1", "journal_mode": "wal", "synchronous": "2", "busy_timeout": "5000", "secure_delete": "1", "temp_store": "2"} {
		var got string
		if err := c.DB.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Fatalf("after %s: %s is %q, want %q (%v)", after, pragma, got, want, err)
		}
	}
	var busy, log, done int
	if err := c.DB.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &done); err != nil || busy != 0 || log != 0 {
		t.Fatalf("after %s: a checkpoint is held up: busy %d, %d frames left (%v)", after, busy, log, err)
	}
	other, err := sql.Open("sqlite", c.dir+"/hub.db?_pragma=busy_timeout(0)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.Begin()
	if err != nil {
		t.Fatalf("after %s: another connection can't write: %v", after, err)
	}
	tx.Rollback()
	inTx, direct := c.key(), c.key()
	if err := c.Tx(t.Context(), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(t.Context(), "INSERT INTO meta(k,v) VALUES(?,'')", inTx)
		return err
	}); err != nil {
		t.Fatalf("after %s: a transaction: %v", after, err)
	}
	if _, err := c.DB.Exec("INSERT INTO meta(k,v) VALUES(?,'')", direct); err != nil {
		t.Fatalf("after %s: a direct write: %v", after, err)
	}
	c.want[inTx], c.want[direct] = true, true
}

// reopened closes the store, opens it again and finds what was saved.
func (c *cancelStore) reopened(t *testing.T) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	if c.Store, err = Open(c.dir); err != nil {
		t.Fatal(err)
	}
	for key, saved := range c.want {
		if n := c.count(t, key); (n > 0) != saved {
			t.Errorf("%s after reopening: %d rows, want saved %t", key, n, saved)
		}
	}
	c.healthy(t, "reopening")
}

type operation struct {
	name string
	run  func(c *cancelStore, ctx context.Context, key string) error
	// A direct write that returns rows can be saved though reading the row
	// was cancelled. Nothing else can be saved and report an error.
	rows bool
	want int
}

const (
	insert    = "INSERT INTO meta(k,v) VALUES(?,test_inside())"
	insertB   = "INSERT INTO meta(k,v) VALUES(?||'b',test_inside())"
	returning = " RETURNING v,test_inside()"
	selects   = "SELECT k,test_inside() FROM (SELECT ? AS k UNION ALL SELECT k FROM meta LIMIT 5)"
)

func inTx(statements ...string) func(*cancelStore, context.Context, string) error {
	return func(c *cancelStore, ctx context.Context, key string) error {
		return c.Tx(ctx, func(conn *sql.Conn) error {
			for _, q := range statements {
				if err := runOn(conn, ctx, q, key); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

func direct(q string) func(*cancelStore, context.Context, string) error {
	return func(c *cancelStore, ctx context.Context, key string) error { return runOn(c.DB, ctx, q, key) }
}

func runOn(on interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ctx context.Context, q, key string) error {
	var a, b any
	switch {
	case strings.HasPrefix(q, "SELECT"):
		rows, err := on.QueryContext(ctx, q, key)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(&a, &b); err != nil {
				return err
			}
		}
		return rows.Err()
	case strings.HasSuffix(q, returning):
		return on.QueryRowContext(ctx, q, key).Scan(&a, &b)
	}
	_, err := on.ExecContext(ctx, q, key)
	return err
}

var operations = []operation{
	{"a transaction's writes", inTx(insert, insertB), false, 2},
	{"a transaction's returned rows", inTx(insert+returning, insertB+returning), false, 2},
	{"a transaction's query, then writes", inTx(selects, insert, insertB), false, 2},
	{"a direct write", direct(insert), false, 1},
	{"a direct write's returned row", direct(insert + returning), true, 1},
	{"a direct query", direct(selects), false, 0},
}

// settle checks one operation's outcome: all of it saved, or none, and never
// success for a write that isn't there.
func (c *cancelStore) settle(t *testing.T, op operation, key, what string, err error) {
	t.Helper()
	n := c.count(t, key)
	if n != 0 && n != op.want || err == nil && n != op.want || err != nil && n != 0 && !op.rows {
		t.Fatalf("%s: %d of %d rows saved, and it returned %v", what, n, op.want, err)
	}
	if op.want > 0 {
		c.want[key] = n > 0
	}
	c.healthy(t, what)
}

// countdown is a context that ends at the n-th look at it.
type countdown struct {
	context.Context
	cancel func()
	left   atomic.Int64
}

func (c *countdown) Done() <-chan struct{} {
	if c.left.Add(-1) == 0 {
		c.cancel()
	}
	return c.Context.Done()
}

// The context ends at each point where anything looks at it.
func TestCancelAtEachLook(t *testing.T) {
	c := openCancel(t)
	inside = func() {}
	for _, op := range operations {
		looks := int64(0)
		for cancelled := true; cancelled; {
			looks++
			ctx, cancel := context.WithCancel(t.Context())
			look := &countdown{Context: ctx, cancel: cancel}
			look.left.Store(looks)
			key := c.key()
			err := op.run(c, look, key)
			cancelled = ctx.Err() != nil
			cancel()
			if !cancelled && err != nil {
				t.Fatalf("%s, not cancelled: %v", op.name, err)
			}
			c.settle(t, op, key, fmt.Sprintf("%s, cancelled at look %d", op.name, looks), err)
		}
		if looks < 3 {
			t.Errorf("%s looked at its context only %d times", op.name, looks)
		}
	}
	c.reopened(t)
}

// The context ends while SQLite is in the middle of a statement. What has
// started finishes, and what comes after it doesn't start.
func TestCancelInsideStatement(t *testing.T) {
	c := openCancel(t)
	sqliteConn := c.raw(t)
	for _, op := range operations {
		for at := 1; ; at++ {
			ctx, cancel := context.WithCancel(t.Context())
			calls := 0
			inside = func() {
				if calls++; calls != at {
					return
				}
				cancel()
				// Time for a driver that watches the context to interrupt.
				for end := time.Now().Add(100 * time.Millisecond); sqliteConn.IsValid() && time.Now().Before(end); time.Sleep(time.Millisecond) {
				}
			}
			key := c.key()
			err := op.run(c, ctx, key)
			cancel()
			reached := calls >= at
			inside = func() {}
			c.settle(t, op, key, fmt.Sprintf("%s, cancelled inside call %d", op.name, at), err)
			if c.raw(t) != sqliteConn {
				t.Fatalf("%s, cancelled inside call %d: the connection was replaced", op.name, at)
			}
			if reached && op.want == 2 && !errors.Is(err, context.Canceled) {
				t.Fatalf("%s, cancelled inside call %d, was committed: %v", op.name, at, err)
			}
			if !reached {
				if at == 1 || err != nil {
					t.Fatalf("%s: %d calls, %v", op.name, calls, err)
				}
				break
			}
		}
	}
	c.reopened(t)
}

// raw is the driver's own connection, under any wrapper.
func (c *cancelStore) raw(t *testing.T) (v driver.Validator) {
	t.Helper()
	conn, err := c.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Raw(func(dc any) error {
		if p, ok := dc.(plainConn); ok {
			dc = p.Conn
		}
		v = dc.(driver.Validator)
		return nil
	})
	return v
}

// The context ends while BEGIN IMMEDIATE waits for another connection's
// lock, and then the lock goes. The transaction it opened doesn't stay open.
func TestCancelInsideBegin(t *testing.T) {
	c := openCancel(t)
	other, err := sql.Open("sqlite", c.dir+"/hub.db?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	lock, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	key, done := c.key(), make(chan error, 1)
	inside = func() {}
	go func() { done <- operations[0].run(c, ctx, key) }()
	time.Sleep(50 * time.Millisecond) // it waits for the lock
	cancel()
	time.Sleep(50 * time.Millisecond)
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled in BEGIN: %v", err)
	}
	c.settle(t, operations[0], key, "a cancelled BEGIN", context.Canceled)
	c.reopened(t)
}

// database/sql must see no method that takes a context, or the driver would.
func TestDriverSeesNoContext(t *testing.T) {
	c := openCancel(t)
	conn, err := c.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Raw(func(dc any) error {
		s, err := dc.(driver.Conn).Prepare("SELECT 1")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		_, exec := dc.(driver.ExecerContext)
		_, query := dc.(driver.QueryerContext)
		_, prepare := dc.(driver.ConnPrepareContext)
		_, begin := dc.(driver.ConnBeginTx)
		_, stmtExec := s.(driver.StmtExecContext)
		_, stmtQuery := s.(driver.StmtQueryContext)
		if exec || query || prepare || begin || stmtExec || stmtQuery {
			t.Errorf("context methods: %t %t %t %t %t %t", exec, query, prepare, begin, stmtExec, stmtQuery)
		}
		return nil
	})
}

// failing is a driver that doesn't run some statements, or runs them and
// still fails.
type failing struct {
	driver.Driver
	skip, after []string
	opened      int
}
type failingConn struct {
	driver.Conn
	f *failing
}
type failingStmt struct {
	driver.Stmt
	ran bool
}

var errDriver = errors.New("the driver failed")

func (f *failing) Open(name string) (driver.Conn, error) {
	f.opened++
	c, err := f.Driver.Open(name)
	return failingConn{c, f}, err
}
func (c failingConn) Prepare(q string) (driver.Stmt, error) {
	if slices.Contains(c.f.skip, q) {
		return nil, errDriver
	}
	s, err := c.Conn.Prepare(q)
	if slices.Contains(c.f.after, q) {
		return failingStmt{Stmt: s}, err
	}
	return s, err
}
func (s failingStmt) Exec(args []driver.Value) (driver.Result, error) {
	if _, err := s.Stmt.Exec(args); err != nil {
		return nil, err
	}
	return nil, errDriver
}

// BEGIN, COMMIT and ROLLBACK can each fail. A connection that may still hold
// a transaction is replaced, and the new one has every setting.
func TestTxStatementFails(t *testing.T) {
	inside = func() {}
	for name, test := range map[string]struct {
		skip, after []string
		stop        bool // the function fails after its writes
		opened      int
		saved       bool
	}{
		"BEGIN":                         {skip: []string{"BEGIN IMMEDIATE"}, opened: 2},
		"BEGIN, once it's done":         {after: []string{"BEGIN IMMEDIATE"}, opened: 1},
		"COMMIT":                        {skip: []string{"COMMIT"}, opened: 1},
		"COMMIT, once it's done":        {after: []string{"COMMIT"}, opened: 2, saved: true},
		"ROLLBACK":                      {skip: []string{"ROLLBACK"}, stop: true, opened: 2},
		"COMMIT and ROLLBACK":           {skip: []string{"COMMIT", "ROLLBACK"}, opened: 2},
		"ROLLBACK, after a good COMMIT": {skip: []string{"ROLLBACK"}, opened: 1, saved: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := openCancel(t)
			f := &failing{Driver: engine}
			c.DB.Close()
			engine = f
			c.DB = sql.OpenDB(connector(c.dir + "/hub.db"))
			c.DB.SetMaxOpenConns(1)
			f.skip, f.after = test.skip, test.after
			key := c.key()
			err := c.Tx(t.Context(), func(conn *sql.Conn) error {
				for _, q := range []string{insert, insertB} {
					if err := runOn(conn, t.Context(), q, key); err != nil {
						return err
					}
				}
				if test.stop {
					return errors.New("stopped")
				}
				return nil
			})
			f.skip, f.after = nil, nil
			if (err == nil) != (name == "ROLLBACK, after a good COMMIT") {
				t.Fatalf("it returned %v", err)
			}
			if n := c.count(t, key); n != map[bool]int{true: 2}[test.saved] {
				t.Fatalf("%d rows saved, want saved %t", n, test.saved)
			}
			c.want[key] = test.saved
			c.healthy(t, name)
			if f.opened != test.opened {
				t.Errorf("%d connections opened, want %d", f.opened, test.opened)
			}
			c.reopened(t)
		})
	}
}

// A panic inside a transaction rolls it back.
func TestTxPanic(t *testing.T) {
	c := openCancel(t)
	inside = func() {}
	key := c.key()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		c.Tx(t.Context(), func(conn *sql.Conn) error {
			if err := runOn(conn, t.Context(), insert, key); err != nil {
				t.Error(err)
			}
			panic("stop")
		})
	}()
	c.settle(t, operations[0], key, "a panic", errors.New("panicked"))
	c.reopened(t)
}

// A caller waiting for the connection returns as soon as it's cancelled, and
// the transaction it waited for goes on.
func TestCancelWhileWaiting(t *testing.T) {
	c := openCancel(t)
	inside = func() {}
	holding, release := make(chan struct{}), make(chan struct{})
	first := c.key()
	done := make(chan error, 1)
	go func() {
		done <- c.Tx(t.Context(), func(conn *sql.Conn) error {
			if err := runOn(conn, t.Context(), insert, first); err != nil {
				return err
			}
			close(holding)
			<-release
			return runOn(conn, t.Context(), insertB, first)
		})
	}()
	<-holding
	for _, op := range operations {
		ctx, cancel := context.WithCancel(t.Context())
		key, waiting := c.key(), make(chan error, 1)
		go func() { waiting <- op.run(c, ctx, key) }()
		time.Sleep(10 * time.Millisecond)
		select {
		case err := <-waiting:
			t.Fatalf("%s didn't wait: %v", op.name, err)
		default:
		}
		cancel()
		select {
		case err := <-waiting:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: %v", op.name, err)
			}
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatalf("%s kept waiting after it was cancelled", op.name)
		}
		c.want[key] = false
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c.settle(t, operations[0], first, "the transaction they waited for", nil)
	c.reopened(t)
}
