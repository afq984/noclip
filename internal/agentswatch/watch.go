// Package agentswatch enriches herdr status events without polling unviewed screens.
package agentswatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/redact"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"sort"
	"time"
)

type Service struct {
	Client   herdrsock.Client
	Resolver conv.Resolver
	Checks   <-chan coordapi.AgentScreenCheck
	Boot     string
}

func (s Service) Process(ctx context.Context, kind, pane string) *coordapi.AgentProcess {
	if s.Boot == "" || (kind != "claude" && kind != "codex") {
		return nil
	}
	procs, err := s.Client.ProcessInfo(ctx, pane)
	if err != nil {
		return nil
	}
	pid, start, err := agentsock.ForegroundProcess(kind, procs)
	process := coordapi.AgentProcess{Boot: s.Boot, PID: pid, Start: start}
	if err != nil || !process.Valid() {
		return nil
	}
	return &process
}

type notice struct {
	pane       string
	generation int
	err        error
}
type sub struct {
	stop       context.CancelFunc
	generation int
}
type tracked struct {
	agent       coordapi.CAgent
	herdrStatus string
	check       string
	loc         conv.Located
	follow      conv.Follower
	pending     map[string]bool
	call, text  string
	callID      string
	wire        string
}

func (s Service) Watch(ctx context.Context, send func(any) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inbox := make(chan notice, 128)
	generation := 0
	subscribe := func(types []map[string]any, pane string) (sub, error) {
		child, stop := context.WithCancel(ctx)
		dec, close, e := s.Client.Subscribe(child, types)
		if e != nil {
			stop()
			return sub{}, e
		}
		generation++
		g := generation
		go func() {
			defer close()
			for {
				var raw json.RawMessage
				e := dec.Decode(&raw)
				select {
				case inbox <- notice{pane, g, e}:
				case <-child.Done():
					return
				}
				if e != nil {
					return
				}
			}
		}()
		return sub{stop, g}, nil
	}
	_, e := subscribe([]map[string]any{{"type": "pane.created"}, {"type": "pane.closed"}, {"type": "pane.moved"}, {"type": "pane.updated"}, {"type": "pane.agent_detected"}}, "")
	if e != nil {
		return e
	}
	subs := map[string]sub{}
	state := map[string]*tracked{}
	refresh := func(initial bool, forcePane string) error {
		panes, e := s.Client.PaneList(ctx)
		if e != nil {
			return e
		}
		byPane := map[string]herdrsock.PaneInfo{}
		for _, p := range panes {
			byPane[p.ID] = p
			if _, ok := subs[p.ID]; !ok {
				v, e := subscribe([]map[string]any{{"type": "pane.agent_status_changed", "pane_id": p.ID}}, p.ID)
				if e != nil {
					var api *proto.Error
					if errors.As(e, &api) && api.Code == "pane_not_found" {
						continue
					}
					return e
				}
				subs[p.ID] = v
			}
		}
		for id, v := range subs {
			if _, ok := byPane[id]; !ok {
				v.stop()
				delete(subs, id)
			}
		}
		agents, e := s.Client.AgentList(ctx)
		if e != nil {
			return e
		}
		seen := map[string]bool{}
		for _, a := range agents {
			// A named pane can remain in agent.list after the agent exits.
			if a.Agent == "" {
				continue
			}
			seen[a.Terminal] = true
			old := state[a.Terminal]
			fresh := old == nil
			if fresh {
				old = &tracked{}
				state[a.Terminal] = old
			}
			changed := fresh || old.agent.Agent != a.Agent || old.herdrStatus != a.Status || old.agent.StateSeq != a.StateSeq || old.agent.Pane != a.Pane || forcePane == a.Pane
			old.herdrStatus = a.Status
			p := byPane[a.Pane]
			title := a.StrippedTitle
			if title == "" {
				title = a.Title
			}
			label := p.Label
			if label == "" {
				label = a.Name
			}
			cwd := a.ForegroundCWD
			if cwd == "" {
				cwd = a.CWD
			}
			old.agent = coordapi.CAgent{Process: old.agent.Process, AgentName: redact.Text(a.Name), PaneLabel: redact.Text(p.Label), Terminal: a.Terminal, Pane: a.Pane, Agent: a.Agent, Status: a.Status, StateSeq: a.StateSeq, CompletionSeq: a.CompletionSeq, Ready: a.Ready, Scrolled: p.Scroll.Offset > 0, Title: redact.Text(title), Label: redact.Text(label), CWD: redact.Text(cwd), Conv: old.agent.Conv, AgyMode: old.agent.AgyMode, CodexMode: old.agent.CodexMode, Line2: old.agent.Line2, Dialog: old.agent.Dialog}
			if changed {
				s.discover(ctx, old)
				s.metadata(ctx, old)
			}
			if changed || old.check != "" {
				s.readDialog(ctx, old, true)
			}
			if old.agent.Status != "blocked" {
				old.agent.Dialog = nil
			}
		}
		for term := range state {
			if !seen[term] {
				delete(state, term)
				if !initial {
					if e := send(coordapi.AgentsEvent{Type: "gone", Terminal: term}); e != nil {
						return e
					}
				}
			}
		}
		return nil
	}
	publish := func() error {
		terms := make([]string, 0, len(state))
		for k := range state {
			terms = append(terms, k)
		}
		sort.Strings(terms)
		for _, term := range terms {
			v := state[term]
			wire, _ := json.Marshal(v.agent)
			if string(wire) != v.wire {
				copy := v.agent
				if e := send(coordapi.AgentsEvent{Type: "agent", Agent: &copy}); e != nil {
					return e
				}
				v.wire = string(wire)
			}
			if v.agent.ScreenClear {
				v.check = ""
			}
		}
		return nil
	}
	if e = refresh(true, ""); e != nil {
		return e
	}
	agents := make([]coordapi.CAgent, 0, len(state))
	for _, v := range state {
		agents = append(agents, v.agent)
		b, _ := json.Marshal(v.agent)
		v.wire = string(b)
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].Terminal < agents[j].Terminal })
	// A snapshot is always an array, including when empty.
	if e = send(struct {
		Type   string            `json:"type"`
		Agents []coordapi.CAgent `json:"agents"`
	}{"snapshot", agents}); e != nil {
		return e
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	seconds := 0
	checks := s.Checks
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case check, ok := <-checks:
			if !ok {
				checks = nil
				continue
			}
			if v := state[check.Terminal]; v != nil {
				v.check = check.ID
				s.readDialog(ctx, v, true)
				if e = publish(); e != nil {
					return e
				}
			}
		case n := <-inbox:
			if n.pane != "" {
				v, ok := subs[n.pane]
				if !ok || v.generation != n.generation {
					continue
				}
			}
			if n.err != nil {
				return fmt.Errorf("herdr subscription disconnected: %w", n.err)
			}
			if e = refresh(false, n.pane); e != nil {
				return e
			}
			if e = publish(); e != nil {
				return e
			}
		case <-tick.C:
			seconds++
			if seconds%10 == 0 {
				if e = refresh(false, ""); e != nil {
					return e
				}
			}
			for _, v := range state {
				if seconds%5 == 0 {
					s.discover(ctx, v)
					s.metadata(ctx, v)
				}
				if seconds%2 == 0 && v.agent.Status == "working" {
					s.metadata(ctx, v)
				}
				if v.agent.Status == "blocked" || v.check != "" {
					s.readDialog(ctx, v, false)
				}
			}
			if e = publish(); e != nil {
				return e
			}
		}
	}
}
func (s Service) discover(ctx context.Context, v *tracked) {
	v.agent.AgyMode = ""
	if v.agent.Agent == "agy" {
		procs, err := s.Client.ProcessInfo(ctx, v.agent.Pane)
		if err == nil {
			v.agent.AgyMode = agentsock.AgyMode(procs)
		}
	}
	loc := s.Resolver.Primary(ctx, conv.Pane{ID: v.agent.Pane, Agent: v.agent.Agent})
	v.agent.Process = s.Process(ctx, v.agent.Agent, v.agent.Pane)
	if loc.PID != 0 && v.agent.Process != nil && (v.agent.Process.PID != loc.PID || v.agent.Process.Start != loc.Start) {
		// Discovery reads the transcript and foreground process separately.
		// A process change between reads must not associate a stale session.
		v.agent.Process = nil
	}
	if loc.Key != v.loc.Key {
		v.follow = conv.Follower{}
		v.agent.Line2 = nil
		v.callID = ""
	}
	v.loc = loc
	v.agent.CodexMode = loc.CodexMode
	v.agent.Conv = &coordapi.CConv{Key: loc.Key, Liveness: loc.Liveness.State, PID: loc.PID}
}
func (s Service) metadata(ctx context.Context, v *tracked) {
	if v.loc.Path == "" {
		return
	}
	e := v.follow.Scan(ctx, s.Resolver.Service(v.loc), func() {
		v.pending = map[string]bool{}
		v.call, v.text = "", ""
	}, func(ev transcript.Event) {
		if ev.Call != nil {
			v.pending[ev.Call.CallID] = true
			v.call = transcript.Chars(ev.Call.Title, 120)
		}
		if ev.Result != nil {
			delete(v.pending, ev.Result.CallID)
		}
		if ev.Text != nil {
			v.text = transcript.Chars(transcript.FirstLine(ev.Text.Text), 120)
		}
	})
	if e != nil {
		return
	}
	v.callID = ""
	if len(v.pending) == 1 {
		for id := range v.pending {
			v.callID = id
		}
	}
	line, src := v.text, "text"
	if v.agent.Status == "working" && v.call != "" {
		line, src = v.call, "step"
	}
	v.agent.Line2 = nil
	if line != "" {
		v.agent.Line2 = &coordapi.Line2{Text: transcript.Chars(redact.Text(line), 120), Src: src}
	}
}
func (s Service) readDialog(ctx context.Context, v *tracked, retry bool) {
	v.agent.Status = v.herdrStatus
	v.agent.ScreenCheck, v.agent.ScreenClear = v.check, false
	a := herdrsock.AgentInfo{Terminal: v.agent.Terminal, Pane: v.agent.Pane, Agent: v.agent.Agent, Status: v.agent.Status}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	attempts := 1
	if retry {
		attempts = 3
	}
	var snap screen.Snapshot
	var e error
	for i := 0; i < attempts; i++ {
		snap, e = screen.Read(readCtx, s.Client, a, profile.For(a.Agent))
		if e == nil {
			break
		}
		if i+1 < attempts {
			select {
			case <-readCtx.Done():
				i = attempts
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	if v.check != "" && e == nil && !snap.Frame.Scrolled {
		if snap.Analysis.Dialog != nil {
			v.agent.Status = "blocked"
		} else if (a.Status == "working" || a.Status == "idle" || a.Status == "done") && snap.Analysis.Input.Found {
			// A detected live composer proves more than the absence of a
			// recognized dialog. An unrecognized modal keeps the check pending.
			v.agent.ScreenClear = true
		}
	}
	if v.agent.Status != "blocked" {
		v.agent.Dialog = nil
		return
	}
	if e != nil {
		v.agent.Dialog = &coordapi.Dialog{Parsed: false}
		return
	}
	d := snap.Frame.Analysis.Dialog

	v.agent.Dialog = d
	v.agent.Dialog.CallID = v.callID
}
