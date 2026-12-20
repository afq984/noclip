package machines

import (
	"bytes"
	"context"
	"errors"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/proto"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoverySkipsInvalidMachineIDs(t *testing.T) {
	dir := t.TempDir()
	const script = `#!/bin/sh
printf '%s\n' '[{"id":"0123456789abcdef0123456789abcdef","label":"Build","target":"ssh-alias"},{"id":"site:sandbox","target":"bad"},{"id":"site/sandbox","target":"bad"},{"id":"bad\nID","target":"bad"},{"id":"local","target":"bad"}]'
`
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var logged bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(old)
	got, err := List(t.Context())
	want := []Profile{{"0123456789abcdef0123456789abcdef", "Build", "ssh-alias"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("discovered %v, %v", got, err)
	}
	if lines := strings.Split(strings.TrimSpace(logged.String()), "\n"); len(lines) != 4 {
		t.Fatalf("expected one log line per invalid entry, got %q", logged.String())
	}
}

type fakeLink struct {
	*hubtest.Fake
	stream *hubtest.Stream
}

func (f fakeLink) Close() error { f.stream.Close(); return nil }
func TestDiscoveryReconnectAndFreshSnapshot(t *testing.T) {
	db := hubtest.StoreWithBoxes(t)
	st := state.New(db)
	var connects atomic.Int32
	var mu sync.Mutex
	var streams []*hubtest.Stream
	list := func(context.Context) ([]Profile, error) { return []Profile{{"remote-id", "Devbox", "ssh-alias"}}, nil }
	connect := func(ctx context.Context, p Profile) (Link, error) {
		connects.Add(1)
		stream := hubtest.NewStream()
		fake := &hubtest.Fake{Up: true, Handler: func(_ context.Context, m string, _ any, out any) error {
			return hubtest.Put(out, map[string]any{"protocol": proto.Version, "herdr": map[string]int{"protocol": 22}})
		}, WatchHandler: func(context.Context, string, any) (hub.Stream, error) { return stream, nil }}
		mu.Lock()
		streams = append(streams, stream)
		mu.Unlock()
		stream.Push(map[string]any{"type": "snapshot", "agents": []any{map[string]any{"terminal": "t1", "agent": "claude", "status": "idle", "conv": map[string]string{"key": "claude/session"}}}})
		return fakeLink{fake, stream}, nil
	}
	m := New(st, list, connect)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if e := m.Refresh(ctx); e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	deadline := time.Now().Add(4 * time.Second)
	for (!st.Ready("local") || !st.Ready("remote-id")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !st.Ready("local") || !st.Ready("remote-id") {
		t.Fatal("missing Local or remote snapshot")
	}
	if _, ok := m.Get("remote-id"); !ok {
		t.Fatal("remote not connected")
	}
	mu.Lock()
	for _, s := range streams {
		s.Close()
	}
	mu.Unlock()
	for connects.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if connects.Load() < 4 {
		t.Fatal("coordinators did not reconnect")
	}
	m.List = func(context.Context) ([]Profile, error) { return nil, errors.New("temporary failure") }
	if e := m.Refresh(ctx); e == nil {
		t.Fatal("lost discovery error")
	}
	m.mu.Lock()
	workers := len(m.workers)
	m.mu.Unlock()
	if workers != 2 {
		t.Fatal("discovery failure removed profiles")
	}
}

func TestInvalidTerminalRejectsCoordinatorEvent(t *testing.T) {
	for _, event := range []coordapi.AgentsEvent{
		{Type: "snapshot", Agents: []coordapi.CAgent{{Terminal: "valid"}, {Terminal: "pane/terminal"}}},
		{Type: "agent", Agent: &coordapi.CAgent{Terminal: "pane/terminal"}},
		{Type: "gone", Terminal: "pane/terminal"},
	} {
		t.Run(event.Type, func(t *testing.T) {
			registry := state.New(hubtest.StoreWithBoxes(t))
			stream := hubtest.NewStream()
			stream.Push(event)
			fake := &hubtest.Fake{
				Handler: func(_ context.Context, _ string, _ any, out any) error {
					return hubtest.Put(out, coordapi.Hello{Protocol: proto.Version, Herdr: map[string]any{"protocol": 22}})
				},
				WatchHandler: func(context.Context, string, any) (hub.Stream, error) { return stream, nil },
			}
			manager := New(registry, func(context.Context) ([]Profile, error) { return nil, nil },
				func(context.Context, Profile) (Link, error) { return fakeLink{fake, stream}, nil })
			lost := make(chan struct{}, 1)
			manager.LinkLost = func(string) {
				select {
				case lost <- struct{}{}:
				default:
				}
			}
			if err := manager.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			select {
			case <-lost:
			case <-time.After(3 * time.Second):
				t.Fatal("invalid event did not close the coordinator link")
			}
			if agents := registry.All(); len(agents) != 0 || registry.Ready("local") {
				t.Fatalf("invalid event reached the registry: %+v", agents)
			}
		})
	}
}

func TestConfiguredProfilesMergeWithDiscovery(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "discovered"
		if fail {
			name = "discovery failed"
		}
		t.Run(name, func(t *testing.T) {
			registry := state.New(hubtest.StoreWithBoxes(t))
			configured := []Profile{
				{ID: "shared", Name: "Configured name", Target: "configured-target"},
				{ID: "configured", Name: "Configured only", Target: "configured-only"},
			}
			discovered := []Profile{
				{ID: "shared", Name: "Discovery name", Target: "discovered-target"},
				{ID: "discovered", Name: "Discovery only", Target: "discovered-only"},
			}
			var discoveryErr error
			want := map[string]Profile{
				"local":      {ID: "local", Name: "Local"},
				"shared":     configured[0],
				"configured": configured[1],
			}
			if fail {
				discoveryErr = errors.New("failed discovery")
			} else {
				want["discovered"] = discovered[1]
			}

			connecting := make(chan Profile, 4)
			ready := make(chan string, 4)
			manager := New(registry, func(context.Context) ([]Profile, error) {
				return discovered, discoveryErr
			}, func(_ context.Context, p Profile) (Link, error) {
				stream := hubtest.NewStream()
				fake := &hubtest.Fake{
					Handler: func(_ context.Context, _ string, _ any, out any) error {
						return hubtest.Put(out, coordapi.Hello{Protocol: proto.Version, Herdr: map[string]any{"protocol": 22}})
					},
					WatchHandler: func(context.Context, string, any) (hub.Stream, error) { return stream, nil },
				}
				stream.Push(coordapi.AgentsEvent{Type: "snapshot"})
				connecting <- p
				return fakeLink{fake, stream}, nil
			})
			manager.Configured = configured
			manager.OnReady = func(_ context.Context, id string) { ready <- id }
			if err := manager.Refresh(t.Context()); !errors.Is(err, discoveryErr) {
				t.Fatalf("discovery error: %v", err)
			}
			defer manager.Close()
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			got := make(map[string]Profile)
			for range want {
				select {
				case id := <-ready:
					if !registry.Ready(id) {
						t.Fatalf("machine %q did not finish connecting", id)
					}
				case <-deadline.C:
					t.Fatal("expected machines did not connect")
				}
				p := <-connecting
				got[p.ID] = p
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("connected profiles: %+v, want %+v", got, want)
			}
			manager.mu.Lock()
			n := len(manager.workers)
			manager.mu.Unlock()
			if n != len(want) {
				t.Fatalf("started %d workers for %d profiles", n, len(want))
			}
		})
	}
}

func TestStderrNeverForwardsSecrets(t *testing.T) {
	w := &SafeStderr{}
	p := []byte("transcript must not be logged\n")
	for i := 0; i < 100; i++ {
		if n, e := w.Write(p); e != nil || n != len(p) {
			t.Fatal(n, e)
		}
	}
	if w.bytes > 512 {
		t.Fatal("unbounded line")
	}
}

func TestAgentSocketRestartsOnSameLink(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var starts []time.Time
	m := &Manager{AgentSocket: func(_ context.Context, machine string, link channel.Coordinator, _ coordapi.Hello) error {
		if machine != "local" {
			t.Fatal(machine)
		}
		starts = append(starts, time.Now())
		if len(starts) == 3 {
			cancel()
		}
		return errors.New("stream closed")
	}}
	defer cancel()
	m.serveAgentSocket(ctx, "local", nil, coordapi.Hello{})
	if len(starts) != 3 || starts[1].Sub(starts[0]) < 90*time.Millisecond || starts[2].Sub(starts[1]) < 190*time.Millisecond {
		t.Fatal(starts)
	}
}

func TestAgentSocketStartsOnEveryCapableMachine(t *testing.T) {
	ctx := t.Context()
	registry := state.New(hubtest.StoreWithBoxes(t))
	ready := make(chan struct {
		machine string
		hello   coordapi.Hello
	}, 2)
	list := func(context.Context) ([]Profile, error) {
		return []Profile{{ID: "remote", Target: "remote"}}, nil
	}
	connect := func(_ context.Context, p Profile) (Link, error) {
		stream := hubtest.NewStream()
		info := coordapi.Hello{Protocol: proto.Version, AgentSock: 1, Herdr: map[string]any{"protocol": 22}}
		if p.ID == "remote" {
			info.AgentSock, info.Launcher = 2, "/agent-bin/noclip"
		}
		fake := &hubtest.Fake{
			Up: true,
			Handler: func(_ context.Context, _ string, _ any, out any) error {
				return hubtest.Put(out, info)
			},
			WatchHandler: func(context.Context, string, any) (hub.Stream, error) { return stream, nil },
		}
		stream.Push(map[string]any{"type": "snapshot", "agents": []any{}})
		return fakeLink{fake, stream}, nil
	}
	m := New(registry, list, connect)
	m.AgentSocket = func(ctx context.Context, machine string, _ channel.Coordinator, info coordapi.Hello) error {
		ready <- struct {
			machine string
			hello   coordapi.Hello
		}{machine, info}
		<-ctx.Done()
		return ctx.Err()
	}
	if err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	hellos := make(map[string]coordapi.Hello)
	for range 2 {
		select {
		case r := <-ready:
			hellos[r.machine] = r.hello
		case <-timer.C:
			t.Fatal("agent socket did not start on both machines")
		}
	}
	if hellos["local"].AgentSock != 1 || hellos["remote"].AgentSock != 2 || hellos["remote"].Launcher != "/agent-bin/noclip" {
		t.Fatal(hellos)
	}
}

func TestAgentSocketCoordinatorHasOnlySocketOperations(t *testing.T) {
	socket := agentSocketCoordinator(nil)
	typ := reflect.TypeOf(socket)
	if typ.NumMethod() != 2 {
		t.Fatal(typ)
	}
	for _, name := range []string{"AgentSocketEvents", "WriteAgentFrame"} {
		if _, ok := typ.MethodByName(name); !ok {
			t.Fatal(name)
		}
	}
}

// A coordinator from before protocol 3 either refuses the hub's hello or
// answers with protocol 2. Either way the machine is incompatible and is never
// marked up, so no agent event or upload reaches it.
func TestOlderCoordinatorIsIncompatibleBeforeUp(t *testing.T) {
	older := map[string]func(out any) error{
		"refuses hello": func(any) error {
			return &proto.Error{Code: "incompatible_protocol", Message: "requires protocol 2"}
		},
		"answers protocol 2": func(out any) error {
			return hubtest.Put(out, coordapi.Hello{Protocol: 2, Herdr: map[string]any{"protocol": 22}})
		},
	}
	for name, hello := range older {
		t.Run(name, func(t *testing.T) {
			registry := state.New(hubtest.StoreWithBoxes(t))
			var watched atomic.Bool
			// The manager calls hello on its own goroutine; the offers are
			// checked here.
			offers := make(chan any, 16)
			manager := New(registry, func(context.Context) ([]Profile, error) { return nil, nil },
				func(context.Context, Profile) (Link, error) {
					stream := hubtest.NewStream()
					fake := &hubtest.Fake{
						Handler: func(_ context.Context, method string, params any, out any) error {
							if method != "hello" {
								t.Errorf("unexpected call %s", method)
							}
							select {
							case offers <- params:
							default:
							}
							return hello(out)
						},
						WatchHandler: func(context.Context, string, any) (hub.Stream, error) {
							watched.Store(true)
							return stream, nil
						},
					}
					return fakeLink{fake, stream}, nil
				})
			if err := manager.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			deadline := time.Now().Add(3 * time.Second)
			for {
				var got hub.Machine
				for _, m := range registry.Machines() {
					if m.M == "local" {
						got = m
					}
				}
				if got.State == "incompatible" {
					if got.Error != "protocol mismatch" {
						t.Fatal(got)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("machine state %+v", got)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if watched.Load() || registry.Ready("local") {
				t.Fatal("an incompatible coordinator was marked up")
			}
			select {
			case params := <-offers:
				if offered := params.(map[string]any)["protocols"]; !reflect.DeepEqual(offered, []int{proto.Version}) {
					t.Fatalf("hub offered %v", offered)
				}
			default:
				t.Fatal("hub sent no hello")
			}
		})
	}
}
