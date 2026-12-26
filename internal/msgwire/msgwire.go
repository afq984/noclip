// Package msgwire is what noclip-msg and the hub say to each other. See
// docs/design/agent-messages.md.
package msgwire

// A run's environment, and where the hub's socket is in a box.
const (
	SocketEnv = "NOCLIP_MSG_SOCKET"
	TokenEnv  = "NOCLIP_MSG_TOKEN"
	BoxSocket = "/run/noclip/state/msg.sock"
)

// Version is every request's v.
const Version = 1

// Limits, in bytes.
const (
	MaxText = 16 << 10 // as for the user's own messages
	MaxName = 64       // as at agent.start
	// MaxRequest holds any text of MaxText, however JSON escapes it.
	MaxRequest = 128 << 10
	MaxAnswer  = 256 << 10
)

// The errors after which the same request is repeated. Any other is final.
const (
	Busy    = "busy"    // nothing was saved
	Unknown = "unknown" // it may be saved
)

// BadToken refuses who asks, so it says nothing about an earlier attempt.
const BadToken = "token"

// Request is one line to the hub.
type Request struct {
	V     int    `json:"v"`
	Op    string `json:"op"` // start, send, rename or list
	Token string `json:"token"`
	Key   string `json:"key,omitempty"`
	To    string `json:"to,omitempty"` // send: an agent's ID, or "starter"; rename: an ID, or "" for itself
	Name  string `json:"name,omitempty"`
	// Harness is the new agent's, or "" for the caller's own.
	Harness string `json:"harness,omitempty"`
	Folder  string `json:"folder,omitempty"`
	Model   string `json:"model,omitempty"`
	Text    string `json:"text,omitempty"`
}

// Answer is the hub's one line back.
type Answer struct {
	OK bool `json:"ok"`
	// Agent and Name are the new agent, or the message's receiver.
	Agent   string  `json:"agent,omitempty"`
	Name    string  `json:"name,omitempty"`
	Agents  []Agent `json:"agents,omitempty"` // list
	More    int     `json:"more,omitempty"`   // list: how many were left out
	Error   string  `json:"error,omitempty"`
	Message string  `json:"message,omitempty"` // for the agent to act on
}

// Agent is one the caller started.
type Agent struct {
	Agent string `json:"agent"`
	Name  string `json:"name"`
	State string `json:"state"`
	Since int64  `json:"since"` // Unix milliseconds, 0 if unknown
}
