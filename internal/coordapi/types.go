// Package coordapi is the shared coordinator v2 wire contract.
package coordapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
)

const Profiles = "profiles7"

type Hello struct {
	AgentSock int               `json:"agentSock,omitempty"`
	Launcher  string            `json:"launcher,omitempty"`
	AgentBoot string            `json:"agentBoot,omitempty"`
	BuildID   string            `json:"build_id"`
	Protocol  int               `json:"protocol"`
	Herdr     map[string]any    `json:"herdr"`
	Parsers   map[string]string `json:"parsers"`
	RV        string            `json:"rv"`
	Profiles  string            `json:"profiles"`
	Arch      string            `json:"arch"`
}
type TerminalParams struct {
	Terminal   string `json:"terminal"`
	IntervalMS int    `json:"intervalMs,omitempty"`
}
type Option struct {
	N         string `json:"n"`
	Key       string `json:"key"`
	Label     string `json:"label"`
	Hint      string `json:"hint,omitempty"`
	Role      string `json:"role"`
	Def       bool   `json:"isDefault"`
	NeedsText bool   `json:"needsText"`
	Pointer   bool   `json:"pointer"`
}

// ApprovalMatch is the content extracted by the terminal profile for correlation.
type ApprovalMatch struct {
	Family    string   `json:"family"`
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated,omitempty"`
}

type Dialog struct {
	ApprovalMatch *ApprovalMatch `json:"approvalMatch,omitempty"`
	Parsed        bool           `json:"parsed"`
	Kind          string         `json:"kind,omitempty"`
	Title         string         `json:"title,omitempty"`
	Subject       string         `json:"subject,omitempty"`
	Question      string         `json:"question,omitempty"`
	Options       []Option       `json:"options,omitempty"`
	FooterKeys    []string       `json:"footerKeys,omitempty"`
	Multi         *[2]int        `json:"multi,omitempty"`
	Hash          string         `json:"hash"`
	Exact         string         `json:"exact"`
	Rows          [2]int         `json:"rows"`
	Walk          bool           `json:"walk"`
	Enter         bool           `json:"enter"`
	CallID        string         `json:"callId,omitempty"`
}
type Input struct {
	Found bool `json:"found"`
	Empty bool `json:"empty"`
}
type Analysis struct {
	Dialog *Dialog `json:"dialog"`
	Input  Input   `json:"input"`
}
type Style struct {
	FG        string `json:"fg,omitempty"`
	BG        string `json:"bg,omitempty"`
	Bold      bool   `json:"bold,omitempty"`
	Dim       bool   `json:"dim,omitempty"`
	Italic    bool   `json:"italic,omitempty"`
	Underline bool   `json:"underline,omitempty"`
	Reverse   bool   `json:"reverse,omitempty"`
	Strike    bool   `json:"strike,omitempty"`
}
type Run struct {
	Text  string
	Style int
}

func (r Run) MarshalJSON() ([]byte, error) { return json.Marshal([2]any{r.Text, r.Style}) }
func (r *Run) UnmarshalJSON(b []byte) error {
	var v [2]json.RawMessage
	if e := json.Unmarshal(b, &v); e != nil {
		return e
	}
	if e := json.Unmarshal(v[0], &r.Text); e != nil {
		return e
	}
	return json.Unmarshal(v[1], &r.Style)
}

type CFrame struct {
	Terminal    string   `json:"terminal"`
	Hash        string   `json:"hash"`
	Stable      string   `json:"stable"`
	DialogExact string   `json:"dialogExact"`
	Scrolled    bool     `json:"scrolled"`
	At          int64    `json:"at"`
	Styles      []Style  `json:"styles"`
	Lines       [][]Run  `json:"lines"`
	RowHashes   []string `json:"rowHashes"`
	Analysis    Analysis `json:"analysis"`
}
type Conversation struct {
	Key      string            `json:"key,omitempty"`
	After    *string           `json:"after"`
	Receipts []PromptReceipt   `json:"receipts,omitempty"`
	Allow    []PromptAllowance `json:"allow,omitempty"`
}
type PromptReceipt struct {
	PromptSha
	Own bool `json:"own"`
}
type PromptAllowance struct {
	After *string `json:"after"`
	Sha   string  `json:"sha"`
}
type DialogAim struct {
	BlockSeq uint64 `json:"blockSeq"`
	Hash     string `json:"hash"`
}
type SendParams struct {
	Terminal     string        `json:"terminal"`
	SendID       string        `json:"sendId"`
	Op           string        `json:"op"`
	Agent        string        `json:"agent"`
	Conv         *Conversation `json:"conv,omitempty"`
	Dialog       *DialogAim    `json:"dialog,omitempty"`
	Exact        string        `json:"exact,omitempty"`
	Stable       string        `json:"stable,omitempty"`
	Text         string        `json:"text,omitempty"`
	Submit       bool          `json:"submit,omitempty"`
	ConfirmMoved bool          `json:"confirmMoved,omitempty"`
	Keys         []string      `json:"keys,omitempty"`
	Key          string        `json:"key,omitempty"`
	Count        int           `json:"count,omitempty"`
	Option       string        `json:"option,omitempty"`
}
type PromptSha struct {
	ID  string `json:"id"`
	Sha string `json:"sha"`
}
type SendResult struct {
	Outcome       string  `json:"outcome"`
	Reason        string  `json:"reason,omitempty"`
	Detail        any     `json:"detail,omitempty"`
	CompletionSeq uint64  `json:"completionSeq,omitempty"`
	Next          *Dialog `json:"next,omitempty"`
	StateSeq      uint64  `json:"stateSeq,omitempty"`
	Frame         *CFrame `json:"frame,omitempty"`
	PromptID      string  `json:"promptId,omitempty"`
}
type VerifyParams struct {
	Terminal string       `json:"terminal"`
	Conv     Conversation `json:"conv"`
	Sha      string       `json:"sha"`
	Exclude  []string     `json:"exclude,omitempty"`
}
type VerifyResult struct {
	Found    bool   `json:"found"`
	PromptID string `json:"promptId,omitempty"`
}
type CConv struct {
	Key      string `json:"key,omitempty"`
	Liveness string `json:"liveness"`
	PID      int    `json:"pid,omitempty"`
}
type Line2 struct {
	Text string `json:"text"`
	Src  string `json:"src"`
}
type AgentProcess struct {
	Boot  string `json:"boot"`
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

func (p AgentProcess) Valid() bool { return p.Boot != "" && p.PID > 1 && p.Start != 0 }

type CAgent struct {
	Process *AgentProcess `json:"process,omitempty"`

	ScreenCheck   string  `json:"screenCheck,omitempty"`
	ScreenClear   bool    `json:"screenClear,omitempty"`
	AgyMode       string  `json:"agyMode,omitempty"`
	CodexMode     string  `json:"codexMode,omitempty"`
	AgentName     string  `json:"agentName,omitempty"`
	PaneLabel     string  `json:"paneLabel,omitempty"`
	Terminal      string  `json:"terminal"`
	Pane          string  `json:"pane"`
	Agent         string  `json:"agent"`
	Label         string  `json:"label"`
	Title         string  `json:"title"`
	CWD           string  `json:"cwd"`
	Status        string  `json:"status"`
	StateSeq      uint64  `json:"stateSeq"`
	CompletionSeq uint64  `json:"completionSeq"`
	Ready         bool    `json:"ready"`
	Scrolled      bool    `json:"scrolled"`
	Conv          *CConv  `json:"conv"`
	Dialog        *Dialog `json:"dialog"`
	Line2         *Line2  `json:"line2"`
}
type AgentScreenCheck struct {
	Terminal string `json:"terminal"`
	ID       string `json:"id"`
}
type AgentsEvent struct {
	Type     string   `json:"type"`
	Agents   []CAgent `json:"agents,omitempty"`
	Agent    *CAgent  `json:"agent,omitempty"`
	Terminal string   `json:"terminal,omitempty"`
}

// Normalize applies canonical Unicode composition, CRLF conversion, and trims
// trailing whitespace. The embedded canonical tables keep the wire stdlib-only.
func Normalize(s string) string {
	return nfc(strings.TrimRightFunc(strings.ReplaceAll(s, "\r\n", "\n"), unicode.IsSpace))
}
func TextSha(s string) string {
	h := sha256.Sum256([]byte(Normalize(s)))
	return hex.EncodeToString(h[:])
}

type ScreenReadParams = TerminalParams
type ScreenWatchParams = TerminalParams
type SummariesParams struct {
	Keys []string `json:"keys"`
}
type Summary struct {
	Key         string `json:"key"`
	FirstPrompt string `json:"firstPrompt"`
	Prompts     int    `json:"prompts"`
	LastTS      int64  `json:"lastTs"`
	State       string `json:"state"`
}
type SummariesResult struct {
	Items []Summary `json:"items"`
}
