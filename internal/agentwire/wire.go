// Package agentwire defines the local agent socket and its coordinator relay.
package agentwire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/filelink"
)

const (
	MaxFrame    = 256 << 10
	MaxBody     = 16 << 10
	InboxBudget = 24 << 10
)

type Refusal struct {
	Code    string `json:"code"`
	Message string `json:"msg"`
}

func (e *Refusal) Error() string { return e.Code + ": " + e.Message }
func Refuse(code string) *Refusal {
	message := strings.ReplaceAll(code, "_", " ")
	switch code {
	case "other_machine":
		message = "agents can only message other agents on the same machine"
	case "codex_daemon":
		message = "this Codex uses the shared app-server daemon; the channel needs `codex --no-daemon`"
	case "codex_mode_unknown":
		message = "the coordinator has not confirmed the recipient's Codex mode; retry shortly"
	case "agy_mode_unknown":
		message = "the coordinator has not confirmed Antigravity's sandbox mode; retry shortly"
	case "sandbox_blocked":
		message = "the Codex sandbox blocks the noclip socket; start Codex with -c sandbox_workspace_write.network_access=true"
	}
	return &Refusal{code, message}
}

func AgySandboxRefusal() *Refusal {
	return &Refusal{Code: "sandbox_blocked", Message: "the Antigravity terminal sandbox hides the noclip socket; start agy without --sandbox and with enableTerminalSandbox off"}
}

func AgyModeRefusal(mode string) *Refusal {
	switch mode {
	case "plain":
		return nil
	case "sandbox":
		return AgySandboxRefusal()
	default:
		return Refuse("agy_mode_unknown")
	}
}

func IsAgyName(name string) bool {
	return name == "agy" || name == "antigravity"
}

type Send struct {
	CID         string        `json:"cid,omitempty"`
	To          string        `json:"to,omitempty"`
	Thread      string        `json:"thread,omitempty"`
	ReplyTo     string        `json:"replyTo,omitempty"`
	Body        string        `json:"body"`
	AwaitsReply bool          `json:"awaitsReply"`
	Attachments []string      `json:"attachments,omitempty"`
	Question    *ChatQuestion `json:"question,omitempty"`
}

type Sent struct {
	To     string `json:"to,omitempty"`
	Msg    string `json:"msg"`
	Thread string `json:"thread"`
	Seq    int64  `json:"seq"`
	Dup    bool   `json:"dup"`
	Owner  bool   `json:"owner,omitempty"`
	Files  []File `json:"files,omitempty"`
}

type Msg struct {
	Msg       string        `json:"msg"`
	Thread    string        `json:"thread"`
	Seq       int64         `json:"seq"`
	From      string        `json:"from"`
	FromLabel string        `json:"fromLabel"`
	ReplyTo   string        `json:"replyTo,omitempty"`
	AutoReply bool          `json:"autoReply"`
	CreatedAt int64         `json:"createdAt"`
	Body      string        `json:"body"`
	Files     []File        `json:"files,omitempty"`
	Question  *ChatQuestion `json:"question,omitempty"`
	Answer    *ChatAnswer   `json:"answer,omitempty"`
}

type More struct {
	Msg       string `json:"msg"`
	FromLabel string `json:"fromLabel"`
	From      string `json:"from"`
	Bytes     int    `json:"bytes"`
}

type InterruptMessage struct {
	Msg       string `json:"msg"`
	From      string `json:"from"`
	FromLabel string `json:"fromLabel"`
	Thread    string `json:"thread"`
	Bytes     int    `json:"bytes"`
}

type Interrupted struct {
	Msgs   []InterruptMessage `json:"msgs"`
	Resume string             `json:"resume,omitempty"`
}

type Pull struct {
	WaitFrom    string       `json:"from,omitempty"`
	Interrupted *Interrupted `json:"interrupted,omitempty"`
	Msgs        []Msg        `json:"msgs"`
	More        []More       `json:"more,omitempty"`
	Claim       string       `json:"claim,omitempty"`
}

var Separators = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

func Normalize(body string) (string, error) {
	if !utf8.ValidString(body) {
		return "", Refuse("bad_body")
	}
	body = Separators.Replace(body)
	for _, r := range body {
		if unicode.IsControl(r) && r != '\t' && r != '\n' {
			return "", Refuse("bad_body")
		}
	}
	return body, nil
}

func Clip(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func Address(principal string) string { return strings.TrimPrefix(principal, "agent:") }

func Socket() string { return SocketCandidates()[0] }

// SocketCandidates gives the coordinator's bind path first, followed by the
// state path a coordinator started without a runtime directory may be using.
func SocketCandidates() []string {
	if override := os.Getenv("NOCLIP_AGENT_SOCK"); override != "" {
		return []string{override}
	}
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	state := filepath.Join(dir, "noclip", "run", "agent.sock")
	if runtime := os.Getenv("XDG_RUNTIME_DIR"); runtime != "" {
		return []string{filepath.Join(runtime, "noclip", "agent.sock"), state}
	}
	return []string{state}
}

type Request struct {
	ID     uint64          `json:"id"`
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Frame struct {
	Decision *Decision       `json:"decision,omitempty"`
	ID       uint64          `json:"id,omitempty"`
	OK       json.RawMessage `json:"ok,omitempty"`
	Err      *Refusal        `json:"err,omitempty"`
	Push     string          `json:"push,omitempty"`
	Text     string          `json:"text,omitempty"`
}

type Attribution struct {
	Kind       string `json:"kind,omitempty"`
	AgyMode    string `json:"agyMode,omitempty"`
	Daemon     bool   `json:"daemon,omitempty"`
	AgentName  string `json:"agentName,omitempty"`
	Term       string `json:"term"`
	Label      string `json:"label"`
	AgentPID   int    `json:"agentPid"`
	AgentStart uint64 `json:"agentStart"`
	Nested     bool   `json:"nested,omitempty"`
	Direct     bool   `json:"direct,omitempty"`
}

type Event struct {
	FileLinks []filelink.Record `json:"fileLinks,omitempty"`
	Type      string            `json:"type"`
	Conn      uint64            `json:"conn"`
	Who       Attribution       `json:"who,omitempty"`
	Request
	BodyBytes    *int      `json:"bodyBytes,omitempty"`
	ReqSHA       *[32]byte `json:"reqSha,omitempty"`
	RedactedBlob bool      `json:"redactedBlob,omitempty"`
	SendSlot     *LastText `json:"sendSlot,omitempty"`
	ReadSlot     *LastText `json:"readSlot,omitempty"`
}

type Relay struct {
	Conn uint64 `json:"conn"`
	Frame
	Close bool       `json:"close,omitempty"`
	Hold  bool       `json:"hold,omitempty"`
	File  *FileChunk `json:"-"`
}

type Hello struct {
	Client  string `json:"client"`
	Agent   string `json:"agent,omitempty"`
	Version int    `json:"v"`
}

type Principal struct {
	Addr  string `json:"addr"`
	Label string `json:"label"`
}

type Identity struct {
	Who       Who         `json:"who"`
	ManagedBy *Principal  `json:"managedBy,omitempty"`
	Manages   []Principal `json:"manages"`
	Chat      string      `json:"chat,omitempty"`
	Mode      string      `json:"mode,omitempty"`
}

type Who struct {
	M     string `json:"m"`
	Term  string `json:"term"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
}

type HookInput struct {
	AgyHookInput
	TurnID               string `json:"turn_id,omitempty"`
	ToolName             string `json:"tool_name,omitempty"`
	InputSHA             string `json:"inputSha,omitempty"`
	SessionID            string `json:"session_id,omitempty"`
	Source               string `json:"source,omitempty"`
	StopHookActive       bool   `json:"stop_hook_active,omitempty"`
	LastAssistantMessage string `json:"last_assistant_message,omitempty"`
}

type AgyHookInput struct {
	ConversationID    string `json:"conversationId,omitempty"`
	InvocationNum     *int   `json:"invocationNum,omitempty"`
	ExecutionNum      *int   `json:"executionNum,omitempty"`
	FullyIdle         *bool  `json:"fullyIdle,omitempty"`
	TerminationReason string `json:"terminationReason,omitempty"`
	Compact           bool   `json:"compact,omitempty"`
}

func (in AgyHookInput) ValidFor(event string) bool {
	if in.ConversationID == "" || len(in.ConversationID) > 256 {
		return false
	}
	switch event {
	case "SessionStart":
		return true
	case "PreInvocation":
		return in.InvocationNum != nil && *in.InvocationNum >= 0
	case "Stop":
		return in.ExecutionNum != nil && *in.ExecutionNum >= 0
	}
	return false
}

type Hook struct {
	Event    string    `json:"event"`
	Input    HookInput `json:"input"`
	LastText *LastText `json:"lastText,omitempty"`
}

type Wake struct {
	SessionID    string `json:"session_id"`
	SessionStart bool   `json:"sessionStart,omitempty"`
}

type HookResult struct {
	Stdout string `json:"stdout,omitempty"`
}

type Wait struct {
	Thread    string `json:"thread,omitempty"`
	From      string `json:"from,omitempty"`
	TimeoutMS int64  `json:"timeoutMs"`
	Question  string `json:"question,omitempty"`
}

func Launcher() string {
	dir := os.Getenv("XDG_DATA_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "noclip", "agent-bin", "noclip")
}

func CleanAutoBody(body string) string {
	body = strings.ToValidUTF8(Separators.Replace(body), "\uFFFD")
	body = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' || r >= 0x7f && r <= 0x9f {
			return -1
		}
		return r
	}, body)

	return body
}

// CleanLabel returns an identity label safe to include in a channel frame.
func CleanLabel(raw string) string { return sanitizeLabel(raw, 32) }

func sanitizeLabel(raw string, limit int) string {
	s := strings.Map(func(r rune) rune {
		switch {
		case r <= 0x1f, r >= 0x7f && r <= 0x9f, r == '\u2028', r == '\u2029',
			r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069',
			r >= '\u200b' && r <= '\u200f', r == '\ufeff':
			return -1
		case strings.ContainsRune("\"<>[]`();", r):
			return '_'
		}
		return r
	}, raw)
	s = strings.TrimSpace(Clip(strings.Join(strings.Fields(s), " "), limit))
	lower := strings.ToLower(s)
	if strings.Contains(lower, "owner") || strings.HasPrefix(lower, "agent ") ||
		lower == "you" || lower == "noclip" || lower == "hub" {
		return ""
	}
	return s
}

// SenderHeader identifies the sender of a doorbell, notice, or message frame.
func SenderHeader(label, addr string) string {
	if addr == "owner" {
		return "from the owner (paired device)"
	}
	if label = sanitizeLabel(label, 128); label == "" {
		label = "unlabelled"
	}
	return "from agent " + label + " (" + Address(addr) + ")"
}
