package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCommittedFixtures(t *testing.T) {
	generate(func(name string, value any) {
		path := filepath.Join(fixtureDir, name+".json")
		want, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
			return
		}
		if !bytes.Equal(encode(value), want) {
			t.Errorf("%s is stale, run bazel run //tools/fixturegen", path)
		}
	})
}
