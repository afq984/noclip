package agentwire

import (
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{
		"fix the build": true, " a ": true, "修好測試": true, "!": true, "🔥": true,
		"❤\ufe0f\u200d🔥": true, "👩\u200d💻 review": true, "می\u200cشود": true,
		strings.Repeat("a", MaxName): true, strings.Repeat("a", MaxName+1): false,
		"": false, "   ": false, "\u00a0\u3000": false, "a\tb": false, "a\nb": false, "a\x7f": false, "a\u0085": false,
		"a\u200bb": false, "a\u2060b": false, "a\ufeff": false, "a\u00adb": false, // invisible
		"a\u202eb": false, "a\u2066b": false, "a\u200f": false, "a\u061c": false, // direction
		"a\u2028b": false, "a\u2029b": false, // line and paragraph
		"\u3164": false, "a\u034fb": false, "a\U000e0041": false, "\u2800": false,
		"\u200d": false, "\ufe0f": false, " \u200da": false, "\u0301": false, "\ue000": false,
		"a\xff": false,
	} {
		if got := ValidName(name); got != want {
			t.Errorf("%q: %v", name, got)
		}
	}
}

// The same cases as the app's, web/lit/agent-start.test.ts.
func TestFirstWords(t *testing.T) {
	for _, c := range [][2]string{
		{"Fix the login redirect", "Fix the login redirect"},
		{"\r\n\n  Fix it\nand the rest", "Fix it"},
		{"\u200b\n\ufeffPasted\ttext\r\nmore", "Pasted text"},
		{"a\u202eb c\u200bd\u0007e", "ab cde"},
		{"❤\ufe0f\u200d🔥 👩\u200d💻 review", "❤\ufe0f\u200d🔥 👩\u200d💻 review"},
		{"\u200d\ufe0fgo", "go"},
		{"/home/me/src/web/index.ts", "/home/me/src/web/index.ts"},
		{"Fix the build before the release goes out tonight", "Fix the build before the release goes out tonight"},
		{"Fix the build before the release goes out tonight, then write the notes",
			"Fix the build before the release goes out tonight, then write…"},
		{"/home/me/d/noclip/web/lit/components/agents/rows/very/long/agent-start.ts",
			"/home/me/d/noclip/web/lit/components/agents/rows/very/long/ag…"},
		{strings.Repeat("🔥", 30), strings.Repeat("🔥", 15) + "…"},
		{strings.Repeat("👩\u200d💻", 20), strings.Repeat("👩\u200d💻", 5) + "…"},
		{strings.Repeat("👍🏽", 20), strings.Repeat("👍🏽", 7) + "…"},
		{strings.Repeat("e\u0301", 40), strings.Repeat("e\u0301", 20) + "…"},
		{strings.Repeat("<", 40), strings.Repeat("<", 10) + "…"},
		{" \u200b\u3164 \u2800 ", ""},
		{"\u0301", ""},
		{"", ""},
	} {
		if got := FirstWords(c[0]); got != c[1] || got != "" && !ValidName(got) {
			t.Errorf("%q: %q, want %q", c[0], got, c[1])
		}
	}
}

func TestValidModel(t *testing.T) {
	for name, want := range map[string]bool{"big": true, "vast-3.1[1m]": true, strings.Repeat("m", 128): true,
		"": false, " ": false, "-x": false, "a\nb": false, "a\x1b": false, strings.Repeat("m", 129): false, strings.Repeat("<", 22): false} {
		if ValidModel(name) != want {
			t.Errorf("%q: want %t", name, want)
		}
	}
}
