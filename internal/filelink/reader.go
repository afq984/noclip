package filelink

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

type Identity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

func OpenRegular(path string) (*os.File, os.FileInfo, error) {
	if !filepath.IsAbs(path) {
		return nil, nil, errors.New("path must be absolute")
	}
	// Looked at before it's opened: opening a device or a FIFO can do something.
	// And again after, as another file may be there by then.
	regular := func(info os.FileInfo, err error) (os.FileInfo, error) {
		if err == nil && !info.Mode().IsRegular() {
			err = errors.New("not a regular file")
		}
		return info, err
	}
	if _, err := regular(os.Stat(path)); err != nil {
		return nil, nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := regular(file.Stat())
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

func Identify(path string) (Identity, error) {
	file, info, err := OpenRegular(path)
	if err != nil {
		return Identity{}, err
	}
	defer file.Close()
	stat := info.Sys().(*syscall.Stat_t)
	return Identity{Device: uint64(stat.Dev), Inode: uint64(stat.Ino)}, nil
}

func Check(path string, expected Identity) error {
	actual, err := Identify(path)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("the command and coordinator reach different files")
	}
	return nil
}
