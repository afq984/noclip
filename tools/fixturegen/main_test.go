package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCommittedFixtures(t *testing.T) {
	generated := make(map[string]bool)
	generate(func(name string, value any) {
		generated[name+".json"] = true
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
	entries, err := os.ReadDir(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".json" && !generated[entry.Name()] {
			t.Errorf("%s has no generator output", filepath.Join(fixtureDir, entry.Name()))
		}
	}
}
