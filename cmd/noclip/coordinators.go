package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/afq984/noclip/internal/hub/store"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// coordinatorPaths never executes an embedded asset. It materializes private,
// content-addressed copies for transport's architecture selection and upload.
func coordinatorPaths(stateDir, single string) (map[string]string, error) {
	if single != "" {
		return map[string]string{"linux/" + runtime.GOARCH: single}, nil
	}
	files := embeddedCoordinators()
	if files == nil {
		return nil, fmt.Errorf("coordinator binaries are missing. Build noclip with Bazel")
	}
	paths := map[string]string{}
	for _, arch := range []string{"amd64", "arm64"} {
		name := "coord-linux-" + arch
		b, e := fs.ReadFile(files, "coordinators/"+name)
		if e != nil {
			return nil, e
		}
		hash := sha256.Sum256(b)
		dir := filepath.Join(stateDir, "coordinators")
		if e = store.PrivateDir(dir); e != nil {
			return nil, e
		}
		path := filepath.Join(dir, hex.EncodeToString(hash[:]))
		if existing, e := os.ReadFile(path); e == nil && sha256.Sum256(existing) == hash {
			if e = os.Chmod(path, 0700); e != nil {
				return nil, e
			}
			paths["linux/"+arch] = path
			continue
		}
		f, e := os.CreateTemp(dir, ".coord-*")
		if e != nil {
			return nil, e
		}
		tmp := f.Name()
		defer os.Remove(tmp)
		if e = f.Chmod(0700); e == nil {
			_, e = f.Write(b)
		}
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e == nil {
			e = closeErr
		}
		if e == nil {
			e = os.Rename(tmp, path)
		}
		if e != nil {
			return nil, e
		}
		paths["linux/"+arch] = path
	}
	return paths, nil
}
