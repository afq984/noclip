package boxes

// The app's agent.start: a new agent in an open box.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// AgentStart is what the app asks for. An empty choice means the default.
type AgentStart struct {
	Device, Key, Box, Harness string
	Folder, Mode, Model       string
	Name                      string // a label only; addresses and records use the ID
}

// StartedAgent is a saved start: the agent and its first run.
type StartedAgent struct{ Agent, Run string }

var (
	ErrNotOpen    = errors.New("the box takes no new work now")
	ErrNotOffered = errors.New("the box doesn't offer that harness, mode or model")
	ErrFolder     = errors.New("the folder is outside what a box mounts")
	ErrUnknown    = errors.New("whether the agent is saved is unknown")
)

// ClaudeModes and ClaudeModels are what a Claude Code agent can be started
// with, the default first.
var ClaudeModes, ClaudeModels = []string{claude.ModeNoAsk}, []string{"default"}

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
	if !s.Unboxed && q.Folder != "" && !mounted(s.Home, q.Folder) {
		return none, ErrFolder
	}
	m.mu.Lock()
	if m.ctx.Err() != nil || m.store == nil { // too late to look the request up
		m.mu.Unlock()
		return none, ErrUnknown
	}
	m.actions.Add(1)
	m.mu.Unlock()
	defer m.actions.Done()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defer context.AfterFunc(m.ctx, cancel)()
	// One at a time in a box: a repeat finds what the first one saved, and each
	// ID is later than the last.
	lock, _ := m.naming.LoadOrStore(q.Box, new(sync.Mutex))
	turn := lock.(*sync.Mutex)
	turn.Lock()
	defer turn.Unlock()

	intent := startIntent{Source: q.Device, Key: q.Key, Kind: "agent", Harness: q.Harness, Operation: "create",
		Requested: startChoices{q.Folder, q.Mode, q.Model}, Name: q.Name}
	// The lookups don't stop with ctx: an agent that is saved must be found.
	saved, err := scanStart(m.store.DB.QueryRowContext(context.WithoutCancel(ctx),
		selectStart+` WHERE box=? AND source=? AND request_key=?`, q.Box, q.Device, q.Key))
	if err == nil {
		if intent.Agent = saved.Agent; saved.startIntent != intent {
			return none, ErrKeyReused
		}
		return StartedAgent{saved.Agent, saved.Job}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return none, fmt.Errorf("%w: %w", ErrUnknown, err)
	}

	r := records{m.store}
	// On the host the folder is checked here, and the agent starts where its
	// links lead now.
	var in startIn
	if s.Unboxed {
		if in.folder, err = r.hostFolder(ctx, s, q.Folder); err != nil {
			return none, err
		}
		in.env = s.Env
		if !m.open(q.Box) {
			m.startHost(ctx, all)
		}
	}
	m.mu.Lock()
	open := m.routers[q.Box]
	m.mu.Unlock()
	if open == nil || !m.open(q.Box) {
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
	if q.Harness != "claude" || !slices.Contains(settings.Harnesses, q.Harness) ||
		q.Mode != "" && !slices.Contains(ClaudeModes, q.Mode) || q.Model != "" && !slices.Contains(ClaudeModels, q.Model) {
		return none, ErrNotOffered
	}
	var newest string
	if err := m.store.DB.QueryRowContext(ctx, "SELECT coalesce(max(agent),'') FROM box_drivers WHERE box=?",
		b.ID).Scan(&newest); err != nil {
		return none, err
	}
	intent.Agent = agentID(newest, time.Now())
	got, err := open.startClaude(ctx, intent, nil, messaging{s.RunKey, s.DataHome}, in)
	if got.Outcome == "" {
		// A save can fail at its commit and still be there. Only what the
		// records don't have is answered as not started.
		var lookup error
		switch got, lookup = r.savedStart(context.WithoutCancel(ctx), b.ID, intent); {
		case errors.Is(lookup, sql.ErrNoRows):
			return none, fmt.Errorf("%w: %w", ErrNotOpen, err)
		case lookup != nil:
			return none, fmt.Errorf("%w: %w", ErrUnknown, errors.Join(err, lookup))
		}
	}
	if err != nil {
		log.Printf("box %s: agent %s: %v", b.ID, got.Agent, err)
	}
	m.Wake(b.ID) // the loop sends Initialize
	return StartedAgent{got.Agent, got.Job}, nil
}

// mounted reports whether a box has the folder: under its home, which appears
// where the user's is, under /tmp or a system folder. A relative one is under
// the home.
func mounted(home, folder string) bool {
	if !path.IsAbs(folder) {
		folder = path.Join(home, folder)
	}
	return folder == "/" || slices.ContainsFunc(append([]string{home, "/tmp"}, launch.SystemFolders...), func(root string) bool {
		return folder == root || strings.HasPrefix(folder, root+"/")
	})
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
