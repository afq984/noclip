package boxes

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
	"golang.org/x/sys/unix"
)

func creation() CreateRequest {
	return CreateRequest{Device: "dev_phone", Key: "Create-1", Label: "work", Harnesses: []string{"codex", "agy", "codex"}}
}

func (f *fixture) created(t *testing.T, q CreateRequest, fresh bool) box {
	t.Helper()
	b, first, err := f.create(t.Context(), q, paths)
	check(t, err)
	if first != fresh || !launch.ValidID(b.ID) || !strings.HasPrefix(b.ID, "b-") || len(b.ID) != 28 {
		t.Fatalf("got %+v fresh=%v, want fresh=%v", b, first, fresh)
	}
	saved, err := f.load(t.Context(), b.ID)
	check(t, err)
	if b != saved {
		t.Fatalf("returned %+v, stored %+v", b, saved)
	}
	return b
}

func (f *fixture) rejectCreation(t *testing.T, q CreateRequest) {
	t.Helper()
	b, first, err := f.create(t.Context(), q, paths)
	if err == nil || first || b != (box{}) {
		t.Fatalf("creation %+v returned %+v fresh=%v err=%v", q, b, first, err)
	}
}

func TestCreationLifecycle(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	q := creation()
	original := f.created(t, q, true)
	if !reflect.DeepEqual(q, creation()) {
		t.Fatal("changed caller's selection")
	}
	q.Harnesses = []string{"agy", "codex"}
	retry := func(phase, label string) box {
		t.Helper()
		b := f.created(t, q, false)
		if b.ID != original.ID || b.Phase != phase || b.Label != label || b.initialLabel != "work" || b.initialHarnesses != `["agy","codex"]` {
			t.Fatalf("retry in %s returned %+v", phase, b)
		}
		return b
	}
	check(t, f.rename(ctx, retry("creating", "work"), "new"))
	f.reopen(t)
	c := retry("creating", "new")
	changed := q
	changed.Label = c.Label
	f.rejectCreation(t, changed)
	changed = q
	changed.Harnesses = []string{"claude"}
	f.rejectCreation(t, changed)
	s := settings("v1")
	check(t, f.configure(ctx, retry("creating", "new"), s))
	s.Harnesses = changed.Harnesses
	check(t, f.configure(ctx, retry("stopped", "new"), s))
	f.rejectCreation(t, changed)
	check(t, f.starting(ctx, retry("stopped", "new")))
	check(t, f.running(ctx, retry("starting", "new"), "i", 1))
	check(t, f.rename(ctx, retry("running", "new"), "running name"))
	f.reopen(t)
	check(t, f.stopping(ctx, retry("running", "running name")))
	check(t, f.ended(ctx, retry("stopping", "running name"), "exit", false))
	check(t, f.deleting(ctx, retry("stopped", "running name")))
	f.reopen(t)
	check(t, f.remove(ctx, retry("deleting", "running name"), false))
	f.reopen(t)
	replacement := f.created(t, q, true)
	if replacement.ID == original.ID || replacement.Label != q.Label || replacement.Phase != "creating" {
		t.Fatal(replacement)
	}
	check(t, f.configure(ctx, f.created(t, q, false), settings("next")))
}

func TestCreationKeys(t *testing.T) {
	f := newFixture(t)
	q := creation()
	invalid := func(bad CreateRequest) {
		t.Helper()
		b, first, err := f.reserveBox(t.Context(), bad, paths, func() string {
			t.Fatalf("allocated an ID for invalid request %#v", bad)
			return ""
		})
		if err == nil || first || b != (box{}) {
			t.Fatal(bad, b, first, err)
		}
	}
	for _, key := range []string{"", strings.Repeat("x", 65), "a b", "a\n", "x/y", "a\x00b", "\xff", "☃"} {
		bad := q
		bad.Key = key
		invalid(bad)
	}
	bad := q
	bad.Device = ""
	invalid(bad)
	bad = q
	bad.Label = "\xff"
	invalid(bad)
	bad = q
	bad.Harnesses = []string{"codex", "unknown"}
	invalid(bad)
	all, err := f.list(t.Context())
	check(t, err)
	if len(all) != 0 {
		t.Fatal(all)
	}
	q.Key = strings.Repeat("A_0-", 16)
	q.Harnesses = nil
	a := f.created(t, q, true)
	q.Harnesses = []string{}
	if f.created(t, q, false) != a || a.initialHarnesses != "[]" {
		t.Fatal("empty set changed")
	}
	q.Device = "dev_laptop"
	b := f.created(t, q, true)
	if b.ID == a.ID {
		t.Fatal("same key conflated devices")
	}
	q.Key = "b"
	q.Harnesses = []string{"claude", "codex", "agy"}
	c := f.created(t, q, true)
	if c.ID == b.ID || c.initialHarnesses != `["agy","claude","codex"]` {
		t.Fatal("wrong box or harnesses for second key", c)
	}
	f.reopen(t)
	q.Harnesses = []string{"codex", "agy", "claude", "agy"}
	if f.created(t, q, false) != c {
		t.Fatal("lost second key")
	}
}

func TestCreationRace(t *testing.T) {
	for _, what := range []string{"same", "changed"} {
		t.Run(what, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			q := creation()
			// Pause the first caller after its lookup and commit the second.
			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			type result struct {
				b     box
				fresh bool
				err   error
			}
			out := make(chan result, 1)
			go func() {
				b, first, err := f.reserveBox(ctx, q, paths, func() string {
					close(entered)
					<-release
					return "b-racer"
				})
				out <- result{b, first, err}
			}()
			receive(t, entered)
			winner := q
			if what == "changed" {
				winner.Label = "other"
			}
			b := f.created(t, winner, true)
			resume()
			got := receive(t, out)
			if got.fresh || what == "same" && (got.err != nil || got.b != b) ||
				what == "changed" && (got.err == nil || got.b != (box{})) {
				t.Fatalf("winner %+v, loser %+v", b, got)
			}
			f.reopen(t)
			all, err := f.list(ctx)
			check(t, err)
			if len(all) != 1 || all[0] != b {
				t.Fatal(all)
			}
			check(t, f.rename(ctx, f.created(t, winner, false), "kept"))
		})
	}
}

func TestCreationCollision(t *testing.T) {
	for _, where := range []string{"store", "config", "data", "state", "runtime"} {
		t.Run(where, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			old := f.created(t, creation(), true)
			base := runtimeRoot(t)
			p := roots{base, base + "/config", base + "/data", base + "/runtime", base + "/state"}
			q := creation()
			q.Key = "another"
			taken := "b-taken"
			file := map[string]string{
				"config":  p.ConfigHome + "/noclip/boxes/" + taken + ".json",
				"data":    p.DataHome + "/noclip/boxes/" + taken,
				"state":   p.StateDir + "/boxes/" + taken,
				"runtime": p.RuntimeDir + "/noclip/boxes/" + taken,
			}[where]
			if where == "store" {
				taken = old.ID
			} else if where == "data" {
				check(t, os.MkdirAll(file, 0700))
			} else {
				check(t, os.MkdirAll(filepath.Dir(file), 0700))
				// Even a dangling link occupies the name.
				check(t, os.Symlink("missing", file))
			}
			ids := []string{taken, "b-free"}
			b, first, err := f.reserveBox(ctx, q, p, func() string {
				if len(ids) == 0 {
					t.Fatal("unexpected ID allocation")
				}
				id := ids[0]
				ids = ids[1:]
				return id
			})
			check(t, err)
			if !first || b.ID != "b-free" || b.roots != p {
				t.Fatal(b, first)
			}
			f.reopen(t)
			again, fresh, err := f.reserveBox(ctx, q, paths, func() string { t.Fatal("allocated on retry"); return "" })
			check(t, err)
			if fresh || again != b || f.created(t, creation(), false) != old {
				t.Fatal("changed the original box or its roots")
			}
			if where == "data" {
				info, err := os.Lstat(file)
				check(t, err)
				if !info.IsDir() {
					t.Fatal(info)
				}
			} else if file != "" {
				target, err := os.Readlink(file)
				check(t, err)
				if target != "missing" {
					t.Fatal(target)
				}
			}
			check(t, f.configure(ctx, again, settings("fresh")))
		})
	}
}

func TestCreationPathError(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	q := creation()
	p := paths
	for _, root := range []*string{&p.Home, &p.ConfigHome, &p.DataHome, &p.RuntimeDir, &p.StateDir} {
		*root = "relative"
		if b, first, err := f.create(ctx, q, p); err == nil || first || b != (box{}) {
			t.Fatal("accepted relative root", p, b, first, err)
		}
		p = paths
	}
	p.DataHome = runtimeRoot(t)
	obstacle := filepath.Join(p.DataHome, "noclip")
	check(t, os.WriteFile(obstacle, nil, 0600))
	if b, first, err := f.create(ctx, q, p); err == nil || first || b != (box{}) {
		t.Fatal("ignored host path error", b, first, err)
	}
	check(t, os.Remove(obstacle))
	// Leave no room for the trailing NUL, then exactly one byte.
	socket := launch.SocketPath(p.RuntimeDir, strings.Repeat("b", 28))
	p.RuntimeDir += strings.Repeat("a", len(unix.RawSockaddrUnix{}.Path)-len(socket))
	if _, first, err := f.create(ctx, q, p); err == nil || first {
		t.Fatal("overlong socket")
	}
	if _, first, err := f.reserveBox(ctx, q, paths, func() string { return "../bad" }); err == nil || first {
		t.Fatal("invalid ID")
	}
	p.RuntimeDir = p.RuntimeDir[:len(p.RuntimeDir)-1]
	b, first, err := f.create(ctx, q, p)
	check(t, err)
	if !first || f.created(t, q, false) != b {
		t.Fatal("lost creation at socket limit", b)
	}
}

func TestCreationCollisionLimit(t *testing.T) {
	f, q := newFixture(t), creation()
	old := f.created(t, q, true)
	q.Key = "another"
	calls := 0
	b, first, err := f.reserveBox(t.Context(), q, paths, func() string {
		calls++
		if calls > 4 {
			t.Fatal("unbounded collision retry")
		}
		return old.ID
	})
	if err == nil || first || b != (box{}) || calls != 4 {
		t.Fatal(b, first, err, calls)
	}
	f.created(t, q, true)
	if f.created(t, creation(), false) != old {
		t.Fatal("collision replaced earlier box")
	}
}

func TestCreationCrash(t *testing.T) {
	const env = "NOCLIP_TEST_CREATE_CUT"
	ctx, q := t.Context(), creation()
	if cut := os.Getenv(env); cut != "" {
		db, err := store.Open(os.Getenv(env + "_DIR"))
		check(t, err)
		if cut == "before" {
			err = db.Tx(ctx, func(c *sql.Conn) error {
				b := box{ID: "b-uncommitted", Label: q.Label, CreatedAt: 1, roots: paths, Phase: "creating", initialHarnesses: `["agy","codex"]`}
				check(t, insertBox(ctx, c, b, q))
				os.Exit(71)
				return nil
			})
			t.Fatalf("survived insert: %v", err)
		}
		_, first, err := (records{db}).create(ctx, q, paths)
		check(t, err)
		if !first {
			t.Fatal("no first creation")
		}
		os.Exit(72)
	}
	for _, cut := range []string{"before", "after"} {
		t.Run(cut, func(t *testing.T) {
			f := newFixture(t)
			check(t, f.db.Close())
			self, err := os.Executable()
			check(t, err)
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestCreationCrash$")
			cmd.Env = append(os.Environ(), env+"="+cut, env+"_DIR="+f.dir)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != map[string]int{"before": 71, "after": 72}[cut] {
				t.Fatalf("wrong cut: %s %v", out, err)
			}
			f.reopen(t)
			before, err := f.list(ctx)
			check(t, err)
			b := f.created(t, q, cut == "before")
			if cut == "before" && len(before) != 0 || cut == "after" && (len(before) != 1 || before[0] != b) {
				t.Fatal(before, b)
			}
			check(t, f.configure(ctx, b, settings("v1")))
			if f.created(t, q, false).Phase != "stopped" {
				t.Fatal("stale retry")
			}
		})
	}
}

func TestCreationRollback(t *testing.T) {
	f := newFixture(t)
	q := creation()
	f.exec(t, `CREATE TRIGGER stop AFTER INSERT ON boxes BEGIN SELECT RAISE(ABORT,'storage'); END`)
	f.rejectCreation(t, q)
	f.exec(t, "DROP TRIGGER stop")
	b := f.created(t, q, true)
	if f.created(t, q, false) != b {
		t.Fatal("retry after rollback")
	}
}

func temporaryCreationRoots(t *testing.T) roots {
	root := runtimeRoot(t)
	return roots{root, root + "/config", root + "/data", root + "/run", root + "/state"}
}

func TestCreationCommitFailure(t *testing.T) {
	f, q, p := newFixture(t), creation(), temporaryCreationRoots(t)
	// The insert succeeds. The deferred foreign key fails at COMMIT.
	f.exec(t, `CREATE TABLE witness (id TEXT REFERENCES boxes(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER late AFTER INSERT ON boxes BEGIN INSERT INTO witness VALUES('absent'); END`)
	b, first, err := f.create(t.Context(), q, p)
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") || first || b != (box{}) {
		t.Fatal(b, first, err)
	}
	f.exec(t, "DROP TRIGGER late")
	if _, first, err := f.create(t.Context(), q, p); err != nil || !first {
		t.Fatal(first, err)
	}
}

func TestCreationCase(t *testing.T) {
	f, q, p := newFixture(t), creation(), temporaryCreationRoots(t)
	create := func(request CreateRequest, fresh bool) box {
		t.Helper()
		b, first, err := f.create(t.Context(), request, p)
		if err != nil || first != fresh {
			t.Fatal(b, first, err)
		}
		return b
	}
	a := create(q, true)
	changed := q
	changed.Label = strings.ToUpper(q.Label)
	if b, first, err := f.create(t.Context(), changed, p); err == nil || first || b != (box{}) {
		t.Fatal(b, first, err)
	}
	changed = q
	changed.Key = strings.ToLower(q.Key)
	create(changed, true)
	changed = q
	changed.Device = strings.ToUpper(q.Device)
	create(changed, true)
	if create(q, false) != a {
		t.Fatal("original box changed")
	}
}

func TestCreationShutdown(t *testing.T) {
	m, f := manager(t)
	root := m.runtime
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	s := Setup{Home: root, ConfigHome: root, DataHome: root, RuntimeDir: root, Settings: settings("test"),
		Prepare: func(context.Context, string, []string, SaveFolder) ([]string, error) {
			close(entered)
			<-release
			return nil, nil
		},
		Publish: func(string, launch.Settings, bool) error { return nil }}
	s.Settings.State = f.dir
	q := creation()
	done := make(chan error, 1)
	go func() { _, err := m.Create(t.Context(), q, s); done <- err }()
	receive(t, entered)
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.Create(short, q, s); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("same key did not wait for preparation", err)
	}
	closed := make(chan struct{})
	go func() { m.Close(); close(closed) }()
	receive(t, m.ctx.Done())
	select {
	case <-closed:
		t.Fatal("released a runtime during preparation")
	case <-time.After(80 * time.Millisecond):
	}
	resume()
	check(t, receive(t, done))
	receive(t, closed)
	if _, err := m.Create(t.Context(), q, s); err == nil {
		t.Fatal("created after close")
	}
	next := lockRoot(t, root)
	check(t, next.Attach(f.db))
	b, err := next.Create(t.Context(), q, s)
	if err != nil || b.Phase != "stopped" || b.Pending {
		t.Fatal(b, err)
	}
}

func TestCreationBlocked(t *testing.T) {
	m, f := manager(t)
	root := m.runtime
	entered, release := make(chan string, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	s := Setup{Home: root, ConfigHome: root, DataHome: root, RuntimeDir: root,
		Settings: launch.Settings{Program: "test", State: f.dir, Protect: []string{root + "/hub"}, Picks: []string{}},
		Publish:  func(string, launch.Settings, bool) error { return nil }}
	q := creation()
	blocked := s
	blocked.Prepare = func(ctx context.Context, id string, _ []string, _ SaveFolder) ([]string, error) {
		entered <- id
		<-release
		return nil, nil
	}
	done := attempt(func() error { _, err := m.Create(t.Context(), q, blocked); return err })
	id := receive(t, entered)

	// A different device or key is independent, including the lock by
	// ID that a stop will need. The original box still has one owner.
	s.Prepare = func(context.Context, string, []string, SaveFolder) ([]string, error) { return nil, nil }
	for _, other := range []CreateRequest{
		{Device: q.Device, Key: "new"}, {Device: "new", Key: q.Key},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		b, err := m.Create(ctx, other, s)
		check(t, err)
		if b.ID == id || b.Phase != "stopped" {
			t.Fatal(b)
		}
		_, unlock, err := m.acquire(ctx, s, CreateRequest{}, b.ID, nil)
		check(t, err)
		unlock()
	}
	short, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	if _, unlock, err := m.acquire(short, s, CreateRequest{}, id, nil); !errors.Is(err, context.DeadlineExceeded) {
		if unlock != nil {
			unlock()
		}
		t.Fatal("ID bypassed same key", err)
	}
	wait := attempt(func() error { _, err := m.Create(t.Context(), q, s); return err })
	closed := attempt(func() error { m.Close(); return nil })
	refused(t, "retry during shutdown", receive(t, wait))
	select {
	case err := <-closed:
		check(t, err)
	case <-time.After(time.Minute):
		t.Fatal("shutdown waited for filesystem")
	}
	if next, err := LockRuntime(root); err == nil {
		next.Close()
		t.Fatal("released while preparing")
	}
	resume()
	refused(t, "post-shutdown commit", receive(t, done))
	f.want(t, id, "creating", 0, 0, "")
	until := time.Now().Add(time.Minute)
	for {
		if next, err := LockRuntime(root); err == nil {
			defer next.Close()
			check(t, next.Attach(f.db))
			b, err := next.Create(t.Context(), q, s)
			if err == nil || !b.Incomplete || b.ID != id {
				t.Fatal(b, err)
			}
			break
		}
		if time.Now().After(until) {
			t.Fatal("never released")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCreationJoin(t *testing.T) {
	m, _ := manager(t)
	root := m.runtime
	s := Setup{Home: root, ConfigHome: root, DataHome: root, RuntimeDir: root,
		Settings: launch.Settings{Program: "test", State: root, Protect: []string{root + "/hub"}, Picks: []string{}},
		Prepare:  func(context.Context, string, []string, SaveFolder) ([]string, error) { return nil, nil }, Publish: func(string, launch.Settings, bool) error { return nil }}
	b, err := m.Create(t.Context(), creation(), s)
	check(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, release, err := m.acquire(ctx, s, CreateRequest{}, b.ID, func(error) { cancel() })
	check(t, err)
	unlock := sync.OnceFunc(release)
	defer unlock()
	wait := attempt(func() error {
		_, done, err := m.acquire(t.Context(), s, CreateRequest{}, b.ID, nil)
		if err == nil {
			done()
		}
		return err
	})
	receive(t, ctx.Done())
	select {
	case <-wait:
		t.Fatal("did not join the cancelled owner")
	case <-time.After(30 * time.Millisecond):
	}
	unlock()
	check(t, receive(t, wait))
}

func TestFolderInodeBits(t *testing.T) {
	f := newFixture(t)
	root := runtimeRoot(t)
	b, _, err := f.create(t.Context(), creation(), roots{root, root, root, root, f.dir})
	check(t, err)
	const inode uint64 = 1<<63 | 123
	err = f.saveFolder(t.Context(), b.ID)("home", inode, unix.StatxTimestamp{Sec: 1 << 34, Nsec: 987654321})
	check(t, err)
	f.reopen(t)
	var bits, sec, nsec int64
	check(t, f.db.DB.QueryRow("SELECT inode,birth_sec,birth_nsec FROM box_folders WHERE box=? AND role='home'", b.ID).Scan(&bits, &sec, &nsec))
	if uint64(bits) != inode || sec != 1<<34 || nsec != 987654321 {
		t.Fatal(bits, sec, nsec)
	}
}
