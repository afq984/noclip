// Package hub defines the phone-facing model and coordinator connection interfaces.
// Coordinator wire types live exclusively in internal/coordapi; these views add
// hub identity/episodes and project redacted coordinator values for the phone.
package hub

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
)

type Stream interface {
	Recv(context.Context) (json.RawMessage, error)
	Close()
}
type Coordinator interface {
	Call(context.Context, string, any, any) error
	Watch(context.Context, string, any) (Stream, error)
}
type Coordinators interface {
	Get(string) (Coordinator, bool)
}
type Conv struct {
	Key      string `json:"key"`
	Liveness string `json:"liveness,omitempty"`
}
type Dialog struct {
	ID         string   `json:"id,omitempty"`
	Hash       string   `json:"hash"`
	Exact      string   `json:"exact"`
	Kind       string   `json:"kind"`
	Parsed     bool     `json:"parsed"`
	Title      string   `json:"title"`
	Subject    string   `json:"subject,omitempty"`
	Question   string   `json:"question,omitempty"`
	Options    []Option `json:"options"`
	FooterKeys []string `json:"footerKeys,omitempty"`
	Multi      *[2]int  `json:"multi,omitempty"`
	CallID     string   `json:"callId,omitempty"`
	OpenedAt   int64    `json:"openedAt,omitempty"`
	AsOf       int64    `json:"asOf,omitempty"`
}
type Option struct {
	Clipped   bool   `json:"clipped,omitempty"`
	Hint      string `json:"hint,omitempty"`
	N         string `json:"n"`
	Key       string `json:"key,omitempty"`
	Label     string `json:"label"`
	Role      string `json:"role"`
	Def       bool   `json:"def,omitempty"`
	NeedsText bool   `json:"needsText,omitempty"`
}
type Answered struct {
	Typed  bool   `json:"typed,omitempty"`
	Dialog string `json:"dialog"`
	By     string `json:"by"`
	Label  string `json:"label"`
	At     int64  `json:"at"`
}
type AgentRef struct {
	M    string `json:"m"`
	Term string `json:"term"`
}
type Managed struct {
	By *AgentRef `json:"by,omitempty"`
}
type Agent struct {
	AgentName     string          `json:"-"`
	PaneLabel     string          `json:"-"`
	Pane          string          `json:"-"`
	Managed       *Managed        `json:"managed,omitempty"`
	Answered      *Answered       `json:"answered,omitempty"`
	M             string          `json:"m"`
	Term          string          `json:"term"`
	Kind          string          `json:"kind"`
	CodexMode     string          `json:"codexMode,omitempty"`
	Name          string          `json:"name"`
	Label         string          `json:"label,omitempty"`
	Title         string          `json:"title,omitempty"`
	Cwd           string          `json:"cwd,omitempty"`
	Status        string          `json:"status"`
	StateSeq      int64           `json:"stateSeq"`
	CompletionSeq int64           `json:"completionSeq"`
	Since         int64           `json:"since"`
	TurnStartedAt int64           `json:"turnStartedAt,omitempty"`
	SettledAt     int64           `json:"settledAt,omitempty"`
	Conv          *Conv           `json:"conv,omitempty"`
	Ask           *Dialog         `json:"ask,omitempty"`
	Line2         json.RawMessage `json:"line2,omitempty"`
	Queued        int             `json:"queued"`
	Stale         bool            `json:"stale"`
	AsOf          int64           `json:"asOf"`
}
type Machine struct {
	M     string `json:"m"`
	Label string `json:"label"`
	State string `json:"state"`
	Since int64  `json:"since,omitempty"`
	Error string `json:"error,omitempty"`
}
type Frame struct {
	Rev         int64             `json:"-"`
	Terminal    string            `json:"terminal,omitempty"`
	Hash        string            `json:"hash"`
	Stable      string            `json:"stable"`
	DialogExact string            `json:"dialogExact"`
	Scrolled    bool              `json:"scrolled"`
	At          int64             `json:"at"`
	Styles      json.RawMessage   `json:"styles"`
	Lines       []json.RawMessage `json:"lines"`
	RowHashes   []string          `json:"rowHashes"`
}

func ID(prefix string, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("random source unavailable")
	}
	return prefix + lower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
