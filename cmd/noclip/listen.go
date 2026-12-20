package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// unixListenPath is the filesystem path of a unix: listen address, which must
// be absolute: a leading @ would be an abstract address, not a file.
func unixListenPath(address string) (string, error) {
	path := strings.TrimPrefix(address, "unix:")
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", errors.New("hub unix listen path must be absolute and contain no NUL bytes")
	}
	return path, nil
}

// listenHTTP runs before the server's workers start: umask is process-wide.
func listenHTTP(address string) (net.Listener, error) {
	if !strings.HasPrefix(address, "unix:") {
		a, e := net.ResolveTCPAddr("tcp", address)
		if e != nil || a.IP == nil || !a.IP.IsLoopback() {
			return nil, errors.New("hub listen address must be loopback")
		}
		return net.ListenTCP("tcp", a)
	}
	path, e := unixListenPath(address)
	if e != nil {
		return nil, e
	}
	if len(path) > 107 {
		return nil, errors.New("hub unix listen path exceeds sun_path limit of 107 bytes")
	}
	parent := filepath.Dir(path)
	if e := os.MkdirAll(parent, 0700); e != nil {
		return nil, e
	}
	i, e := os.Stat(parent)
	if e != nil {
		return nil, e
	}
	if i.Mode().Perm()&0022 != 0 {
		return nil, errors.New("hub unix listen parent must not be group- or world-writable")
	}
	if i, e := os.Lstat(path); e == nil {
		if i.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("hub unix listen path is not a socket")
		}
		c, e := net.DialTimeout("unix", path, time.Second)
		if e == nil {
			c.Close()
			return nil, errors.New("hub unix listen socket is live; another hub is running")
		}
		if !errors.Is(e, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("probe hub unix listen socket: %w", e)
		}
		if e = os.Remove(path); e != nil {
			return nil, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	old := syscall.Umask(0177)
	l, e := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	// UnixListener unlinks its socket on Close, including HTTP shutdown.
	return l, e
}
