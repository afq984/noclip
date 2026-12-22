package agentwire

import (
	"encoding/json"
	"unicode"
	"unicode/utf8"
)

// MaxName is what a new agent's name may take in a message, without its quotes.
const MaxName = 64

// ValidName reports whether a new agent can be called this: something to see,
// within MaxName, and nothing that hides, reorders or breaks the line it's on.
// Joiners and variation selectors are part of how emoji and some scripts are
// written, so they may follow something visible.
func ValidName(name string) bool {
	wire, _ := json.Marshal(name)
	if !utf8.ValidString(name) || len(wire)-2 > MaxName {
		return false
	}
	seen := false
	for _, r := range name {
		switch {
		case unicode.In(r, unicode.Join_Control, unicode.Variation_Selector):
			if !seen {
				return false
			}
		case unicode.IsControl(r), r == '\u2800', // braille with no dots
			unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point):
			return false
		case unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S):
			seen = true
		}
	}
	return seen
}
