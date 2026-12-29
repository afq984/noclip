package changes

import (
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/msgwire"
)

func TestParse(t *testing.T) {
	raw := `commit dabbad00
Author: Someone

    Keep the old answers.
diff --git a/a b/a
index 3367afdbbf..3e5126c4e7 100644
--- a/a
+++ b/a
@@ -1,1 +1,1 @@ new
-old
+new
\ No newline at end of file
diff --git a/binary b/binary
index 7a002a81f2..53273dfcf7
Binary files a/binary and b/binary differ
diff --git a/empty b/empty
deleted file mode 100644
index e69de29bb2..0000000000
diff --git a/a b b/foo z
rename from a b
rename to foo z
old mode 100644
new mode 100755
diff --git "a/\303\251" "b/\303\251"
old mode 100644
new mode 100755
diff --git a/x b/y
similarity index 70%
copy from x
copy to y
--- a/x
+++ b/y
@@ -1 +1 @@
-before
+after
`
	files, err := Parse([]byte(raw))
	if err != nil || len(files) != 6 {
		t.Fatal(files, err)
	}
	if f := files[0]; f.Path != "a" || f.Added != 1 || f.Removed != 1 || !f.NewNoNewline || f.OldNoNewline {
		t.Fatal(f)
	}
	if f := files[1]; !f.Binary || f.Path != "binary" || f.Op != "modify" {
		t.Fatal(f)
	}
	if f := files[2]; f.Op != "delete" || f.OldMode != "100644" || f.Path != "empty" {
		t.Fatal(f)
	}
	if f := files[3]; f.Op != "move" || f.Path != "a b" || f.MoveTo != "foo z" || f.NewMode != "100755" {
		t.Fatal(f)
	}
	if f := files[4]; f.Op != "modify" || f.Path != "é" || f.NewMode != "100755" {
		t.Fatal(f)
	}
	if f := files[5]; f.Op != "copy" || f.MoveTo != "y" || f.Added != 1 || f.Removed != 1 {
		t.Fatal(f)
	}
}

func TestLabels(t *testing.T) {
	for _, tc := range []struct{ diff, path, op string }{
		{"--- /tmp/old\n+++ /tmp/new\n@@ -1 +1 @@\n-a\n+b", "/tmp/new", "modify"},
		{"--- old\t2026-01-01 01:00\n+++ new\t2026-01-01 02:00\n@@ -1 +1 @@\n-a\n+b", "new", "modify"},
		{"--- /dev/null\n+++ a/b\n@@ -0,0 +1 @@\n+\xff", "a/b", "add"},
		{"Binary files /tmp/a and /tmp/b differ", "/tmp/b", "modify"},
		{"diff --git a/and and b b/and and b\nnew file mode 100644\nBinary files /dev/null and b/and and b differ", "and and b", "add"},
		{"diff --git a/new b/new\nnew file mode 100644\nindex 000..123", "new", "add"},
		{"diff --git a/a b/a\n--- a/a\n+++ /dev/null\n@@ -1 +0,0 @@\n-old", "a", "delete"},
		{"diff --git a/x y b/x y\n--- a/x y\t\n+++ b/x y\t\n@@ -1 +1 @@\n-a\n+b\n", "x y", "modify"},
	} {
		files, err := Parse([]byte(tc.diff))
		if err != nil || len(files) != 1 || files[0].Path != tc.path || files[0].Op != tc.op {
			t.Errorf("%q: %+v, %v", tc.diff, files, err)
		}
	}
}

func TestReject(t *testing.T) {
	const one = "--- x\n+++ x\n@@ -1 +1 @@\n-a\n+b\n"
	for _, bad := range []string{"", "just prose", "--- x\n+++ y\n", "diff --git a/a b/a\nindex 123..456", "diff --cc a\n@@@", "diff --git a/x b/y\nrename from x\n", "diff --git a/a b/a\nold mode 100644\n", "diff --git a/a b/a\nGIT binary patch", one + "+trailing", one + "--- x\n+++ y\n@@ -1 +1 @@\n-a"} {
		if files, err := Parse([]byte(bad)); err == nil || files != nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, good := range []string{strings.Repeat(one, maxFiles), one[:len(one)-1] + strings.Repeat("x", msgwire.MaxDiff-len(one)+1)} {
		if _, err := Parse([]byte(good)); err != nil {
			t.Fatal(err)
		}
		if _, err := Parse([]byte(good + one)); err == nil {
			t.Error("over limit")
		}
	}
}

// A line and side must pick just one row in the file, even with zero-context hunks.
func TestOrderedHunks(t *testing.T) {
	const start = "--- a\n+++ a\n@@ -2,2 +2,2 @@\n b\n-c\n+C\n"
	for _, tail := range []string{
		"@@ -3 +4 @@\n-x\n+y", "@@ -4 +2 @@\n-x\n+y", "@@ -2,0 +4 @@\n+y",
	} {
		if _, err := Parse([]byte(start + tail)); err == nil {
			t.Errorf("accepted overlap: %q", tail)
		}
	}
	if _, err := Parse([]byte(start + "@@ -3,0 +4 @@\n+y\n@@ -4 +4,0 @@\n-z\n")); err != nil {
		t.Fatal(err)
	}
}

func TestConflictingMetadata(t *testing.T) {
	for _, body := range []string{
		"new file mode 100644\ndeleted file mode 100644\n",
		"new file mode 100644\nold mode 100644\nnew mode 100755\n",
		"Binary files a/a and b/a differ\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-a\n+b\n",
		"rename from a\nrename to b\ndeleted file mode 100644\n",
		"Binary files differ\n",
	} {
		if _, err := Parse([]byte("diff --git a/a b/a\n" + body)); err == nil {
			t.Errorf("accepted conflicting file: %q", body)
		}
	}
}

func TestNames(t *testing.T) {
	for _, tail := range []string{"new file mode 100644", "old mode 100644\nnew mode 100755", "Binary files a/a b/x and b/a b/x differ"} {
		files, err := Parse([]byte("diff --git a/a b/x b/a b/x\n" + tail))
		if err == nil {
			t.Errorf("ambiguous header: %+v", files)
		}
	}
	// Both names in the unified headers independently identify this path.
	const edit = "diff --git a/a b/x b/a b/x\n--- a/a b/x\n+++ b/a b/x\n@@ -1 +1 @@\n-a\n+b\n"
	if files, err := Parse([]byte(edit)); err != nil || len(files) != 1 || files[0].Path != "a b/x" {
		t.Fatal(files, err)
	}
	// A single mode change in jj. The manufactured names are different,
	// so the repeated-path check alone cannot catch it.
	const path = "secret.go b/secret.go b/secret.go b/secret.go\nold mode 100644\nnew mode 100755\ndiff --git a/secret.go b/secret.go"
	if files, err := Parse([]byte("diff --git a/" + path + " b/" + path + "\nold mode 100644\nnew mode 100755\n")); err == nil {
		t.Fatal(files)
	}
	for _, raw := range []string{
		"diff --git a/n\n--- a b/n\n--- a\nnew file mode 100644",
		"diff --git a/a b/a\n--- a/a\n+++ b/n\n@@ -1 +1 @@\n-a\n+b",
		"diff --git a/a b/x b/y\nnew file mode 100644",
		"Binary files x and y and z differ",
		"diff --git a/a b/a\n--- a/different\n+++ b/a\n@@ -1 +1 @@\n-a\n+b",
		"diff --git a/a b/a\nBinary files a/different and b/a differ",
		"--- x\n+++ \xff\n@@ -1 +1 @@\n-a\n+b",
		"--- x\n+++ \"bad\n@@ -1 +1 @@\n-a\n+b",
		"--- x\n+++ n\n--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b",
	} {
		if files, err := Parse([]byte(raw)); err == nil {
			t.Errorf("accepted %q as %+v", raw, files)
		}
	}
}

func TestRepeatedGitPath(t *testing.T) {
	// jj prints this single empty file's name twice, including its newlines.
	path := "p b/p\nnew file mode 100644\ndiff --git a/evil b/evil\n--- a/evil\n+++ b/evil\n@@ -1 +1 @@\n-good\n+bad\ndiff --git a/p b/p"
	if files, err := Parse([]byte("diff --git a/" + path + " b/" + path + "\nnew file mode 100644\nindex 000..123\n")); err == nil {
		t.Fatal(files)
	}
	const del = "diff --git a/x b/x\ndeleted file mode 100644\n"
	const add = "diff --git a/x b/x\nnew file mode 120000\n"
	if files, err := Parse([]byte(del + add)); err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	for _, bad := range []string{del + del, add + add, add + del, del + add + del + add} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Error(bad)
		}
	}
}

func TestPartialDiff(t *testing.T) {
	const file = "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n"
	for _, prefix := range []string{"@@ -1 +1 @@\n-a\n+b\n", "* Unmerged path foo\n", "Only in b: secret.go\n", "diff -ru a/y b/y\ntruncated\n"} {
		if files, err := Parse([]byte(prefix + file)); err == nil {
			t.Fatal(prefix, files)
		}
	}
	for _, flags := range []string{"-ru", "-ruN", "-Nru", "-urN", "-r -u", "-N -u -r", "-r -u -N"} {
		header := "diff " + flags + " "
		if files, err := Parse([]byte(header + "a/x b/x\n" + file + header + "a/y b/y\n" + strings.ReplaceAll(file, "/x", "/y"))); err != nil || len(files) != 2 || files[1].Path != "b/y" {
			t.Error(flags, files, err)
		}
	}
	if _, err := Parse([]byte("diff --git x x\n" + file)); err == nil || !strings.Contains(err.Error(), "prefixes") {
		t.Fatal(err)
	}
}
