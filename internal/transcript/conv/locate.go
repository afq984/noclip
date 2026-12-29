package conv

import (
	"context"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type Pane struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
}
type Process struct {
	PID  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	CWD  string   `json:"cwd"`
}
type Ref struct {
	Agent string `json:"agent"`
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	Value string `json:"value,omitempty"`
}
type Parent struct {
	Key       string `json:"key"`
	ToolUseID string `json:"toolUseId"`
}
type OpenRequest struct {
	Pane         Pane    `json:"pane"`
	AgentSession *Ref    `json:"agentSession,omitempty"`
	Key          string  `json:"key,omitempty"`
	Parent       *Parent `json:"parent,omitempty"`
}
type Located struct {
	CodexMode string
	Path, Key string
	PID       int
	Start     uint64
	Subagent  bool
	Liveness  Liveness
}
type Resolver struct {
	Home, Proc   string
	Panes        func(context.Context) ([]Pane, error)
	ProcessInfo  func(context.Context, string) ([]Process, error)
	ProcessStart func(int) uint64
	// Unwatched says that nobody can tell which sessions run, so a file found by
	// its key alone isn't one that ended.
	Unwatched bool
	// Decorate, if set, is asked once for each page of l's file, and for each
	// text fetched from it, with the context of the request. mark returns the
	// events of one row as they are to be shown, and done ends the page.
	Decorate  func(ctx context.Context, l Located) (mark func([]transcript.Event) []transcript.Event, done func())
	PaneRead  func(context.Context, string, string, int) (string, error)
	readBytes func(int64)
}

func (r Resolver) roots() (string, string) {
	home := r.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	proc := r.Proc
	if proc == "" {
		proc = "/proc"
	}
	return home, proc
}
func processAgent(p Process) string {
	names := []string{p.Name}
	if len(p.Argv) > 0 {
		names = append(names, p.Argv[0])
		if filepath.Base(p.Argv[0]) == "node" && len(p.Argv) > 1 {
			names = append(names, p.Argv[1])
		}
	}
	for _, name := range names {
		n := strings.ToLower(filepath.Base(name))
		if n == "claude" || n == "claude-code" {
			return "claude"
		}
		if n == "codex" || n == "codex-cli" || n == "codex.js" {
			return "codex"
		}
	}
	return ""
}
func (r Resolver) Primary(ctx context.Context, pane Pane) (located Located) {
	var start uint64
	if r.ProcessStart != nil {
		defer func() {
			if located.PID > 0 && r.ProcessStart(located.PID) == start {
				located.Start = start
			}
		}()
	}
	var mode string
	if pane.Agent == "codex" {
		mode = "unknown"
		defer func() { located.CodexMode = mode }()
	}
	home, proc := r.roots()
	if !transcript.SupportsAgent(pane.Agent) {
		return Located{Liveness: Liveness{State: "stale", Reason: "agent"}}
	}
	if r.ProcessInfo == nil {
		return Located{Liveness: Liveness{State: "none"}}
	}
	ps, e := r.ProcessInfo(ctx, pane.ID)
	if e != nil {
		return Located{Liveness: Liveness{State: "none", Reason: "process_info"}}
	}
	if pane.Agent == "codex" {
		for _, p := range ps {
			if p.PID <= 1 || processAgent(p) != "codex" || slices.Contains(p.Argv, "app-server") {
				continue
			}
			daemon, err := codex.UsesDaemon(ctx, home, proc, p.PID)
			if err != nil {
				continue
			}
			if daemon {
				mode = "daemon"
				break
			}
			if slices.Contains(p.Argv, "--no-daemon") {
				mode = "embedded"
			}
		}
	}
	mismatch := false
	pending := false
	for _, p := range ps {
		agent := processAgent(p)
		if agent != "" && agent != pane.Agent {
			mismatch = true
			continue
		}
		if r.ProcessStart != nil {
			start = r.ProcessStart(p.PID)
		}
		if pane.Agent == "claude" {
			session, e := claude.PIDSession(home, proc, p.PID)
			if e != nil {
				continue
			}
			path, e := claude.Find(home, session.SessionID)
			key := "claude/" + session.SessionID
			if e == nil {
				return Located{Path: path, Key: key, PID: p.PID, Liveness: Liveness{State: "live", Reason: session.Status}}
			}
			return Located{Key: key, PID: p.PID, Liveness: Liveness{State: "pending", Reason: session.Status}}
		}
		path, key := codex.FD(home, proc, p.PID)
		if path != "" {
			if mode != "daemon" {
				mode = "embedded"
			}
			return Located{Path: path, Key: key, PID: p.PID, Liveness: Liveness{State: "live"}}
		}
		if agent == pane.Agent {
			if path, key := r.daemonRollout(ctx, pane.ID, home, proc, p.PID); path != "" {
				return Located{Path: path, Key: key, PID: p.PID, Liveness: Liveness{State: "live"}}
			}
			pending = true
		}
	}
	if mismatch {
		return Located{Liveness: Liveness{State: "stale", Reason: "agent"}}
	}
	if pending {
		return Located{Liveness: Liveness{State: "pending"}}
	}
	return Located{Liveness: Liveness{State: "none"}}
}
func (r Resolver) daemonRollout(ctx context.Context, pane, home, proc string, pid int) (string, string) {
	if r.PaneRead == nil || r.Panes == nil {
		return "", ""
	}
	readPrompt := func(id string) (string, error) {
		ansi, err := r.PaneRead(ctx, id, "recent", 300)
		return screen.Parse(ansi).CodexPrompt(), err
	}
	prompt, err := readPrompt(pane)
	if err != nil || prompt == "" {
		return "", ""
	}
	path, key := codex.DaemonFD(ctx, home, proc, pid, prompt)
	if path == "" {
		return "", ""
	}
	panes, err := r.Panes(ctx)
	if err != nil {
		return "", ""
	}
	// A sibling TUI can render a prompt before its rollout append is visible.
	// Treat another pane with the same evidence as ambiguous during that gap.
	for _, other := range panes {
		if other.ID == pane || other.Agent != "codex" {
			continue
		}
		if text, err := readPrompt(other.ID); err == nil && text == prompt {
			return "", ""
		}
	}
	return path, key
}

func (l Located) Service() Service {
	return Service{Path: l.Path, Key: l.Key, Subagent: l.Subagent, Liveness: l.Liveness}
}
func (r Resolver) ByKey(key string) Located {
	home, _ := r.roots()
	k, e := transcript.ParseKey(key)
	if e != nil {
		return Located{Liveness: Liveness{State: "stale", Reason: "key"}}
	}
	var path string
	if k.Agent == "claude" {
		if k.Subagent != "" {
			path, e = claude.FindAgent(home, k.Session, k.Subagent)
		} else {
			path, e = claude.Find(home, k.Session)
		}
	} else {
		path, e = codex.Find(home, k.Session)
	}
	if e != nil {
		return Located{Key: key, Liveness: Liveness{State: "none"}}
	}
	live := Liveness{State: "exited"}
	if r.Unwatched {
		live = Liveness{State: "none", Reason: "unwatched"}
	}
	return Located{Path: path, Key: key, Subagent: k.Subagent != "", Liveness: live}
}
func (r Resolver) Open(ctx context.Context, req OpenRequest) Located {
	stale := func(reason string) Located { return Located{Liveness: Liveness{State: "stale", Reason: reason}} }
	if req.AgentSession != nil {
		copyRef := *req.AgentSession
		if copyRef.Value != "" {
			copyRef.ID = copyRef.Value
		}
		req.AgentSession = &copyRef
	}
	if ref := req.AgentSession; ref != nil {
		valid := ref.Kind == "id" && ref.Agent == req.Pane.Agent
		if ref.Agent == "codex" {
			_, e := transcript.ParseKey("codex/" + ref.ID)
			valid = valid && e == nil
		} else {
			valid = valid && transcript.ValidSession(ref.ID)
		}
		if !valid {
			return stale("ref")
		}
	}
	if req.Key != "" {
		k, e := transcript.ParseKey(req.Key)
		if e != nil || (req.Pane.Agent != "" && k.Agent != req.Pane.Agent) {
			return stale("key")
		}
	}
	if req.Parent != nil {
		home, _ := r.roots()
		k, e := transcript.ParseKey(req.Parent.Key)
		if e != nil || k.Agent != "claude" || req.Parent.ToolUseID == "" || (req.Pane.Agent != "" && req.Pane.Agent != "claude") {
			return stale("parent")
		}
		meta, ok := claude.Agents(home, k.Session)[req.Parent.ToolUseID]
		if !ok {
			return Located{Liveness: Liveness{State: "none"}}
		}
		key := "claude/" + k.Session + "/" + meta.AgentID
		out := r.ByKey(key)
		if out.Path != "" && req.Pane.Agent == "claude" {
			primary := r.Primary(ctx, req.Pane)
			if primary.Liveness.State == "stale" {
				return primary
			}
			if primary.Key == "claude/"+k.Session {
				out.Liveness = primary.Liveness
			}
		}
		return out
	}
	if req.Pane.Agent != "" {
		primary := r.Primary(ctx, req.Pane)
		if primary.Liveness.State != "none" {
			return primary
		}
	}
	if ref := req.AgentSession; ref != nil {
		if ref.Agent == "codex" {
			home, _ := r.roots()
			if path, e := codex.FindSession(home, ref.ID); e == nil {
				return Located{Path: path, Key: "codex/" + codex.RolloutID(filepath.Base(path)), Liveness: Liveness{State: "exited"}}
			}
		}
		return r.ByKey(ref.Agent + "/" + ref.ID)
	}
	if req.Key != "" {
		return r.ByKey(req.Key)
	}
	return Located{Liveness: Liveness{State: "none"}}
}
func (r Resolver) Service(l Located) Service {
	s := l.Service()
	s.readBytes = r.readBytes
	if r.Decorate != nil {
		s.decorate = func(ctx context.Context) (func([]transcript.Event) []transcript.Event, func()) {
			return r.Decorate(ctx, l)
		}
	}
	home, _ := r.roots()
	if strings.HasPrefix(l.Key, "codex/") {
		s.Root = filepath.Join(home, ".codex/sessions")
		s.Parser = codex.Parse
		s.PV = codex.Version
		s.repeated = codex.Repeated
	}
	if strings.HasPrefix(l.Key, "claude/") {
		s.Root = filepath.Join(home, ".claude/projects")
		home, _ := r.roots()
		k, e := transcript.ParseKey(l.Key)
		if e == nil {
			s.AgentMap = func() map[string]AgentInfo {
				out := map[string]AgentInfo{}
				for call, m := range claude.Agents(home, k.Session) {
					out[call] = AgentInfo{AgentID: m.AgentID, Type: m.Type, Desc: m.Desc}
				}
				return out
			}
			if k.Subagent != "" {
				s.Self = func() *Subagent {
					m, ok := claude.Agent(home, k.Session, k.Subagent)
					if !ok {
						return nil
					}
					return &Subagent{Type: transcript.Chars(m.Type, 80), Desc: transcript.Chars(m.Desc, 160), Nested: m.Parent != ""}
				}
			}
		}
	}
	return s
}

// ForStop locates the attributed process's transcript without consulting its pane.
func (r Resolver) ForStop(kind, id string, pid int) Located {
	key := kind + "/" + id
	if _, err := transcript.ParseKey(key); err != nil {
		return Located{}
	}
	if kind == "codex" {
		home, proc := r.roots()
		path, got := codex.FD(home, proc, pid)
		if path != "" && (got == key || strings.HasPrefix(got, key+"_")) {
			return Located{Path: path, Key: got}
		}
	}
	return r.ByKey(key)
}

// SendPosition samples the attributed process's primary transcript.
func (r Resolver) SendPosition(kind string, pid int) (string, string) {
	home, proc := r.roots()
	var loc Located
	switch kind {
	case "claude":
		session, err := claude.PIDSession(home, proc, pid)
		if err != nil {
			return "", ""
		}
		loc = r.ForStop(kind, session.SessionID, pid)
	case "codex":
		loc.Path, loc.Key = codex.FD(home, proc, pid)
	}
	if loc.Path == "" {
		return "", ""
	}
	path, err := r.Service(loc).path()
	if err != nil {
		return "", ""
	}
	end, err := jsonl.CompleteEnd(path)
	if err != nil || end == 0 {
		return "", ""
	}
	return loc.Key, (transcript.EventID{Off: end - 1}).String()
}
