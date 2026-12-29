package claude

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// LineVersion names this package's encoding of input lines. Records keep it
// with each line.
const LineVersion = "noclip-claude-line/1"

// lineSpace is the namespace of CLI line IDs.
var lineSpace = [16]byte{0x6f, 0x7e, 0x1d, 0x2c, 0x0b, 0x5a, 0x4c, 0x3e, 0x9d, 0x8f, 0x1a, 0x2b, 0x3c, 0x4d, 0x5e, 0x6f}

// LineID derives a request's CLI line ID: a version 5 UUID in lineSpace of
// the netstrings of LineVersion, the box, the source and the key. It is
// separate from the hub ID and the child input ID.
func LineID(box, source, key string) string {
	h := sha1.New()
	h.Write(lineSpace[:])
	for _, p := range []string{LineVersion, box, source, key} {
		fmt.Fprintf(h, "%d:%s,", len(p), p)
	}
	var b [16]byte
	copy(b[:], h.Sum(nil))
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	return formatUUID(b)
}

func formatUUID(b [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// canonicalUUID is the only form accepted for IDs read or written.
var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validUUID(s string) bool { return canonicalUUID.MatchString(s) }

// Line is one input: its exact bytes, ending in a newline, and its CLI line ID.
type Line = adapter.Line

// Block is one part of a prompt: text, or an image with its media type.
type Block struct {
	Text      string
	MediaType string
	Data      []byte
}

// ErrDeferred reports a request this slice doesn't carry.
var ErrDeferred = errors.New("claude: not in the first slice")

// Supports reports whether this slice writes a line for a request kind.
// Login refreshes and mode or queue changes wait.
func Supports(kind string) error {
	switch kind {
	case "initialize", "prompt", "interrupt", "answer", "models", "settings", "context", "model", "effort":
		return nil
	case "login", "mode", "withdraw":
		return ErrDeferred
	}
	return fmt.Errorf("claude: unknown request kind %q", kind)
}

var errLine = errors.New("claude: invalid line")

var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

type object = map[string]any // encoded with sorted keys, so lines are deterministic

func line(id string, v object) (Line, error) {
	if !validUUID(id) {
		return Line{}, errLine
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil { // Encode ends the line with its newline.
		return Line{}, err
	}
	return Line{ID: id, Bytes: b.Bytes()}, nil
}

func control(id string, request object) (Line, error) {
	return line(id, object{"type": "control_request", "request_id": id, "request": request})
}

// InitializeLine is the first input of every process.
func InitializeLine(id string) (Line, error) {
	return control(id, object{"subtype": "initialize"})
}

// InterruptLine ends the running turn. Stop now's final interrupt may also
// cancel queued prompts, when the latest system/init advertised it.
func InterruptLine(id string, cancelQueued bool) (Line, error) {
	request := object{"subtype": "interrupt"}
	if cancelQueued {
		request["cancel_queued"] = true
	}
	return control(id, request)
}

// RefuseLine refuses a permission request, in words the agent can act on.
// Claude Code makes them the failed step's result, and the turn goes on. id is
// the records' own: the line names only the request it answers.
func RefuseLine(id, request, reason string) (Line, error) {
	if !validUUID(request) {
		return Line{}, errLine
	}
	why := "A rule in the settings asks."
	if reason != "" {
		why = "Its reason: " + strings.TrimRight(reason, ".") + "."
	}
	return line(id, object{"type": "control_response", "response": object{"subtype": "success", "request_id": request,
		"response": object{"behavior": "deny", "message": "noclip refused this: Claude Code asks for permission here, " +
			"and the user can't answer that in noclip yet. " + why + " Don't reach the same result another way. Go on without it, or tell the user what you need."}}})
}

// LineText is the text that a prompt's line begins with, or "".
func LineText(line []byte) string {
	var l struct {
		Message struct{ Content []struct{ Text string } }
	}
	if json.Unmarshal(line, &l) != nil || len(l.Message.Content) == 0 {
		return ""
	}
	return l.Message.Content[0].Text
}

// PromptLine is a user prompt of text and image blocks.
func PromptLine(id string, blocks []Block) (Line, error) {
	var content []any
	for _, b := range blocks {
		switch {
		case b.Text != "" && b.MediaType == "" && b.Data == nil && utf8.ValidString(b.Text):
			content = append(content, object{"type": "text", "text": b.Text})
		case b.Text == "" && imageTypes[b.MediaType] && len(b.Data) > 0:
			content = append(content, object{"type": "image", "source": object{"type": "base64",
				"media_type": b.MediaType, "data": base64.StdEncoding.EncodeToString(b.Data)}})
		default:
			return Line{}, errLine
		}
	}
	if len(content) == 0 {
		return Line{}, errLine
	}
	return line(id, object{"type": "user", "message": object{"role": "user", "content": content},
		"parent_tool_use_id": nil, "session_id": "", "uuid": id})
}
