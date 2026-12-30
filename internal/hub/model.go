// Package hub defines the phone-facing model and coordinator connection interfaces.
// Coordinator wire types live exclusively in internal/coordapi; these views add
// hub identity/episodes and project coordinator values for the phone.
package hub

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
)

// SendLimits apply to the first message as well as later sends.
type SendLimits struct{ TextBytes, PerAgent int }

func DefaultSendLimits() SendLimits { return SendLimits{TextBytes: 16384, PerAgent: 8} }

type Stream interface {
	Recv(context.Context) (json.RawMessage, error)
	Close()
}
type Coordinator interface {
	Call(context.Context, string, any, any) error
	Watch(context.Context, string, any) (Stream, error)
}
type Coordinators interface {
	Get(string) (Coordinator, bool)
}
type Conv struct {
	Key      string `json:"key"`
	Liveness string `json:"liveness,omitempty"`
}
type AskHold struct {
	Until int64 `json:"until"`
}
type ApprovalSettings struct {
	ProcessUnavailable bool `json:"processUnavailable,omitempty"`
	Hold               bool `json:"hold"`
	DefaultHold        bool `json:"defaultHold,omitempty"`
	Overridden         bool `json:"overridden,omitempty"`
}

func (a ApprovalSettings) WithDefault(hold bool) ApprovalSettings {
	a.DefaultHold = hold
	if !a.Overridden && !a.ProcessUnavailable {
		a.Hold = hold
	}
	return a
}

type ApprovalDefault struct {
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	Hold            bool   `json:"hold"`
	HoldShowsDialog bool   `json:"holdShowsDialog"`
}
type Capabilities struct {
	Hold            bool `json:"hold"`
	TypedAnswers    bool `json:"typedAnswers"`
	HoldShowsDialog bool `json:"holdShowsDialog"`
}

type Harness struct {
	Name            string
	Caps            Capabilities
	HoldUnavailable string
	Allow, Deny     string
	permissionTool  string
}

var harnesses = []struct {
	kind string
	Harness
}{
	{"claude", Harness{
		Name: "Claude", Caps: Capabilities{Hold: true, TypedAnswers: true, HoldShowsDialog: true},
		Allow: "Yes", Deny: "No",
	}},
	{"codex", Harness{
		Name: "Codex", Caps: Capabilities{Hold: true, TypedAnswers: true},
		Allow: "Approve once", Deny: "Reject", permissionTool: "exec",
	}},
	{"agy", Harness{Name: "Antigravity", HoldUnavailable: "agy_approvals", Allow: "Yes", Deny: "No"}},
}

func HarnessFor(kind string) Harness {
	for _, h := range harnesses {
		if h.kind == kind {
			return h.Harness
		}
	}
	return Harness{Name: "Agent", HoldUnavailable: "unsupported", Allow: "Yes", Deny: "No"}
}

func ApprovalDefaults(choices map[string]bool) []ApprovalDefault {
	defaults := []ApprovalDefault{}
	for _, h := range harnesses {
		if h.Caps.Hold {
			hold, explicit := choices[h.kind]
			if !explicit {
				hold = h.Caps.HoldShowsDialog
			}
			defaults = append(defaults, ApprovalDefault{h.kind, h.Name, hold, h.Caps.HoldShowsDialog})
		}
	}
	return defaults
}

func (h Harness) PermissionBadge(tool *agentwire.Tool) string {
	if h.permissionTool == "" {
		return ""
	}
	name := h.permissionTool
	if tool != nil && tool.Kind == "codex_patch" {
		name = "apply_patch"
	}
	return h.Name + " · " + name
}

type Dialog struct {
	ApprovalMatch *coordapi.ApprovalMatch `json:"-"`
	Lines         int                     `json:"lines,omitempty"`
	Source        string                  `json:"source,omitempty"`
	InputSHA      string                  `json:"inputSha,omitempty"`
	Prev          string                  `json:"prev,omitempty"`
	FallbackCause string                  `json:"fallbackCause,omitempty"`
	State         string                  `json:"state,omitempty"`
	Tool          *agentwire.Tool         `json:"tool,omitempty"`
	Input         json.RawMessage         `json:"input,omitempty"`
	More          bool                    `json:"more,omitempty"`
	Questions     []agentwire.Question    `json:"questions,omitempty"`
	Hold          *AskHold                `json:"hold,omitempty"`
	HookOnly      bool                    `json:"-"`
	ID            string                  `json:"id,omitempty"`
	Hash          string                  `json:"hash"`
	Exact         string                  `json:"exact"`
	Kind          string                  `json:"kind"`
	Badge         string                  `json:"badge,omitempty"`
	Parsed        bool                    `json:"parsed"`
	Title         string                  `json:"title"`
	Subject       string                  `json:"subject,omitempty"`
	Question      string                  `json:"question,omitempty"`
	Options       []Option                `json:"options"`
	FooterKeys    []string                `json:"footerKeys,omitempty"`
	Multi         *[2]int                 `json:"multi,omitempty"`
	CallID        string                  `json:"callId,omitempty"`
	OpenedAt      int64                   `json:"openedAt,omitempty"`
	AsOf          int64                   `json:"asOf,omitempty"`
}
type Option struct {
	ScreenRole string `json:"-"`
	Reason     bool   `json:"reason,omitempty"`
	Clipped    bool   `json:"clipped,omitempty"`
	Hint       string `json:"hint,omitempty"`
	N          string `json:"n"`
	Key        string `json:"key,omitempty"`
	Label      string `json:"label"`
	Role       string `json:"role"`
	Def        bool   `json:"def,omitempty"`
	NeedsText  bool   `json:"needsText,omitempty"`
}
type Answered struct {
	Elsewhere bool   `json:"elsewhere,omitempty"`
	Typed     bool   `json:"typed,omitempty"`
	Dialog    string `json:"dialog"`
	By        string `json:"by"`
	Label     string `json:"label"`
	At        int64  `json:"at"`
}
type AgentRef struct {
	M    string `json:"m"`
	Term string `json:"term"`
}
type Managed struct {
	By   *AgentRef `json:"by,omitempty"`
	Away bool      `json:"away,omitempty"`
}

func (a Agent) Quiet() bool {
	return a.Managed != nil && !a.Managed.Away
}

type ChatView struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Since    int64  `json:"since,omitempty"`
	IdleWake bool   `json:"idleWake"`
	Unread   int    `json:"unread,omitempty"`
}
type ChatQuestion struct {
	Msg  string `json:"msg"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

// BoxRef names a box's agent. Its M is "box:" + Box and its Term is Agent.
type BoxRef struct {
	Box   string `json:"box"`
	Agent string `json:"agent"`
}

// Driver is the latest attempt to run a box's agent (docs/design/api.md §2.9).
type Driver struct {
	State  string `json:"state"`
	Run    string `json:"run"`
	Reason string `json:"reason,omitempty"`
	Resume bool   `json:"resume,omitempty"`
	// StartedAt is when the hub accepted the start or Resume that made Run, in
	// ms. Left out for a run from before the hub saved it.
	StartedAt int64 `json:"startedAt,omitempty"`
	// UserStopped says that the user's Stop, of the agent or of its box, ended
	// this run, or the one whose outcome still reads "unknown" after a Resume.
	UserStopped bool `json:"userStopped,omitempty"`
	// CutOff describes an automatic stop. Never use the diagnostic as a status or notification.
	CutOff          string        `json:"cutOff,omitempty"`
	BadLine         *BadLine      `json:"badLine,omitempty"`
	ClosedQuestions []BoxQuestion `json:"closedQuestions,omitempty"`
	CheckingResume  bool          `json:"checkingResume,omitempty"`
	MissingRecord   bool          `json:"missingRecord,omitempty"`
	// Error is the harness's last lines from a start that failed: its words, to show as text only.
	// Where noclip knows the reason, Error is noclip's sentence and Original the harness's lines.
	Error    string `json:"error,omitempty"`
	Original string `json:"original,omitempty"`
}

type BadLine struct {
	Bytes  int    `json:"bytes"`
	Kind   string `json:"kind"`
	Prefix string `json:"prefix"`
	More   bool   `json:"more,omitempty"`
}

// Ended reports whether the run is over: nothing about it changes before the next one.
func (d *Driver) Ended() bool { return d != nil && (d.State == "stopped" || d.State == "failed") }

type Agent struct {
	Process coordapi.AgentProcess `json:"-"`
	Box     *BoxRef               `json:"box,omitempty"`
	Driver  *Driver               `json:"driver,omitempty"`
	// SessionID is what the harness's Terminal command takes in the folder Cwd, once
	// something was said to the agent.
	SessionID string `json:"sessionId,omitempty"`
	// Session is the same of a Claude Code agent: an app from before SessionID gives
	// claude --resume for any that has it.
	Session string `json:"session,omitempty"`
	// Removed says that the user removed an ended agent from the list. The app shows it in History.
	Removed bool `json:"removed,omitempty"`
	// StartedBy is the agent in the same box that started this one; empty means the user.
	StartedBy string `json:"startedBy,omitempty"`
	// Hub times in milliseconds of the latest and first consecutive login rejections.
	LoginRejectedAt    int64  `json:"loginRejectedAt,omitempty"`
	LoginRejectedSince int64  `json:"loginRejectedSince,omitempty"`
	Outcome            string `json:"outcome,omitempty"` // "unknown": the turn has no result
	Turn               string `json:"turn,omitempty"`    // a box agent's open turn, the hub's own handle
	// TurnAlone says that the open turn takes no message, as while Codex compacts: each waits for its end.
	TurnAlone bool `json:"turnAlone,omitempty"`
	// A box agent's open questions, oldest first, and how many more are open than are shown.
	Questions     []BoxQuestion `json:"questions,omitempty"`
	MoreQuestions int           `json:"moreQuestions,omitempty"`
	// Mode is "plan" while a box agent is in its harness's plan mode, and else empty.
	Mode string `json:"mode,omitempty"`
	// Model is the name of the model that a box agent uses, and Effort its level, if
	// the model has any. Both are the harness's words, and empty when it hasn't said.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// NextModel is what the user picked for the agent's next turn, where its harness changes
	// neither before that; nil if nothing waits.
	NextModel *ModelUse `json:"nextModel,omitempty"`
	// Background is a box agent's work beside its main turn; nil when none is known.
	Background *BoxBackground `json:"background,omitempty"`
	// Context is how full a box agent's context is; nil when its harness hasn't said.
	Context *Context `json:"context,omitempty"`
	// Elsewhere says that another program has a live host agent's session, or wrote in it.
	Elsewhere *BoxElsewhere `json:"elsewhere,omitempty"`
	// Left is what ended runs of a host agent left running; empty once all that
	// was told of has ended, nil where there was nothing or the hub can't tell.
	Left *LeftRunning `json:"left,omitempty"`

	ScreenCheck   string           `json:"-"`
	ScreenClear   bool             `json:"-"`
	Approvals     ApprovalSettings `json:"approvals"`
	AgentName     string           `json:"-"`
	PaneLabel     string           `json:"-"`
	Pane          string           `json:"-"`
	Managed       *Managed         `json:"managed,omitempty"`
	Answered      *Answered        `json:"answered,omitempty"`
	M             string           `json:"m"`
	Term          string           `json:"term"`
	Kind          string           `json:"kind"`
	HarnessName   string           `json:"harnessName"`
	Capabilities  Capabilities     `json:"capabilities"`
	AgyMode       string           `json:"agyMode,omitempty"`
	CodexMode     string           `json:"codexMode,omitempty"`
	Name          string           `json:"name"`
	Renamed       Renamed          `json:"renamed,omitzero"` // a box's or host's agent whose name was given since its start
	Label         string           `json:"label,omitempty"`
	Title         string           `json:"title,omitempty"`
	Cwd           string           `json:"cwd,omitempty"`
	Status        string           `json:"status"`
	StateSeq      int64            `json:"stateSeq"`
	CompletionSeq int64            `json:"completionSeq"`
	Since         int64            `json:"since,omitempty"` // left out when unknown, as asOf is
	TurnStartedAt int64            `json:"turnStartedAt,omitempty"`
	SettledAt     int64            `json:"settledAt,omitempty"`
	Conv          *Conv            `json:"conv,omitempty"`
	Transcript    bool             `json:"transcript"`
	Chat          *ChatView        `json:"chat,omitempty"`
	ChatQuestion  *ChatQuestion    `json:"chatQuestion,omitempty"`
	UnreadChat    int              `json:"unreadChat,omitempty"`
	ChatLine      string           `json:"-"`
	Ask           *Dialog          `json:"ask,omitempty"`
	Line2         json.RawMessage  `json:"line2,omitempty"`
	Queued        int              `json:"queued"`
	Stale         bool             `json:"stale"`
	AsOf          int64            `json:"asOf,omitempty"`
}

// Renamed says who gave an agent its name since it started, "user" or "agent",
// and Was is the name it would have without, or "".
type Renamed struct {
	By  string `json:"by"`
	Was string `json:"was"`
}

// BoxBackground is the work that still runs beside or after an agent's main turn,
// and the subagents that the turn waits for.
type BoxBackground struct {
	Agents   int       `json:"agents,omitempty"`
	Commands int       `json:"commands,omitempty"`
	Tasks    []BoxTask `json:"tasks,omitempty"` // in the order they came, as many as fit
	// The turn waits for a subagent, too, that had no room and isn't counted.
	Unlisted bool `json:"unlisted,omitempty"`
}

// BoxTask is one of them. ID is the harness's, the words the model's.
type BoxTask struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`           // "agent" or "command"
	Type        string `json:"type,omitempty"` // of a subagent, as "Explore"
	Description string `json:"description,omitempty"`
	StartedAt   int64  `json:"startedAt,omitempty"` // 0 when unknown
	Call        string `json:"call,omitempty"`      // the tool use that started a subagent the turn waits for
}

// Context is in tokens. At Limit the harness compacts by itself, or as near to that as it says.
type Context struct {
	Used  int64 `json:"used"`
	Limit int64 `json:"limit"`
}

// BoxElsewhere is another program in the session of a host agent, which gets no
// message while that is open or written (api.md §2.9). It's for the app only: no
// agent is told of it. When it's gone, the agent doesn't know what was said there:
// written, until a Resume, or both, for good, as the agent went on meanwhile.
type BoxElsewhere struct {
	State    string `json:"state"`              // "open", "written" or "both"
	Both     bool   `json:"both,omitempty"`     // while open: what is said there won't reach the agent
	Said     string `json:"said,omitempty"`     // with both: names what was said
	Terminal bool   `json:"terminal,omitempty"` // by its own word
	Since    int64  `json:"since,omitempty"`    // when the hub saw it come, or go
	PID      int    `json:"pid,omitempty"`      // while open
}

// LeftRunning is the commands that ended runs of an agent left running, the
// oldest first, and how many more there are than are listed.
type LeftRunning struct {
	Commands []LeftCommand `json:"commands"`
	More     int           `json:"more,omitempty"`
}

// LeftCommand is one of them. Run, PID and Start name it to agent.endLeft.
// Since is when it started, in Unix milliseconds. Command may hold secrets.
type LeftCommand struct {
	Run     string `json:"run"`
	PID     int    `json:"pid"`
	Start   uint64 `json:"start"`
	Since   int64  `json:"since"`
	Command string `json:"command"`
	Folder  string `json:"folder,omitempty"` // where it runs, if the box says
}

// BoxQuestion is one thing a box agent asks. ID is the hub's, the words the harness's.
type BoxQuestion struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind,omitempty"` // "ask" is answered, "plan" approved; what has none can't be
	Since     int64          `json:"since"`
	Parts     []QuestionPart `json:"parts"`
	Clipped   bool           `json:"clipped,omitempty"`
	MoreParts int            `json:"moreParts,omitempty"` // of its questions, left out to fit
}

// QuestionPart is one question of those asked together.
type QuestionPart struct {
	Header   string           `json:"header,omitempty"`
	Question string           `json:"question"`
	Multiple bool             `json:"multiple,omitempty"`
	Options  []QuestionChoice `json:"options,omitempty"`
}

// QuestionChoice is one of the answers a question offers.
type QuestionChoice struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Deletion names what may remain after a failed box.delete.
type Deletion struct {
	Why  string   `json:"why"`
	Left []string `json:"left"`
}

// Box is a box as the app is told it (docs/design/api.md §2.9).
type Box struct {
	FilesIn   bool     `json:"filesIn,omitempty"` // the running box accepts uploads
	Box       string   `json:"box"`
	Label     string   `json:"label"`
	Harnesses []string `json:"harnesses"`
	Phase     string   `json:"phase"`
	Router    string   `json:"router,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Agent     string   `json:"agent,omitempty"` // whom the reason is about
	Why       string   `json:"why,omitempty"`   // the launcher's error, of start_failed
	Created   int64    `json:"-"`               // boxes are listed in this order
	Kind      string   `json:"kind,omitempty"`  // "host" for the host, absent on boxes
	// ModelsOf is what a new agent of a harness can be started with here, as the
	// harness said it last. One that never has isn't in it.
	ModelsOf map[string][]ModelChoice `json:"modelsOf,omitempty"`
	// Models are Claude Code's of these, for an app from before ModelsOf.
	Models   []ModelChoice `json:"models,omitempty"`
	Deletion *Deletion     `json:"deletion,omitempty"`
	// LoginCopied is when the box last got a copy of a harness's login again,
	// in Unix milliseconds.
	LoginCopied map[string]int64 `json:"loginCopied,omitempty"`
	// BindMounts are a box's bind-mounted folders: empty with none, and nil,
	// left out, of what can't have any.
	BindMounts []BindMount `json:"bindMounts,omitzero"`
	// AddedHarnesses were given to the box, and it has them only from its next start on.
	AddedHarnesses []string `json:"addedHarnesses,omitempty"`
	// NoLogin says of a harness that was added why its login didn't come with the box's first start
	// with it (boxes.LoginNone and so on).
	NoLogin map[string]string `json:"noLogin,omitempty"`
}

// BindMount is one folder of the host that a box has bind-mounted, or is to
// have (docs/design/api.md §2.9).
type BindMount struct {
	Path string `json:"path"` // with the home as ~
	// At is the folder in the box, for an agent's start and as its cwd has it.
	At    string `json:"at"`
	Write bool   `json:"write,omitempty"`
	// State is "" for one that is as listed, or that a stopped box has listed.
	// A running box has "next": from its next start; "removed": until then;
	// "out": left out of this start, for Why; "unknown": the hub can't tell.
	State string   `json:"state,omitempty"`
	Why   string   `json:"why,omitempty"`
	Keys  []string `json:"keys,omitempty"`
}

// ModelUse is a model that an agent is to use, in its harness's words, and its level of effort,
// if it has any.
type ModelUse struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// ModelChoice is a model that a harness offers, in its words. Value is what to ask
// for it with.
type ModelChoice struct {
	Value       string   `json:"value"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
	// DefaultEffort is the one that goes with the model where none is picked. Without it the
	// harness settles that.
	DefaultEffort string `json:"defaultEffort,omitempty"`
}

type Machine struct {
	M     string `json:"m"`
	Label string `json:"label"`
	State string `json:"state"`
	Since int64  `json:"since,omitempty"`
	Error string `json:"error,omitempty"`
}
type Frame struct {
	Rev         int64             `json:"-"`
	Terminal    string            `json:"terminal,omitempty"`
	Hash        string            `json:"hash"`
	Stable      string            `json:"stable"`
	DialogExact string            `json:"dialogExact"`
	Scrolled    bool              `json:"scrolled"`
	At          int64             `json:"at"`
	Styles      json.RawMessage   `json:"styles"`
	Lines       []json.RawMessage `json:"lines"`
	RowHashes   []string          `json:"rowHashes"`
}

func ID(prefix string, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("random source unavailable")
	}
	return prefix + lower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}
