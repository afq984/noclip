package changes

import (
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

func TestHunks(t *testing.T) {
	p := patch{rest: "@@ -1,0 +2 @@\n+x\n@@ -4,2 +5,2 @@ fn\n ctx\n--- old\n\\ No newline at end of file\n+++ new\n\\ No newline at end of file\n--- more\n"}
	var f transcript.FileDiff
	if err := p.hunks(&f); err != nil {
		t.Fatal(err)
	}
	if p.rest != "--- more\n" || f.Added != 2 || f.Removed != 1 || !f.OldNoNewline || !f.NewNoNewline || len(f.Hunks) != 2 || f.Hunks[1].New != [2]int{5, 2} || f.Hunks[0].Old != [2]int{1, 0} || f.Hunks[1].Lines[2] != "+++ new" {
		t.Fatal(f, p)
	}
}

func TestBadHunks(t *testing.T) {
	for _, raw := range []string{
		"@@@ -1 -1 +1 @@@\n-x\n+y", "@@ -1 +1 @@\n-x", "@@ -1 +1 @@\n-x\n-y", "@@ -1 +1 @@\n x",
		"@@ -1 +1 @@\n?x\n+y", "@@ -0 +1 @@\n-x\n+y", "@@ -0,0 +0,0 @@",
		"@@ -1,2 +1 @@\n-x\n\\ No newline at end of file\n-y\n+z",
		"@@ -1 +1 @@\n-x\n+y\n\\ other", "@@ -999999999999999999999999 +1 @@\n-x\n+y",
		"@@ -1,2147483647 +1 @@\n-x\n+y",
	} {
		p := patch{rest: raw}
		if p.hunks(&transcript.FileDiff{}) == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestLineLimit(t *testing.T) {
	p := patch{rest: "@@ -0,0 +1,20000 @@\n" + strings.Repeat("+x\n", maxLines)}
	if err := p.hunks(&transcript.FileDiff{}); err != nil {
		t.Fatal(err)
	}
	p.rest = "@@ -1 +0,0 @@\n-y"
	if err := p.hunks(&transcript.FileDiff{}); err != tooManyLines {
		t.Fatal(err)
	}
}
