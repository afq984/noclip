// Package testbin finds programs and assets in Bazel test runfiles.
package testbin

import (
	"os"
	"path/filepath"
	"testing"
)

func Binary(name string) string {
	p := os.Getenv(name)
	if p != "" && !filepath.IsAbs(p) && os.Getenv("TEST_SRCDIR") != "" {
		p = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), p)
	}
	return p
}

// RequireBinary locates a runtime dependency declared by the Bazel test target.
func RequireBinary(t testing.TB, name string) string {
	t.Helper()
	path := Binary(name)
	if !filepath.IsAbs(path) {
		t.Fatalf("%s is missing from Bazel runfiles. Run this test with bazel test.", name)
	}
	return path
}

// EachClaude runs f with each Claude Code that MODULE.bazel has for the tests
// of host agents and boxes: what noclip relies on must hold in both.
func EachClaude(t *testing.T, f func(t *testing.T, bin string)) {
	t.Helper()
	t.Run("older", func(t *testing.T) { f(t, RequireBinary(t, "NOCLIP_CLAUDE_BIN")) })
	t.Run("newer", func(t *testing.T) { f(t, RequireBinary(t, "NOCLIP_CLAUDE_NEWER_BIN")) })
}
