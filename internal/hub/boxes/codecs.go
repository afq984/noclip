package boxes

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// codec is how the hub registers and runs the agents of a harness.
type codec struct {
	harness  Harness             // app-facing metadata and capabilities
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
	offered          bool
	needsSessionScan bool   // attach/resume scans live processes for held sessions
	legacyStartRow   bool   // start details live in legacy box_starts columns instead of agent_starts
	inheritsEffort   bool   // same-harness agent starts inherit the starter's chosen effort with its model
	initOnAdmission  bool   // box recovery sends Initialize before opening the box
	first, last      string // startup steps, the same for a single step
	step             func(*router, context.Context, child, string) (input, error)
	match            func(context.Context, *sql.Conn, child, event) (string, error) // require a reply to a saved input
	offsetRefusal    bool                                                           // a server request ID can be reused
	earlyRefusal     bool                                                           // requests may precede even the handshake reply
	assigns          bool                                                           // the harness assigns the session
	receipt          func(adapter.Observation) []byte                               // the harness can open a turn at a receipt
	opens            bool                                                           // the write of a prompt opens its turn: nothing that comes says so
	// commands returns what an agent takes that has listed none; nil: nothing.
	commands func() []adapter.SlashCommand
	// saveCommands stores a harness's command list update inside the event transaction;
	// nil stores into the default agent_commands table.
	saveCommands func(ctx context.Context, c *sql.Conn, k child, payload []byte) error
	// commandsTable is a harness-specific table read before agent_commands by AgentCommands;
	// empty reads agent_commands alone.
	commandsTable string
	// askModels describes how AskModels probes the harness for its model list;
	// nil means the harness has no proactive model discovery probe.
	askModels *question
	view      *viewHooks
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

	initLine         func(id string) (inputLine, error)
	promptLine       func(id string, blocks []promptBlock) (inputLine, error)
	acceptOlderLines bool // held messages may already contain a complete line from an earlier hub
	tracksContext    bool
	onIdle           func(*liveLoop, *liveAgent)
	linkPrompt       func(*liveLoop, context.Context, *liveAgent)
	liveEligibility  func(*liveLoop, string) eligibility
	undoOpening      func(context.Context, *sql.Conn, input) (bool, error)
	steers           func([]byte) bool
	rehold           func(input) (inputLine, error)
	settleSteer      func(context.Context, *sql.Conn, child, uint64) error

	cancelByResult    bool // an interrupt's outcome comes with the turn result
	dropsEmptySession bool // a new session needs a turn before it can be resumed
	onPromptResult    func(context.Context, *sql.Conn, child, []byte) error
	beforeDispatch    func(*router, context.Context, *gate, input)

	unsaved    func(state []byte, session string) bool
	encodeHeld func(id, text string) (inputLine, error) // nil stores plain text until dispatch
	endedTurns func(context.Context, *sql.Conn, child, []event) (map[string]bool, error)
	onRelease  func(records, context.Context, string, string, string, ops.Runner) error

	readAsked           func([]byte) adapter.Asked
	answerLine          func(asked adapter.Asked, id, request string, with adapter.Answer) (inputLine, error)
	singleCancelPerTurn bool // a second cancel could end the following turn
	// Immediate model and context controls, and commands that affect model settings.
	modelLine  func(id, kind, to string) (inputLine, error)
	namedModel func(text string) string
	clears     func(command string) bool

	// setModel sends a separate request before the next prompt (tellModel).
	// The restart policy applies independently of how a choice is delivered.
	forgetsModelOnRestart, forgetsEffortOnRestart bool
	setModel                                      func(id, session string, use modelUse) (inputLine, error)
	// validModel reports whether an explicit model and effort choice can be encoded; nil: no extra check.
	validModel func(model, effort string) bool
	// loginRefused reads in the session's file whether a result means that its login was refused.
	// nil: decode tells.
	loginRefused func(ctx context.Context, place ops.Place, session string, result []byte) (bool, error)
}

// codecForLine identifies the encoder of a saved input. Held forms may have no codec.
func codecForLine(version string) codec {
	for _, c := range codecs {
		if c.line == version {
			return c
		}
	}
	return codec{}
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
var (
	codecs              map[string]codec
	inInitOnAdmission   string
	inContext           string
	inSingleCancel      string
	inCancelByResult    string
	inReceipt           string
	inDropsEmptySession string
)

// sqlHarnesses builds a SQL "IN (...)" list for every registered harness matching match.
func sqlHarnesses(match func(codec) bool) string {
	return sqlCodecValues(match, func(c codec) string { return c.harness.Kind })
}

// sqlLines matches saved input versions for the selected codecs.
func sqlLines(match func(codec) bool) string {
	return sqlCodecValues(match, func(c codec) string { return c.line })
}

func sqlCodecValues(match func(codec) bool, value func(codec) string) string {
	var b strings.Builder
	b.WriteString("IN (")
	n := 0
	for _, h := range harnesses {
		c := codecs[h.Kind]
		if !match(c) {
			continue
		}
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('\'')
		b.WriteString(strings.ReplaceAll(value(c), "'", "''"))
		b.WriteByte('\'')
		n++
	}
	b.WriteByte(')')
	return b.String()
}

func validHarnessKind(kind string) bool {
	if len(kind) == 0 || kind[0] < 'a' || kind[0] > 'z' {
		return false
	}
	for i := 1; i < len(kind); i++ {
		c := kind[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func validSQLTable(name string) bool {
	if len(name) == 0 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func register(all ...codec) {
	lines := make(map[string]bool, len(all))
	for _, c := range all {
		if c.line == "" || lines[c.line] {
			panic("boxes: empty or duplicate line version for " + c.harness.Kind)
		}
		if c.receipt != nil && c.endedTurns == nil {
			panic("boxes: missing receipt history for " + c.harness.Kind)
		}
		if c.steers != nil && (c.rehold == nil || c.settleSteer == nil) {
			panic("boxes: incomplete steering hooks for " + c.harness.Kind)
		}
		if c.cancelByResult && c.interrupt == nil {
			panic("boxes: result cancellation without interrupt for " + c.harness.Kind)
		}
		lines[c.line] = true
	}
	codecs = make(map[string]codec, len(all))
	harnesses = make([]Harness, 0, len(all))
	for _, c := range all {
		kind := c.harness.Kind
		if !validHarnessKind(kind) {
			panic("boxes: invalid harness kind " + kind)
		}
		if c.commandsTable != "" && !validSQLTable(c.commandsTable) {
			panic("boxes: invalid commands table " + c.commandsTable)
		}
		if _, dup := codecs[kind]; dup {
			panic("boxes: duplicate harness registration " + kind)
		}
		codecs[kind] = c
		harnesses = append(harnesses, c.harness)
	}
	inSingleCancel = sqlHarnesses(func(c codec) bool { return c.singleCancelPerTurn })
	inRuns = sqlHarnesses(func(codec) bool { return true })
	inContext = sqlHarnesses(func(c codec) bool { return c.tracksContext })
	inInitOnAdmission = sqlHarnesses(func(c codec) bool { return c.initOnAdmission })
	inCancelByResult = sqlLines(func(c codec) bool { return c.cancelByResult })
	inReceipt = sqlHarnesses(func(c codec) bool { return c.receipt != nil })
	inDropsEmptySession = sqlHarnesses(func(c codec) bool { return c.dropsEmptySession })
	turnOpened = turnOpenedSQL()
	keptThread = keptThreadSQL()
	// Both send queries embed the receipts, which include cancellation.
	cancelled = cancelledSQL()
	sentReceipts = sentReceiptsSQL()
	sendStates = sendStatesSQL()
	openSends = openSendsSQL()
	receiptStatus = receiptStatusSQL()
	HostConversations = hostConversationsSQL()
	agentInput = agentInputSQL()
	selectInput = selectInputSQL()
	agentBinding = agentBindingSQL()
	agentCommandsQuery = agentCommandsSQL()
}

func init() {
	register(claudeCodec(), codexCodec(), agyCodec())
}
