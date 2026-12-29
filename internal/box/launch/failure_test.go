package launch

import (
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWhyAStartFailed(t *testing.T) {
	runtime := t.TempDir()
	// One that the hub doesn't expect leaves nothing.
	StartFailed(runtime, "b-1", errors.New("by hand"))
	if e, err := os.ReadDir(runtime); err != nil || len(e) != 0 {
		t.Fatal(e, err)
	}
	if err := ExpectStart(runtime, "b-2"); err != nil {
		t.Fatal(err)
	}
	StartFailed(runtime, "b-1", errors.New("by hand"))
	if why := WhyFailed(runtime, "b-1"); why != "" {
		t.Fatal(why)
	}
	for _, c := range []struct{ said, want string }{
		{"mount /usr: no such file", "mount /usr: no such file"},
		{"one\n\ttwo\r\n", "one two"},
		{"a\x1b[31mred\x00\u202e\xff", "a[31mred\uFFFD"},
		{strings.Repeat("é", 256), strings.Repeat("é", 256)},
		{strings.Repeat("é", 400), strings.Repeat("é", 254) + "…"},
	} {
		if err := ExpectStart(runtime, "b-1"); err != nil {
			t.Fatal(err)
		}
		if why := WhyFailed(runtime, "b-1"); why != "" {
			t.Fatalf("an earlier start's %q", why)
		}
		StartFailed(runtime, "b-1", errors.New(c.said))
		if why := WhyFailed(runtime, "b-1"); why != c.want || len(why) > maxFailure || !utf8.ValidString(why) {
			t.Errorf("%q: %q, %d bytes", c.said, why, len(why))
		}
	}
	// One that can't be written says nothing of the next start.
	StartFailed(runtime, "b-1", errors.New("earlier"))
	if err := os.Chmod(failurePath(runtime, "b-1"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := ExpectStart(runtime, "b-1"); err != nil || WhyFailed(runtime, "b-1") != "" {
		t.Fatal(err, WhyFailed(runtime, "b-1"))
	}
	// A wrong ID, typed by hand, names no other file.
	other := runtime + "/noclip/notes"
	if err := os.WriteFile(other, []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	StartFailed(runtime, "../notes", errors.New("elsewhere"))
	if b, err := os.ReadFile(other); string(b) != "mine" {
		t.Fatalf("%q, %v", b, err)
	}
	ForgetStart(runtime, "b-1")
	if WhyFailed(runtime, "b-1") != "" {
		t.Fatal("still there")
	}
}
