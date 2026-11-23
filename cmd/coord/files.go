package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"golang.org/x/sys/unix"
)

var cacheTerm = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var cacheMsg = regexp.MustCompile(`^msg_[a-z2-7]{16}$`)

type fileCache struct{ mu sync.Mutex }

func fileCachePath() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "noclip", "files"), nil
}

func cacheName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	name = agentwire.FilenameDisplay(name)
	name = strings.TrimLeft(name, ".-")
	if len(name) > 120 {
		end := 120
		for !utf8.RuneStart(name[end]) {
			end--
		}
		name = name[:end]
	}
	if name == "" {
		return "file"
	}
	return name
}

func cacheDir(parent int, name string) (int, error) {
	if err := unix.Mkdirat(parent, name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, err
	}
	d, err := unix.Openat(parent, name, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if err != nil {
		return -1, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(d, &st); err != nil || st.Uid != uint32(os.Getuid()) || st.Mode&0077 != 0 {
		unix.Close(d)
		return -1, errors.New("attachment directory must be private")
	}
	return d, nil
}

func rootCache(create bool) (string, int, error) {
	path, err := fileCachePath()
	if err != nil {
		return "", -1, err
	}
	cache := filepath.Dir(filepath.Dir(path))
	if create {
		if err := os.MkdirAll(cache, 0700); err != nil {
			return "", -1, err
		}
	}
	root, err := unix.Open(cache, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if err != nil {
		return "", -1, err
	}
	defer unix.Close(root)
	var noclip, files int
	if create {
		noclip, err = cacheDir(root, "noclip")
	} else {
		noclip, err = unix.Openat(root, "noclip", unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	}
	if err != nil {
		return "", -1, err
	}
	defer unix.Close(noclip)
	if create {
		files, err = cacheDir(noclip, "files")
	} else {
		files, err = unix.Openat(noclip, "files", unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	}
	return path, files, err
}

func validCacheLocation(term, msg string) bool {
	return cacheTerm.MatchString(term) && term != "." && term != ".." && cacheMsg.MatchString(msg)
}

func (c *fileCache) write(chunk agentwire.FileChunk) (string, error) {
	if !validCacheLocation(chunk.Term, chunk.Msg) || chunk.Ord < 1 ||
		chunk.Off < 0 || chunk.File.Bytes < 0 || chunk.Off > chunk.File.Bytes ||
		int64(len(chunk.Data)) > chunk.File.Bytes-chunk.Off || len(chunk.Data) > 4<<20 ||
		chunk.Last != (chunk.Off+int64(len(chunk.Data)) == chunk.File.Bytes) {
		return "", errors.New("invalid attachment chunk")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	path, root, err := rootCache(true)
	if err != nil {
		return "", err
	}
	defer unix.Close(root)
	term, err := cacheDir(root, chunk.Term)
	if err != nil {
		return "", err
	}
	defer unix.Close(term)
	msg, err := cacheDir(term, chunk.Msg)
	if err != nil {
		return "", err
	}
	defer unix.Close(msg)
	name := strconv.Itoa(chunk.Ord) + "-" + cacheName(chunk.File.Name)
	part := name + ".part"
	flags := unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_RDWR
	if chunk.Off == 0 {
		_ = unix.Unlinkat(msg, part, 0)
		flags |= unix.O_CREAT | unix.O_EXCL
	}
	fd, err := unix.Openat(msg, part, flags, 0600)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), part)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != chunk.Off || info.Mode().Perm() != 0600 {
		return "", errors.New("invalid attachment staging file")
	}
	if _, err := f.WriteAt(chunk.Data, chunk.Off); err != nil {
		return "", err
	}
	if !chunk.Last {
		return "", nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	if hex.EncodeToString(sum.Sum(nil)) != chunk.File.SHA256 {
		_ = unix.Unlinkat(msg, part, 0)
		return "", errors.New("attachment digest mismatch")
	}
	if err := unix.Renameat(msg, part, msg, name); err != nil {
		return "", err
	}
	return filepath.Join(path, chunk.Term, chunk.Msg, name), nil
}

func (c *fileCache) delete(term, msg string) error {
	if !validCacheLocation(term, msg) {
		return errors.New("invalid attachment location")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, root, err := rootCache(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(root)
	t, err := unix.Openat(root, term, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(t)
	return removeCachedMessage(t, msg)
}

func removeCachedMessage(t int, msg string) error {
	fd, err := unix.Openat(t, msg, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), msg)
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return unix.Unlinkat(t, msg, unix.AT_REMOVEDIR)
}

func (c *fileCache) sweep(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		c.sweepOnce(time.Now().Add(-7 * 24 * time.Hour))
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *fileCache) sweepOnce(before time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, root, err := rootCache(false)
	if err != nil {
		return
	}
	r := os.NewFile(uintptr(root), "attachment cache")
	defer r.Close()
	terms, _ := r.Readdirnames(-1)
	for _, term := range terms {
		if !validCacheLocation(term, "msg_aaaaaaaaaaaaaaaa") {
			continue
		}
		fd, err := unix.Openat(root, term, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
		if err != nil {
			continue
		}
		t := os.NewFile(uintptr(fd), term)
		entries, _ := t.Readdir(-1)
		for _, m := range entries {
			if m.IsDir() && cacheMsg.MatchString(m.Name()) && m.ModTime().Before(before) {
				_ = removeCachedMessage(fd, m.Name())
			}
		}
		t.Close()
	}
}

func attachmentCacheError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("attachment cache: %w", err)
}
