package agentwire

import (
	"encoding/json"
	"strings"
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
	return utf8.ValidString(name) && fits(name, MaxName) && name != "" && shown(name) == name
}

// ValidModel says whether text can name a model or an effort. Which ones there are, the harness says.
func ValidModel(name string) bool {
	return fits(name, 128) && strings.TrimSpace(name) != "" && !strings.HasPrefix(name, "-") && !strings.ContainsFunc(name, unicode.IsControl)
}

func fits(name string, n int) bool {
	wire, _ := json.Marshal(name)
	return len(wire)-2 <= n
}

// shown is a line without what a name can't have, or "" if it has nothing to see.
func shown(line string) string {
	seen := false
	line = strings.Map(func(r rune) rune {
		switch {
		case unicode.In(r, unicode.Join_Control, unicode.Variation_Selector):
			if !seen {
				return -1
			}
		case unicode.IsControl(r), r == '\u2800', // braille with no dots
			unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		case unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S):
			seen = true
		}
		return r
	}, line)
	if !seen {
		return ""
	}
	return line
}

// FirstWords is what an agent is called after a message of the user's: the first words
// of its first line with something to see, with "…" where that line is cut, or "" if no
// name can be made of it. The app names a new agent so too (web/lit/agent-start.ts).
func FirstWords(text string) string {
	const most = MaxName - len("…")
	line := ""
	for l := range strings.FieldsFuncSeq(text, func(r rune) bool { return strings.ContainsRune("\n\v\f\r\u0085\u2028\u2029", r) }) {
		if line = shown(strings.ReplaceAll(l, "\t", " ")); line != "" {
			break
		}
	}
	name := ""
	for word := range strings.FieldsSeq(line) {
		next := strings.TrimSpace(name + " " + word)
		if !fits(next, most) {
			if name == "" {
				name = head(word, most)
			}
			return name + "…"
		}
		name = next
	}
	return name
}

// head is as much of a longer word as fits in n, cut between characters as they're seen.
func head(word string, n int) string {
	cut, last := 0, rune(0)
	for i, r := range word {
		inside := last == '\u200d' || r >= 0x1f3fb && r <= 0x1f3ff || // an emoji's next part, or its skin
			unicode.In(r, unicode.M, unicode.Join_Control, unicode.Variation_Selector)
		if last = r; inside {
			continue
		}
		if !fits(word[:i], n) {
			break
		}
		cut = i
	}
	return word[:cut]
}
