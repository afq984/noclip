package launch

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReached(t *testing.T) {
	t.Run("plain", func(t *testing.T) { testReached(t, t.TempDir()) })
	// As where /home is a link: a box's folders have two names, and a link
	// above every mount chooses nothing that a box controls.
	t.Run("through a link", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(root+"/real", 0700); err != nil {
			t.Fatal(err)
		}
		mustLink(t, "real", root+"/alias")
		testReached(t, root+"/alias")
	})
}

func testReached(t *testing.T, root string) {
	c := layoutAt(t, root)
	if _, err := prepare(c); err != nil {
		t.Fatal(err)
	}
	home := c.Data + "/boxes/b1/home"
	mkfile(t, root+"/out/file", 0600)
	mustLink(t, root+"/out", home+"/dist")
	mustLink(t, home, root+"/into")
	// Links that lead into a box's home and out again: the box chooses what
	// each of these names.
	mustLink(t, home+"/dist", root+"/two")
	up, err := filepath.Rel(root, home+"/dist")
	if err != nil {
		t.Fatal(err)
	}
	mustLink(t, up, root+"/relative")
	// A ".." leaves a folder of the box's, which it can swap for a link; so
	// does one after a folder that isn't there yet.
	out := strings.Repeat("/..", strings.Count(home, "/")+4) + "/usr-absent"
	mkfile(t, home+"/sub/file", 0600)
	mustLink(t, home+"/sub"+out, root+"/dotdot")
	mustLink(t, home+"/absent"+out, root+"/missing")
	// A chain longer than the system follows, with a link of the box's in it,
	// and a loop that the box can break.
	for i := range 50 {
		to := fmt.Sprintf("%s/c%d", root, i+1)
		switch i {
		case 14:
			mustLink(t, to, home+"/mid")
			to = home + "/mid"
		case 49:
			to = root + "/out"
		}
		mustLink(t, to, fmt.Sprintf("%s/c%d", root, i))
	}
	mustLink(t, root+"/loop", home+"/loop")
	mustLink(t, home+"/loop", root+"/loop")
	mustLink(t, root+"/spin", root+"/spin")
	mkfile(t, root+"/locked/agent", 0600)
	if err := os.Chmod(root+"/locked", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(root+"/locked", 0700) })
	for path, reached := range map[string]bool{
		"/srv/elsewhere":                  false,
		c.State:                           false, // the journals in it are the boxes' own
		c.State + "/hub.db":               false,
		root + "/out":                     false,
		root + "/locked/agent":            false,
		c.State + "/boxes/b1":             true,
		"/usr/bin/true":                   true,
		"/etc/absent":                     true,
		c.Home:                            true, // holds the harness mounts
		c.Data:                            true,
		c.Programs + "/absent":            true,
		c.Data + "/boxes/other/home/file": true,
		c.Home + "/.local/bin/agy":        true,
		c.Home + "/.local/share/claude/versions/2.0":                true,
		c.Home + "/.local/share/claude/other":                       false,
		c.Home + "/.local/bin/codex":                                true,
		c.Home + "/.codex/packages/standalone/releases/1.0/bin/new": true,
		c.Home + "/.codex/packages/standalone/releases/1.0/new":     false,
		c.Home + "/.codex/auth.json":                                false,
		home + "/dist":                                              true, // as written, though the link leads outside
		home + "/dist/file":                                         true,
		root + "/into/file":                                         true, // after links are followed
		root + "/two":                                               true,
		root + "/two/file":                                          true, // a link in the middle of the path
		root + "/relative":                                          true,
		root + "/dotdot":                                            true,
		root + "/missing":                                           true,
		root + "/c0":                                                true,
		root + "/c16":                                               false, // past the box's link
		root + "/loop":                                              true,
		root + "/spin":                                              false,
	} {
		var want []string
		if reached {
			want = []string{path}
		}
		if got, err := Reached(c, []string{path}); err != nil || !slices.Equal(got, want) {
			t.Errorf("Reached(%s) = %q, %v", path, got, err)
		}
	}
	// A path that can't be followed hides no other.
	got, err := Reached(c, []string{root + "/locked/agent", "/usr/bin/true"})
	if err != nil || !slices.Equal(got, []string{"/usr/bin/true"}) {
		t.Error(got, err)
	}
	// The launcher refuses a box for such a path too.
	refused := c
	refused.Protected = []string{root + "/two"}
	if _, err := prepare(refused); err == nil || !strings.Contains(err.Error(), "on the way to protected") {
		t.Error(err)
	}
	// A state folder that boxes mount is reached.
	c.State = "/usr/absent-state"
	if got, err := Reached(c, nil); err != nil || !slices.Equal(got, []string{c.State}) {
		t.Error(got, err)
	}
}

// A Codex that the launcher refuses is not mounted, and neither is the folder
// it is in: that of the hub's binary, which would keep the hub from its boxes.
func TestReachedOtherCodex(t *testing.T) {
	for name, install := range map[string]func(t *testing.T, bin string){
		"a file":              func(t *testing.T, bin string) { mkfile(t, bin+"/codex", 0700) },
		"a link to a file":    func(t *testing.T, bin string) { mkfile(t, bin+"/mine", 0700); mustLink(t, "mine", bin+"/codex") },
		"a link to nothing":   func(t *testing.T, bin string) { mustLink(t, "mine", bin+"/codex") },
		"nothing at the path": func(*testing.T, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			c := layout(t)
			bin := c.Home + "/.local/bin"
			mkfile(t, bin+"/noclip", 0700)
			if err := os.Remove(bin + "/codex"); err != nil {
				t.Fatal(err)
			}
			install(t, bin)
			if got, err := Reached(c, []string{bin + "/noclip"}); err != nil || len(got) != 0 {
				t.Errorf("Reached = %q, %v", got, err)
			}
			if err := CheckHarness(c.Home, "codex"); err == nil {
				t.Error("the launcher takes it")
			}
		})
	}
}

// Reached keeps its own list of what boxes mount. It must hold every host
// folder and file that the launcher binds.
func TestReachedCoversLauncher(t *testing.T) {
	c := layout(t)
	if _, err := prepare(c); err != nil {
		t.Fatal(err)
	}
	s := &setup{}
	defer func() {
		for _, fd := range s.opened {
			unix.Close(fd)
		}
	}()
	var err error
	if s.g, err = protect(c); err != nil {
		t.Fatal(err)
	}
	system, harnesses, err := s.sources(c)
	if err != nil {
		t.Fatal(err)
	}
	own, err := s.ownFolders(c, slices.Concat(system, harnesses))
	if err != nil {
		t.Fatal(err)
	}
	var bound []string
	for _, m := range slices.Concat(system, harnesses, own) {
		if m.src != "" && m.kind != "--symlink" {
			bound = append(bound, m.src)
		}
	}
	got, err := Reached(c, bound)
	slices.Sort(got)
	slices.Sort(bound)
	// /usr, /etc, the programs, two commands, one versions folder, the bin
	// folder of a release, two own.
	if err != nil || len(bound) < 9 || !slices.Equal(got, slices.Compact(bound)) {
		t.Fatal(got, bound, err)
	}
}
