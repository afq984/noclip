package main

import (
	"go/build"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func boxImports(t *testing.T) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..")
	ctx := build.Default
	ctx.CgoEnabled = false // The box binary builds with pure = "on".
	if src := os.Getenv("TEST_SRCDIR"); src != "" {
		root = filepath.Join(src, os.Getenv("TEST_WORKSPACE"))
		ctx.BuildTags = []string{"bazel"}
	}
	imports := make(map[string][]string)
	for _, dir := range []string{"cmd/noclip-box", "internal/box/wire", "internal/box/journal"} {
		p, err := ctx.ImportDir(filepath.Join(root, dir), 0)
		if err != nil {
			t.Fatal(err)
		}
		imports[dir] = p.Imports
	}
	return imports
}

func TestBoxDoesNotImportHarness(t *testing.T) {
	for dir, deps := range boxImports(t) {
		if slices.Contains(deps, "github.com/afq984/noclip/internal/box/harness") {
			t.Errorf("%s imports the host's harness table", dir)
		}
	}
}

func TestBoxImports(t *testing.T) {
	const box = "github.com/afq984/noclip/internal/box/"
	for dir, deps := range boxImports(t) {
		for _, dep := range deps {
			switch dep {
			case "golang.org/x/sys/unix", box + "wire", box + "journal":
				continue
			}
			// Match cmd/go/internal/search.IsStandardImportPath.
			first, _, _ := strings.Cut(dep, "/")
			if dep == "C" || strings.Contains(first, ".") {
				t.Errorf("%s imports %s", dir, dep)
			}
		}
	}
}
