//go:build bazel

package main

import (
	"embed"
	"io/fs"
)

//go:embed coordinators/coord-linux-amd64 coordinators/coord-linux-arm64
var coordinatorFiles embed.FS

func embeddedCoordinators() fs.FS { return coordinatorFiles }
