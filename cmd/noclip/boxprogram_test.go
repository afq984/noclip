package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/afq984/noclip/internal/testbin"
	"golang.org/x/sys/unix"
)

func boxName(b []byte) string {
	sum := sha256.Sum256(b)
	return "noclip-box-" + hex.EncodeToString(sum[:])
}

// names lists the folder's entries.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// inNamespace runs the calling top-level test again in a mount namespace of
// its own, where it can mount, and returns whether this is that run. A test
// begins `if !inNamespace(t) { return }`.
func inNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv("NOCLIP_TEST_NAMESPACE") != "" {
		return true
	}
	cmd := exec.Command("/usr/bin/unshare", "--user", "--map-root-user", "--mount", "--propagation", "private", "--",
		os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$")
	cmd.Env = append(os.Environ(), "NOCLIP_TEST_NAMESPACE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("in a private mount namespace: %v\n%s", err, out)
	}
	return false
}

// bind mounts src over dst for the rest of the test.
func bind(t *testing.T, src, dst string) {
	t.Helper()
	if err := unix.Mount(src, dst, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Unmount(dst, unix.MNT_DETACH) })
}

// watchSyncs records the folders syncDir is called on, as paths.
func watchSyncs(t *testing.T) *[]string {
	var synced []string
	real := syncDir
	syncDir = func(fd int) error {
		p, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		synced = append(synced, p)
		return real(fd)
	}
	t.Cleanup(func() { syncDir = real })
	return &synced
}

func TestInstallBoxProgram(t *testing.T) {
	data := t.TempDir()
	b := []byte("#!box program one")
	name, err := installBoxProgram(data, b)
	if err != nil {
		t.Fatal(err)
	}
	if name != boxName(b) {
		t.Errorf("name = %q, want %q", name, boxName(b))
	}
	path := data + "/noclip/box-programs/" + name
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0700 {
		t.Fatalf("installed file = %v, %v", info, err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, b) {
		t.Errorf("installed bytes = %q", got)
	}
	for _, d := range []string{"box-programs", "box-staging"} {
		if fi, err := os.Stat(data + "/noclip/" + d); err != nil || fi.Mode().Perm() != 0700 {
			t.Errorf("%s = %v, %v", d, fi, err)
		}
	}
	if left := names(t, data+"/noclip/box-staging"); len(left) != 0 {
		t.Errorf("staging holds %v", left)
	}

	// A matching copy is reused, not rewritten.
	if again, err := installBoxProgram(data, b); err != nil || again != name {
		t.Fatalf("reinstall = %q, %v", again, err)
	}
	if now, _ := os.Lstat(path); !os.SameFile(info, now) {
		t.Error("a matching copy was replaced")
	}

	// A new version sits beside the old one.
	other := []byte("#!box program two")
	if _, err := installBoxProgram(data, other); err != nil {
		t.Fatal(err)
	}
	if got := names(t, data+"/noclip/box-programs"); !slices.Equal(got, slices.Sorted(slices.Values([]string{boxName(b), boxName(other)}))) {
		t.Errorf("programs = %v", got)
	}
}

// Anything else at the program's name is refused and left as it is.
func TestInstallBoxProgramConflicts(t *testing.T) {
	b := []byte("the program")
	name := boxName(b)
	for what, set := range map[string]func(path string){
		"other content": func(p string) { os.WriteFile(p, []byte("not it"), 0700) },
		"truncated":     func(p string) { os.WriteFile(p, b[:4], 0700) },
		"mode 0755":     func(p string) { os.WriteFile(p, b, 0700); os.Chmod(p, 0755) },
		"mode 0600":     func(p string) { os.WriteFile(p, b, 0600) },
		"hard link": func(p string) {
			os.WriteFile(p+".other", b, 0700)
			os.Link(p+".other", p)
		},
		"symlink": func(p string) {
			os.WriteFile(p+".other", b, 0700)
			os.Symlink(p+".other", p)
		},
		"folder": func(p string) { os.Mkdir(p, 0700) },
	} {
		t.Run(what, func(t *testing.T) {
			data := t.TempDir()
			dir := data + "/noclip/box-programs"
			os.MkdirAll(dir, 0700)
			set(dir + "/" + name)
			before, _ := os.Lstat(dir + "/" + name)
			if _, err := installBoxProgram(data, b); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("err = %v", err)
			}
			after, err := os.Lstat(dir + "/" + name)
			if err != nil || !os.SameFile(before, after) {
				t.Errorf("the file at the name changed: %v", err)
			}
			if left := names(t, data+"/noclip/box-staging"); len(left) != 0 {
				t.Errorf("staging holds %v", left)
			}
		})
	}
}

// An installer that loses the race to publish takes the winner's copy if it
// is the program, and never replaces a file that is not.
func TestInstallBoxProgramRace(t *testing.T) {
	b := []byte("the program")
	for what, winner := range map[string][]byte{"same program": b, "other file": []byte("squatter")} {
		t.Run(what, func(t *testing.T) {
			data := t.TempDir()
			path := data + "/noclip/box-programs/" + boxName(b)
			afterCheck = func() { os.WriteFile(path, winner, 0700) }
			t.Cleanup(func() { afterCheck = func() {} })
			_, err := installBoxProgram(data, b)
			got, _ := os.ReadFile(path)
			if !bytes.Equal(got, winner) || (err == nil) != bytes.Equal(winner, b) {
				t.Errorf("err = %v, file = %q", err, got)
			}
			if left := names(t, data+"/noclip/box-staging"); len(left) != 0 {
				t.Errorf("staging holds %v", left)
			}
		})
	}
}

func TestInstallBoxProgramUnsafeFolders(t *testing.T) {
	b := []byte("p")
	for what, set := range map[string]func(data string){
		"programs is a link": func(d string) { os.Symlink(d+"/elsewhere", d+"/noclip/box-programs") },
		"staging is a link":  func(d string) { os.Symlink(d+"/elsewhere", d+"/noclip/box-staging") },
		"noclip is a link":   func(d string) { os.RemoveAll(d + "/noclip"); os.Symlink(d+"/elsewhere", d+"/noclip") },
		"programs is open":   func(d string) { os.Mkdir(d+"/noclip/box-programs", 0755); os.Chmod(d+"/noclip/box-programs", 0755) },
		"staging is shared":  func(d string) { os.Mkdir(d+"/noclip/box-staging", 0770); os.Chmod(d+"/noclip/box-staging", 0770) },
		"noclip is writable": func(d string) { os.Chmod(d+"/noclip", 0777) },
		"programs is a file": func(d string) { os.WriteFile(d+"/noclip/box-programs", nil, 0700) },
	} {
		t.Run(what, func(t *testing.T) {
			data := t.TempDir()
			os.MkdirAll(data+"/elsewhere", 0700)
			os.MkdirAll(data+"/noclip", 0700)
			set(data)
			if _, err := installBoxProgram(data, b); err == nil {
				t.Error("installed")
			}
			if left := names(t, data+"/elsewhere"); len(left) != 0 {
				t.Errorf("a link was followed: %v", left)
			}
		})
	}
}

// Installing is repeated by every hub, and by every box started at once.
func TestInstallBoxProgramConcurrent(t *testing.T) {
	data := t.TempDir()
	b := bytes.Repeat([]byte("box "), 1<<16)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range cap(errs) {
		wg.Go(func() {
			_, err := installBoxProgram(data, b)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := names(t, data+"/noclip/box-programs"); !slices.Equal(got, []string{boxName(b)}) {
		t.Errorf("programs = %v", got)
	}
	if left := names(t, data+"/noclip/box-staging"); len(left) != 0 {
		t.Errorf("staging holds %v", left)
	}
}

// A file left in staging by a crash never shows in the programs folder.
func TestInstallBoxProgramStaleStaging(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(data+"/noclip/box-staging", 0700)
	os.WriteFile(data+"/noclip/box-staging/.tmp-0000", []byte("partial"), 0700)
	name, err := installBoxProgram(data, []byte("whole"))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(t, data+"/noclip/box-programs"); !slices.Equal(got, []string{name}) {
		t.Errorf("programs = %v", got)
	}
}

func TestInstallBoxProgramMissing(t *testing.T) {
	data := t.TempDir()
	if _, err := installBoxProgram(data, nil); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Lstat(data + "/noclip"); err == nil {
		t.Error("a missing program still created folders")
	}
}

// The embedded program is the native standalone binary, installed under the
// digest of its bytes.
func TestEmbeddedBoxProgram(t *testing.T) {
	standalone, err := os.ReadFile(testbin.RequireBinary(t, "NOCLIP_BOX_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(embeddedBox, standalone) {
		t.Fatalf("the embedded program (%d bytes) differs from the standalone binary (%d bytes)", len(embeddedBox), len(standalone))
	}
	f, err := elf.NewFile(bytes.NewReader(embeddedBox))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[runtime.GOARCH]
	if f.Machine != want || f.Class != elf.ELFCLASS64 || f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		t.Errorf("ELF %v %v %v, want a native %v executable", f.Class, f.Machine, f.Type, runtime.GOARCH)
	}
	if f.Section(".interp") != nil {
		t.Error("the program wants a dynamic loader")
	}
	data := t.TempDir()
	name, err := installBoxProgram(data, embeddedBox)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(standalone)
	got, err := os.ReadFile(filepath.Join(data, "noclip/box-programs", name))
	if want := fmt.Sprintf("noclip-box-%x", sum); name != want || err != nil || !bytes.Equal(got, standalone) {
		t.Errorf("installed %q (%v), want %q", name, err, want)
	}
}

// The roots are taken as the launcher takes them, as clean absolute paths:
// otherwise the installer and the launcher could pick different folders
// (here root/link/.. is root/a for the installer, and root for the launcher's
// Clean). A refusal comes before anything is created.
func TestInstallBoxProgramRoots(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(root+"/a/b", 0700)
	os.Symlink("a/b", root+"/link")
	t.Chdir(root)
	for _, data := range []string{root + "/link/..", "a", ".", root + "/a/../a", root + "/a/"} {
		if _, err := installBoxProgram(data, []byte("p")); err == nil {
			t.Errorf("root %q accepted", data)
		}
	}
	for _, dir := range []string{root, root + "/a", root + "/a/b"} {
		if got := names(t, dir); dir == root && !slices.Equal(got, []string{"a", "link"}) || dir == root+"/a" && !slices.Equal(got, []string{"b"}) || dir == root+"/a/b" && len(got) != 0 {
			t.Errorf("%s holds %v", dir, got)
		}
	}
}

// A folder is durable only once the folder holding it is synced, so the
// whole chain is, from the root down, and a failure is an error.
func TestInstallBoxProgramSyncsParents(t *testing.T) {
	data := t.TempDir()
	synced := watchSyncs(t)
	if _, err := installBoxProgram(data, []byte("p")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{data, data + "/noclip", data + "/noclip/box-programs", data + "/noclip/box-staging"} {
		if !slices.Contains(*synced, want) {
			t.Errorf("%s was not synced; synced %q", want, *synced)
		}
	}

	// A folder another installer has just made may not be durable yet.
	data = t.TempDir()
	makeDir = func(fd int, name string, mode uint32) error { unix.Mkdirat(fd, name, mode); return unix.EEXIST }
	t.Cleanup(func() { makeDir = unix.Mkdirat })
	*synced = nil
	if _, err := installBoxProgram(data, []byte("p")); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(*synced, data) || !slices.Contains(*synced, data+"/noclip") {
		t.Errorf("a folder made by another installer left its parent unsynced: %q", *synced)
	}
	makeDir = unix.Mkdirat

	// A failed sync fails the installation, wherever it falls. Before the
	// rename nothing is published; after it the complete program is visible
	// and the error is still returned. Either way a retry on the same root
	// succeeds and leaves the one program.
	b := []byte("p")
	before, after := 0, 0
	for i := range 8 {
		data = t.TempDir()
		calls, real := 0, syncDir
		syncDir = func(fd int) error {
			if calls++; calls == i+1 {
				return unix.EIO
			}
			return real(fd)
		}
		fds := openFDs(t)
		renamed := false
		beforeRename = func() error { renamed = true; return nil }
		_, err := installBoxProgram(data, b)
		beforeRename = func() error { return nil }
		syncDir = real
		if (calls > i) != (err != nil) {
			t.Errorf("sync %d of %d failed: err = %v", i+1, calls, err)
		}
		if after := openFDs(t); after != fds {
			t.Errorf("sync %d: %d descriptors open, were %d", i+1, after, fds)
		}
		// A failure before the rename publishes nothing; after it, the
		// complete program is visible.
		var published os.FileInfo
		if err != nil {
			if !renamed {
				before++
				entries, rerr := os.ReadDir(data + "/noclip/box-programs")
				if rerr != nil && !os.IsNotExist(rerr) {
					t.Errorf("sync %d: box-programs: %v", i+1, rerr)
				} else if len(entries) != 0 {
					t.Errorf("sync %d: box-programs holds %d entries, want none", i+1, len(entries))
				}
			} else {
				after++
				entries, rerr := os.ReadDir(data + "/noclip/box-programs")
				if rerr != nil {
					t.Errorf("sync %d: box-programs: %v", i+1, rerr)
				} else if len(entries) != 1 {
					t.Errorf("sync %d: box-programs holds %d entries, want one file", i+1, len(entries))
				} else {
					path := data + "/noclip/box-programs/" + entries[0].Name()
					if got, rerr := os.ReadFile(path); rerr != nil || !bytes.Equal(got, b) {
						t.Errorf("sync %d: published program = %q, %v", i+1, got, rerr)
					}
					if info, serr := os.Stat(path); serr != nil {
						t.Errorf("sync %d: published program: %v", i+1, serr)
					} else {
						published = info
					}
				}
			}
		}
		name, err := installBoxProgram(data, b)
		if got := names(t, data+"/noclip/box-programs"); err != nil || !slices.Equal(got, []string{name}) || len(names(t, data+"/noclip/box-staging")) != 0 {
			t.Errorf("sync %d: retry = %v; programs %v", i+1, err, got)
		}
		// A retry after a published failure reuses the published program.
		if published != nil && err == nil {
			if info, serr := os.Stat(data + "/noclip/box-programs/" + name); serr != nil {
				t.Errorf("sync %d: retried program: %v", i+1, serr)
			} else if !os.SameFile(published, info) {
				t.Errorf("sync %d: retry installed a new program", i+1)
			}
		}
	}
	if before == 0 || after == 0 {
		t.Fatalf("sync loop never failed before or after the rename: before = %d, after = %d", before, after)
	}
}

// openFDs counts the descriptors this process has open.
func openFDs(t *testing.T) int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// A folder already there is synced too: an earlier attempt that made it may
// have failed before syncing its parent, and another may be making it now. So
// a retry on the same root syncs the whole chain again, and so does an
// install that finds the child visible at its first open.
func TestInstallBoxProgramSyncsExisting(t *testing.T) {
	data := t.TempDir()
	root := data
	syncDir = func(fd int) error {
		if p, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd)); p == root {
			return unix.EIO
		}
		return nil
	}
	_, err := installBoxProgram(data, []byte("p"))
	syncDir = unix.Fsync
	if err == nil {
		t.Fatal("a failed sync of the root was ignored")
	}
	synced := watchSyncs(t)
	if _, err := installBoxProgram(data, []byte("p")); err != nil || !slices.Contains(*synced, data) {
		t.Errorf("retry = %v; synced %q", err, *synced)
	}

	other := t.TempDir()
	os.Mkdir(other+"/noclip", 0700)
	*synced = nil
	if _, err := installBoxProgram(other, []byte("p")); err != nil || !slices.Contains(*synced, other) {
		t.Errorf("a visible folder: %v; synced %q", err, *synced)
	}
}

// While a program is written, the live folder holds no part of it: it is in
// staging, which the box never sees. An interrupted install leaves nothing
// in either, and a retry completes it.
func TestInstallBoxProgramPublication(t *testing.T) {
	data := t.TempDir()
	programs, staging := data+"/noclip/box-programs", data+"/noclip/box-staging"
	old, err := installBoxProgram(data, []byte("old program"))
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	beforeRename = func() error {
		seen++
		if got := names(t, programs); !slices.Equal(got, []string{old}) {
			t.Errorf("while writing, the live folder holds %v", got)
		}
		if got := names(t, staging); len(got) != 1 || !strings.HasPrefix(got[0], ".tmp-") {
			t.Errorf("while writing, staging holds %v", got)
		}
		return errors.New("interrupted")
	}
	t.Cleanup(func() { beforeRename = func() error { return nil } })
	if _, err := installBoxProgram(data, []byte("new program")); err == nil || seen != 1 {
		t.Fatalf("err = %v after %d pauses", err, seen)
	}
	if got := names(t, programs); !slices.Equal(got, []string{old}) {
		t.Errorf("after the interruption the live folder holds %v", got)
	}
	if got := names(t, staging); len(got) != 0 {
		t.Errorf("after the interruption staging holds %v", got)
	}
	beforeRename = func() error { return nil }
	name, err := installBoxProgram(data, []byte("new program"))
	if got := names(t, programs); err != nil || !slices.Equal(got, slices.Sorted(slices.Values([]string{old, name}))) {
		t.Errorf("after the retry: %v, %v", got, err)
	}
}

// A mount on a folder or on the program itself, even a bind of the same
// filesystem, is not the user's folder or file: the install refuses it.
func TestInstallBoxProgramMounts(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	b := []byte("the program")
	for _, folder := range []string{"box-programs", "box-staging"} {
		data := t.TempDir()
		if _, err := installBoxProgram(data, b); err != nil {
			t.Fatal(err)
		}
		other := data + "/other-" + folder
		os.Mkdir(other, 0700)
		bind(t, other, data+"/noclip/"+folder)
		if _, err := installBoxProgram(data, b); err == nil || !strings.Contains(err.Error(), "mount") {
			t.Errorf("%s with a mount on it: %v", folder, err)
		}
	}
	data := t.TempDir()
	name, err := installBoxProgram(data, b)
	if err != nil {
		t.Fatal(err)
	}
	copy := data + "/copy"
	if err := os.WriteFile(copy, b, 0700); err != nil {
		t.Fatal(err)
	}
	bind(t, copy, data+"/noclip/box-programs/"+name)
	if _, err := installBoxProgram(data, b); err == nil || !strings.Contains(err.Error(), name) {
		t.Errorf("a mount on the program: %v", err)
	}
}

// A serving hub goes on trying to put its programs there, and once they are, does no more.
func TestHubPrograms(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "noclip", "box-programs")
	inTheWay := filepath.Join(dir, "noclip-ops")
	if err := os.MkdirAll(inTheWay, 0700); err != nil {
		t.Fatal(err)
	}
	put := hubPrograms(data)
	if put() == nil || put() == nil {
		t.Fatal("said to be there with a folder in the way")
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(inTheWay); err != nil || !bytes.Equal(b, embeddedOps) {
		t.Fatal("another noclip-ops", err)
	}
	if err := os.WriteFile(inTheWay, []byte("mark"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(inTheWay); string(b) != "mark" {
		t.Fatal("installed again")
	}
}

// noclip-msg keeps its name, and a newer one replaces it.
func TestInstallHubProgram(t *testing.T) {
	data := t.TempDir()
	path := filepath.Join(data, "noclip", "box-programs", "noclip-api")
	for _, program := range []string{"one", "one", "two"} {
		if err := installHubProgram(data, "noclip-api", []byte(program)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		info, statErr := os.Lstat(path)
		if err != nil || statErr != nil || string(b) != program || info.Mode() != 0700 {
			t.Fatal(string(b), err, statErr)
		}
	}
	// A link left there is replaced, not followed.
	other := filepath.Join(data, "other")
	if err := os.WriteFile(other, []byte("two"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	if err := installHubProgram(data, "noclip-api", []byte("three")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(other); string(b) != "two" {
		t.Fatalf("wrote through the link: %q", b)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatal(err)
	}
	if err := installHubProgram(data, "noclip-api", nil); err == nil {
		t.Fatal("installed nothing")
	}
}
