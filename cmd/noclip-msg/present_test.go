package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/msgwire"
)

const made = `{"ok":true,"change":"c7","revision":2,"files":1,"added":3,"removed":1}` + "\n"

// The command says which of the change's revisions aren't the agent's.
func TestPresentOnAnotherAgentsChange(t *testing.T) {
	others := []struct{ sent, said string }{
		{"[1]", "Revision 1 is another agent's.\n"},
		{"[1,2]", "Revisions 1 and 2 are another agent's.\n"},
		{`[1,2],"several":true`, "Revisions 1 and 2 are other agents'.\n"},
		{"[1,2,3]", "Revisions 1–3 are another agent's.\n"},
		{"[1,2,4,5,6,9]", "Revisions 1, 2, 4–6 and 9 are another agent's.\n"},
	}
	h := listen(t, filepath.Join(t.TempDir(), "sock"), func(i int) string {
		return strings.Replace(made, `"removed":1`, `"removed":1,"others":`+others[i].sent, 1)
	})
	for _, o := range others {
		code, out, errs := command(h.path, "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n", quick, "present", "--change", "c7")
		if _, rest, _ := strings.Cut(out, "\n"); code != done || rest != o.said {
			t.Error(code, out, errs)
		}
	}
}

func TestPresent(t *testing.T) {
	dir := t.TempDir()
	h := listen(t, filepath.Join(dir, "sock"), func(i int) string {
		if i == 1 {
			return strings.Replace(made, `"revision":2`, `"revision":3`, 1)
		}
		return made
	})
	// The bytes go as they are, also those that are no UTF-8.
	in := "--- a\n+++ b\n@@ -1 +1 @@\n-caf\xe9\n+cafe\n"
	code, out, errs := command(h.path, in, quick, "present", "--title", "Spell it out")
	if code != done || out != "Presented change c7, revision 2 (1 file, +3 \u22121). The user can open it under Changes. For a new version, present again with --change c7.\n" {
		t.Fatal(code, out, errs)
	}
	if _, out, _ := command(h.path, in, quick, "present", "--change", "c7"); !strings.HasPrefix(out, "Presented change c7, revision 3 ") {
		t.Fatal(out)
	}
	got := h.got()
	if q := got[0]; q.Op != "present" || string(q.Diff) != in || q.Title != "Spell it out" || q.Change != "" || q.Key == "" || q.Text != "" {
		t.Fatalf("%+v", q)
	}
	if q := got[1]; q.Change != "c7" || q.Title != "" || q.Key == got[0].Key {
		t.Fatalf("%+v", q)
	}

	old, new := filepath.Join(dir, "old"), filepath.Join(dir, "new")
	for name, text := range map[string]string{old: "one\n", new: "two\n"} {
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, errs := command(h.path, "not this", quick, "present", "--title", "t", old, new); code != done {
		t.Fatal(code, errs)
	}
	want := "--- " + old + "\n+++ " + new + "\n@@ -1 +1 @@\n-one\n+two\n"
	if got := string(h.got()[2].Diff); got != want {
		t.Fatalf("%q", got)
	}
}

// What is refused here reaches no hub.
func TestPresentRefused(t *testing.T) {
	dir := t.TempDir()
	h := listen(t, filepath.Join(dir, "sock"), always(made))
	a, big := filepath.Join(dir, "a"), filepath.Join(dir, "big")
	for name, text := range map[string]string{a: "a\n", big: strings.Repeat("x\n", msgwire.MaxDiff)} {
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		stdin, says string
		args        []string
	}{
		{"d", "needs --title", nil},
		{"d", "one line", []string{"--title", "a\nb"}},
		{"d", "one line", []string{"--title", strings.Repeat("é", msgwire.MaxTitle+1)}},
		{"d", "two files", []string{"--title", "t", a}},
		{"", "no difference", []string{"--title", "t"}},
		{strings.Repeat("x", msgwire.MaxDiff+1), "in parts", []string{"--title", "t"}},
		{"", "don't differ", []string{"--title", "t", a, a}},
		{"", "in parts", []string{"--title", "t", a, big}},
		{"", "no such file", []string{"--title", "t", a, a + "not"}},
		{"", "is a folder", []string{"--title", "t", dir, a}},
	} {
		code, out, errs := command(h.path, c.stdin, quick, append([]string{"present"}, c.args...)...)
		if code != misused || out != "" || !strings.Contains(errs, c.says) {
			t.Errorf("%.80q: %d %q %.300q", c.args, code, out, errs)
		}
	}
	if n := len(h.got()); n != 0 {
		t.Fatal("sent", n)
	}
	// The largest of both fits a request.
	code, _, errs := command(h.path, strings.Repeat("\x01", msgwire.MaxDiff), quick, "present", "--title", strings.Repeat("\U0001F600", msgwire.MaxTitle))
	if code != done {
		t.Fatal(code, errs)
	}
}

func TestPresentJJ(t *testing.T) {
	dir := t.TempDir()
	h := listen(t, filepath.Join(dir, "sock"), always(made))
	commit, change := strings.Repeat("a", 40), strings.Repeat("z", 32)
	p1, p2 := strings.Repeat("b", 40), strings.Repeat("c", 40)
	ids := strings.Join([]string{commit, change, p1, p2}, " ")
	script := `#!/bin/sh
case "$*" in
  *"log "*" -r ` + commit + ` "*) printf '%s\n' "$NAMES";;
  *"log "*" -r @ "*) echo "$IDS";;
  *"log "*" -r many "*) echo "$IDS"; echo "$IDS";;
  *"log "*" -r none "*) exit 0;;
  *"diff --git -r ` + commit + `") printf '%s' "$PATCH";;
  *) exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "jj"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("IDS", ids)
	t.Setenv("PATCH", made)
	t.Setenv("NAMES", "[\"old name\"]\n[\"new name\"]")
	ask := func(rev string) (int, string, string) {
		return command(h.path, "ignored", quick, "present", "--title", "first", "--jj", rev)
	}
	if code, _, errs := ask("@"); code != done {
		t.Fatal(code, errs)
	}
	q := h.got()[0]
	if q.JJ == nil || q.JJ.Commit != commit || q.JJ.Change != change || strings.Join(q.JJ.Parents, " ") != p1+" "+p2 || string(q.Diff) != made {
		t.Fatal(q)
	}
	for _, names := range []string{`["x\nnew file mode 100644"]
["x"]`, `["x"]
["b\t"]`} {
		t.Setenv("NAMES", names)
		if code, _, errs := ask("@"); code != misused || !strings.Contains(errs, "control") {
			t.Error(code, errs)
		}
	}
	t.Setenv("NAMES", "[]\n[]")
	t.Setenv("PATCH", "")
	for rev, want := range map[string]string{"many": "exactly one", "none": "exactly one", "@": "no changes"} {
		if code, _, errs := ask(rev); code != misused || !strings.Contains(errs, want) {
			t.Error(rev, code, errs)
		}
	}
	t.Setenv("IDS", "oops invalid")
	if code, _, errs := ask("@"); code != misused || !strings.Contains(errs, "IDs") || len(h.got()) != 1 {
		t.Error(code, errs)
	}
}

func TestPresentUncertain(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "sock"), always(""))
	once := quick
	once.patience = 0
	for flag, want := range map[string]string{"--title": "another change", "--change": "another revision"} {
		code, _, errs := command(h.path, "patch", once, "present", flag, "c1")
		if code != unsure || !strings.Contains(errs, "Ask the user to check Changes") || !strings.Contains(errs, want) {
			t.Fatal(code, errs)
		}
	}
}

func TestNullLabels(t *testing.T) {
	file := filepath.Join(t.TempDir(), "one")
	if err := os.WriteFile(file, []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, files := range [][]string{{file, "/dev/null"}, {"/dev/null", file}} {
		b, err := (presentation{files: files}).diff(&msgwire.Request{}, nil)
		if err != nil || !strings.Contains(string(b), " /dev/null\n") || !strings.Contains(string(b), " "+file+"\n") {
			t.Fatal(string(b), err)
		}
	}
}

func TestParentLimit(t *testing.T) {
	id := strings.Repeat("a", 40)
	j := msgwire.JJ{Commit: id, Change: strings.Repeat("z", 32)}
	for range 100 {
		j.Parents = append(j.Parents, id)
	}
	if !j.Valid() {
		t.Error("100 parents rejected")
	}
	j.Parents = append(j.Parents, id)
	if j.Valid() {
		t.Error("101 parents admitted")
	}
}
