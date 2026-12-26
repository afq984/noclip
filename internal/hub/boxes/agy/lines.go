// Package agy speaks Antigravity ACP over stdio. The hub journals each
// write once and owns dispatch, including the race between cancel and end.
package agy

import (
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

const LineVersion = "noclip-agy-line/1"

type Start struct {
	Session, Folder, Instructions, Programs string
	SkipPermissions                         bool
}

// Capabilities come from the successful initialize control payload.
type Capabilities struct{ Append, Resume bool }

type object = map[string]any

var ErrInput = errors.New("agy: invalid input")
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var integer = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

func directory(s string) bool {
	return path.IsAbs(s) && path.Clean(s) == s && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func (s Start) valid() bool {
	return directory(s.Folder) && (s.Session == "" || uuid.MatchString(s.Session)) && utf8.ValidString(s.Instructions)
}

func Command(home string, s Start) (client.Command, error) {
	h, ok := harness.Lookup(harness.Antigravity)
	if !ok || !directory(home) || !s.valid() {
		return client.Command{}, ErrInput
	}
	search := "/usr/local/bin:/usr/bin:/bin"
	if s.Programs != "" {
		if !directory(s.Programs) || strings.Contains(s.Programs, ":") {
			return client.Command{}, ErrInput
		}
		search = s.Programs + ":" + search
	}
	args := []string{path.Join(home, h.Command), "acp", "--stdio"}
	if s.SkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	return client.Command{Args: args, Dir: s.Folder, Env: []string{"HOME=" + home, "PATH=" + search, "LANG=C.UTF-8"}}, nil
}

func line(id string, msg object) (adapter.Line, error) {
	if !uuid.MatchString(id) {
		return adapter.Line{}, ErrInput
	}
	msg["jsonrpc"] = "2.0"
	b, err := json.Marshal(msg)
	if err != nil || len(b) >= adapter.MaxLine {
		return adapter.Line{}, ErrInput
	}
	return adapter.Line{ID: id, Bytes: append(b, '\n')}, nil
}

func request(id, method string, params object) (adapter.Line, error) {
	return line(id, object{"id": method + ":" + id, "method": method, "params": params})
}

func InitializeLine(id string) (adapter.Line, error) {
	return request(id, "initialize", object{"protocolVersion": 1, "clientCapabilities": object{}})
}

// SessionLine appends only explicitly supplied text. For a session that
// retained the original instructions, leave Instructions empty on resume.
func SessionLine(id string, s Start, c Capabilities) (adapter.Line, error) {
	if !s.valid() || s.Session != "" && !c.Resume || s.Instructions != "" && !c.Append {
		return adapter.Line{}, ErrInput
	}
	method, p := "session/new", object{"cwd": s.Folder, "mcpServers": []any{}}
	if s.Session != "" {
		method, p["sessionId"] = "session/resume", s.Session
	}
	if s.Instructions != "" {
		p["_meta"] = object{"antigravity": object{"systemPrompt": object{"append": s.Instructions}}}
	}
	return request(id, method, p)
}

func PromptLine(id, session, text string) (adapter.Line, error) {
	if !uuid.MatchString(session) || text == "" || !utf8.ValidString(text) {
		return adapter.Line{}, ErrInput
	}
	return request(id, "session/prompt", object{"sessionId": session, "prompt": []object{{"type": "text", "text": text}}})
}

// PromptText recovers the original message from a saved PromptLine.
func PromptText(line []byte) string {
	var msg struct {
		Method string
		Params struct{ Prompt []struct{ Type, Text string } }
	}
	if json.Unmarshal(line, &msg) != nil || msg.Method != "session/prompt" ||
		len(msg.Params.Prompt) != 1 || msg.Params.Prompt[0].Type != "text" {
		return ""
	}
	return msg.Params.Prompt[0].Text
}

// InterruptLine is a session-wide notification. It has no acknowledgement.
func InterruptLine(id, session string) (adapter.Line, error) {
	if !uuid.MatchString(session) {
		return adapter.Line{}, ErrInput
	}
	return line(id, object{"method": "session/cancel", "params": object{"sessionId": session}})
}

func serverID(raw json.RawMessage) string {
	if len(raw) <= 256 && integer.Match(raw) {
		return string(raw)
	}
	var id *string
	if !utf8.Valid(raw) || json.Unmarshal(raw, &id) != nil || id == nil || len(*id) > 256 {
		return ""
	}
	b, _ := json.Marshal(*id)
	return string(b)
}

func RefuseLine(id, request string) (adapter.Line, error) {
	server := serverID(json.RawMessage(request))
	if server == "" {
		return adapter.Line{}, ErrInput
	}
	return line(id, object{"id": json.RawMessage(server), "error": object{"code": -32601, "message": "Unsupported request"}})
}
