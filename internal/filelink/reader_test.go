package filelink

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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

// What isn't a regular file isn't opened: a FIFO's writer isn't let go on.
func TestWhatIsNotAFileStaysShut(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		if f, err := os.OpenFile(pipe, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
	}()
	time.Sleep(50 * time.Millisecond) // the writer waits for a reader
	if _, _, err := OpenRegular(pipe); err == nil {
		t.Error("a FIFO was taken for a file")
	}
	select {
	case <-opened:
		t.Error("the FIFO was opened")
	case <-time.After(100 * time.Millisecond):
	}
	reader, err := os.OpenFile(pipe, os.O_RDONLY|syscall.O_NONBLOCK, 0) // and the writer ends
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	<-opened
}
