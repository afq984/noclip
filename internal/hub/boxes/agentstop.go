package boxes

// The app's agent.stop, and the end of an agent that doesn't exit by itself.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"syscall"
	"time"
)

// AgentStop is what the app asks: stop the run it saw of an agent.
type AgentStop struct{ Device, Key, Box, Agent, Run string }

var ErrNoAgent = errors.New("the box has no such agent")

// AgentState refuses a request the agent's run can't take: run_changed, or the
// state the run is in.
type AgentState string

func (e AgentState) Error() string { return "the agent's run is " + string(e) }

// StopAgent saves that an agent's input is to be closed, which bars every later
// message, and closes it, after one interrupt if that can go now. A nil error
// means the stop is saved, not that the process has exited; the live loop ends
// one that doesn't. The same device and key give the same answer. ErrUnknown
// means the records couldn't say whether it is saved.
func (m *Manager) StopAgent(ctx context.Context, q AgentStop) error {
	m.mu.Lock()
	if m.ctx.Err() != nil || m.store == nil {
		m.mu.Unlock()
		return ErrUnknown
	}
	m.actions.Add(1)
	open := m.routers[q.Box]
	m.mu.Unlock()
	defer m.actions.Done()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defer context.AfterFunc(m.ctx, cancel)()
	// Stops have their own keys among a box's requests.
	ask := request{Source: q.Device, Key: "stop/" + q.Key, Kind: "stop"}
	// saved is the agent whose stop this key saved. It doesn't stop with ctx.
	saved := func() (agent string, err error) {
		err = m.store.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT s.agent FROM box_requests r
			JOIN box_starts s USING(box,job) WHERE r.box=? AND r.source=? AND r.request_key=?`,
			q.Box, ask.Source, ask.Key).Scan(&agent)
		return agent, err
	}
	switch agent, err := saved(); {
	case err == nil && agent == q.Agent:
		return nil
	case err == nil:
		return ErrKeyReused
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	// stoppable is the run as the app is told it, refused if it isn't q's or has
	// no input to close.
	stoppable := func() error {
		a, err := readAgent(context.WithoutCancel(ctx), m.store, q.Box, q.Agent)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNoAgent
		case err != nil:
			return err
		case open == nil:
			return ErrNotOpen
		case a.Driver.Run != q.Run:
			return AgentState("run_changed")
		case a.Driver.State != "live" && a.Driver.State != "initializing":
			return AgentState(a.Driver.State)
		}
		return nil
	}
	if err := stoppable(); err != nil {
		return err
	}
	k := child{startKey: startKey{Box: q.Box, Job: q.Run}}
	if err := m.store.DB.QueryRowContext(ctx, "SELECT instance,start_id,process FROM box_starts WHERE box=? AND job=?",
		q.Box, q.Run).Scan(&k.Instance, &k.ID, &k.Process); err != nil {
		return fmt.Errorf("%w: %w", ErrNotOpen, err)
	}
	_, err := open.stopInput(ctx, k, ask)
	m.Wake(q.Box) // the loop sends a close that is still owed
	if err == nil {
		return nil
	}
	// A close that failed stays owed, and a save can fail at its commit and
	// still be there.
	switch _, lookup := saved(); {
	case lookup == nil:
		log.Printf("box %s: agent %s: stop saved: %v", q.Box, q.Agent, err)
		return nil
	case !errors.Is(lookup, sql.ErrNoRows):
		return fmt.Errorf("%w: %w", ErrUnknown, errors.Join(err, lookup))
	}
	// Something overtook the request.
	if now := stoppable(); now != nil {
		return now
	}
	return fmt.Errorf("%w: %w", ErrNotOpen, err)
}

// stopGrace is how long a stopped agent has to exit by itself, and then to end
// on SIGTERM.
var stopGrace = 10 * time.Second

// stopping is when the loop next signals a stopped agent, and how often it has.
type stopping struct {
	next time.Time
	sent int
}

// end ends the process group of an agent the user stopped and that is still
// there: a closed input ends nothing that hangs. SIGTERM first, then SIGKILL
// until the box lets the process go. A new opening of the box starts over.
func (x *liveLoop) end(ctx context.Context, a *liveAgent) {
	s, ok := x.stops[a.Run]
	if !ok {
		x.stops[a.Run] = &stopping{next: time.Now().Add(stopGrace)}
		return
	}
	if time.Now().Before(s.next) {
		return
	}
	sig := syscall.SIGTERM
	if s.sent > 0 {
		sig = syscall.SIGKILL
	}
	call, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := x.client.Signal(call, a.Process, sig, true); err != nil && s.sent < 2 {
		log.Printf("box %s: agent %s: %v after its stop: %v", x.local.id, a.Agent, sig, err)
	}
	s.next, s.sent = time.Now().Add(stopGrace), s.sent+1
}
