package filelink

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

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
