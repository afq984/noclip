package launch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestReadFolders(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "noclip", "box-folders", "b1.json")
	if got, err := ReadFolders(home, "b1"); got != nil || err != nil {
		t.Fatalf("no file: %v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		text string
		ok   bool
	}{
		{`{"folders":["/a","/b"]}`, true}, {`{"folders":[]}`, true},
		{`{"folders":["a"]}`, false}, {`{"folders":["/a/../b"]}`, false}, {`{"folders":["/a","/a"]}`, false},
		{`{}`, false}, {`{"folders":["/a"],"more":1}`, false},
	} {
		if err := os.WriteFile(path, []byte(c.text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFolders(home, "b1"); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.text, err)
		}
	}
}

// A folder with another filesystem mounted inside it is left out: bubblewrap
// would refuse the overlay and end the box.
func TestCheckPickMount(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	table, err := mountTable()
	if err != nil {
		t.Fatal(err)
	}
	g := &guard{table: table}
	fd, why, err := checkPick(g, dir, nil)
	if why != "" {
		t.Fatal(why, err)
	}
	os.NewFile(uintptr(fd), dir).Close()
	g.table = append(slices.Clone(table), mountPoint{id: 1 << 60, dev: "0:0", root: "/", point: dir + "/disk"})
	if _, why, err := checkPick(g, dir, nil); why != FolderMount {
		t.Fatalf("why = %q: %v", why, err)
	}
}

func TestPickTimeout(t *testing.T) {
	defer func(d time.Duration) { pickTimeout = d }(pickTimeout)
	pickTimeout = 10 * time.Millisecond
	hung := make(chan struct{})
	defer close(hung)
	_, why, err := timed(func() (int, string, error) {
		<-hung
		return -1, "", errors.New("too late")
	})
	if why != FolderSlow {
		t.Fatalf("why = %q: %v", why, err)
	}
}
