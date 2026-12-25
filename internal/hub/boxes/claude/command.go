// Package claude drives Claude Code through its stream-json interface for a
// box's router. It is pure: it builds commands and input lines, and decodes
// output, from explicit inputs. The router owns every durable step. See
// docs/design/adapter-claude.md.
package claude

import (
	"crypto/rand"
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/harness"
)

// Operation is how a start reaches its session.
type Operation string

const (
	Create Operation = "create" // a fresh session under a generated ID
	Attach Operation = "attach" // a session the hub didn't create
	Resume Operation = "resume" // the session of an earlier job of the same agent
)

// Snapshot is a start's system prompt snapshot policy.
type Snapshot string

const (
	SnapshotDefault Snapshot = "default"
	SnapshotOff     Snapshot = "off"
)

// ModeNoAsk is the mode that doesn't ask before acting. This slice starts
// every agent in it; other modes wait for answers to be supported.
const ModeNoAsk = "bypassPermissions"

// boxPath is the search path the launcher gives a box's processes.
const boxPath = "/usr/local/bin:/usr/bin:/bin"

// Start is what a start record supplies for the command.
type Start struct {
	Operation Operation
	Session   string // canonical UUID
	Folder    string // absolute, inside the box
	Mode      string
	Model     string // empty for the CLI's default
	Effort    string // the same
	StockText string // the stock start-up text, naming the original starter
	Snapshot  Snapshot
	Programs  string // a folder of noclip's programs for PATH, or empty
}

// ErrStart reports a start the command can't be built for.
var ErrStart = errors.New("claude: invalid start")

// NewSession returns a fresh random session ID for Create.
func NewSession() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return formatUUID(b), nil
}

// Command builds the CLI's invocation in a box whose home is home. The
// environment is complete: nothing is inherited from the box process.
func Command(home string, s Start) (client.Command, error) {
	h, ok := harness.Lookup(harness.ClaudeCode)
	if !ok || !path.IsAbs(home) || path.Clean(home) != home || !validUUID(s.Session) ||
		!path.IsAbs(s.Folder) || path.Clean(s.Folder) != s.Folder || s.Mode != ModeNoAsk ||
		!argument(s.Model, true) || !argument(s.Effort, true) || !argument(s.StockText, false) ||
		s.Programs != "" && (!path.IsAbs(s.Programs) || strings.ContainsAny(s.Programs, ":\x00")) {
		return client.Command{}, ErrStart
	}
	var target []string
	switch {
	case s.Operation == Create && s.Snapshot == SnapshotDefault:
		target = []string{"--session-id", s.Session}
	case s.Operation == Resume && s.Snapshot == SnapshotDefault:
		target = []string{"--resume", s.Session}
	case (s.Operation == Attach || s.Operation == Resume) && s.Snapshot == SnapshotOff:
		target = []string{"--resume", s.Session, "--system-prompt-snapshot", "off"}
	default:
		return client.Command{}, ErrStart
	}
	args := []string{path.Join(home, h.Command), "-p", "--input-format", "stream-json",
		"--output-format", "stream-json", "--verbose", "--replay-user-messages", "--include-partial-messages",
		"--permission-prompt-tool", "stdio", "--permission-mode", s.Mode}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	args = append(append(args, "--append-system-prompt", s.StockText), target...)
	search := path.Join(home, ".local/bin") + ":" + boxPath
	if s.Programs != "" {
		search = s.Programs + ":" + search
	}
	env := []string{"HOME=" + home, "PATH=" + search,
		"LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1"}
	return client.Command{Args: args, Env: env, Dir: s.Folder}, nil
}

// argument accepts a value the CLI can't read as a flag of its own.
func argument(v string, empty bool) bool {
	if v == "" {
		return empty
	}
	return len(v) <= 1<<20 && utf8.ValidString(v) && !strings.ContainsRune(v, 0) && v[0] != '-'
}
