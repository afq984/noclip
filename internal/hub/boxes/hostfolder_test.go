package boxes

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
)

// Any existing folder is allowed but those a box writes to, however they are
// reached.
func TestHostFolders(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	s := Setup{Home: root + "/home", ConfigHome: root + "/cfg", DataHome: root + "/data", Settings: launch.Settings{State: root + "/state"}}
	ctx, box := t.Context(), "b-one"
	home := filepath.Join(s.DataHome, "noclip/boxes", box, "home")
	journal := filepath.Join(s.Settings.State, "boxes", box)
	// A box on record, whose folders an earlier hub put elsewhere.
	old := Setup{DataHome: root + "/old-data", Settings: launch.Settings{State: root + "/old-state"}}
	oldHome := filepath.Join(old.DataHome, "noclip/boxes/b-old/home")
	oldJournal := filepath.Join(old.Settings.State, "boxes/b-old")
	_, _, err := f.create(ctx, CreateRequest{Device: "dev_phone", Key: "old", Label: "old", Harnesses: []string{"claude"}},
		roots{s.Home, root + "/cfg", old.DataHome, root + "/run", old.Settings.State})
	check(t, err)
	// A typed start can still use noclip's own settings.
	settings := filepath.Join(s.ConfigHome, "noclip")
	for _, dir := range []string{settings, oldHome, oldJournal, home + "/src/web", journal + "/run", filepath.Join(s.Home, "work"), filepath.Join(s.Home, "locked/in")} {
		check(t, os.MkdirAll(dir, 0700))
	}
	check(t, os.WriteFile(filepath.Join(s.Home, "file"), nil, 0600))
	check(t, os.Symlink(home+"/src", filepath.Join(s.Home, "into")))
	check(t, os.Symlink(home, filepath.Join(s.Home, "work/whole")))
	check(t, os.Chmod(filepath.Join(s.Home, "locked"), 0))
	t.Cleanup(func() { os.Chmod(filepath.Join(s.Home, "locked"), 0700) })
	r := f.records
	real := func(p string) string {
		p, err := filepath.EvalSymlinks(p)
		check(t, err)
		return p
	}
	for asked, want := range map[string]string{"": s.Home, "~": s.Home, "work": s.Home + "/work", "~/work": s.Home + "/work",
		"/": "/", settings: settings, s.DataHome: s.DataHome, filepath.Dir(home): filepath.Dir(home)} {
		if filepath.Dir(home) == asked {
			want = "" // the box's own folder isn't its home
		}
		got, err := r.hostFolder(ctx, s, asked)
		if want != "" && (err != nil || got != real(want)) {
			t.Fatal(asked, got, err)
		}
	}
	// ~ stands for the home, in what is told.
	rel := func(p string) string {
		if rest, ok := strings.CutPrefix(p, real(s.Home)+"/"); ok {
			return "~/" + rest
		}
		return p
	}
	for asked, want := range map[string]FolderError{
		"nowhere":         {Why: "missing", Folder: "~/nowhere"},
		"file":            {Why: "not_folder", Folder: "~/file"},
		"file/below":      {Why: "not_folder", Folder: "~/file/below"},
		"locked/in":       {Why: "no_access", Folder: "~/locked/in"},
		"locked":          {Why: "no_access", Folder: "~/locked"},
		home:              {Why: "box_home", Folder: rel(real(home)), Box: box, BoxFolder: "~"},
		home + "/src/web": {Why: "box_home", Folder: rel(real(home + "/src/web")), Box: box, BoxFolder: "~/src/web"},
		"into/web":        {Why: "box_home", Folder: rel(real(home + "/src/web")), From: "~/into/web", Box: box, BoxFolder: "~/src/web"},
		"work/whole/src":  {Why: "box_home", Folder: rel(real(home + "/src")), From: "~/work/whole/src", Box: box, BoxFolder: "~/src"},
		journal:           {Why: "box_home", Folder: rel(real(journal)), Box: box},
		journal + "/run":  {Why: "box_home", Folder: rel(real(journal + "/run")), Box: box},
	} {
		got, err := r.hostFolder(ctx, s, asked)
		var refused *FolderError
		if !errors.As(err, &refused) || !errors.Is(err, ErrFolder) || got != "" || *refused != want {
			t.Errorf("%s: %q %+v %v, want %+v", asked, got, refused, err, want)
		}
	}
	// The homes and journals on record are refused too, wherever the hub's are now.
	for _, asked := range []string{oldHome, oldJournal} {
		if _, err := r.hostFolder(ctx, s, asked); !errors.Is(err, ErrFolder) {
			t.Fatal(asked, err)
		}
	}
}
