package boxes

// What a run gets so that it can message other agents with noclip-api.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/msgwire"
)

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
	// Keys, here and in agentsend.go, not words: running agents hold what was made with them.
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

// programs is the folder with noclip-api for a run's PATH.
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
	if len(m.key) == 0 {
		return nil
	}
	return []string{msgwire.SocketEnv + "=" + msgSocket(box, state), msgwire.TokenEnv + "=" + RunToken(m.key, job)}
}
