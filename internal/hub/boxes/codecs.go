package boxes

import (
	"context"
	"database/sql"
	"slices"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// codec is how the hub reads what the agents of a harness write.
type codec struct {
	line     string              // the version of the lines that they are sent
	text     func([]byte) string // text of a prompt the relay didn't write
	decode   func(adapter.Input) (adapter.Output, error)
	suspends func(adapter.Observation) (code string, stop bool)
	stderr   func(state []byte) []byte // the end of what the process printed
	unready  func(state []byte) string // why it didn't get ready, in noclip's words, or ""; nil: it never knows
	payload  int                       // the version of an observation's payload
	turnEnd  string                    // what is in each frame that ends a turn, maybe a subagent's, and in no other; "": only decode tells
	// began is told all that comes within a turn, or is nil.
	began func(ctx context.Context, c *sql.Conn, k child, turn string, live []adapter.Live) error
	// Whether the user and other agents can start, resume and write to its agents. Those of
	// another are left by a later version of the hub, and only read, listed and ended.
	offered       bool
	first, last   string // startup steps, the same for a single step
	step          func(*router, context.Context, child, string) (input, error)
	match         func(context.Context, *sql.Conn, child, event) (string, error) // require a reply to a saved input
	offsetRefusal bool                                                           // a server request ID can be reused
	earlyRefusal  bool                                                           // requests may precede even the handshake reply
	assigns       bool                                                           // the harness assigns the session
	receipt       func(adapter.Observation) []byte                               // the harness can open a turn at a receipt
	opens         bool                                                           // the write of a prompt opens its turn: nothing that comes says so
	commands      func() []codex.SlashCommand                                    // what an agent takes that has listed none; nil: nothing
	view          *viewHooks
	// doing is what a frame says that the agent does, for its line in the list.
	doing func(l adapter.Live, folder string) adapter.Activity
	// recent is the end of a session's file, or nil for Claude Code's (remembered.last).
	recent    func(ctx context.Context, place ops.Place, session string) ([]conv.Entry, error)
	launch    func(*router, context.Context, startIntent, registryScan, messaging, startIn) (start, error)
	modes     []string // those that an agent of it can be saved in
	noAsk     string   // the resolved mode that can start another harness
	dispatch  func(context.Context, *sql.Conn, *gate, *input, string) (bool, error)
	turnsDown func(context.Context, *sql.DB, *input) (reason string, err error) // why a held message can't go at all, or ""; nil: each can
	interrupt func(input, string, string) (inputLine, error)
	inner     func(state []byte, turn string) (names string, told bool) // what an Interrupt of the open turn names, and whether the harness has said it; nil: that turn
	stop      func(input, adapter.Checkpoint, string, string) (inputLine, bool, error)
	refuse    func(string, permission) (inputLine, error)
	// setModel has a session use a model from its next turn on, on its own and only as long as its
	// process runs (tellModel). nil: a prompt can name one, or the harness can't change it so.
	setModel func(id, session string, use modelUse) (inputLine, error)
	// loginRefused reads in the session's file whether a result means that its login was refused.
	// nil: decode tells.
	loginRefused func(ctx context.Context, place ops.Place, session string, result []byte) (bool, error)
}

// modeUnknown is the code of a start that was refused because of its mode.
const modeUnknown = "mode_unknown"

// keepsTo says whether this hub knows the mode that an agent was saved in. A later version
// can have saved another, and what this one does by default may go further.
func keepsTo(harness, mode string) bool {
	return slices.Contains(codecs[harness].modes, mode)
}

// startsIn says whether an agent of a harness can be started or resumed in a box, if the box
// has the harness. The app is told the same.
func startsIn(box, harness string) bool {
	return report(harness).allows(box)
}

func (h Harness) allows(box string) bool {
	place := "box"
	if box == launch.HostID {
		place = "host"
	}
	return slices.Contains(h.Places, place)
}

func report(kind string) Harness {
	for _, h := range Harnesses() {
		if h.Kind == kind {
			return h
		}
	}
	return Harness{}
}

// hostHarnesses are what the host has. Its record, made once, names Claude Code alone.
func hostHarnesses() []string {
	var all []string
	for _, h := range Harnesses() {
		if h.allows(launch.HostID) {
			all = append(all, h.Kind)
		}
	}
	return all
}

// codecs has the harnesses that the hub can run agents of, which inRuns names too.
// Launchers themselves consult the registry when preparing instructions.
var codecs map[string]codec

func init() {
	codecs = map[string]codec{
		"agy": agyCodec(),
		"claude": {
			line: claude.LineVersion, text: claude.LineText, decode: claude.DecodeRead, suspends: claude.Suspends, stderr: claude.Stderr,
			payload: claude.PayloadVersion, turnEnd: claudeTurnEnd, offered: true, view: &unbound, doing: claude.ActivityOf, modes: ClaudeModes, noAsk: claude.ModeNoAsk,
			first: "initialize", last: "initialize", step: func(r *router, ctx context.Context, k child, _ string) (input, error) {
				return r.initialize(ctx, k)
			},
			launch: func(r *router, ctx context.Context, i startIntent, scan registryScan, msg messaging, in startIn) (start, error) {
				return r.startClaude(ctx, i, scan, msg, in)
			},
			dispatch: func(ctx context.Context, c *sql.Conn, g *gate, w *input, turn string) (bool, error) {
				return g.mayDispatch(ctx, c, *w, turn)
			},
			interrupt: func(w input, _, _ string) (inputLine, error) { return interruptLine(w.child, w.request, false) },
			stop: func(w input, p adapter.Checkpoint, session, turn string) (inputLine, bool, error) {
				cancel, ok := claude.StopFlags(p, session, turn)
				if !ok {
					return inputLine{}, false, nil
				}
				line, err := interruptLine(w.child, w.request, cancel)
				return line, true, err
			},
			refuse: func(id string, p permission) (inputLine, error) {
				return claudeLine(claude.RefuseLine(id, p.request, p.reason))
			},
		},
		"codex": {
			line: codex.LineVersion, text: codex.PromptText, decode: codex.DecodeRead, suspends: codex.Suspends, stderr: codex.Stderr, unready: codex.Unready,
			payload: codex.PayloadVersion, turnEnd: codex.TurnEnd, offered: true, view: &threadView, doing: codex.ActivityOf, recent: codex.Recent, modes: []string{codexFullAccess}, noAsk: codexFullAccess,
			first: "handshake", last: "thread", step: (*router).codexStep, assigns: true, receipt: codexReceipt,
			launch: func(r *router, ctx context.Context, i startIntent, _ registryScan, msg messaging, in startIn) (start, error) {
				return r.startCodex(ctx, i, msg, in)
			},
			dispatch: func(ctx context.Context, c *sql.Conn, _ *gate, w *input, turn string) (bool, error) {
				ok, err := takesNext(ctx, c, *w, turn)
				if err != nil || !ok {
					return false, err
				}
				return encodeHeld(ctx, c, w, turn)
			},
			turnsDown: func(ctx context.Context, db *sql.DB, w *input) (string, error) {
				_, _, reason, err := codexSkill(ctx, db, w)
				return reason, err
			},
			interrupt: codexInterrupt, inner: codex.OpenTurn, commands: codex.Commands,
			stop: func(w input, p adapter.Checkpoint, session, turn string) (inputLine, bool, error) {
				names, told := codex.OpenTurn(p.State, turn)
				line, err := codexInterrupt(w, session, names)
				return line, err == nil && told, nil // without a turn that can be named, just close the input
			},
			refuse: func(id string, p permission) (inputLine, error) {
				return codexLine(codex.RefuseLine(id, p.request, p.method))
			},
		},
	}
}
