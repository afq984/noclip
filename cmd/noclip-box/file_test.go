package main

import (
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func TestFile(t *testing.T) {
	c := launch(t, 1<<20).connect(t, "")
	d := t.TempDir()
	if err := os.WriteFile(d+"/data", []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d+"/private", []byte("invisible"), 0000); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(d+"/pipe", 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("data", d+"/link"); err != nil {
		t.Fatal(err)
	}
	get := func(path string, off int64, n int) wire.FileReply {
		t.Helper()
		if err := wire.Write(c, wire.Request{Op: "file", Path: path, Offset: off, Count: n}); err != nil {
			t.Fatal(err)
		}
		var r wire.FileReply
		if err := wire.Read(c, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for path, want := range map[string]string{d: "folder", d + "/missing": "gone", d + "/private": "denied",
		d + "/pipe": "special", "/dev/null": "special", "/proc/self/fd/0": "special", "/proc/self/root/etc/passwd": "special",
		"relative": "invalid", "/a\t": "invalid", "/a\u0080": "invalid", "/" + strings.Repeat("x", 4096): "invalid"} {
		for _, n := range []int{0, 1} {
			if got := get(path, 0, n); got.Error != want || got.Chunk != nil {
				t.Errorf("%q: %+v want %s", path, got, want)
			}
		}
	}
	for _, q := range []struct {
		off int64
		n   int
	}{{-1, 1}, {math.MaxInt64, 1}, {0, -1}, {0, wire.MaxFileChunk + 1}} {
		if get(d+"/link", q.off, q.n).Error != "invalid" {
			t.Error(q)
		}
	}
	meta := get(d+"/link", 0, 0).Chunk
	if meta == nil || meta.Size != 5 || meta.EOF || len(meta.Data) != 0 {
		t.Fatal(meta)
	}
	first := get(d+"/link", 0, 2).Chunk
	last := get(d+"/data", 2, wire.MaxFileChunk).Chunk
	if first == nil || last == nil || first.EOF || !last.EOF || last.Offset != 2 || string(first.Data) != "he" || string(last.Data) != "llo" ||
		last.Inode != meta.Inode || meta.ChangedNS == 0 || meta.ModifiedNS == 0 {
		t.Fatal(first, last)
	}
	c.ok(wire.Request{Op: "list"})
}

func TestPinnedDuringStart(t *testing.T) {
	path := t.TempDir() + "/file"
	if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	pin, err := pinFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pin)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := openPinned(pin)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	data := make([]byte, 1)
	if n, err := unix.Read(fd, data); n != 1 || err != nil || string(data) != "a" {
		t.Fatal(n, err, data)
	}
	// Start a child while both descriptors are held, as spawn does.
	cmd := exec.Command("/bin/sh", "-c", `for f in /proc/self/fd/*; do [ "$f" -ef "$1" ] && exit 1; done; exit 0`, "child", path+".old")
	if err := cmd.Run(); err != nil {
		t.Fatal("child inherited the file", err)
	}
}

func TestFileSlots(t *testing.T) {
	b := new(box)
	for i := range b.fileSlots {
		b.fileSlots[i].Lock()
	}
	q := wire.Request{Path: "/"}
	if b.file(q).Error != "busy" {
		t.Fatal("fifth read started")
	}
	b.fileSlots[0].Unlock()
	if b.file(q).Error != "folder" || b.file(q).Error != "folder" {
		t.Fatal("lost a slot")
	}
	if (wire.Request{Path: "/\xff"}).ValidFile() {
		t.Error("invalid UTF-8")
	}
}
