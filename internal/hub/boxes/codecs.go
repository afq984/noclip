package boxes

import (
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
	turnEnd  string                    // what is in each frame that ends a turn, and in no other
	// Whether the user and other agents can start, resume and write to its agents. Those of
	// another are left by a later version of the hub, and only read, listed and ended.
	offered bool
}

// codecs has the harnesses that the hub can run agents of, which inRuns names too.
var codecs = map[string]codec{
	"claude": {claude.LineVersion, claude.DecodeRead, claude.Suspends, claude.Stderr, claude.PayloadVersion, claudeTurnEnd, true},
	"codex":  {codex.LineVersion, codex.DecodeRead, codex.Suspends, codex.Stderr, codex.PayloadVersion, codex.TurnEnd, false},
}
