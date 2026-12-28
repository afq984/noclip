package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/msgwire"
)

const made = `{"ok":true,"change":"c7","revision":2,"files":1,"added":3,"removed":1}` + "\n"

func TestPresent(t *testing.T) {
	dir := t.TempDir()
	h := listen(t, filepath.Join(dir, "sock"), func(i int) string {
		if i == 1 {
			return `{"ok":true,"change":"c7","revision":2,"same":true}` + "\n"
		}
		return made
	})
	// The bytes go as they are, also those that are no UTF-8.
	in := "--- a\n+++ b\n@@ -1 +1 @@\n-caf\xe9\n+cafe\n"
	code, out, errs := command(h.path, in, quick, "present", "--title", "Spell it out")
	if code != done || out != "Presented change c7, revision 2 (1 file, +3 \u22121). The user can open it in this conversation. For a new version, present again with --change c7.\n" {
		t.Fatal(code, out, errs)
	}
	if _, out, _ := command(h.path, in, quick, "present", "--change", "c7"); out != "Same as revision 2; nothing new to show.\n" {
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
