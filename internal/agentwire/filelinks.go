package agentwire

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/afq984/noclip/internal/filelink"
)

// SendLookup resolves the intended recipient and checks for a committed send
// before the CLI opens any files.
type SendLookup struct {
	CID     string   `json:"cid"`
	To      string   `json:"to,omitempty"`
	Thread  string   `json:"thread,omitempty"`
	ReplyTo string   `json:"replyTo,omitempty"`
	Key     [32]byte `json:"key"`
}

type SendPrepared struct {
	Owner bool  `json:"owner"`
	Sent  *Sent `json:"sent,omitempty"`
}

type LinkChecks struct {
	Send  Send                `json:"send"`
	Key   [32]byte            `json:"key"`
	CWD   string              `json:"cwd"`
	Home  string              `json:"home,omitempty"`
	Files []filelink.Identity `json:"files"`
}

func SendKey(s Send) [32]byte {
	s.CID = ""
	raw, _ := json.Marshal(s)
	return sha256.Sum256(raw)
}

// The pre-upload key uses attachment arguments, which are stable across retries.
func LinkedSendKey(s Send, paths []string) [32]byte {
	if len(paths) == 0 {
		return SendKey(s)
	}
	s.CID = ""
	s.Attachments = paths
	raw, _ := json.Marshal(s)
	return sha256.Sum256(append([]byte("linked-send\x00"), raw...))
}

func BrokenLink(target, cwd, path string, cause error) *Refusal {
	if path == "" {
		path = "(unresolved)"
	}
	return &Refusal{Code: "broken_file_link", Message: fmt.Sprintf(
		"file link %q from working directory %q (attempted path %q): %v. Correct the link, name the path as text, or attach the file.",
		target, cwd, path, cause)}
}
