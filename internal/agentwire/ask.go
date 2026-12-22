package agentwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const MaxAskInput = 192 << 10

type AskRequest struct {
	Event          string          `json:"event"`
	SessionID      string          `json:"session_id"`
	TurnID         string          `json:"turn_id,omitempty"`
	Cwd            string          `json:"cwd,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	AgentID        string          `json:"agent_id,omitempty"` // the subagent that asks
	ToolName       string          `json:"tool_name"`
	Raw            json.RawMessage `json:"tool_input"`
	InputSHA       string          `json:"inputSha"`
}

type AskOpen struct {
	Event     string          `json:"event"`
	SessionID string          `json:"session_id"`
	TurnID    string          `json:"turn_id,omitempty"`
	Tool      Tool            `json:"tool"`
	Input     json.RawMessage `json:"input,omitempty"`
	Questions []Question      `json:"questions,omitempty"`
	Targets   []string        `json:"targets,omitempty"`
	InputSHA  string          `json:"inputSha"`
	CallID    string          `json:"callId,omitempty"`
	Clipped   bool            `json:"clipped,omitempty"`
}

type Tool struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type Question struct {
	Header      string           `json:"header,omitempty"`
	Question    string           `json:"question"`
	MultiSelect bool             `json:"multiSelect"`
	Options     []QuestionOption `json:"options"`
}

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Preview     string `json:"preview,omitempty"`
}

type Answer struct {
	Q     int    `json:"q"`
	Picks []int  `json:"picks"`
	Text  string `json:"text,omitempty"`
}

type AskMode struct {
	Mode string `json:"mode"`
	Ask  string `json:"ask,omitempty"`
}

type Decision struct {
	InputSHA string   `json:"inputSha"`
	Behavior string   `json:"behavior"`
	Message  string   `json:"message,omitempty"`
	Answers  []Answer `json:"answers,omitempty"`
}

// AskDisplay renders tool text independently of the raw input used for the digest.
func AskDisplay(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var display strings.Builder
	for _, char := range text {
		switch {
		case char < ' ' && char != '\n' && char != '\t':
			display.WriteRune(0x2400 + char)
		case char == 0x7f:
			display.WriteRune('␡')
		case char >= 0x80 && char <= 0x9f, char >= 0x202a && char <= 0x202e,
			char >= 0x2066 && char <= 0x2069, char == 0x200e, char == 0x200f, char == 0x061c:
			fmt.Fprintf(&display, "\\u%04x", char)
		default:
			display.WriteRune(char)
		}
	}
	return display.String()
}

// FilenameDisplay uses the same visible escapes as AskDisplay and keeps names
// on one line for download attributes, headers, and the attachment cache.
func FilenameDisplay(name string) string {
	return strings.NewReplacer("\n", "␊", "\t", "␉").Replace(AskDisplay(name))
}

func AskHash(tool string, raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var input any
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		return ""
	}
	var canonical bytes.Buffer
	encoder := json.NewEncoder(&canonical)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(map[string]any{"tool_name": tool, "tool_input": input}) != nil {
		return ""
	}
	hash := sha256.Sum256(bytes.TrimSuffix(canonical.Bytes(), []byte{'\n'}))
	return hex.EncodeToString(hash[:])
}

// QuestionAnswers validates the complete answer and maps picks to the supplied labels.
func QuestionAnswers(questions []Question, answers []Answer) (map[string]string, bool) {
	if len(questions) == 0 || len(answers) != len(questions) {
		return nil, false
	}
	values := make(map[string]string, len(questions))
	seen := make(map[int]bool, len(questions))
	for _, answer := range answers {
		if answer.Q < 0 || answer.Q >= len(questions) || seen[answer.Q] {
			return nil, false
		}
		seen[answer.Q] = true
		q := questions[answer.Q]
		count := len(answer.Picks)
		if answer.Text != "" {
			count++
		}
		if count == 0 || !q.MultiSelect && count > 1 {
			return nil, false
		}
		labels := make([]string, 0, count)
		picks := make(map[int]bool, len(answer.Picks))
		for _, pick := range answer.Picks {
			if pick < 0 || pick >= len(q.Options) || picks[pick] {
				return nil, false
			}
			picks[pick] = true
			labels = append(labels, q.Options[pick].Label)
		}
		if answer.Text != "" {
			labels = append(labels, answer.Text)
		}
		values[q.Question] = strings.Join(labels, ", ")
	}
	return values, len(values) == len(questions)
}

// AskAck says that the hook wrote the decision. Shown means that the coordinator
// saw the dialog still open just before.
type AskAck struct {
	Shown bool `json:"shown,omitempty"`
}

type AskResult struct {
	SessionID string            `json:"session_id"`
	CallID    string            `json:"callId,omitempty"`
	Answers   map[string]string `json:"answers,omitempty"`
	Terminal  bool              `json:"terminal,omitempty"`
	// Source is whose decision Claude used: "hook", or another word for the terminal.
	// It is empty when the transcript doesn't say.
	Source string `json:"source,omitempty"`
}
