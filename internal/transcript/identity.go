package transcript

import (
	"fmt"
	"regexp"
	"strings"
)

const uuidText = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var uuid = regexp.MustCompile(`^` + uuidText + `$`)
var aid = regexp.MustCompile(`(?i)^a[0-9a-f]{6,32}$`)

func ValidSession(s string) bool { return uuid.MatchString(s) }
func ValidAgent(s string) bool   { return aid.MatchString(s) }

// SupportsAgent reports whether the coordinator can discover this agent's transcript.
func SupportsAgent(kind string) bool {
	return kind == "claude" || kind == "codex"
}

type Key struct{ Agent, Session, Subagent string }

func ParseKey(s string) (Key, error) {
	a := strings.Split(s, "/")
	if len(a) == 2 && a[0] == "codex" {
		ids := strings.Split(a[1], "_")
		if len(ids) > 2 {
			return Key{}, errKey()
		}
		for _, id := range ids {
			if !ValidSession(id) {
				return Key{}, errKey()
			}
		}
		return Key{Agent: "codex", Session: a[1]}, nil
	}
	if (len(a) == 2 || len(a) == 3) && a[0] == "claude" && ValidSession(a[1]) {
		k := Key{Agent: "claude", Session: a[1]}
		if len(a) == 3 {
			if !ValidAgent(a[2]) {
				return Key{}, errKey()
			}
			k.Subagent = a[2]
		}
		return k, nil
	}
	return Key{}, errKey()
}

func errKey() error { return fmt.Errorf("invalid stream key") }
