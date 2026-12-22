package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes"
	"golang.org/x/sys/unix"
)

var folderRoles = []string{"data", "home", "journal", "runtime"}

func (e *creationEnv) folder(id, role string) string {
	switch role {
	case "data":
		return filepath.Dir(e.home(id))
	case "home":
		return e.home(id)
	case "journal":
		return e.h.State + "/boxes/" + id
	case "runtime":
		return e.root + "/run/noclip/boxes/" + id
	}
	panic(role)
}

type folderStamp struct{ inode, sec, nsec int64 }

func (e *creationEnv) stamps(t *testing.T, id string) map[string]folderStamp {
	t.Helper()
	out := map[string]folderStamp{}
	rows, err := e.db.DB.Query("SELECT role,inode,birth_sec,birth_nsec FROM box_folders WHERE box=?", id)
	createCheck(t, err)
	defer rows.Close()
	for rows.Next() {
		var role string
		var f folderStamp
		createCheck(t, rows.Scan(&role, &f.inode, &f.sec, &f.nsec))
		out[role] = f
	}
	createCheck(t, rows.Err())
	return out
}

// Independently compare what a later cleanup would have to match on these
// private, unmounted test paths. A valid home also requires its data parent.
func (e *creationEnv) matches(t *testing.T, id string, roles ...string) {
	t.Helper()
	proofs := e.stamps(t, id)
	var got []string
	for _, role := range folderRoles {
		path := e.folder(id, role)
		var st unix.Statx_t
		const mask = unix.STATX_INO | unix.STATX_BTIME
		err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, mask, &st)
		if err == unix.ENOENT {
			continue
		}
		createCheck(t, err)
		if st.Mask&mask != mask {
			t.Fatal("test root needs inode and birth time", path)
		}
		if role == "home" && len(got) == 0 {
			continue
		}
		if proofs[role] == (folderStamp{int64(st.Ino), st.Btime.Sec, int64(st.Btime.Nsec)}) {
			got = append(got, role)
		}
	}
	if !slices.Equal(got, roles) {
		t.Fatalf("matched %v, want %v, saved %+v", got, roles, proofs)
	}
}

// Keep the host service manager out of the test. Observe the durable
// state at the command boundary, then report an immediate service exit.
func (e *creationEnv) tryLaunch(t *testing.T, id string, atStart func()) error {
	t.Helper()
	s := e.setup(t)
	s.Unit = func(_ context.Context, got, op string) (string, error) {
		if got != id {
			t.Fatal(got)
		}
		if op == "start" {
			atStart()
		}
		return "", nil
	}
	return e.m.SetRunning(t.Context(), id, s, true)
}

func (e *creationEnv) launchProofs(t *testing.T, id string, roles ...string) {
	t.Helper()
	starts := 0
	err := e.tryLaunch(t, id, func() { starts++; e.matches(t, id, roles...) })
	if starts != 1 || err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatal(starts, err)
	}
}

func TestFolderCancel(t *testing.T) {
	for i, role := range folderRoles {
		for _, at := range []string{"mkdir", "sync", "stat", "save", "saved"} {
			t.Run(role+"/"+at, func(t *testing.T) {
				e := createEnv(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				s := e.setup(t)
				var id, parent string
				var starting context.Context
				if i >= 2 {
					id = e.done(t, "").ID
				}
				s.Unit = func(ctx context.Context, got, op string) (string, error) {
					if got != id || op != "show" {
						t.Errorf("unexpected command %s %s", got, op)
					}
					if starting == nil {
						starting = ctx
					}
					return "", nil
				}
				hit := false
				stopped := make(chan error, 1)
				cut := func(where string) {
					if hit || at != where {
						return
					}
					hit = true
					if i < 2 {
						cancel() // The committed creator keeps preparing the home.
						return
					}
					go func() { stopped <- e.m.SetRunning(t.Context(), id, s, false) }()
					select {
					case <-starting.Done():
					case <-time.After(3 * time.Second):
						t.Fatal("Stop did not interrupt Start")
					}
				}
				defer func() { makeDir, syncDir, folderStatx = unix.Mkdirat, unix.Fsync, unix.Statx }()
				makeDir = func(dir int, name string, mode uint32) error {
					if err := unix.Mkdirat(dir, name, mode); err != nil {
						return err
					}
					if id == "" && strings.HasPrefix(name, "b-") {
						id = name
					}
					base, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dir))
					createCheck(t, err)
					if id != "" && filepath.Join(base, name) == e.folder(id, role) {
						parent = base
						cut("mkdir")
					}
					return nil
				}
				syncDir = func(fd int) error {
					base, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
					createCheck(t, err)
					if base == parent {
						cut("sync")
					}
					return unix.Fsync(fd)
				}
				folderStatx = func(fd int, path string, flags, mask int, st *unix.Statx_t) error {
					base, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
					createCheck(t, err)
					if base == e.folder(id, role) {
						cut("stat")
					}
					return unix.Statx(fd, path, flags, mask, st)
				}
				wrap := func(save boxes.SaveFolder) boxes.SaveFolder {
					return func(got string, inode uint64, birth unix.StatxTimestamp) error {
						if got == role {
							cut("save")
						}
						err := save(got, inode, birth)
						if got == role {
							cut("saved")
						}
						return err
					}
				}
				if i < 2 {
					prepare := s.Prepare
					s.Prepare = func(ctx context.Context, id string, names []string, save boxes.SaveFolder) ([]string, error) {
						return prepare(ctx, id, names, wrap(save))
					}
					b, err := e.m.Create(ctx, e.q, s)
					createCheck(t, err)
					if b.ID != id || b.Phase != "stopped" {
						t.Fatal(b)
					}
					wantTestFile(t, e.home(id)+loginA, marker+loginA)
				} else {
					publish := s.Republish
					s.Republish = func(id string, want launch.Settings, save boxes.SaveFolder) error {
						return publish(id, want, wrap(save))
					}
					err := e.m.SetRunning(ctx, id, s, true)
					if !hit || !errors.Is(err, context.Canceled) {
						t.Fatal(hit, err)
					}
					createCheck(t, <-stopped)
				}
				if !hit {
					t.Fatal("missed cancellation")
				}
				makeDir, syncDir, folderStatx = unix.Mkdirat, unix.Fsync, unix.Statx
				e.restart(t)
				before := e.stamps(t, id)
				if _, ok := before[role]; !ok {
					t.Fatal("lost proof", before)
				}
				e.matches(t, id, folderRoles[:len(before)]...)
				e.launchProofs(t, id, folderRoles...)
				e.restart(t)
				e.matches(t, id, folderRoles...)
				after := e.stamps(t, id)
				for name, saved := range before {
					if saved != after[name] {
						t.Fatal("replaced proof", name, saved, after[name])
					}
				}
			})
		}
	}
}

func TestFolderShutdown(t *testing.T) {
	e := createEnv(t)
	s := e.setup(t)
	prepare := s.Prepare
	closed := make(chan struct{})
	s.Prepare = func(ctx context.Context, id string, names []string, save boxes.SaveFolder) ([]string, error) {
		return prepare(ctx, id, names, func(role string, inode uint64, birth unix.StatxTimestamp) error {
			if role == "home" {
				go func() { e.m.Close(); close(closed) }()
				select {
				case <-ctx.Done():
				case <-time.After(3 * time.Second):
					t.Fatal("creation did not see shutdown")
				}
			}
			return save(role, inode, birth)
		})
	}
	b, err := e.m.Create(t.Context(), e.q, s)
	if !errors.Is(err, context.Canceled) || !b.Incomplete {
		t.Fatal(b, err)
	}
	<-closed
	e.restart(t)
	e.incomplete(t, b.ID)
	e.matches(t, b.ID, "data", "home")
	if len(names(t, e.home(b.ID))) != 0 {
		t.Fatal("copied logins after shutdown")
	}
}

func TestFolderSwapped(t *testing.T) {
	for i, role := range folderRoles {
		for _, swap := range []string{"older", "occupied"} {
			t.Run(role+"/"+swap, func(t *testing.T) {
				e := createEnv(t)
				var id string
				if i >= 2 {
					id = e.done(t, "").ID
				}
				other := e.root + "/other"
				if swap == "older" {
					createCheck(t, os.Mkdir(other, 0700))
					// Cross a filesystem timestamp tick before the new mkdir.
					var st unix.Statx_t
					createCheck(t, unix.Statx(unix.AT_FDCWD, other, 0, unix.STATX_BTIME, &st))
					var now unix.Timespec
					until := time.Now().Add(time.Second)
					for {
						createCheck(t, unix.ClockGettime(unix.CLOCK_REALTIME_COARSE, &now))
						if now.Nano() > time.Unix(st.Btime.Sec, int64(st.Btime.Nsec)).UnixNano() {
							break
						}
						if time.Now().After(until) {
							t.Fatal("clock did not advance")
						}
						time.Sleep(time.Millisecond)
					}
				}
				hit := false
				defer func() { makeDir = unix.Mkdirat }()
				makeDir = func(dir int, name string, mode uint32) error {
					if err := unix.Mkdirat(dir, name, mode); err != nil {
						return err
					}
					if id == "" && strings.HasPrefix(name, "b-") {
						id = name
					}
					base, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dir))
					createCheck(t, err)
					path := filepath.Join(base, name)
					if id != "" && path == e.folder(id, role) {
						hit = true
						createCheck(t, os.Rename(path, e.root+"/made"))
						if swap == "occupied" {
							createCheck(t, os.Mkdir(other, 0700))
							putTestFile(t, other+"/foreign", "untouched")
						}
						createCheck(t, os.Rename(other, path))
					}
					return nil
				}
				var err error
				if i < 2 {
					_, err = e.create(t)
				} else {
					err = e.tryLaunch(t, id, func() { t.Error("launched with replacement") })
				}
				makeDir = unix.Mkdirat
				if !hit || err == nil {
					t.Fatal(hit, err)
				}
				e.restart(t)
				e.matches(t, id, folderRoles[:i]...)
				if i < 2 {
					e.incomplete(t, id)
					if _, err := os.Stat(e.home(id) + loginA); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("copied login into replacement", err)
					}
				} else {
					// A later start may use an existing folder but never certifies it.
					e.launchProofs(t, id, slices.Delete(slices.Clone(folderRoles), i, i+1)...)
				}
				if _, proved := e.stamps(t, id)[role]; proved {
					t.Fatal("certified replacement")
				}
				if swap == "occupied" {
					wantTestFile(t, e.folder(id, role)+"/foreign", "untouched")
				}
			})
		}
	}
}

func TestFolderNoInode(t *testing.T) {
	e := createEnv(t)
	folderStatx = func(fd int, path string, flags, mask int, st *unix.Statx_t) error {
		err := unix.Statx(fd, path, flags, mask, st)
		st.Mask &^= unix.STATX_INO
		return err
	}
	defer func() { folderStatx = unix.Statx }()
	id := e.done(t, "").ID
	e.launchProofs(t, id)
	e.restart(t)
	e.matches(t, id)
	if len(e.stamps(t, id)) != 0 {
		t.Fatal("accepted a birth time without an inode")
	}
}

func TestFolderHistory(t *testing.T) {
	e := createEnv(t)
	id := e.done(t, "").ID
	e.matches(t, id, "data", "home")
	initial := e.stamps(t, id)
	if len(initial) != 2 {
		t.Fatal(initial)
	}
	e.restart(t)
	e.done(t, id)
	e.launchProofs(t, id, folderRoles...)
	all := e.stamps(t, id)
	if len(all) != 4 || all["home"] != initial["home"] || all["data"] != initial["data"] {
		t.Fatal(all)
	}
	e.restart(t)
	// Even writing identical values over an existing proof is wrong.
	_, err := e.db.DB.Exec(`CREATE TRIGGER reject_reproof BEFORE INSERT ON box_folders BEGIN SELECT RAISE(ABORT,'adopted'); END;
	CREATE TRIGGER reject_update BEFORE UPDATE ON box_folders BEGIN SELECT RAISE(ABORT,'replaced'); END;`)
	createCheck(t, err)
	e.done(t, id)
	e.launchProofs(t, id, folderRoles...)
	old := embeddedBox
	defer func() { embeddedBox = old }()
	embeddedBox = []byte("upgrade")
	e.launchProofs(t, id, folderRoles...)
	e.row(t, id, "stopped", 2)
	_, err = e.db.DB.Exec("DROP TRIGGER reject_reproof; DROP TRIGGER reject_update")
	createCheck(t, err)
	if got := e.stamps(t, id); !reflect.DeepEqual(got, all) {
		t.Fatal(got)
	}

	e.close()
	createCheck(t, os.Rename(e.root+"/run", e.root+"/old-runtime"))
	createCheck(t, os.Mkdir(e.root+"/run", 0700))
	e.restart(t)
	e.matches(t, id, "data", "home", "journal")
	e.launchProofs(t, id, folderRoles...)
	got := e.stamps(t, id)
	if got["runtime"] == all["runtime"] {
		t.Fatal("kept rebooted runtime")
	}
	all["runtime"] = got["runtime"]
	if !reflect.DeepEqual(got, all) {
		t.Fatal(got, all)
	}
	e.restart(t)
	e.launchProofs(t, id, folderRoles...)
}

func TestFolderReplacement(t *testing.T) {
	for _, role := range folderRoles {
		t.Run(role, func(t *testing.T) {
			e := createEnv(t)
			id := e.done(t, "").ID
			e.launchProofs(t, id, folderRoles...)
			all := e.stamps(t, id)
			dir := e.folder(id, role)
			createCheck(t, os.Rename(dir, e.root+"/old"))
			createCheck(t, os.Mkdir(dir, 0700))
			if role == "data" {
				createCheck(t, os.Rename(e.root+"/old/home", e.home(id)))
			}
			e.restart(t)
			var want []string
			for _, r := range folderRoles {
				if r != role && !(role == "data" && r == "home") {
					want = append(want, r)
				}
			}
			e.matches(t, id, want...)
			e.done(t, id)
			_ = e.tryLaunch(t, id, func() { e.matches(t, id, want...) })
			if got := e.stamps(t, id); !reflect.DeepEqual(got, all) {
				t.Fatal("adopted", got)
			}
			e.matches(t, id, want...)
		})
	}
}

func TestFolderLostRace(t *testing.T) {
	for i, role := range folderRoles {
		t.Run(role, func(t *testing.T) {
			e := createEnv(t)
			var id string
			if i >= 2 {
				id = e.done(t, "").ID
			}
			hit := false
			makeDir = func(dir int, name string, mode uint32) error {
				parent, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dir))
				createCheck(t, err)
				if id == "" && strings.HasPrefix(name, "b-") {
					id = name
				}
				if id != "" && filepath.Join(parent, name) == e.folder(id, role) {
					createCheck(t, unix.Mkdirat(dir, name, mode))
					putTestFile(t, e.folder(id, role)+"/foreign", "untouched")
					hit = true
					return unix.EEXIST
				}
				return unix.Mkdirat(dir, name, mode)
			}
			defer func() { makeDir = unix.Mkdirat }()
			var err error
			if i < 2 {
				_, err = e.create(t)
			} else {
				err = e.tryLaunch(t, id, func() { t.Fatal("launched after race") })
			}
			if !hit || !errors.Is(err, unix.EEXIST) {
				t.Fatal(hit, err)
			}
			makeDir = unix.Mkdirat
			e.restart(t)
			if len(e.stamps(t, id)) != i {
				t.Fatal(e.stamps(t, id))
			}
			e.matches(t, id, folderRoles[:i]...)
			if i < 2 {
				e.incomplete(t, id)
			} else {
				_ = e.tryLaunch(t, id, func() {})
			}
			if _, ok := e.stamps(t, id)[role]; ok {
				t.Fatal("adopted preexisting", role)
			}
			wantTestFile(t, e.folder(id, role)+"/foreign", "untouched")
		})
	}
}

func TestFolderCrash(t *testing.T) {
	const key = "NOCLIP_TEST_PROOF_CUT"
	if cut := os.Getenv(key); cut != "" {
		e := openCreation(t, os.Getenv(key+"_ROOT"))
		role, when, _ := strings.Cut(cut, "/")
		var id string
		if role == "runtime" || role == "journal" {
			id = e.done(t, "").ID
		}
		// The child exits either side of the actual parent fsync.
		target := ""
		makeDir = func(dir int, name string, mode uint32) error {
			if id == "" && strings.HasPrefix(name, "b-") {
				id = name
			}
			parent, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dir))
			createCheck(t, err)
			if err := unix.Mkdirat(dir, name, mode); err != nil {
				return err
			}
			if id != "" && filepath.Join(parent, name) == e.folder(id, role) {
				target = parent
			}
			return nil
		}
		syncDir = func(fd int) error {
			parent, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
			createCheck(t, err)
			if parent == target {
				if when == "failed" {
					return unix.EIO
				}
				if when == "synced" {
					createCheck(t, unix.Fsync(fd))
				}
				os.Exit(73)
			}
			return unix.Fsync(fd)
		}
		var err error
		if id == "" {
			_, err = e.create(t)
		} else {
			err = e.tryLaunch(t, id, func() { t.Fatal("start before sync") })
		}
		if when == "failed" && errors.Is(err, unix.EIO) {
			os.Exit(73)
		}
		t.Fatal("missed failure", err)
	}
	for i, role := range folderRoles {
		for _, when := range []string{"made", "synced", "failed"} {
			t.Run(role+"/"+when, func(t *testing.T) {
				e := createEnv(t)
				e.close()
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFolderCrash$")
				cmd.Env = append(os.Environ(), key+"="+role+"/"+when, key+"_ROOT="+e.root)
				output, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 73 {
					t.Fatalf("crash: %v %s", err, output)
				}
				e.restart(t)
				var id string
				createCheck(t, e.db.DB.QueryRow("SELECT id FROM boxes").Scan(&id))
				if _, err := os.Stat(e.folder(id, role)); err != nil {
					t.Fatal(err)
				}
				e.matches(t, id, folderRoles[:i]...)
				if len(e.stamps(t, id)) != i {
					t.Fatal(e.stamps(t, id))
				}
				if i < 2 {
					e.incomplete(t, id)
				} else {
					_ = e.tryLaunch(t, id, func() {})
				}
				if _, ok := e.stamps(t, id)[role]; ok {
					t.Fatal("retry certified interrupted mkdir")
				}
			})
		}
	}
}

func TestFolderSaveFailure(t *testing.T) {
	for i, role := range folderRoles {
		t.Run(role, func(t *testing.T) {
			e := createEnv(t)
			_, err := e.db.DB.Exec(`CREATE TRIGGER fail BEFORE INSERT ON box_folders WHEN NEW.role='` + role + `' BEGIN SELECT RAISE(ABORT,'unrecorded'); END`)
			createCheck(t, err)
			var id string
			if i < 2 {
				b, failed := e.create(t)
				id, err = b.ID, failed
				if _, err := os.Lstat(e.home(id) + loginA); !os.IsNotExist(err) {
					t.Fatal("copied before proof", err)
				}
			} else {
				id = e.done(t, "").ID
				err = e.tryLaunch(t, id, func() { t.Fatal("started without commit") })
			}
			if err == nil || !strings.Contains(err.Error(), "unrecorded") {
				t.Fatal(err)
			}
			_, err = e.db.DB.Exec("DROP TRIGGER fail")
			createCheck(t, err)
			e.restart(t)
			e.matches(t, id, folderRoles[:i]...)
			if i < 2 {
				e.incomplete(t, id)
			} else {
				_ = e.tryLaunch(t, id, func() {})
			}
			if _, ok := e.stamps(t, id)[role]; ok {
				t.Fatal("replaced missing proof")
			}
		})
	}
}

func TestFolderNoBirth(t *testing.T) {
	const key = "NOCLIP_TEST_NO_BIRTH"
	if root := os.Getenv(key); root != "" {
		e := openCreation(t, root)
		folderStatx = func(fd int, path string, flags, mask int, st *unix.Statx_t) error {
			err := unix.Statx(fd, path, flags, mask, st)
			st.Mask &^= unix.STATX_BTIME
			return err
		}
		id := e.done(t, "").ID
		e.launchProofs(t, id)
		e.matches(t, id)
		if len(e.stamps(t, id)) != 0 {
			t.Fatal("invented proof")
		}
		return
	}
	e := createEnv(t)
	e.close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFolderNoBirth$")
	cmd.Env = append(os.Environ(), key+"="+e.root)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	e.restart(t)
	var id string
	createCheck(t, e.db.DB.QueryRow("SELECT id FROM boxes").Scan(&id))
	for _, role := range folderRoles {
		if !strings.Contains(string(out), e.folder(id, role)+": no folder proof") || !strings.Contains(string(out), "birth time") {
			t.Fatal(string(out))
		}
	}
	e.done(t, id)
	e.launchProofs(t, id)
	if len(e.stamps(t, id)) != 0 {
		t.Fatal("adopted after support returned")
	}
}

func TestFolderPinned(t *testing.T) {
	e := createEnv(t)
	saved := e.root + "/moved"
	folderStatx = func(fd int, path string, flags, mask int, st *unix.Statx_t) error {
		if fd < 0 || path != "" || flags&unix.AT_EMPTY_PATH == 0 {
			t.Fatal("looked up by name")
		}
		name, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		createCheck(t, err)
		if filepath.Base(name) == "home" {
			createCheck(t, os.Rename(name, saved))
			createCheck(t, os.Mkdir(name, 0700))
		}
		return unix.Statx(fd, path, flags, mask, st)
	}
	defer func() { folderStatx = unix.Statx }()
	b, err := e.create(t)
	if err == nil || !b.Incomplete {
		t.Fatal(b, err)
	}
	e.incomplete(t, b.ID)
	e.matches(t, b.ID, "data")
	if len(names(t, e.home(b.ID))) != 0 {
		t.Fatal("used replacement")
	}
	createCheck(t, os.Rename(e.home(b.ID), e.root+"/replacement"))
	createCheck(t, os.Rename(saved, e.home(b.ID)))
	e.matches(t, b.ID, "data", "home")
}

func TestFolderInterruptedRenewal(t *testing.T) {
	e := createEnv(t)
	id := e.done(t, "").ID
	e.launchProofs(t, id, folderRoles...)
	before := e.stamps(t, id)
	e.close()
	createCheck(t, os.Rename(e.root+"/run", e.root+"/before"))
	createCheck(t, os.Mkdir(e.root+"/run", 0700))
	e.restart(t)
	_, err := e.db.DB.Exec(`CREATE TRIGGER stall BEFORE UPDATE ON box_folders BEGIN SELECT RAISE(IGNORE); END`)
	createCheck(t, err)
	if err := e.tryLaunch(t, id, func() { t.Fatal("started before renewal") }); err == nil {
		t.Fatal("lost renewal")
	}
	_, err = e.db.DB.Exec("DROP TRIGGER stall")
	createCheck(t, err)
	e.restart(t)
	e.launchProofs(t, id, "data", "home", "journal")
	if got := e.stamps(t, id); !reflect.DeepEqual(before, got) {
		t.Fatal("adopted on retry", got)
	}
}

func TestFolderRecorderRequired(t *testing.T) {
	e := createEnv(t)
	id := e.done(t, "").ID
	s := e.setup(t)
	// The nil used internally for lookup must never let Prepare copy again.
	createCheck(t, os.Remove(e.home(id)+loginA))
	if _, err := s.Prepare(t.Context(), id, []string{"claude"}, nil); err == nil {
		t.Fatal("adopted home")
	}
	if _, err := os.Stat(e.home(id) + loginA); !os.IsNotExist(err) {
		t.Fatal("copied into existing home", err)
	}
	want, err := launch.ReadSettings(s.ConfigHome, id)
	createCheck(t, err)
	if err := s.Republish(id, want, nil); err == nil {
		t.Fatal("launched without recorder")
	}
	e.matches(t, id, "data", "home")
	e.launchProofs(t, id, folderRoles...)
}
