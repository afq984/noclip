//go:build !bazel

package main

// embeddedBox is empty: only a Bazel build embeds the box program.
var embeddedBox []byte

// embeddedMsg is empty likewise.
var embeddedMsg []byte
