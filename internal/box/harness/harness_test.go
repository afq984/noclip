package harness

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// safePath matches only plain relative paths, with no shell-special
// characters and no leading "-" or "/".
var safePath = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._/-]*$`)

func TestTable(t *testing.T) {
	seen := make(map[string]bool)
	for _, h := range Table {
		if h.Name == "" {
			t.Errorf("harness has empty name")
		} else if seen[h.Name] {
			t.Errorf("duplicate harness %q", h.Name)
		} else {
			seen[h.Name] = true
		}
		if h.Command == "" {
			t.Errorf("%s: harness has empty command", h.Name)
		}
		for _, p := range []string{h.Command, h.Versions, h.Releases, h.Bin} {
			if p != "" && (!filepath.IsLocal(p) || filepath.Clean(p) != p) {
				t.Errorf("%s: %q is not a clean path in the home", h.Name, p)
			}
		}
		if len(h.LoginFiles) == 0 {
			t.Errorf("%s: harness has no login files", h.Name)
		}
		if h.LoginMark != "" && !slices.Contains(h.LoginFiles, h.LoginMark) {
			t.Errorf("%s: %q isn't one of its login files", h.Name, h.LoginMark)
		}
		for _, p := range h.LoginFiles {
			if filepath.Dir(p) != filepath.Dir(h.LoginFiles[0]) {
				t.Errorf("%s: login file %q is in another folder", h.Name, p)
			}
			if filepath.IsAbs(p) {
				t.Errorf("%s: login file %q is absolute", h.Name, p)
			}
			if filepath.Clean(p) != p {
				t.Errorf("%s: login file %q is not clean", h.Name, p)
			}
			for _, elem := range strings.Split(p, "/") {
				if elem == ".." {
					t.Errorf("%s: login file %q contains %q", h.Name, p, elem)
				}
			}
			if p == "." || !safePath.MatchString(p) {
				t.Errorf("%s: login file %q is not a plain relative path", h.Name, p)
			}
		}
	}
	for _, name := range []string{ClaudeCode, Codex, Antigravity} {
		if !seen[name] {
			t.Errorf("missing harness %q", name)
		}
	}
}

func TestLookup(t *testing.T) {
	for _, h := range Table {
		got, ok := Lookup(h.Name)
		if !ok {
			t.Errorf("Lookup(%q) not found", h.Name)
			continue
		}
		if got.Name != h.Name {
			t.Errorf("Lookup(%q) = %q, want %q", h.Name, got.Name, h.Name)
		}
	}
	for _, name := range []string{"", "Claude", "claude "} {
		if _, ok := Lookup(name); ok {
			t.Errorf("Lookup(%q) found, want not found", name)
		}
	}
}
