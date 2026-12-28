package codex

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
)

var numbered = regexp.MustCompile(`^ *[0-9]+\. (/.*)$`)

// maxWarning is how much of its words is kept. Long folder names fit, and it's saved with each start.
const maxWarning = 16 << 10

// leftOut is a warning that Codex uses no settings of the folders it works in, as the user hasn't
// trusted them: a notice in Codex's words. It's nil for any other warning, and where the user
// marked them as untrusted, as Codex's terminal then doesn't ask again.
func leftOut(params json.RawMessage) *transcript.Notice {
	var p struct{ Summary string }
	if json.Unmarshal(params, &p) != nil || !strings.Contains(p.Summary, "until the project is trusted") {
		return nil
	}
	var folders []string // each has its line, and what to do about it after that
	for line := range strings.Lines(p.Summary) {
		if m := numbered.FindStringSubmatch(strings.TrimRight(line, "\n")); m != nil {
			folders = append(folders, strings.Clone(m[1]))
		} else if len(folders) > 0 && strings.Contains(line, "is marked as untrusted") {
			folders = folders[:len(folders)-1]
		}
	}
	if len(folders) == 0 {
		return nil
	}
	text := strings.TrimSpace(p.Summary)
	if len(text) > maxWarning {
		text = head(text, maxWarning) + "…"
	}
	return &transcript.Notice{Code: "left-out", Clip: transcript.Clip{Text: text},
		LeftOut: &transcript.LeftOut{Folders: folders, Command: []string{"codex"}, Answer: "Trust and continue"}}
}
