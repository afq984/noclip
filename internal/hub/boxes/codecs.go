package boxes

import (
	"slices"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

// codec is how the hub reads what the agents of a harness write.
type codec struct {
	line     string // the version of the lines that they are sent
	decode   func(adapter.Input) (adapter.Output, error)
	suspends func(adapter.Observation) (code string, stop bool)
	stderr   func(state []byte) []byte // the end of what the process printed
	payload  int                       // the version of an observation's payload
	turnEnd  string                    // what is in each frame that ends a turn, maybe a subagent's, and in no other
	// Whether the user and other agents can start, resume and write to its agents. Those of
	// another are left by a later version of the hub, and only read, listed and ended.
	offered bool
	view    *viewHooks
}

// startsIn says whether an agent of a harness can be started or resumed in a box, if the box
// has the harness. The app is told the same.
func startsIn(box, harness string) bool {
	place := "box"
	if box == launch.HostID {
		place = "host"
	}
	return slices.ContainsFunc(Harnesses(), func(h Harness) bool { return h.Kind == harness && slices.Contains(h.Places, place) })
}

// hostHarnesses are what the host has. Its record, made once, names Claude Code alone.
func hostHarnesses() []string {
	all := []string{"claude"}
	if startsIn(launch.HostID, "codex") {
		all = append(all, "codex")
	}
	return all
}

// codecs has the harnesses that the hub can run agents of, which inRuns names too.
var codecs = map[string]codec{
	"claude": {line: claude.LineVersion, decode: claude.DecodeRead, suspends: claude.Suspends, stderr: claude.Stderr, payload: claude.PayloadVersion, turnEnd: claudeTurnEnd, offered: true, view: &unbound},
	"codex":  {line: codex.LineVersion, decode: codex.DecodeRead, suspends: codex.Suspends, stderr: codex.Stderr, payload: codex.PayloadVersion, turnEnd: codex.TurnEnd, offered: true, view: &threadView},
}
