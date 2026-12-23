package boxes

// What a harness printed when its start failed, for the app to show as text.
// It comes from the box, so it decides nothing (api.md §2.9).

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxDriverError = 512

// escapes are a terminal's control sequences.
var escapes = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)?|.)?`)

// lastLines is the end of what was printed, as plain text of at most
// maxDriverError bytes: whole lines where one fits, never part of a character.
func lastLines(printed []byte) string {
	s := escapes.ReplaceAllString(strings.ToValidUTF8(string(printed), "\uFFFD"), "")
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return -1
		}
		return r
	}, s))
	if len(s) <= maxDriverError {
		return s
	}
	at := len(s) - maxDriverError
	for !utf8.RuneStart(s[at]) {
		at++
	}
	end := s[at:]
	if _, rest, ok := strings.Cut(end, "\n"); ok && s[at-1] != '\n' {
		end = rest
	}
	return strings.TrimSpace(end)
}
