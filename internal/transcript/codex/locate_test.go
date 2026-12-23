package codex

import (
	"os"
	"path/filepath"
	"testing"
)

// A lookup finds the newest stretch of a session, and nothing that is linked in
// from outside the sessions.
func TestFindByName(t *testing.T) {
	const a, b, c = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	home := t.TempDir()
	day := func(d, name string) string {
		t.Helper()
		p := filepath.Join(home, ".codex/sessions/2026/12", d, "rollout-2026-12-"+d+"T00-00-00-"+name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, rewound := day("01", a), day("02", a+"_"+b)
	for _, p := range []string{old, rewound} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(home, "outside.jsonl")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, day("03", c)); err != nil {
		t.Fatal(err)
	}
	if got, err := FindSession(home, a); err != nil || filepath.Base(got) != filepath.Base(rewound) {
		t.Error(got, err)
	}
	if got, err := Find(home, a); err != nil || filepath.Base(got) != filepath.Base(old) {
		t.Error(got, err)
	}
	if got, err := Find(home, c); err == nil {
		t.Error(got)
	}
}
