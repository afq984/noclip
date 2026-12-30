package boxes

// The app's agent.resume: an ended agent's session in a new run.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// AgentResume is what the app asks: go on from the run it saw of an agent.
type AgentResume struct {
	Device, Key, Box, Agent, Run string
	AcceptIncompleteScan         bool
}

// Refusal is why a Resume saved nothing, as the app's error code. The same key
// may be sent again.
type Refusal string

func (r Refusal) Error() string { return "resume refused: " + string(r) }

// ResumeAgent saves a new run of an agent on the session its last ready one
// had, and starts its harness. The request carries no prompt, though a message
// kept for the agent goes in once the run is ready. A nil error means the run
// is saved, however it went. The same device and key give the same run again.
// ErrUnknown means the records couldn't say whether it is saved.
func (m *Manager) ResumeAgent(ctx context.Context, all Setup, q AgentResume) (string, error) {
	s, ok := all.For(q.Box)
	if !ok {
		return "", ErrNotOpen
	}
	ctx, done, err := m.startTurn(ctx, q.Box)
	if err != nil {
		return "", err
	}
	defer done()
	// The lookups don't stop with ctx: a run that is saved must be found. Start
	// and Resume share their keys.
	saved, err := scanStart(m.store.DB.QueryRowContext(context.WithoutCancel(ctx),
		selectStart+` WHERE box=? AND source=? AND request_key=?`, q.Box, q.Device, q.Key))
	switch {
	case err == nil && saved.Operation == "resume" && saved.Agent == q.Agent && saved.ExpectedJob == q.Run &&
		saved.AcceptIncompleteScan == q.AcceptIncompleteScan:
		return saved.Job, nil
	case err == nil:
		return "", ErrKeyReused
	case !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	a, err := readAgent(ctx, m.store, q.Box, q.Agent)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoAgent
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	switch {
	case !s.Unboxed && m.opened(q.Box) == nil:
		return "", ErrNotOpen
	case a.Driver.Run != q.Run:
		return "", AgentState("run_changed")
	case !startsIn(q.Box, a.Kind):
		return "", ErrNotOffered
	case !a.Driver.Resume:
		return "", AgentState(a.Driver.State)
	}
	if a.Driver.CutOff != "" {
		found, err := m.HasRecord(ctx, q.Box, q.Agent, q.Run)
		if err != nil {
			return "", err
		}
		if !found {
			return "", Refusal("record_missing")
		}
	}
	intent := startIntent{Source: q.Device, Key: q.Key, Kind: "agent", Agent: q.Agent, Operation: "resume",
		ExpectedJob: q.Run, AcceptIncompleteScan: q.AcceptIncompleteScan}
	var folder, mode string // the folder in full, which a.Cwd isn't
	var sent, ready bool
	var decoded []byte // what the last run's output left
	if err := m.store.DB.QueryRowContext(ctx, `SELECT d.harness,d.session,d.resume_job,coalesce(d.resume_turn,''),coalesce(s.folder,''),coalesce(s.mode,''),
		EXISTS (SELECT 1 FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
			JOIN box_starts o USING(box,instance,process)
			WHERE i.box=d.box AND o.agent=d.agent AND r.kind='message' AND i.outcome<>'notWritten'),
		coalesce(p.startup,'')='ready',p.adapter_state
		FROM box_drivers d JOIN `+starts+` s USING(box,job) LEFT JOIN box_processes p USING(box,instance,process)
		WHERE d.box=? AND d.agent=?`, q.Box, q.Agent).
		Scan(&intent.Harness, &intent.RequestedSession, &intent.OriginJob, &intent.OriginTurn, &folder, &mode,
			&sent, &ready, &decoded); err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	if !keepsTo(intent.Harness, mode) {
		return "", fmt.Errorf("%w: %q", Refusal(modeUnknown), mode)
	}
	// Claude Code saves a conversation from its first message on: before that,
	// there is none to resume. One that was sent may still not have been read.
	unsaved := !sent || !ready && claude.NoConversation(decoded, intent.RequestedSession)
	// The session belongs to the folder it ran in.
	in, err := m.hostStart(ctx, all, s, folder)
	if err != nil {
		return "", err
	}
	if s.Unboxed && in.folder != folder { // a link stands there now
		return "", &FolderError{Why: "missing", Folder: a.Cwd}
	}
	in.unsaved = unsaved
	if in.model, err = chosen(ctx, m.store.DB, q.Box, q.Agent, "model"); err == nil {
		in.effort, err = chosen(ctx, m.store.DB, q.Box, q.Agent, "effort")
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	open := m.opened(q.Box)
	if open == nil {
		return "", ErrNotOpen
	}
	switch {
	case s.Unboxed:
	case inFolder(folder, bindDir):
		// Of a bind mount that's been taken away, the folders above another can
		// still be there, with none of its files.
		if err = m.inBind(ctx, open, folder); errors.Is(err, errNotBound) {
			err = &FolderError{Why: "missing", Folder: folder}
		}
	default:
		_, err = open.look(ctx, folder)
	}
	if err != nil {
		return "", err
	}
	started, err := m.launch(ctx, open, intent, scanForStart, messaging{s.RunKey, s.DataHome}, in)
	return started.Run, refusedSession(err)
}

// HasRecord checks a stopped agent's actual session before offering Resume.
// A missing record must never silently turn a Resume into a fresh start.
func (m *Manager) HasRecord(ctx context.Context, box, agent, run string) (bool, error) {
	// A failed Resume may have no session of its own. Check the last
	// ready run, which still owns the conversation.
	var home, harness, session string
	err := m.store.DB.QueryRowContext(ctx, `SELECT b.home,d.harness,coalesce(s.session,'')
		FROM box_drivers d JOIN boxes b ON b.id=d.box JOIN box_starts s ON s.box=d.box AND s.job=d.resume_job
		WHERE d.box=? AND d.agent=? AND d.job=? AND d.disposition='ended'`, box, agent, run).Scan(&home, &harness, &session)
	if errors.Is(err, sql.ErrNoRows) {
		return false, AgentState("run_changed")
	}
	if err != nil || session == "" {
		return false, err
	}
	filed := map[string]ops.Func[string, bool]{"codex": codex.Filed, "agy": agy.Filed}
	if at, ok := filed[harness]; ok {
		found, err := at.At(ctx, m.place(box, home), session)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return found, err
	}
	if box == launch.HostID {
		view := codecs[harness].view
		if view == nil || view.find == nil {
			return false, nil
		}
		path, err := view.find(home, session)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil && info.Mode().IsRegular() && info.Size() > 0, err
	}
	if harness != "claude" {
		return false, nil
	}
	part, err := m.readSession(ctx, box, session, 0, 1)
	return part.Size > 0, err
}

// scanForStart looks whether a session that a start would open is open already.
func scanForStart(ctx context.Context, r *router) (holderReport, error) {
	report, err := scanRegistry(ctx, r)
	if err != nil {
		err = fmt.Errorf("%w: %w", Refusal("scan_failed"), err)
	}
	return report, err
}

// refusedSession is err in the words a refused resume or takeover is told in.
func refusedSession(err error) error {
	switch {
	case errors.Is(err, errSessionMove):
		err = AgentState("session_move")
	case errors.Is(err, errSessionHeld):
		err = Refusal("session_held")
	case errors.Is(err, errScanIncomplete):
		err = Refusal("scan_incomplete")
	}
	return err
}

// startTurn admits a start or resume in a box, one at a time: a repeat finds
// what the first one saved, and each agent ID is later than the last.
func (m *Manager) startTurn(ctx context.Context, box string) (context.Context, func(), error) {
	m.mu.Lock()
	if m.ctx.Err() != nil || m.store == nil { // too late to look the request up
		m.mu.Unlock()
		return nil, nil, ErrUnknown
	}
	m.actions.Add(1)
	m.mu.Unlock()
	lock, _ := m.naming.LoadOrStore(box, new(sync.Mutex))
	turn := lock.(*sync.Mutex)
	turn.Lock() // several resumes may wait, as after a crash
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	stop := context.AfterFunc(m.ctx, cancel)
	return ctx, func() {
		turn.Unlock()
		stop()
		cancel()
		m.actions.Done()
	}, nil
}

// opened is a box's router while it takes new work, or nil.
func (m *Manager) opened(box string) *router {
	m.mu.Lock()
	open := m.routers[box]
	m.mu.Unlock()
	if open == nil || !m.open(box) {
		return nil
	}
	return open
}
