package boxes

// What a run gets so that it can message other agents with noclip-msg.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/msgwire"
)

// hasMessages says whether a box's agents can message each other. It decides
// their environment, their start-up text and whether the hub listens.
func hasMessages(box string) bool { return box == "host" || boxMessages }

// boxMessages turns messages on in boxes. It is off until the owner has seen a
// wording for docs/decisions.md; only tests set it. Before it is on, answer list
// from a reading up to a second old: each request now reads all of the box's
// agents under the lock of the app's own list, so an agent that asks without
// pause delays what the app shows.
var boxMessages = false

// msgSocket is the hub's socket as the box's agents see it. The host box's is
// in its journal folder, under state.
func msgSocket(box, state string) string {
	if box == "host" {
		return filepath.Join(state, "boxes", box, "msg.sock")
	}
	return msgwire.BoxSocket
}

// RunToken is what a run shows to say who it is.
func RunToken(key []byte, job string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("noclip-msg/1\x00" + job))
	return job + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// TokenRun is the run a token was made for, if RunToken made it with key.
// Whether that run may still ask is for the caller to check.
func TokenRun(key []byte, token string) (string, bool) {
	job, _, _ := strings.Cut(token, ".")
	if len(key) == 0 || job == "" || !hmac.Equal([]byte(token), []byte(RunToken(key, job))) {
		return "", false
	}
	return job, true
}

// messaging is what a start needs from the serving hub.
type messaging struct {
	key      []byte
	dataHome string
}

// programs is the folder with noclip-msg for a run's PATH.
func (m messaging) programs(box string) string {
	if box != "host" {
		return launch.ProgramsDir
	}
	if m.dataHome == "" {
		return ""
	}
	return filepath.Join(m.dataHome, "noclip", "box-programs")
}

func (m messaging) env(box, job, state string) []string {
	if !hasMessages(box) || len(m.key) == 0 {
		return nil
	}
	return []string{msgwire.SocketEnv + "=" + msgSocket(box, state), msgwire.TokenEnv + "=" + RunToken(m.key, job)}
}
