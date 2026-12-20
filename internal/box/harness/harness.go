// Package harness describes the programs and login files a box can receive.
package harness

// Names in box settings.
const (
	ClaudeCode  = "claude"
	Codex       = "codex"
	Antigravity = "agy"
)

// Entry describes one installation. Relative paths start at the user's home.
// With neither Versions nor Under, the command must itself be a regular file.
type Entry struct {
	Name       string
	Command    string
	Versions   string   // mount this folder read-only and require the target directly inside it
	Under      string   // require the target below this already mounted system folder
	LoginFiles []string // fixed relative paths used in the login copy's shell command
}

// Table lists the harnesses in login copy order. Only tests replace it.
var Table = []Entry{
	{
		Name: ClaudeCode, Command: ".local/bin/claude", Versions: ".local/share/claude/versions",
		LoginFiles: []string{".claude/.credentials.json"},
	},
	{
		Name: Codex, Command: "/usr/bin/codex", Under: "/usr/lib/openai-codex",
		LoginFiles: []string{".codex/auth.json"},
	},
	{
		Name: Antigravity, Command: ".local/bin/agy",
		LoginFiles: []string{".gemini/antigravity-cli/antigravity-oauth-token"},
	},
}

// Lookup finds a harness by its exact settings name.
func Lookup(name string) (Entry, bool) {
	for _, h := range Table {
		if h.Name == name {
			return h, true
		}
	}
	return Entry{}, false
}
