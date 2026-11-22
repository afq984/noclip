package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

func socketDir(t *testing.T) string {
	t.Helper()
	dir, e := os.MkdirTemp("/tmp", "hubunix-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestUnixListenModeAndShutdown(t *testing.T) {
	dir := socketDir(t)
	path := dir + "/new/noclip.sock"
	l, e := listenHTTP("unix:" + path)
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	for path, want := range map[string]os.FileMode{path: 0600, dir + "/new": 0700} {
		i, e := os.Stat(path)
		if e != nil || i.Mode().Perm() != want {
			t.Fatalf("%s: mode %v, error %v", path, i, e)
		}
	}
	s := &http.Server{}
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	if e := s.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := <-done; e != http.ErrServerClosed {
		t.Fatal(e)
	}
	if _, e := os.Lstat(path); !os.IsNotExist(e) {
		t.Fatalf("socket survived shutdown: %v", e)
	}
}

func TestUnixListenExistingPath(t *testing.T) {
	for _, kind := range []string{"stale", "live", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			path := socketDir(t) + "/noclip.sock"
			switch kind {
			case "stale", "live":
				l, e := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
				if e != nil {
					t.Fatal(e)
				}
				defer l.Close()
				if kind == "stale" {
					l.SetUnlinkOnClose(false)
					l.Close()
				}
			case "file":
				if e := os.WriteFile(path, []byte("keep"), 0600); e != nil {
					t.Fatal(e)
				}
			case "symlink":
				if e := os.Symlink("missing", path); e != nil {
					t.Fatal(e)
				}
			}
			before, _ := os.Lstat(path)
			l, e := listenHTTP("unix:" + path)
			if kind == "stale" {
				if e != nil {
					t.Fatal(e)
				}
				l.Close()
				return
			}
			if e == nil {
				l.Close()
				t.Fatal("accepted existing " + kind)
			}
			after, e := os.Lstat(path)
			if e != nil || !os.SameFile(before, after) {
				t.Fatalf("existing %s changed: %v", kind, e)
			}
		})
	}
}

func TestUnixListenRejectsUnsafePaths(t *testing.T) {
	dir := socketDir(t)
	for _, mode := range []os.FileMode{0720, 0702} {
		if e := os.Chmod(dir, mode); e != nil {
			t.Fatal(e)
		}
		if l, e := listenHTTP("unix:" + dir + "/noclip.sock"); e == nil {
			l.Close()
			t.Fatalf("accepted writable parent %o", mode)
		}
	}
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"relative.sock", dir + "/" + strings.Repeat("x", 108), dir + "/" + strings.Repeat("é", 54)} {
		if l, e := listenHTTP("unix:" + path); e == nil {
			l.Close()
			t.Fatalf("accepted unsafe path %q", path)
		}
	}
}

func TestTCPListenStaysLoopback(t *testing.T) {
	for _, address := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "bad"} {
		if l, e := listenHTTP(address); e == nil {
			l.Close()
			t.Fatalf("accepted %q", address)
		}
	}
	l, e := listenHTTP("127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	l.Close()
}
