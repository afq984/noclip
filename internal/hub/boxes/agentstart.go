package boxes

// The app's agent.start: a new agent in an open box.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/transcript"
)

// AgentStart is what the app asks for. An empty choice means the default.
type AgentStart struct {
	Device, Key, Box, Harness string
	Folder, Mode              string
	Model, Effort             string       // from the box's list for the harness
	Message                   StartMessage // zero for none
	Name                      string       // a label only; addresses and records use the ID

	asked *asked // for a start that an agent asked for
	// Session makes it go on with a conversation of this computer's that noclip
	// didn't start, on the host: Claude Code's ID of it, without a Folder or a
	// Message. Conversation finds its folder and title, and is asked only about
	// a start that isn't saved yet.
	Session              string
	AcceptIncompleteScan bool
	Conversation         func() (folder, title string, ok bool)
}

// StartMessage is a new agent's first message, with the rid a box.send of it
// would carry. Blocks is its payload.blocks as posted, or "": an agent's
// files.
type StartMessage struct{ RID, Text, Blocks string }

// Valid says whether the message has the form of a box.send, with at most limit
// bytes of text.
func (m StartMessage) Valid(limit int) bool {
	_, files := attached(m.blocks())
	return sendRID.MatchString(m.RID) && (m.Text != "" && m.Blocks == "" || files) && len(m.Text) <= limit &&
		utf8.ValidString(m.Text) && !strings.ContainsFunc(m.Text, control)
}

// blocks is Blocks as a box.send has them.
func (m StartMessage) blocks() []promptBlock {
	if m.Blocks == "" {
		return nil
	}
	return []promptBlock{{Kind: "blocks", Data: []byte(m.Blocks)}}
}

// A repeat of a key is the same request only with the same rid, text and files:
// the hub has the message under that rid alone, and an app left waiting under another
// would take it for lost and send it again. A valid rid has a fixed length, and
// no text has the NUL before the files.
func (m StartMessage) digest() string {
	if m == (StartMessage{}) {
		return ""
	}
	said := m.RID + m.Text
	if m.Blocks != "" {
		said += "\x00" + m.Blocks
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(said)))
}

// StartedAgent is a saved start: the agent and its first run.
type StartedAgent struct{ Agent, Run string }

var (
	ErrNotOpen    = errors.New("the box takes no new work now")
	ErrNotOffered = errors.New("the box doesn't offer that harness, mode, model or effort")
	ErrFolder     = errors.New("the folder is outside what a box mounts")
	ErrUnknown    = errors.New("whether the agent is saved is unknown")
	// ErrNoConversation: this computer has no conversation to go on with.
	ErrNoConversation = errors.New("no such conversation")
)

// Taken is why a conversation can't be taken over: an agent has it.
type Taken struct{ Box, Agent string }

func (t Taken) Error() string { return "the session is agent " + t.Agent + "'s" }

// HostConversations is, as SQL from FROM on, the host's drivers that have a
// conversation whose file history.Computer lists. One that failed to take a session over before it
// was ready doesn't have it: it can be taken over again.
const HostConversations = `FROM box_drivers d JOIN ` + starts + ` s USING(box,job)
	LEFT JOIN box_processes p USING(box,instance,process)
	WHERE d.box='` + launch.HostID + `' AND d.harness IN ('claude','codex','agy') AND d.session<>''
	AND NOT (s.operation='attach' AND d.disposition='ended' AND coalesce(p.startup,'')<>'ready')`

// ClaudeModes are what a Claude Code agent can be started in, the default first.
var ClaudeModes = []string{claude.ModeNoAsk}

// starterFolder, under a box's home, is where the app offers to start its
// first agent.
const starterFolder = "work"

// StartAgent saves a new agent and starts its harness. A nil error means the
// start is saved, however it went: the agent's driver says that. The same device
// and key give the same agent again. ErrUnknown means the records couldn't say
// whether it is saved, and only then may it be. ctx must outlive the app's
// connection, as a start cut off part way closes the box until it is reached
// again.
func (m *Manager) StartAgent(ctx context.Context, all Setup, q AgentStart) (StartedAgent, error) {
	var none StartedAgent
	s, ok := all.For(q.Box)
	if !ok {
		return none, ErrNotOpen
	}
	bound := !s.Unboxed && inFolder(q.Folder, bindDir)
	if !s.Unboxed && q.Folder != "" && !bound && !mounted(s.Home, q.Folder) {
		return none, ErrFolder
	}
	if q.Session != "" && q.Harness != "claude" { // whose conversations alone can be taken over
		return none, ErrNotOffered
	}
	ctx, done, err := m.startTurn(ctx, q.Box)
	if err != nil {
		return none, err
	}
	defer done()

	intent := startIntent{Source: q.Device, Key: q.Key, Kind: "agent", Harness: q.Harness, Operation: "create",
		Requested: startChoices{q.Folder, q.Mode, q.Model, q.Effort}, Message: q.Message.digest(), Name: q.Name}
	if q.Session != "" {
		intent.Operation, intent.RequestedSession, intent.AcceptIncompleteScan = "attach", q.Session, q.AcceptIncompleteScan
	}
	// The lookups don't stop with ctx: an agent that is saved must be found.
	saved, err := scanStart(m.store.DB.QueryRowContext(context.WithoutCancel(ctx),
		selectStart+` WHERE box=? AND source=? AND request_key=?`, q.Box, q.Device, q.Key))
	if err == nil {
		if q.Session != "" && q.Name == "" {
			intent.Name = saved.Name // the conversation's title, as it was then
		}
		if intent.Agent = saved.Agent; saved.startIntent != intent {
			return none, ErrKeyReused
		}
		return StartedAgent{saved.Agent, saved.Job}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return none, fmt.Errorf("%w: %w", ErrUnknown, err)
	}

	r := records{m.store}
	folder := q.Folder
	if q.Session != "" {
		if folder, intent.Name, err = m.takeOver(ctx, q); err != nil {
			return none, err
		}
	}
	in, err := m.hostStart(ctx, all, s, folder)
	if err != nil {
		return none, err
	}
	// The session belongs to the folder it ran in.
	if q.Session != "" && in.folder != folder {
		return none, &FolderError{Why: "missing", Folder: homeShort(folder, homesOf(s.Home)...)}
	}
	open := m.opened(q.Box)
	if open == nil {
		return none, ErrNotOpen
	}
	b, err := r.load(ctx, q.Box)
	if err != nil {
		return none, err
	}
	settings, err := r.settings(ctx, b.ID, b.Launch)
	if err != nil {
		return none, err
	}
	h := report(q.Harness)
	if !h.allows(b.ID) || !slices.Contains(settings.Harnesses, q.Harness) ||
		q.Mode != "" && !slices.Contains(h.Modes, q.Mode) {
		return none, ErrNotOffered
	}
	if q.Harness == "agy" && (q.Model != "" || q.Effort != "") && !agy.ValidModel(q.Model, q.Effort) {
		return none, ErrNotOffered
	}
	// What an agent passes on of its own needn't be in the list, as "opusplan".
	// An explicit effort is always validated, even when the model is inherited or omitted.
	if passed := q.asked != nil && q.asked.Model == "" && q.asked.Effort == ""; !passed && (q.Model != "" || q.Effort != "") {
		// On harnesses without a "default" model entry (AsSet: Codex, Antigravity),
		// "default" is the hub's sentinel for omitted model, not a model name.
		if h.AsSet && q.Model == "default" {
			return none, ErrNotOffered
		}
		list, err := r.offered(ctx, q.Harness)
		if err != nil {
			return none, err
		}
		// The harness judges a model that the user picked and the list lacks: it may take it all
		// the same. What an agent names goes there only while there's no list, as after an update.
		// Harnesses that compose model and effort into one identifier (setModel, i.e. Antigravity)
		// require a saved list to validate an explicit effort.
		_, listed := listedModel(list, q.Model)
		judges := h.Models && q.Model != "" && (codecs[q.Harness].setModel == nil || q.Effort == "") &&
			(q.asked == nil && !listed || q.asked != nil && len(list) == 0)
		if !judges && !(AgentModels{Models: list, Value: "default"}).offers(q.Model, q.Effort) {
			return none, ErrNotOffered
		}
	}
	// The app offers starterFolder where no agent has run, so nobody has made it
	// yet. Of any other folder, the box says whether it's there.
	switch {
	case bound:
		err = m.inBind(ctx, open, q.Folder)
	case !s.Unboxed && q.Folder != "" && q.Folder != starterFolder:
		_, err = open.look(ctx, inHome(open.home, q.Folder))
	}
	if err != nil {
		return none, err
	}
	var files *Attachments
	if ids, ok := attached(q.Message.blocks()); ok {
		if m.files == nil || !h.Files {
			return none, ErrNotOffered
		}
		var uploads []transcript.File
		err = m.store.Tx(ctx, func(c *sql.Conn) error {
			if err := paired(ctx, c, q.Device); err != nil {
				return err
			}
			var used bool
			if err := c.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM box_sends WHERE device_id=? AND rid=?)", q.Device, q.Message.RID).Scan(&used); err != nil {
				return err
			}
			if used {
				return ErrKeyReused
			}
			var reason string
			var err error
			uploads, reason, err = m.files.uploads(ctx, c, q.Device, ids)
			if err == nil && reason != "" {
				return Refusal(reason)
			}
			return err
		})
		if err != nil {
			return none, err
		}
		var reason string
		files, reason, err = m.files.give(ctx, open, uploads)
		if err != nil && q.Box != launch.HostID && open.ctx.Err() == nil {
			// The app retries an unanswered start under the same key.
			return none, fmt.Errorf("%w: %w", ErrUnknown, err)
		}
		if err != nil {
			return none, fmt.Errorf("%w: %w", ErrNotOpen, err)
		}
		if reason != "" {
			return none, Refusal(reason)
		}
	}
	var newest string
	if err := m.store.DB.QueryRowContext(ctx, "SELECT coalesce(max(agent),'') FROM box_drivers WHERE box=?",
		b.ID).Scan(&newest); err != nil {
		return none, err
	}
	intent.Agent = agentID(newest, time.Now())
	in.first, in.files, in.asked = q.Message, files, q.asked
	// If it can't be made, the start fails.
	if !s.Unboxed && q.asked == nil && q.Folder == starterFolder && s.MakeWork != nil {
		if err := s.MakeWork(b.ID); err != nil {
			log.Printf("box %s: ~/%s: %v", b.ID, starterFolder, err)
		}
	}
	if q.Session == "" {
		return m.launch(ctx, open, intent, nil, messaging{s.RunKey, s.DataHome}, in)
	}
	started, err := m.launch(ctx, open, intent, scanForStart, messaging{s.RunKey, s.DataHome}, in)
	return started, refusedSession(err)
}

// takeOver is the folder and name of an agent that goes on with q's
// conversation, when it may.
func (m *Manager) takeOver(ctx context.Context, q AgentStart) (folder, name string, err error) {
	var agent string
	err = m.store.DB.QueryRowContext(ctx, "SELECT d.agent "+HostConversations+" AND (d.harness,d.session)=(?,?) ORDER BY d.agent DESC LIMIT 1",
		q.Harness, q.Session).Scan(&agent)
	switch {
	case err == nil:
		return "", "", Taken{q.Box, agent}
	case !errors.Is(err, sql.ErrNoRows):
		return "", "", fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	folder, title, ok := q.Conversation()
	if !ok || !filepath.IsAbs(folder) {
		return "", "", ErrNoConversation
	}
	if name = q.Name; name == "" {
		if title = transcript.Chars(title, 40); agentwire.ValidName(title) {
			name = title
		}
	}
	return folder, name, nil
}

// hostStart checks the folder a host agent is to start in, and starts the host
// if it takes no work. A box needs neither.
func (m *Manager) hostStart(ctx context.Context, all, s Setup, folder string) (in startIn, err error) {
	if !s.Unboxed {
		return in, nil
	}
	// The folder is checked here, and the agent starts where its links lead now.
	if in.folder, err = (records{m.store}).hostFolder(ctx, s, folder); err != nil {
		return in, err
	}
	in.env = s.Env
	if !m.open(launch.HostID) {
		// Another call may have opened it since.
		if err := m.startHost(ctx, all); err != nil && !m.open(launch.HostID) {
			return in, fmt.Errorf("%w: %w", ErrNotOpen, err)
		}
	}
	return in, nil
}

// launch saves a start and sends it to the open box. A nil error means it is
// saved, however it went.
func (m *Manager) launch(ctx context.Context, open *router, intent startIntent, scan registryScan, msg messaging, in startIn) (StartedAgent, error) {
	var none StartedAgent
	id := open.local.id
	launch := codecs[intent.Harness].launch
	if launch == nil {
		return none, ErrNotOffered
	}
	got, err := launch(open, ctx, intent, scan, msg, in)
	if got.Outcome == "" {
		// A save can fail at its commit and still be there. Only what the
		// records don't have is answered as not started.
		var lookup error
		switch got, lookup = (records{m.store}).savedStart(context.WithoutCancel(ctx), id, intent); {
		case errors.Is(lookup, sql.ErrNoRows) && errors.Is(err, ErrKeyReused): // the message's rid
			return none, ErrKeyReused
		case errors.Is(lookup, sql.ErrNoRows) && errors.Is(err, ErrCallerGone):
			return none, ErrCallerGone
		case errors.Is(lookup, sql.ErrNoRows):
			return none, fmt.Errorf("%w: %w", ErrNotOpen, err)
		case lookup != nil:
			return none, fmt.Errorf("%w: %w", ErrUnknown, errors.Join(err, lookup))
		}
	}
	if err != nil {
		log.Printf("box %s: agent %s: %v", id, got.Agent, err)
	}
	m.Wake(id) // the loop sends the first step
	return StartedAgent{got.Agent, got.Job}, nil
}

// mounted reports whether every box has the folder: under its home, which
// appears where the user's is, under /tmp or a system folder. A relative one is
// under the home. A box's bind mounts are inBind's.
func mounted(home, folder string) bool {
	if !path.IsAbs(folder) {
		folder = path.Join(home, folder)
	}
	return folder == "/" || slices.ContainsFunc(append([]string{home, "/tmp"}, launch.SystemFolders...), func(root string) bool {
		return folder == root || strings.HasPrefix(folder, root+"/")
	})
}

// ValidFolder says whether text can name the folder of a start, whatever the box has. A bind mount's
// folder has the budget of the same one on the host.
func ValidFolder(folder string) bool {
	odd := func(part string) bool { return part == "" || part == "." || part == ".." }
	wire, _ := json.Marshal(strings.TrimPrefix(folder, launch.BindDir))
	return folder == "/" || len(wire)-2 <= 256 && !strings.ContainsFunc(folder, unicode.IsControl) &&
		!slices.ContainsFunc(strings.Split(strings.TrimPrefix(folder, "/"), "/"), odd)
}

// agentID begins with the time of creation, and after the newest one's even if
// the clock has gone back, so IDs sort oldest first.
func agentID(newest string, now time.Time) string {
	ms := now.UnixMilli()
	var last int64
	if _, err := fmt.Sscanf(newest, "a-%12x-", &last); err == nil {
		ms = max(ms, last+1)
	}
	return hub.ID(fmt.Sprintf("a-%012x-", ms), 8)
}
