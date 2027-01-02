// Package msgwire is what noclip-api and the hub say to each other. See
// docs/design/agent-messages.md.
package msgwire

import "strings"

// A run's environment, and where the hub's socket is in a box.
const (
	SocketEnv = "NOCLIP_MSG_SOCKET"
	TokenEnv  = "NOCLIP_MSG_TOKEN"
	BoxSocket = "/run/noclip/state/msg.sock"
)

// Version is the protocol version for ordinary requests. EffortVersion is used
// for start requests that carry an explicit Effort so hubs predating --effort
// reject the request instead of silently starting an agent without it.
const (
	Version        = 1
	EffortVersion  = 2
	ReceiptVersion = 3 // require a receipt on start or send
)

// Limits, in bytes.
const (
	MaxText    = 64 << 10
	MaxPreview = 16 << 10 // reply previews also live in bounded checkpoints
	MaxName    = 64       // as at agent.start
	MaxDiff    = 1 << 20  // a presented change's diff
	MaxTitle   = 200      // its title, one line, in code points
	// MaxRequest holds a diff of MaxDiff, which goes as base64, or any text of
	// MaxText however JSON escapes it.
	MaxRequest  = 1536 << 10
	MaxAnswer   = 256 << 10
	MaxReceipts = 64
)

// The errors after which the same request is repeated. Any other is final.
const (
	Busy    = "busy"    // nothing was saved
	Unknown = "unknown" // it may be saved
)

// KeyConflict is also the wording older hubs use for a definitive key conflict.
const KeyConflict = "This key was used for another request. Nothing was sent."

// Older hubs use these exact bad_request messages before key lookup.
const (
	Unreadable     = "noclip can't read this request. Nothing was sent."
	InvalidMessage = "The key or the message is empty or too long. Nothing was sent."
)

// BadToken refuses who asks, so it says nothing about an earlier attempt.
const BadToken = "token"

// Request is one line to the hub.
type Request struct {
	V     int    `json:"v"`
	Op    string `json:"op"` // start, send, wait, rename, list, models or present
	Token string `json:"token"`
	Key   string `json:"key,omitempty"`
	To    string `json:"to,omitempty"` // send: an agent's ID, or "starter"; rename: an ID, or "" for itself
	Name  string `json:"name,omitempty"`
	// Harness is the new agent's, or "" for the caller's own.
	Harness  string   `json:"harness,omitempty"`
	Folder   string   `json:"folder,omitempty"`
	Model    string   `json:"model,omitempty"`
	Effort   string   `json:"effort,omitempty"`
	Text     string   `json:"text,omitempty"`
	Receipts []string `json:"receipts,omitempty"` // wait
	// Title, Change and Diff are present's. Change is the ID of the change that
	// gets a new revision, or "" for a new change, which needs a Title. Diff is
	// bytes, so that it arrives as it was made.
	Title  string `json:"title,omitempty"`
	Change string `json:"change,omitempty"`
	Diff   []byte `json:"diff,omitempty"`
	JJ     *JJ    `json:"jj,omitempty"`
}

// Answer is the hub's one line back.
type Answer struct {
	OK bool `json:"ok"`
	// Agent and Name are the new agent, or the message's receiver.
	Agent     string    `json:"agent,omitempty"`
	Name      string    `json:"name,omitempty"`
	Agents    []Agent   `json:"agents,omitempty"`    // list
	More      int       `json:"more,omitempty"`      // list: how many were left out
	Harnesses []Harness `json:"harnesses,omitempty"` // models
	Receipt   string    `json:"receipt,omitempty"`
	Run       string    `json:"run,omitempty"`
	Turns     []Turn    `json:"turns,omitempty"` // wait
	// What present made.
	Change     string `json:"change,omitempty"`
	Revision   int    `json:"revision,omitempty"`
	Files      int    `json:"files,omitempty"`
	Added      int    `json:"added,omitempty"`
	Removed    int    `json:"removed,omitempty"`
	Others     []int  `json:"others,omitempty"`  // earlier revisions that another agent presented
	Several    bool   `json:"several,omitempty"` // Others are from more than one agent
	Error      string `json:"error,omitempty"`
	Message    string `json:"message,omitempty"`     // for the agent to act on
	RetryAfter int64  `json:"retry_after,omitempty"` // whole seconds
	RetryAt    int64  `json:"retryAt,omitempty"`     // Unix milliseconds
}

// Turn is the status of one saved start or send.
type Turn struct {
	Receipt string `json:"receipt"`
	Agent   string `json:"agent,omitempty"`
	Name    string `json:"name,omitempty"`
	Run     string `json:"run,omitempty"`
	State   string `json:"state"`
	Settled bool   `json:"settled"`
	Detail  string `json:"detail,omitempty"`
	Since   int64  `json:"since,omitempty"` // when saved, Unix milliseconds
}

// Agent is one the caller started.
type Agent struct {
	Agent   string `json:"agent"`
	Name    string `json:"name"`
	Harness string `json:"harness,omitempty"`
	State   string `json:"state"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Since   int64  `json:"since"` // Unix milliseconds, 0 if unknown
}

// Harness is one harness available to start agents in this box, with its
// saved models.
type Harness struct {
	Harness string  `json:"harness"`
	Name    string  `json:"name"`
	Models  []Model `json:"models"`
}

// Model is one model a harness offers, from the hub's saved lists. Value is
// what --model takes, and Efforts are what --effort takes.
type Model struct {
	Value         string   `json:"value"`
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
}

// JJ identifies the commit the caller diffed. These are labels supplied
// by the agent, never instructions for the hub to access a repository.
type JJ struct {
	Commit  string   `json:"commit"`
	Change  string   `json:"change"`
	Parents []string `json:"parents"`
}

func (j JJ) Valid() bool {
	id := func(s, alphabet string, n int) bool {
		return len(s) == n && strings.Trim(s, alphabet) == ""
	}
	const hex = "0123456789abcdef"
	if !id(j.Commit, hex, 40) || !id(j.Change, "zyxwvutsrqponmlk", 32) || j.Parents == nil || len(j.Parents) > 100 {
		return false
	}
	for _, p := range j.Parents {
		if !id(p, hex, 40) {
			return false
		}
	}
	return true
}
