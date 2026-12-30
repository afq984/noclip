package filelink

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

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
