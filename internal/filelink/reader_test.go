package filelink

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSameFileRequiresReadableRegularIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample")
	other := filepath.Join(dir, "other")
	alias := filepath.Join(dir, "alias")
	for _, name := range []string{path, other} {
		if err := os.WriteFile(name, []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	id, err := Identify(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(alias, id); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{other, dir, fifo, filepath.Join(dir, "absent")} {
		if err := Check(name, id); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
}
