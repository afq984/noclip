package boxes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"golang.org/x/sys/unix"
)

func TestEraseBindMount(t *testing.T) {
	if os.Getenv("TEST_ERASE_CHILD") == "" {
		cmd := exec.Command("unshare", "-Ur", "-m", "--", os.Args[0], "-test.run=^TestEraseBindMount$")
		cmd.Env = append(os.Environ(), "TEST_ERASE_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("private mount namespace: %v: %s", err, out)
		}
		return
	}
	for _, at := range []string{"folder", "home", "file"} {
		t.Run(at, func(t *testing.T) { eraseMounted(t, at) })
	}
}

func eraseMounted(t *testing.T, at string) {
	f, b, names := deletionFixture(t)
	home := names[dataDir] + "/home"
	outside := t.TempDir()
	check(t, os.WriteFile(outside+"/keep", nil, 0600))
	check(t, os.Chmod(outside, 0555))
	defer os.Chmod(outside, 0700)
	src, dest := outside, home
	switch at {
	case "folder":
		dest += "/mounted"
		check(t, os.Mkdir(dest, 0700))
	case "file":
		src += "/keep"
		dest += "/login"
	}
	check(t, unix.Mount(src, dest, "", unix.MS_BIND, ""))
	defer unix.Unmount(dest, unix.MNT_DETACH)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	updates := make(chan hub.Box, 8)
	m.OnChange(func(v hub.Box) { updates <- v })
	s := deletionSetup(b)
	check(t, m.Delete(b.ID, s, false))
	<-updates
	if v := <-updates; v.Reason != "delete_files" || v.Deletion == nil || !strings.Contains(v.Deletion.Why, "Unmount it") {
		t.Fatalf("mount not reported: %s %+v", v.Reason, v.Deletion)
	}
	leave := at == "folder"
	if !leave {
		check(t, unix.Unmount(dest, unix.MNT_DETACH))
	}
	check(t, m.Delete(b.ID, s, leave))
	waitDeleted(t, f, b.ID)
	if leave {
		_, err := os.Stat(dest + "/keep")
		check(t, err)
	} else if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("home left after unmount", err)
	}
	_, err := os.Stat(outside + "/keep")
	check(t, err)
	st, err := os.Stat(outside)
	check(t, err)
	if st.Mode().Perm() != 0555 {
		t.Fatal("changed permissions through mount")
	}
}

func eraseFixture(t *testing.T) (*fixture, box, string) {
	t.Helper()
	f := newFixture(t)
	p := roots{t.TempDir(), t.TempDir(), t.TempDir(), runtimeRoot(t), f.dir}
	b, _, err := f.create(t.Context(), CreateRequest{Device: "device", Key: "make", Label: "work"}, p)
	check(t, err)
	check(t, f.deleting(t.Context(), b))
	b.Phase = "deleting"
	home := b.DataHome + "/noclip/boxes/" + b.ID + "/home"
	check(t, os.MkdirAll(home, 0700))
	var st unix.Statx_t
	check(t, unix.Statx(unix.AT_FDCWD, home, 0, unix.STATX_INO|unix.STATX_BTIME, &st))
	check(t, f.saveFolder(t.Context(), b.ID)("home", st.Ino, st.Btime))
	return f, b, home
}

func TestEraseLinkedRoots(t *testing.T) {
	f, b, names := deletionFixture(t)
	b.Phase = "deleting"
	for _, root := range []*string{&b.ConfigHome, &b.StateDir, &b.DataHome} {
		link := t.TempDir() + "/link"
		check(t, os.Symlink(*root, link))
		*root = link
	}
	for i, path := range names {
		check(t, f.erase(t.Context(), b, i))
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("left %s: %v", path, err)
		}
	}
}

func TestEraseRootAliases(t *testing.T) {
	f, b, home := eraseFixture(t)
	check(t, os.WriteFile(home+"/keep", nil, 0600))
	b.StateDir = t.TempDir() + "/state"
	b.RuntimeDir = t.TempDir() + "/run"
	check(t, os.Symlink(b.DataHome+"/noclip", b.StateDir))
	check(t, os.Symlink(b.DataHome, b.RuntimeDir))
	for _, step := range []int{journalDir, runtimeDir} {
		if f.erase(t.Context(), b, step) == nil {
			t.Fatal("accepted alias of the home tree", step)
		}
		_, err := os.Stat(home + "/keep")
		check(t, err)
	}
}

func TestEraseMissingParents(t *testing.T) {
	f, b, _ := eraseFixture(t)
	b.ConfigHome = t.TempDir() + "/missing"
	for _, dir := range []string{"", b.ConfigHome, b.ConfigHome + "/noclip"} {
		if dir != "" {
			check(t, os.Mkdir(dir, 0700))
		}
		check(t, f.erase(t.Context(), b, settingsFile))
	}
	for _, step := range []int{journalDir, runtimeDir} {
		check(t, f.erase(t.Context(), b, step))
	}
	disk := b.DataHome
	b.DataHome = t.TempDir() + "/data"
	for _, dir := range []string{b.DataHome, b.DataHome + "/noclip", b.DataHome + "/noclip/boxes"} {
		if err := f.erase(t.Context(), b, dataDir); err == nil || !strings.Contains(err.Error(), "data folder") {
			t.Fatalf("missing %s: %v", dir, err)
		}
		check(t, os.Mkdir(dir, 0700))
	}
	// Even an empty box directory doesn't account for a recorded home.
	check(t, os.Mkdir(b.targets()[dataDir], 0700))
	if err := f.erase(t.Context(), b, dataDir); err == nil {
		t.Fatal("accepted a missing home that is still on record")
	}
	// Retry with the original disk. Only this verified removal can clear
	// the home record and make an empty directory safe to clean up.
	empty := b.DataHome
	b.DataHome = disk
	check(t, f.erase(t.Context(), b, dataDir))
	b.DataHome = empty
	check(t, f.erase(t.Context(), b, dataDir))
	check(t, f.erase(t.Context(), b, dataDir))
}

func TestEraseOnlyBox(t *testing.T) {
	f, b, home := eraseFixture(t)
	outside := t.TempDir()
	keep := outside + "/keep"
	check(t, os.WriteFile(keep, []byte("host"), 0600))
	check(t, os.Symlink(outside, home+"/dir"))
	check(t, os.Link(keep, home+"/hard"))
	check(t, unix.Mkfifo(home+"/pipe", 0600))
	check(t, os.MkdirAll(home+"/mod/none", 0700))
	check(t, os.WriteFile(home+"/mod/none/login", nil, 0600))
	check(t, os.Chmod(home+"/mod/none", 0000))
	check(t, os.Chmod(home+"/mod", 0555))
	check(t, os.Chmod(home, 0000))
	names := b.targets()
	names[savedOutput] = f.db.LostDir() + "/" + b.ID + "-old"
	for _, i := range []int{settingsFile, savedOutput} {
		check(t, os.MkdirAll(filepath.Dir(names[i]), 0700))
		check(t, os.WriteFile(names[i], []byte(outside), 0600))
	}
	other := f.db.LostDir() + "/" + b.ID + "a-piece"
	check(t, os.WriteFile(other, nil, 0600))
	for _, i := range []int{journalDir, runtimeDir} {
		check(t, os.MkdirAll(names[i], 0700))
		check(t, os.Symlink(keep, names[i]+"/sock"))
	}
	for i, path := range names {
		check(t, f.erase(t.Context(), b, i))
		check(t, f.erase(t.Context(), b, i))
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: %v", path, err)
		}
		data, err := os.ReadFile(keep)
		if err != nil || string(data) != "host" {
			t.Fatal("touched outside file")
		}
		_, err = os.Stat(other)
		check(t, err)
	}
}

func TestEraseRefuses(t *testing.T) {
	for _, test := range []string{"swapped", "unrecorded", "birth", "link", "parent", "public", "unexpected"} {
		t.Run(test, func(t *testing.T) {
			f, b, home := eraseFixture(t)
			keep := home + "/keep"
			switch test {
			case "swapped":
				check(t, os.Rename(home, home+"-old"))
				check(t, os.Mkdir(home, 0700))
			case "unrecorded":
				f.exec(t, "DELETE FROM box_folders")
			case "birth":
				f.exec(t, "UPDATE box_folders SET birth_sec=birth_sec+1")
			case "link", "parent":
				from := home
				if test == "parent" {
					from = b.DataHome + "/noclip"
				}
				check(t, os.Rename(from, from+"-old"))
				check(t, os.Symlink(from+"-old", from))
			case "public":
				check(t, os.Chmod(b.DataHome+"/noclip/boxes", 0777))
			case "unexpected":
				keep = filepath.Dir(home) + "/keep"
			}
			check(t, os.WriteFile(keep, nil, 0600))
			if test == "swapped" {
				check(t, os.Chmod(home, 0555))
			}
			if err := f.erase(t.Context(), b, dataDir); err == nil {
				t.Fatal("accepted unsafe home")
			}
			if test == "swapped" {
				st, err := os.Stat(home)
				check(t, err)
				check(t, os.Chmod(home, 0700))
				if st.Mode().Perm() != 0555 {
					t.Fatal("changed permissions before verifying the home")
				}
			}
			_, err := os.Stat(keep)
			check(t, err)
			if test == "unexpected" {
				check(t, os.Remove(keep))
				check(t, f.erase(t.Context(), b, dataDir))
			}
		})
	}
	f, b, _ := eraseFixture(t)
	for _, b.ID = range []string{"host", "other", "../escape", "b-" + strings.Repeat("a", 25), "b-" + strings.Repeat("8", 26)} {
		if f.erase(t.Context(), b, dataDir) != errStale {
			t.Fatal(b.ID)
		}
	}
}
