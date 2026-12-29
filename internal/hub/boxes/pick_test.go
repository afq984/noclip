package boxes

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
)

// A folder is checked for a bind mount with its links followed, and refused if
// a box couldn't have it; the login keys in it come with it.
func TestCheckBind(t *testing.T) {
	paths := browseRoots(t)
	p := paths[0]
	home := p.Home
	c := launch.Config{Home: home, Runtime: t.TempDir(), Data: p.DataHome + "/noclip", State: p.StateDir,
		Protected: []string{home + "/conf/noclip", home + "/conf/herdr"}, BindExempt: []string{home + "/conf/herdr"}}
	rules := BindRules{c, []string{home + "/gnupg", home + "/agent/sock"}}
	for _, dir := range []string{
		"/conf/noclip", "/conf/herdr", "/gnupg", "/agent", "/work/plain", "/work/keyed/.ssh", "/.claude/projects",
		"/work/" + strings.Repeat("d", 200) + "/" + strings.Repeat("e", 80),
	} {
		check(t, os.MkdirAll(home+dir, 0700))
	}
	check(t, os.MkdirAll(p.DataHome+"/noclip/boxes/b-1/home", 0700))
	check(t, os.Symlink(home+"/work/plain", home+"/link"))
	check(t, os.Symlink(home+"/work/keyed/.ssh", home+"/.ssh"))
	check(t, os.WriteFile(home+"/file", nil, 0600))

	look := func(folder string) (*BindFolder, *FolderError, string) {
		t.Helper()
		page, err := (FolderRequest{Folder: folder, Bind: &rules}).run(paths, func(folderID) folderGrant { return folderGrant{OK: true} })
		if f, ok := errors.AsType[*FolderError](err); ok {
			return nil, f, f.Why
		}
		check(t, err)
		if page.Rows != nil {
			t.Fatal("a pick lists nothing", page)
		}
		return page.Bind, nil, ""
	}
	for _, want := range []struct {
		folder, path string
		keys         []string
	}{
		{"~/link", "/work/plain", nil},
		{"work/plain", "/work/plain", nil},
		{"~/conf/herdr", "/conf/herdr", nil},
		// ~/.ssh is a link into it.
		{"~/work/keyed", "/work/keyed", []string{"~/work/keyed/.ssh"}},
		{"~/.claude/projects", "/.claude/projects", []string{"~/.claude"}},
	} {
		got, f, _ := look(want.folder)
		if f != nil || got.Path != home+want.path || got.Folder != "~"+want.path || !slices.Equal(got.Keys, want.keys) {
			t.Errorf("%s: %+v, %+v", want.folder, got, f)
		}
	}
	for folder, want := range map[string]string{
		"~/no": "missing", "~/file": "not_folder", "~/conf/noclip": "holds", p.StateDir: "noclip_home",
		p.DataHome + "/noclip/boxes/b-1/home": "box_home", "~": "holds", "/proc": "holds",
		"~/work/" + strings.Repeat("d", 200) + "/" + strings.Repeat("e", 80): "too_long",
	} {
		if got, _, why := look(folder); why != want {
			t.Errorf("%s: %q (%+v), want %s", folder, why, got, want)
		}
	}
	for folder, want := range map[string]string{
		"~": launch.HoldsNoclip, "~/conf/noclip": launch.HoldsNoclip, p.DataHome: launch.HoldsNoclip,
		"/proc": launch.HoldsSystem, c.Runtime: launch.HoldsSystem,
		"~/gnupg": launch.HoldsKeys, "~/agent": launch.HoldsKeys,
	} {
		if _, f, _ := look(folder); f == nil || f.What != want {
			t.Errorf("%s: %+v, want it to hold %s", folder, f, want)
		}
	}
}
