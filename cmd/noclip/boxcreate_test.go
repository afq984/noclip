package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/afq984/noclip/internal/box/creds"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/api"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/store"
	"golang.org/x/sys/unix"
)

const (
	loginA = "/.claude/.credentials.json"
	loginB = "/.codex/auth.json"
	loginC = "/.gemini/antigravity-cli/antigravity-oauth-token"
	marker = "synthetic-login-12a-607b80"
)

func createCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func putTestFile(t *testing.T, path, text string) {
	t.Helper()
	createCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
	createCheck(t, os.WriteFile(path, []byte(text), 0600))
}

func wantTestFile(t *testing.T, path, text string) {
	t.Helper()
	b, err := os.ReadFile(path)
	createCheck(t, err)
	if string(b) != text {
		t.Fatalf("wrong contents at %s", path)
	}
}

type creationEnv struct {
	root string
	h    hubServing
	db   *store.Store
	m    *boxes.Manager
	q    boxes.CreateRequest
}

func createEnv(t *testing.T) *creationEnv {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "create-")
	createCheck(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	for _, name := range []string{"home", "cfg", "data", "run", "state"} {
		createCheck(t, os.Mkdir(root+"/"+name, 0700))
	}
	for _, path := range []string{loginA, loginB, loginC, "/.ssh/id_rsa", "/.claude/settings.json",
		"/.codex/config.toml", "/.codex/history.jsonl", "/.codex/sessions/2026/01/02/rollout.jsonl"} {
		putTestFile(t, root+"/home"+path, marker+path)
	}
	return openCreation(t, root)
}

func openCreation(t *testing.T, root string) *creationEnv {
	t.Helper()
	hubEnv(t, root+"/home", map[string]string{"XDG_CONFIG_HOME": root + "/cfg", "XDG_DATA_HOME": root + "/data",
		"XDG_RUNTIME_DIR": root + "/run", "XDG_STATE_HOME": root + "/state"})
	h := hubServing{State: root + "/state", Admin: root + "/run/admin", Config: root + "/cfg/custom", Exe: root + "/hub", Cwd: root, Cfg: settings{Listen: "unix:" + root + "/run/web"}}
	e := &creationEnv{root: root, h: h, q: boxes.CreateRequest{Device: "phone", Key: "create", Label: "Work", Harnesses: []string{"codex", "claude", "codex"}}}
	e.restart(t)
	t.Cleanup(e.close)
	return e
}

func (e *creationEnv) close() {
	if e.m != nil {
		e.m.Close()
		e.db.Close()
		e.m = nil
	}
}

func (e *creationEnv) restart(t *testing.T) {
	t.Helper()
	e.close()
	var err error
	e.m, err = boxes.LockRuntime(e.root + "/run")
	createCheck(t, err)
	e.db, err = store.OpenWithBoxes(e.h.State)
	createCheck(t, err)
	createCheck(t, e.m.Attach(e.db))
}

func (e *creationEnv) setup(t *testing.T) boxes.Setup {
	t.Helper()
	s, err := e.h.boxSetup()
	createCheck(t, err)
	s.Ready = nil // these are about a saved box; TestServeCreateLeavesNoDeadBox is about before
	return s
}

func (e *creationEnv) create(t *testing.T) (boxes.Creation, error) {
	t.Helper()
	return e.m.Create(t.Context(), e.q, e.setup(t))
}

func (e *creationEnv) home(id string) string { return e.root + "/data/noclip/boxes/" + id + "/home" }
func (e *creationEnv) file(id string) string { return e.root + "/cfg/noclip/boxes/" + id + ".json" }

func (e *creationEnv) row(t *testing.T, id, phase string, rev int) {
	t.Helper()
	var got string
	var n, desired int
	createCheck(t, e.db.DB.QueryRow(`SELECT phase,coalesce(desired_revision,0),(SELECT count(*) FROM box_settings WHERE box=id) FROM boxes WHERE id=?`, id).Scan(&got, &desired, &n))
	if got != phase || n != rev || desired != rev {
		t.Fatal(got, desired, n)
	}
}

func (e *creationEnv) done(t *testing.T, id string) boxes.Creation {
	t.Helper()
	b, err := e.create(t)
	createCheck(t, err)
	if b.ID == "" || id != "" && b.ID != id || b.Phase != "stopped" || b.Pending || b.Label != e.q.Label {
		t.Fatal(b)
	}
	e.row(t, b.ID, "stopped", 1)
	got, err := launch.ReadSettings(e.root+"/cfg", b.ID)
	createCheck(t, err)
	state, protect, err := e.h.boxPaths()
	createCheck(t, err)
	hs := append([]string{}, e.q.Harnesses...)
	slices.Sort(hs)
	want := launch.Settings{Program: boxName(embeddedBox), Harnesses: slices.Compact(hs), Picks: []string{}, State: state, Protect: protect}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got, want)
	}
	prog, err := os.ReadFile(e.root + "/data/noclip/box-programs/" + want.Program)
	if err != nil || !bytes.Equal(prog, embeddedBox) {
		t.Fatal("program", err)
	}
	return b
}

func (e *creationEnv) incomplete(t *testing.T, id string) {
	t.Helper()
	e.restart(t)
	b, err := e.create(t)
	if err == nil || !strings.Contains(err.Error(), "incomplete") || b.ID != id || b.Phase != "creating" || !b.Incomplete || b.Pending {
		t.Fatal(b, err)
	}
	e.row(t, id, "creating", 0)
	if _, err := os.Lstat(e.file(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("launchable incomplete box", err)
	}
}

func (e *creationEnv) noLeak(t *testing.T, output string) {
	t.Helper()
	files, err := filepath.Glob(e.h.State + "/hub.db*")
	createCheck(t, err)
	if len(files) == 0 {
		t.Fatal("missing store")
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		createCheck(t, err)
		output += string(data)
	}
	for _, p := range []string{loginA, loginB, loginC} {
		sum := sha256.Sum256([]byte(marker + p))
		for _, s := range []string{marker, string(sum[:]), hex.EncodeToString(sum[:])} {
			if strings.Contains(output, s) {
				t.Fatal("login material escaped")
			}
		}
	}
}

func TestCreateBox(t *testing.T) {
	e := createEnv(t)
	b := e.done(t, "")
	home := e.home(b.ID)
	for _, p := range []string{home, filepath.Dir(home)} {
		i, err := os.Stat(p)
		createCheck(t, err)
		if !i.IsDir() || i.Mode().Perm() != 0700 {
			t.Fatal(i)
		}
	}
	if got := names(t, home); !slices.Equal(got, []string{".claude", ".codex"}) {
		t.Fatal(got)
	}
	for _, login := range []string{loginA, loginB} { // the login alone, of all that the harness keeps
		if got := names(t, filepath.Dir(home+login)); !slices.Equal(got, []string{filepath.Base(login)}) {
			t.Fatal(got)
		}
	}
	for _, p := range []string{loginA, loginB} {
		wantTestFile(t, home+p, marker+p)
		putTestFile(t, e.root+"/home"+p, "changed")
	}
	info, err := os.Stat(e.file(b.ID))
	createCheck(t, err)
	e.restart(t)
	e.q.Harnesses = []string{"claude", "codex"}
	e.done(t, b.ID)
	after, err := os.Stat(e.file(b.ID))
	createCheck(t, err)
	if !os.SameFile(info, after) {
		t.Fatal("retry replaced settings")
	}
	for _, p := range []string{loginA, loginB} {
		wantTestFile(t, home+p, marker+p)
	}
	e.noLeak(t, fmt.Sprint(b))
	putTestFile(t, home+loginB, "renewed in the box")
	wantTestFile(t, e.root+"/home"+loginB, "changed")
	e.q.Harnesses = nil
	if _, err := e.create(t); err == nil {
		t.Fatal("changed intent")
	}
	e.q.Key = "empty"
	c := e.done(t, "")
	if c.ID == b.ID || len(names(t, e.home(c.ID))) != 0 {
		t.Fatal(c)
	}
	e.q.Key = "unknown"
	e.q.Harnesses = []string{"bad"}
	if _, err := e.create(t); err == nil {
		t.Fatal("unknown harness")
	}
	e.q.Harnesses = []string{"agy"}
	createCheck(t, os.Remove(e.root+"/home"+loginC))
	d := e.done(t, "")
	if !slices.Equal(d.Missing, []string{"agy"}) || len(names(t, e.home(d.ID))) != 0 {
		t.Fatal(d)
	}
	e.done(t, d.ID)
}

// A box that was created when a harness was offered still answers its original key when it isn't any more.
func TestCreateBoxOldKey(t *testing.T) {
	e := createEnv(t)
	e.q.Harnesses = []string{"agy", "claude"}
	old := e.done(t, "")
	e.restart(t)
	s, err := e.h.boxSetup()
	createCheck(t, err)
	s.Ready = func([]string) error { return errors.New("not offered") }
	again, err := e.m.Create(t.Context(), e.q, s)
	if err != nil || again.ID != old.ID {
		t.Fatal(again, err)
	}
	wantTestFile(t, e.home(old.ID)+loginC, marker+loginC)
	e.q.Key = "new"
	if made, err := e.m.Create(t.Context(), e.q, s); err == nil || made.ID != "" {
		t.Fatal(made, err)
	}
}

func TestCreateBoxPartial(t *testing.T) {
	e := createEnv(t)
	createCheck(t, os.Chmod(e.root+"/home"+loginB, 0000))
	b, err := e.create(t)
	if !errors.Is(err, unix.EACCES) || b.Phase != "creating" || !strings.Contains(err.Error(), loginB[1:]) {
		t.Fatal(b, err)
	}
	e.noLeak(t, fmt.Sprint(b, err))
	wantTestFile(t, e.home(b.ID)+loginA, marker+loginA)
	createCheck(t, os.Chmod(e.root+"/home"+loginB, 0600))
	e.incomplete(t, b.ID)
	if _, err := os.Stat(e.home(b.ID) + loginB); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	e.q.Key = "fresh"
	e.done(t, "")
}

func TestCreateBoxRace(t *testing.T) {
	e := createEnv(t)
	s := e.setup(t)
	var mu sync.Mutex
	copies := 0
	prepare := s.Prepare
	s.Prepare = func(ctx context.Context, id string, h []string, save boxes.SaveFolder) ([]string, error) {
		mu.Lock()
		copies++
		mu.Unlock()
		return prepare(ctx, id, h, save)
	}
	type result struct {
		b   boxes.Creation
		err error
	}
	out := make(chan result, 2)
	for range 2 {
		go func() { b, err := e.m.Create(t.Context(), e.q, s); out <- result{b, err} }()
	}
	a, b := <-out, <-out
	if a.err != nil || b.err != nil || a.b.ID != b.b.ID || a.b.Phase != "stopped" || b.b.Phase != "stopped" || copies != 1 {
		t.Fatal(a, b, copies)
	}
	e.done(t, a.b.ID)
	// The label is still the same. Two more keys get independent homes.
	for _, key := range []string{"second", "third"} {
		q := e.q
		q.Key = key
		go func() {
			b, err := e.m.Create(t.Context(), q, s)
			out <- result{b, err}
		}()
	}
	c, d := <-out, <-out
	if c.err != nil || d.err != nil || c.b.ID == d.b.ID || copies != 3 {
		t.Fatal(c, d, copies)
	}
	for _, r := range []result{a, c, d} {
		wantTestFile(t, e.home(r.b.ID)+loginA, marker+loginA)
	}
	e.done(t, a.b.ID)
}

func TestCreateBoxCrash(t *testing.T) {
	const key = "NOCLIP_TEST_CREATE_STAGE"
	if stage := os.Getenv(key); stage != "" {
		e := openCreation(t, os.Getenv(key+"_ROOT"))
		s := e.setup(t)
		if stage == "reserved" {
			s.Prepare = func(context.Context, string, []string, boxes.SaveFolder) ([]string, error) {
				os.Exit(71)
				return nil, nil
			}
		}
		firstLogins = func(host, home string, h []creds.Harness) ([]string, error) {
			if stage == "home" {
				os.Exit(71)
			}
			if stage == "one" {
				h = h[:1]
			}
			missing, err := creds.First(host, home, h)
			createCheck(t, err)
			if stage == "one" || stage == "two" {
				os.Exit(71)
			}
			return missing, nil
		}
		if stage == "stopped" {
			s.Publish = func(string, launch.Settings, bool) error { os.Exit(71); return nil }
		}
		_, err := e.m.Create(t.Context(), e.q, s)
		createCheck(t, err)
		if stage == "published" {
			os.Exit(71)
		}
		t.Fatal("missed cut")
	}
	for n, stage := range []string{"reserved", "home", "one", "two", "stopped", "published"} {
		t.Run(stage, func(t *testing.T) {
			e := createEnv(t)
			e.close()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCreateBoxCrash$")
			cmd.Env = append(os.Environ(), key+"="+stage, key+"_ROOT="+e.root)
			output, err := cmd.CombinedOutput()
			var x *exec.ExitError
			if !errors.As(err, &x) || x.ExitCode() != 71 {
				t.Fatalf("%s: %v", output, err)
			}
			e.restart(t)
			var id string
			createCheck(t, e.db.DB.QueryRow("SELECT id FROM boxes").Scan(&id))
			e.noLeak(t, string(output))
			// What the app is told when the hub is back.
			told, err := boxes.Listed(t.Context(), e.db)
			createCheck(t, err)
			want := [2]string{"creating", "incomplete"}
			if n == 4 {
				want = [2]string{"stopped", "pending_install"}
			} else if n == 5 {
				want = [2]string{"stopped", ""}
			}
			if len(told) != 1 || [2]string{told[0].Phase, told[0].Reason} != want {
				t.Fatalf("listed %+v, want %q", told, want)
			}
			if n > 0 {
				e.matches(t, id, "data", "home")
			}
			for i, p := range []string{loginA, loginB} {
				putTestFile(t, e.root+"/home"+p, "changed")
				if n >= i+2 {
					wantTestFile(t, e.home(id)+p, marker+p)
				}
			}
			if n < 4 {
				e.incomplete(t, id)
				if n == 0 {
					if _, err := os.Lstat(filepath.Dir(e.home(id))); !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
				} else if len(names(t, e.home(id))) != n-1 {
					t.Fatal("replayed login")
				}
			} else {
				e.row(t, id, "stopped", 1)
				_, err := os.Stat(e.file(id))
				if n == 4 && !errors.Is(err, os.ErrNotExist) || n == 5 && err != nil {
					t.Fatal("publication order", err)
				}
				e.done(t, id)
				for _, p := range []string{loginA, loginB} {
					wantTestFile(t, e.home(id)+p, marker+p)
				}
			}
		})
	}
}

func TestCreateBoxCancellation(t *testing.T) {
	e := createEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := e.setup(t)
	prepare := s.Prepare
	s.Prepare = func(ctx context.Context, id string, h []string, save boxes.SaveFolder) ([]string, error) {
		e.row(t, id, "creating", 0)
		cancel()
		return prepare(ctx, id, h, save)
	}
	b, err := e.m.Create(ctx, e.q, s)
	createCheck(t, err)
	if ctx.Err() == nil || b.Phase != "stopped" || b.Pending {
		t.Fatal(b)
	}
	e.restart(t)
	e.done(t, b.ID)
	_, err = e.db.DB.Exec("UPDATE boxes SET phase='deleting'")
	createCheck(t, err)
	createCheck(t, os.Remove(e.file(b.ID)))
	got, err := e.create(t)
	if err == nil || got.Phase != "deleting" || got.ID != b.ID {
		t.Fatal(got, err)
	}
	if _, err := os.Stat(e.file(b.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	e.q.Key = "next"
	e.done(t, "")
}

func TestCreateBoxPublication(t *testing.T) {
	for _, fault := range []string{"program", "conflict", "rename", "sync", "readback", "race", "full"} {
		t.Run(fault, func(t *testing.T) {
			e := createEnv(t)
			s := e.setup(t)
			publish := s.Publish
			s.Publish = func(id string, settings launch.Settings, first bool) error {
				e.row(t, id, "stopped", 1)
				if !first {
					t.Fatal("new publication marked retry")
				}
				prog := e.root + "/data/noclip/box-programs/" + settings.Program
				file := e.file(id)
				switch fault {
				case "program":
					saved := embeddedBox
					embeddedBox = nil
					defer func() { embeddedBox = saved }()
				case "conflict":
					putTestFile(t, prog, "other")
				default:
					beforeRename = func() error {
						if _, err := os.Stat(prog); err != nil {
							return nil
						}
						switch fault {
						case "rename":
							return unix.EIO
						case "full":
							return unix.ENOSPC
						case "race":
							putTestFile(t, file, "other")
						case "readback", "sync":
							syncDir = func(fd int) error {
								if fault == "sync" {
									return unix.EIO
								}
								putTestFile(t, file, strings.Replace(string(mustCreateRead(t, file)), settings.Program, "different", 1))
								return unix.Fsync(fd)
							}
						}
						return nil
					}
					defer func() { beforeRename = func() error { return nil }; syncDir = unix.Fsync }()
				}
				return publish(id, settings, first)
			}
			b, err := e.m.Create(t.Context(), e.q, s)
			if err == nil || !b.Pending || b.Phase != "stopped" {
				t.Fatal(b, err)
			}
			if fault == "full" && !errors.Is(err, unix.ENOSPC) {
				t.Fatal(err)
			}
			e.row(t, b.ID, "stopped", 1)
			e.restart(t)
			file := e.file(b.ID)
			switch fault {
			case "race", "readback", "conflict":
				path := file
				if fault == "conflict" {
					path = e.root + "/data/noclip/box-programs/" + boxName(embeddedBox)
				}
				if fault != "readback" {
					wantTestFile(t, path, "other")
				}
				again, err := e.create(t)
				if err == nil || !again.Pending || again.ID != b.ID {
					t.Fatal(again, err)
				}
				if fault != "readback" {
					wantTestFile(t, path, "other")
				}
				createCheck(t, os.Remove(path))
			case "sync":
				_, err := launch.ReadSettings(e.root+"/cfg", b.ID)
				createCheck(t, err)
				// A visible rename still needs its directory synced on retry.
				syncDir = func(fd int) error {
					path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
					createCheck(t, err)
					if path == filepath.Dir(file) {
						return unix.EIO
					}
					return unix.Fsync(fd)
				}
				defer func() { syncDir = unix.Fsync }()
				again, err := e.create(t)
				syncDir = unix.Fsync
				if !errors.Is(err, unix.EIO) || !again.Pending {
					t.Fatal(again, err)
				}
			default:
				if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("published on failure", err)
				}
			}
			putTestFile(t, e.root+"/home"+loginA, "new")
			e.done(t, b.ID)
			wantTestFile(t, e.home(b.ID)+loginA, marker+loginA)
		})
	}
}

func mustCreateRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	createCheck(t, err)
	return b
}

func TestCreateBoxRoots(t *testing.T) {
	for _, fault := range []string{"missing", "moved", "no-runtime", "different-runtime", "replaced-runtime", "changed-protection", "lost-home"} {
		t.Run(fault, func(t *testing.T) {
			e := createEnv(t)
			if fault == "no-runtime" || fault == "different-runtime" || fault == "replaced-runtime" {
				var undo func()
				switch fault {
				case "no-runtime":
					t.Setenv("XDG_RUNTIME_DIR", "")
				case "different-runtime":
					t.Setenv("XDG_RUNTIME_DIR", e.root+"/data")
				case "replaced-runtime":
					createCheck(t, os.Rename(e.root+"/run", e.root+"/old"))
					createCheck(t, os.MkdirAll(e.root+"/run/noclip", 0700))
					undo = func() {
						createCheck(t, os.Rename(e.root+"/run", e.root+"/other"))
						createCheck(t, os.Rename(e.root+"/old", e.root+"/run"))
					}
				}
				s, err := e.h.boxSetup()
				if err == nil {
					_, err = e.m.Create(t.Context(), e.q, s)
				}
				if err == nil {
					t.Fatal("bad runtime")
				}
				if undo != nil {
					undo()
				}
				t.Setenv("XDG_RUNTIME_DIR", e.root+"/run")
				e.done(t, "")
				return
			}
			b := e.done(t, "")
			createCheck(t, os.Remove(e.file(b.ID)))
			var undo func()
			switch fault {
			case "missing":
				createCheck(t, os.Rename(e.root+"/data", e.root+"/old"))
				undo = func() { createCheck(t, os.Rename(e.root+"/old", e.root+"/data")) }
			case "moved":
				// Isolate the saved roots check from the protect list check.
				_, err := e.db.DB.Exec("UPDATE boxes SET home=?", e.root+"/old-home")
				createCheck(t, err)
				undo = func() {
					_, err := e.db.DB.Exec("UPDATE boxes SET home=?", e.root+"/home")
					createCheck(t, err)
				}
			case "changed-protection":
				t.Setenv("SSH_AUTH_SOCK", e.root+"/agent")
				undo = func() { t.Setenv("SSH_AUTH_SOCK", "") }
			case "lost-home":
				createCheck(t, os.Rename(e.home(b.ID), e.root+"/old"))
				undo = func() { createCheck(t, os.Rename(e.root+"/old", e.home(b.ID))) }
			}
			again, err := e.create(t)
			if err == nil || !again.Pending || again.ID != b.ID {
				t.Fatal(again, err)
			}
			if _, err := os.Lstat(e.file(b.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			undo()
			e.done(t, b.ID)
		})
	}
}

func TestCreateBoxNewHome(t *testing.T) {
	for _, fault := range []string{"id", "home", "cfg", "run", "state", "link", "mode", "owner", "full", "pinned", "exchanged"} {
		t.Run(fault, func(t *testing.T) {
			e := createEnv(t)
			s := e.setup(t)
			neighbor := e.root + "/neighbor"
			createCheck(t, os.Mkdir(neighbor, 0700))
			putTestFile(t, neighbor+"/kept", "untouched")
			called := false
			firstLogins = func(host, home string, h []creds.Harness) ([]string, error) {
				called = true
				return creds.First(host, home, h)
			}
			defer func() { makeDir = unix.Mkdirat; firstLogins = creds.First; boxUID = os.Getuid }()
			prepare := s.Prepare
			s.Prepare = func(ctx context.Context, id string, h []string, save boxes.SaveFolder) ([]string, error) {
				dir := filepath.Dir(e.home(id))
				switch fault {
				case "id":
					createCheck(t, os.MkdirAll(dir, 0700))
					putTestFile(t, dir+"/other", "kept")
				case "cfg":
					putTestFile(t, e.file(id), "kept")
				case "run":
					putTestFile(t, e.root+"/run/noclip/boxes/"+id, "kept")
				case "state":
					putTestFile(t, e.root+"/state/boxes/"+id, "kept")
				case "link":
					createCheck(t, os.MkdirAll(e.root+"/data/noclip", 0700))
					createCheck(t, os.Symlink(neighbor, e.root+"/data/noclip/boxes"))
				case "mode":
					createCheck(t, os.MkdirAll(e.root+"/cfg/noclip/boxes", 0700))
					createCheck(t, os.Chmod(e.root+"/cfg/noclip/boxes", 0755))
				case "owner":
					boxUID = func() int { return os.Getuid() + 1 }
				case "pinned", "exchanged":
					firstLogins = func(host, home string, hs []creds.Harness) ([]string, error) {
						called = true
						createCheck(t, os.Rename(e.home(id), e.root+"/saved"))
						if fault == "pinned" {
							createCheck(t, os.Symlink(neighbor, e.home(id)))
						} else {
							createCheck(t, os.Mkdir(e.home(id), 0700))
						}
						return creds.First(host, home, hs)
					}
				case "home", "full":
					makeDir = func(fd int, name string, mode uint32) error {
						if name == "home" {
							if fault == "full" {
								return unix.ENOSPC
							}
							createCheck(t, unix.Mkdirat(fd, name, 0700))
							return unix.EEXIST
						}
						return unix.Mkdirat(fd, name, mode)
					}
				}
				return prepare(ctx, id, h, save)
			}
			b, err := e.m.Create(t.Context(), e.q, s)
			if err == nil || b.Phase != "creating" || !b.Incomplete || called != (fault == "pinned" || fault == "exchanged") {
				t.Fatal(b, err, called)
			}
			if fault == "full" && !errors.Is(err, unix.ENOSPC) {
				t.Fatal(err)
			}
			if fault == "cfg" {
				wantTestFile(t, e.file(b.ID), "kept")
				createCheck(t, os.Remove(e.file(b.ID)))
			}
			if fault == "id" {
				wantTestFile(t, filepath.Dir(e.home(b.ID))+"/other", "kept")
			}
			if called {
				wantTestFile(t, e.root+"/saved"+loginA, marker+loginA)
			}
			wantTestFile(t, neighbor+"/kept", "untouched")
			if len(names(t, neighbor)) != 1 {
				t.Fatal("wrote into neighbor")
			}
			e.incomplete(t, b.ID)
		})
	}
}

func TestCreateBoxBind(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	e := createEnv(t)
	from, to := e.root+"/neighbor", e.root+"/data/noclip/boxes"
	createCheck(t, os.Mkdir(from, 0700))
	createCheck(t, os.MkdirAll(to, 0700))
	bind(t, from, to)
	b, err := e.create(t)
	if err == nil || !b.Incomplete || len(names(t, from)) != 0 {
		t.Fatal(b, err)
	}
	e.incomplete(t, b.ID)
}

func TestCreateBoxFullDisk(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	e := createEnv(t)
	data := e.root + "/data"
	createCheck(t, unix.Mount("tmpfs", data, "tmpfs", 0, "size=32k,mode=0700"))
	t.Cleanup(func() { unix.Unmount(data, unix.MNT_DETACH) })
	putTestFile(t, e.root+"/home"+loginB, strings.Repeat(marker, 8192))
	b, err := e.create(t)
	if !errors.Is(err, unix.ENOSPC) || !b.Incomplete {
		t.Fatal(b, err)
	}
	e.noLeak(t, fmt.Sprint(err))
	wantTestFile(t, e.home(b.ID)+loginA, marker+loginA)
	createCheck(t, os.Remove(e.home(b.ID)+loginB))
	e.incomplete(t, b.ID)
}

func TestCreateBoxLoginMount(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	e := createEnv(t)
	from := e.root + "/neighbor"
	createCheck(t, os.Mkdir(from, 0700))
	firstLogins = func(host, home string, h []creds.Harness) ([]string, error) {
		path, err := os.Readlink(home)
		createCheck(t, err)
		path += "/.claude"
		createCheck(t, os.Mkdir(path, 0700))
		bind(t, from, path)
		return creds.First(host, home, h)
	}
	defer func() { firstLogins = creds.First }()
	b, err := e.create(t)
	if err == nil || !b.Incomplete || len(names(t, from)) != 0 {
		t.Fatal(b, err)
	}
	e.incomplete(t, b.ID)
}

func TestCreateBoxSaveFailure(t *testing.T) {
	e := createEnv(t)
	_, err := e.db.DB.Exec(`CREATE TRIGGER fail AFTER INSERT ON box_settings BEGIN SELECT RAISE(ABORT,'full'); END`)
	createCheck(t, err)
	b, err := e.create(t)
	if err == nil || !b.Incomplete {
		t.Fatal(b, err)
	}
	_, err = e.db.DB.Exec("DROP TRIGGER fail")
	createCheck(t, err)
	wantTestFile(t, e.home(b.ID)+loginA, marker+loginA)
	e.incomplete(t, b.ID)
	e.q.Key = "new"
	e.done(t, "")
}

func TestCreateBoxChangedName(t *testing.T) {
	e := createEnv(t)
	b := e.done(t, "")
	s := e.setup(t)
	s.Prepare = func(context.Context, string, []string, boxes.SaveFolder) ([]string, error) {
		t.Fatal("copied again")
		return nil, nil
	}
	s.Publish = func(string, launch.Settings, bool) error {
		t.Fatal("published over another revision or a launch")
		return nil
	}
	_, err := e.db.DB.Exec(`INSERT INTO box_settings SELECT box,2,program,'[]',picks,state_dir,protect FROM box_settings;
 UPDATE boxes SET label='renamed',desired_revision=2`)
	createCheck(t, err)
	got, err := e.m.Create(t.Context(), e.q, s)
	if err != nil || got.ID != b.ID || got.Label != "renamed" || got.Pending {
		t.Fatal(got, err)
	}
	_, err = e.db.DB.Exec(`UPDATE boxes SET desired_revision=1,launch_revision=1,phase='starting'`)
	createCheck(t, err)
	got, err = e.m.Create(t.Context(), e.q, s)
	if err != nil || got.ID != b.ID || got.Phase != "starting" || got.Pending {
		t.Fatal(got, err)
	}
	_, err = e.db.DB.Exec(`UPDATE boxes SET launch_revision=NULL,phase='stopped';
		INSERT INTO box_instances SELECT id,'old',1,1,1,2,'done',0 FROM boxes`)
	createCheck(t, err)
	got, err = e.m.Create(t.Context(), e.q, s)
	if err != nil || got.ID != b.ID || got.Phase != "stopped" || got.Pending {
		t.Fatal(got, err)
	}
}

func TestCreateBoxPendingLinks(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	e := createEnv(t)
	b := e.done(t, "")
	path := e.file(b.ID)
	link := e.root + "/link"
	createCheck(t, os.Link(path, link))
	if got, err := e.create(t); err == nil || !got.Pending {
		t.Fatal(got, err)
	}
	createCheck(t, os.Remove(link))
	putTestFile(t, link, string(mustCreateRead(t, path)))
	bind(t, link, path)
	if got, err := e.create(t); err == nil || !got.Pending {
		t.Fatal(got, err)
	}
	createCheck(t, unix.Unmount(path, unix.MNT_DETACH))
	e.done(t, b.ID)
}

func TestCreateBoxNoProgram(t *testing.T) {
	e := createEnv(t)
	saved := embeddedBox
	embeddedBox = nil
	defer func() { embeddedBox = saved }()
	if _, err := e.h.boxSetup(); err == nil {
		t.Fatal("missing program")
	}
	embeddedBox = saved
	e.done(t, "")
}
func TestCreateBoxSyncHome(t *testing.T) {
	e := createEnv(t)
	defer func() { syncDir = unix.Fsync }()
	hit := false
	syncDir = func(fd int) error {
		path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		createCheck(t, err)
		if strings.HasPrefix(path, e.root+"/data/noclip/boxes/") && filepath.Base(path) == "home" {
			id := filepath.Base(filepath.Dir(path))
			e.row(t, id, "creating", 0)
			wantTestFile(t, path+loginA, marker+loginA)
			hit = true
			return unix.EIO
		}
		return unix.Fsync(fd)
	}
	b, err := e.create(t)
	if !hit || !errors.Is(err, unix.EIO) || !b.Incomplete {
		t.Fatal(b, err)
	}
	e.incomplete(t, b.ID)
}

func TestCreateBoxPublishedRetry(t *testing.T) {
	for _, change := range []string{"protection", "program", "journals", "runtime"} {
		t.Run(change, func(t *testing.T) {
			e := createEnv(t)
			id := e.done(t, "").ID
			contents := mustCreateRead(t, e.file(id))
			before, err := os.Stat(e.file(id))
			createCheck(t, err)
			createCheck(t, os.Remove(e.home(id)+loginA))
			e.restart(t)
			switch change {
			case "protection":
				t.Setenv("SSH_AUTH_SOCK", e.root+"/new.sock")
			case "program":
				orig := embeddedBox
				defer func() { embeddedBox = orig }()
				embeddedBox = []byte("new version for installation only")
			case "journals":
				createCheck(t, os.MkdirAll(e.root+"/state/boxes/"+id, 0700))
			case "runtime":
				createCheck(t, os.MkdirAll(e.root+"/run/noclip/boxes/"+id, 0700))
			}
			s := e.setup(t)
			s.Prepare = func(context.Context, string, []string, boxes.SaveFolder) ([]string, error) {
				t.Fatal("recopied logins")
				return nil, nil
			}
			b, err := e.m.Create(t.Context(), e.q, s)
			if err != nil || b.ID != id || b.Pending || b.Incomplete || b.Phase != "stopped" {
				t.Fatal(b, err)
			}
			e.row(t, id, "stopped", 1)
			after, err := os.Stat(e.file(id))
			createCheck(t, err)
			if !os.SameFile(before, after) {
				t.Fatal("replaced settings")
			}
			wantTestFile(t, e.file(id), string(contents))
			if _, err := os.Stat(e.home(id) + loginA); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if change == "program" {
				if _, err := os.Stat(e.root + "/data/noclip/box-programs/" + s.Settings.Program); !os.IsNotExist(err) {
					t.Fatal("installed on retry", err)
				}
			}
			// A differing file cannot justify either success or a rewrite.
			putTestFile(t, e.file(id), strings.Replace(string(contents), `"claude"`, `"agy"`, 1))
			if got, err := e.create(t); err == nil || !got.Pending {
				t.Fatal(got, err)
			}
			createCheck(t, os.Remove(e.file(id)))
			if got, err := e.create(t); err == nil || !got.Pending {
				t.Fatal(got, err)
			}
			if _, err := os.Stat(e.file(id)); !os.IsNotExist(err) {
				t.Fatal("published after change", err)
			}
		})
	}
}

// A start the host refuses says why, as a creation does. What a failed save
// says stays in the log.
func TestStartSaysWhatTheHostRefuses(t *testing.T) {
	e := createEnv(t)
	made, err := e.create(t)
	createCheck(t, err)
	s := e.setup(t)
	want, err := launch.ReadSettings(s.ConfigHome, made.ID)
	createCheck(t, err)
	republish := func(saved error) (string, bool) {
		t.Helper()
		err := s.Republish(made.ID, want, func(string, uint64, unix.StatxTimestamp) error { return saved })
		if err == nil {
			t.Fatal("republished")
		}
		why, ok := errors.AsType[api.NotSetUp](err)
		return string(why), ok
	}
	if why, ok := republish(errors.New("SQL logic error")); ok {
		t.Fatal("the app is told", why)
	}
	createCheck(t, os.Chmod(e.h.State+"/boxes", 0755))
	if why, ok := republish(nil); !ok || !strings.HasSuffix(why, "boxes must be the user's own and private") {
		t.Fatal(why, ok)
	}
}

// ~/work is made in the home of a box, a new one or one made long ago. What the
// box put there itself stays, and a link leads the hub nowhere.
func TestMakeWork(t *testing.T) {
	e := createEnv(t)
	id := e.done(t, "").ID
	home, outside := e.home(id), e.root+"/outside"
	work := home + "/work"
	s := e.setup(t)
	tree := func(dir string) (list []string) {
		t.Helper()
		createCheck(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			link, _ := os.Readlink(path)
			list = append(list, fmt.Sprint(path, info.Mode(), info.ModTime(), link))
			return nil
		}))
		return list
	}

	createCheck(t, s.MakeWork(id))
	if st, err := os.Lstat(work); err != nil || !st.IsDir() || st.Mode().Perm()&0700 != 0700 || st.Mode().Perm()&0022 != 0 {
		t.Fatal(st, err)
	}
	createCheck(t, os.Mkdir(outside, 0700))
	putTestFile(t, outside+"/file", "theirs")
	for name, put := range map[string]func() error{
		"a folder with files": func() error {
			return errors.Join(os.Mkdir(work, 0700), os.WriteFile(work+"/notes", []byte("mine"), 0600))
		},
		"a file":             func() error { return os.WriteFile(work, []byte("x"), 0600) },
		"a link to a folder": func() error { return os.Symlink(outside, work) },
		"a link to a file":   func() error { return os.Symlink(outside+"/file", work) },
		"a link to nothing":  func() error { return os.Symlink(outside+"/new", work) },
		"a link to itself":   func() error { return os.Symlink("work", work) },
	} {
		createCheck(t, os.RemoveAll(work))
		createCheck(t, put())
		inside, out := tree(home), tree(outside)
		if err := s.MakeWork(id); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !slices.Equal(tree(home), inside) || !slices.Equal(tree(outside), out) {
			t.Errorf("%s was changed", name)
		}
	}

	// A home that is a link is none, nor is there one to make for another box.
	createCheck(t, os.RemoveAll(home))
	createCheck(t, os.Symlink(outside, home))
	before := tree(outside)
	for _, id := range []string{id, "b-none"} {
		if err := s.MakeWork(id); err == nil {
			t.Errorf("%s: made", id)
		}
	}
	if _, err := os.Lstat(e.root + "/data/noclip/boxes/b-none"); !slices.Equal(tree(outside), before) || !errors.Is(err, os.ErrNotExist) {
		t.Error("something was made", err)
	}
}
