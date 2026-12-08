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
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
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
