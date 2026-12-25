package claude

import (
	"strings"
	"unicode"
)

// Clears says whether a message is Claude Code's command that goes on with an empty
// conversation, in a new session. A name for the old one may follow it.
func Clears(text string) bool {
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		text = text[:i]
	}
	return text == "/clear" || text == "/reset" || text == "/new"
}
