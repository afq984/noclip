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
