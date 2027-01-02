// Package harness describes the programs and login files a box can receive.
package harness

// Names in box settings.
const (
	ClaudeCode  = "claude"
	Codex       = "codex"
	Antigravity = "agy"
)

// Entry describes one installation. Its paths start at the user's home.
// With neither Versions nor Releases, the command must itself be a regular file.
type Entry struct {
	Name     string
	Command  string
	Versions string // mount this folder read-only and require the target directly inside it
	// Releases requires the target in the bin folder of a folder directly inside this one. Only that
	// bin folder is mounted, read-only at Bin, and the command is a link into it: the program finds
	// the others it runs beside itself, by where its own file is.
	Releases, Bin string
	// LoginFiles are fixed relative paths in one folder, used in the login copy's shell command. Of
	// several, a login can have any, and a copy has exactly the same ones.
	LoginFiles []string
	// LoginMark is the one of them that can be empty, and is no login by itself.
	LoginMark string
	// LoginRenews is the key in them, JSON then, of what the harness renews its login with and can
	// use once: a copy that renews itself ends the login that it was copied from.
	LoginRenews string
}

const antigravityLogin = ".gemini/antigravity-cli/antigravity-oauth-token"

// Table lists the harnesses in login copy order. Only tests replace it.
var Table = []Entry{
	{
		Name: ClaudeCode, Command: ".local/bin/claude", Versions: ".local/share/claude/versions",
		LoginFiles: []string{".claude/.credentials.json"}, LoginRenews: "refreshToken",
	},
	{
		Name: Codex, Command: ".local/bin/codex",
		Releases: ".codex/packages/standalone/releases", Bin: ".codex/packages/standalone/current/bin",
		LoginFiles: []string{".codex/auth.json"}, LoginRenews: "refresh_token",
	},
	{
		Name: Antigravity, Command: ".local/bin/agy",
		// Measured with 1.6.4: a new login is the first two. The empty one says that it goes by the
		// first, and without it by the third, which is of an earlier version.
		LoginFiles: []string{antigravityLogin + "-unified", antigravityLogin + "-unified-session", antigravityLogin},
		LoginMark:  antigravityLogin + "-unified-session",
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
