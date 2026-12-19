package main

import (
	"go/build"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBoxImports(t *testing.T) {
	root := filepath.Join("..", "..")
	ctx := build.Default
	ctx.CgoEnabled = false // The box binary builds with pure = "on".
	if src := os.Getenv("TEST_SRCDIR"); src != "" {
		root = filepath.Join(src, os.Getenv("TEST_WORKSPACE"))
		ctx.BuildTags = []string{"bazel"}
	}
	const box = "github.com/afq984/noclip/internal/box/"
	for _, dir := range []string{"cmd/noclip-box", "internal/box/wire", "internal/box/journal"} {
		p, err := ctx.ImportDir(filepath.Join(root, dir), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range p.Imports {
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
