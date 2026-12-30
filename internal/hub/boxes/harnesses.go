package boxes

import (
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

// Harness is what the app is told of a harness: its name, and what noclip can do with its
// agents. The app offers what is said here, and what isn't said, not (docs/decisions.md,
// Capabilities).
type Harness struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Agents says that an app from before Places can start its agents. Such an app offers them
	// wherever a box has the harness, with a model to name, and starts another harness's where
	// it hasn't: so it's said of Claude Code alone.
	Agents bool `json:"agents"`
	// Modes are those an agent can be started in, the default first.
	Modes []string `json:"modes,omitempty"`
	// Places are where an agent can be started: on the "host", in a "box". None: the hub
	// starts, resumes and writes to none of its agents.
	Places []string `json:"places,omitempty"`
	// Models says that a start can name a model and an effort, of the box's list for it.
	Models bool `json:"models,omitempty"`
	// RereadsLogin says that a running agent reads a login copied into its box again,
	// from its next message on. The app's line after a copy, "Send your message
	// again.", holds only then: whoever offers in boxes a harness without it words
	// that line for it (loginNotice in web/lit/box-end.ts).
	RereadsLogin bool `json:"rereadsLogin,omitempty"`
	// ModelNextTurn says that a live agent's model and effort can be changed from its next turn on,
	// also where the hub can't say yet which it uses.
	ModelNextTurn bool `json:"modelNextTurn,omitempty"`
	// AsSet says that a start which names no model has the one of the harness's own settings, and
	// its list has no entry for that.
	AsSet bool `json:"asSet,omitempty"`
	// MidTurn says that a message sent while a turn runs goes in between two of its steps.
	MidTurn bool `json:"midTurn,omitempty"`
	// Commands are what an agent takes as commands before it has listed its own.
	Commands []string `json:"commands,omitempty"`
	// Of those, Bare take no words, and Alone have a turn of their own, which takes no message.
	Bare  []string `json:"bare,omitempty"`
	Alone []string `json:"alone,omitempty"`
	// TerminalOnly are the commands that only the harness's own terminal has. No agent takes them.
	TerminalOnly []string `json:"terminalOnly,omitempty"`
	// Terminal is the program and its arguments that go on with a session in a terminal, before
	// the session's ID.
	Terminal []string `json:"terminal,omitempty"`
	// FolderPrograms says that an agent can run the hooks and MCP servers which the folder's files
	// name, without a question, and has New agent say so for the host.
	FolderPrograms bool `json:"folderPrograms,omitempty"`
	// Files says the harness can read attached files by path.
	Files bool `json:"files,omitempty"`
	// Continues says that a conversation of the host's that noclip didn't start can go on here.
	Continues bool `json:"continues,omitempty"`
}

var harnesses = []Harness{
	{Kind: "claude", Name: "Claude Code", Agents: true, Modes: ClaudeModes, Places: []string{"host", "box"}, Models: true, RereadsLogin: true, MidTurn: true, Files: true,
		Commands: []string{"clear", "new", "reset", "compact", "model", "effort"}, Terminal: []string{"claude", "--resume"}, FolderPrograms: true, Continues: true},
	{Kind: "codex", Name: "Codex", Places: []string{"host", "box"}, Models: true, RereadsLogin: true, ModelNextTurn: true, FolderPrograms: true, AsSet: true, MidTurn: true, Files: true,
		Commands: []string{codex.Compact, codex.Review}, Bare: []string{codex.Compact}, Alone: []string{codex.Compact, codex.Review}, TerminalOnly: codex.TerminalOnly, Terminal: []string{"codex", "resume"}},
	{Kind: "agy", Name: "Antigravity", Modes: agyModes, Places: []string{"host"}, Models: true, ModelNextTurn: true, AsSet: true, FolderPrograms: true, Files: true},
}

// Harnesses are all that the hub knows. Of one whose agents this hub doesn't offer it says
// only the name.
func Harnesses() []Harness {
	all := slices.Clone(harnesses)
	for i, h := range all {
		if !codecs[h.Kind].offered {
			all[i] = Harness{Kind: h.Kind, Name: h.Name}
		}
	}
	return all
}
