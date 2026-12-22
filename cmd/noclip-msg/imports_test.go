package main

import (
	"go/build"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The command goes into every box: it depends on nothing of the hub.
func TestImports(t *testing.T) {
	root := filepath.Join("..", "..")
	ctx := build.Default
	ctx.CgoEnabled = false // The binary builds with pure = "on".
	if src := os.Getenv("TEST_SRCDIR"); src != "" {
		root = filepath.Join(src, os.Getenv("TEST_WORKSPACE"))
		ctx.BuildTags = []string{"bazel"}
	}
	for _, dir := range []string{"cmd/noclip-msg", "internal/msgwire"} {
		p, err := ctx.ImportDir(filepath.Join(root, dir), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range p.Imports {
			first, _, _ := strings.Cut(dep, "/")
			if dep != "github.com/afq984/noclip/internal/msgwire" && (dep == "C" || strings.Contains(first, ".")) {
				t.Errorf("%s imports %s", dir, dep)
			}
		}
	}
}
