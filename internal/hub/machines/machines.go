// Package machines maintains coordinator channels for discovered and configured profiles.
package machines

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transport"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"
)

type Profile struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Target string `json:"target"`
}
type Link interface {
	hub.Coordinator
	Close() error
}
type ListFunc func(context.Context) ([]Profile, error)
type ConnectFunc func(context.Context, Profile) (Link, error)
type Manager struct {
	State       *state.Registry
	List        ListFunc
	Configured  []Profile
	Connect     ConnectFunc
	OnReady     func(context.Context, string)
	AgentSocket func(context.Context, string, channel.Coordinator, coordapi.Hello) error
	AgentGone   func(context.Context, string, string)
	LinkLost    func(string)
	mu          sync.Mutex
	links       map[string]Link
	workers     map[string]context.CancelFunc
	wg          sync.WaitGroup
}

func New(st *state.Registry, list ListFunc, connect ConnectFunc) *Manager {
	return &Manager{State: st, List: list, Connect: connect, links: map[string]Link{}, workers: map[string]context.CancelFunc{}}
}
func (m *Manager) Get(id string) (hub.Coordinator, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.links[id]
	return c, ok
}

func (m *Manager) CheckScreen(ctx context.Context, ref hub.AgentRef, id string) {
	link, ok := m.Get(ref.M)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = link.Call(ctx, "agents.check_screen", coordapi.AgentScreenCheck{Terminal: ref.Term, ID: id}, nil)
}

func (m *Manager) ApprovalProcess(ctx context.Context, ref hub.AgentRef) (coordapi.AgentProcess, error) {
	link, ok := m.Get(ref.M)
	if !ok {
		return coordapi.AgentProcess{}, errors.New("machine is disconnected")
	}
	var process coordapi.AgentProcess
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := link.Call(ctx, "agents.process", coordapi.TerminalParams{Terminal: ref.Term}, &process)
	return process, err
}
func List(ctx context.Context) ([]Profile, error) {
	out, e := exec.CommandContext(ctx, "herdr", "machine", "list", "--json").Output()
	if e != nil {
		return nil, errors.New("machine discovery failed")
	}
	var raw []map[string]json.RawMessage
	if json.Unmarshal(out, &raw) != nil {
		var wrapper struct {
			Machines []map[string]json.RawMessage `json:"machines"`
		}
		if e = json.Unmarshal(out, &wrapper); e != nil {
			return nil, e
		}
		raw = wrapper.Machines
	}
	profiles := []Profile{}
	for _, r := range raw {
		read := func(keys ...string) string {
			for _, k := range keys {
				var s string
				if json.Unmarshal(r[k], &s) == nil && s != "" {
					return s
				}
			}
			return ""
		}
		id := read("id")
		if !hub.ValidMachineID(id) || id == "local" {
			log.Printf("skipping herdr machine with invalid ID %q", id)
			continue
		}
		target := read("target", "ssh_target", "ssh_host", "host", "name")
		if target == "" {
			continue
		}
		profiles = append(profiles, Profile{id, read("name", "label"), target})
	}
	return profiles, nil
}
func (m *Manager) Refresh(ctx context.Context) error {
	discovered, e := m.List(ctx)
	profiles := append([]Profile{{"local", "Local", ""}}, m.Configured...)
	if e == nil {
		profiles = append(profiles, discovered...)
	}
	present := map[string]bool{}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range profiles {
		if present[p.ID] {
			continue
		}
		present[p.ID] = true
		if _, ok := m.workers[p.ID]; !ok {
			worker, cancel := context.WithCancel(ctx)
			m.workers[p.ID] = cancel
			m.wg.Add(1)
			go m.run(worker, p)
		}
	}
	// A failed discovery keeps existing remote profiles: a transient CLI failure
	// must not close channels and abandon in-flight sends.
	if e == nil {
		for id, cancel := range m.workers {
			if !present[id] {
				cancel()
				delete(m.workers, id)
			}
		}
	}
	return e
}
func (m *Manager) Run(ctx context.Context) {
	m.Refresh(ctx)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			m.Close()
			return
		case <-ticker.C:
			m.Refresh(ctx)
		}
	}
}
func (m *Manager) Close() {
	m.mu.Lock()
	for _, cancel := range m.workers {
		cancel()
	}
	m.workers = map[string]context.CancelFunc{}
	m.mu.Unlock()
	m.wg.Wait()
}
func (m *Manager) run(ctx context.Context, p Profile) {
	defer m.wg.Done()
	delay := time.Second
	downSince := int64(0)
	for {
		if ctx.Err() != nil {
			return
		}
		m.State.Machine(hub.Machine{M: p.ID, Label: p.Name, State: "connecting"})
		c, e := m.Connect(ctx, p)
		incompatible := errors.Is(e, transport.ErrIncompatible)
		var hello coordapi.Hello
		if e == nil {
			e = transport.IncompatibleHello(c.Call(ctx, "hello", map[string]any{"protocols": []int{proto.Version}}, &hello))
			incompatible = errors.Is(e, transport.ErrIncompatible)
			if e == nil {
				if running, ok := hello.Herdr["running"].(bool); ok && !running {
					e = errors.New("herdr unavailable")
				} else if hello.Protocol != proto.Version || hello.Herdr["protocol"] != float64(22) {
					incompatible = true
					e = errors.New("incompatible coordinator or herdr protocol")
				}
			}
		}
		if e == nil {
			m.mu.Lock()
			m.links[p.ID] = c
			m.mu.Unlock()
			m.State.Machine(hub.Machine{M: p.ID, Label: p.Name, State: "up"})
			linkCtx, stopLink := context.WithCancel(ctx)
			var socketWorker sync.WaitGroup
			startAgentSocket := hello.AgentSock >= 1 && m.AgentSocket != nil
			stream, err := c.Watch(ctx, "agents.watch", map[string]any{})
			e = err
			if err == nil {
				for {
					raw, err := stream.Recv(ctx)
					if err != nil {
						e = err
						break
					}
					var event coordapi.AgentsEvent
					if json.Unmarshal(raw, &event) != nil {
						e = errors.New("invalid agent event")
						break
					}
					switch event.Type {
					case "snapshot":
						all := make([]hub.Agent, 0, len(event.Agents))
						for _, wire := range event.Agents {
							var a hub.Agent
							a, e = hub.AgentFromCoordinator(p.ID, wire)
							if e != nil {
								break
							}
							all = append(all, a)
						}
						if e != nil {
							break
						}
						before := m.State.All()
						e = m.State.Snapshot(ctx, p.ID, all)
						if e == nil && m.AgentGone != nil {
							present := map[string]bool{}
							for _, a := range all {
								present[a.Term] = true
							}
							for _, a := range before {
								if a.M == p.ID && !present[a.Term] {
									m.AgentGone(ctx, p.ID, a.Term)
								}
							}
						}
						if e == nil {
							m.State.RecheckMachine(p.ID)
							if startAgentSocket {
								// A reconnecting hook can use the transcript binding as
								// soon as the agent socket accepts its first connection.
								startAgentSocket = false
								socketWorker.Go(func() { m.serveAgentSocket(linkCtx, p.ID, c, hello) })
							}
							delay = time.Second
							downSince = 0
							if m.OnReady != nil {
								m.OnReady(ctx, p.ID)
							}
						}
					case "agent":
						if event.Agent == nil {
							e = errors.New("missing agent")
						} else {
							var a hub.Agent
							a, e = hub.AgentFromCoordinator(p.ID, *event.Agent)
							if e == nil {
								e = m.State.Observe(ctx, a)
							}
						}
					case "gone":
						if !hub.ValidTerminalID(event.Terminal) {
							e = errors.New("invalid terminal ID")
							break
						}
						e = m.State.Gone(ctx, p.ID, event.Terminal)
						if e == nil && m.AgentGone != nil {
							m.AgentGone(ctx, p.ID, event.Terminal)
						}
					default:
						e = errors.New("invalid agent event")
					}
					if e != nil {
						break
					}
				}
				stream.Close()
			}
			if ctx.Err() == nil {
				if downSince == 0 {
					downSince = time.Now().UnixMilli()
				}
				m.State.Machine(hub.Machine{M: p.ID, Label: p.Name, State: "down", Since: downSince, Error: "coordinator connection lost"})
				if m.LinkLost != nil {
					m.LinkLost(p.ID)
				}
			}
			stopLink()
			socketWorker.Wait()
		}
		m.mu.Lock()
		delete(m.links, p.ID)
		m.mu.Unlock()
		if c != nil {
			c.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if downSince == 0 {
			downSince = time.Now().UnixMilli()
		}
		status := "down"
		msg := "coordinator connection lost"
		if incompatible {
			status = "incompatible"
			msg = "protocol mismatch"
		}
		m.State.Machine(hub.Machine{M: p.ID, Label: p.Name, State: status, Since: downSince, Error: msg})
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(30*time.Second, delay*2)
	}
}

type transportLink struct{ *transport.Client }
type transportStream struct{ *transport.Stream }

func (s transportStream) Recv(ctx context.Context) (json.RawMessage, error) {
	f, e := s.Stream.Recv(ctx)
	if e != nil {
		return nil, e
	}
	if f.Error != nil {
		return nil, f.Error
	}
	if f.Done {
		return nil, io.EOF
	}
	if len(f.Data) == 0 {
		return f.Result, nil
	}
	return f.Data, nil
}
func (s transportStream) Close() { s.Cancel() }
func (c transportLink) Watch(ctx context.Context, method string, params any) (hub.Stream, error) {
	s, e := c.Open(ctx, method, params)
	if e != nil {
		return nil, e
	}
	return transportStream{s}, nil
}

// Connector boots the architecture-matched coordinator and negotiates the
// coordinator protocol.
func Connector(base transport.Config) ConnectFunc {
	return func(ctx context.Context, p Profile) (Link, error) {
		cfg := base
		cfg.Target = p.Target
		if p.ID == "local" {
			cfg.Prefix = []string{"sh", "-c"}
		} else if len(cfg.Prefix) == 0 {
			cfg.Prefix = []string{"ssh", p.Target}
		}
		c, _, e := transport.Connect(ctx, cfg)
		if e != nil {
			return nil, e
		}
		return transportLink{c}, nil
	}
}

// SafeStderr intentionally discards coordinator stderr. Even bounded forwarding
// could persist arbitrary transcript text; structured metadata is reported above.
type SafeStderr struct {
	mu    sync.Mutex
	bytes int
	lines int
	since time.Time
}

func (w *SafeStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.since) > time.Minute {
		w.lines = 0
		w.bytes = 0
		w.since = time.Now()
	}
	for _, c := range p {
		if c == '\n' {
			w.lines++
			w.bytes = 0
		} else if w.lines < 20 && w.bytes < 512 {
			w.bytes++
		}
	}
	return len(p), nil
}

type agentSocketLink struct {
	open  func(context.Context) (hub.Stream, error)
	write func(context.Context, agentwire.Relay) error
}

func (l agentSocketLink) AgentSocketEvents(ctx context.Context) (hub.Stream, error) {
	return l.open(ctx)
}

func (l agentSocketLink) WriteAgentFrame(ctx context.Context, frame agentwire.Relay) error {
	return l.write(ctx, frame)
}

func agentSocketCoordinator(link hub.Coordinator) channel.Coordinator {
	return agentSocketLink{
		open: func(ctx context.Context) (hub.Stream, error) { return link.Watch(ctx, "agentsock.serve", struct{}{}) },
		write: func(ctx context.Context, relay agentwire.Relay) error {
			if relay.File != nil {
				var response struct{ Path string }
				err := link.Call(ctx, "agentsock.files", relay.File, &response)
				relay.File.File.Path = response.Path
				return err
			}
			method := "agentsock.reply"
			if relay.ID == 0 {
				method = "agentsock.push"
			}
			return link.Call(ctx, method, relay, nil)
		},
	}
}

func (m *Manager) serveAgentSocket(ctx context.Context, machine string, link hub.Coordinator, hello coordapi.Hello) {
	delay := 100 * time.Millisecond
	socket := agentSocketCoordinator(link)
	for ctx.Err() == nil {
		start := time.Now()
		err := m.AgentSocket(ctx, machine, socket, hello)
		if ctx.Err() != nil {
			return
		}
		log.Printf("agent socket on %s exited: %v", machine, err)
		if time.Since(start) >= 30*time.Second {
			delay = 100 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(5*time.Second, delay*2)
	}
}
