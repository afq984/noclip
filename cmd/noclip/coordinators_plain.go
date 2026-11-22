//go:build !bazel

package main

import "io/fs"

func embeddedCoordinators() fs.FS { return nil }
