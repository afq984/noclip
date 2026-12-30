package conv

import (
	"context"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"os"
	"path/filepath"
	"strings"
)

type Parent struct {
	Key       string `json:"key"`
	ToolUseID string `json:"toolUseId"`
}
type OpenRequest struct {
	Key    string  `json:"key,omitempty"`
	Parent *Parent `json:"parent,omitempty"`
}
type Located struct {
	Path, Key string
	Subagent  bool
	Liveness  Liveness
}
type Resolver struct {
	Home string
	// Decorate, if set, is asked once for each page of l's file, and for each
	// text fetched from it, with the context of the request. mark returns the
	// events of one row as they are to be shown, and done ends the page.
	Decorate  func(ctx context.Context, l Located) (mark func([]transcript.Event) []transcript.Event, done func())
	readBytes func(int64)
}

func (r Resolver) home() string {
	home := r.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return home
}

func (l Located) Service() Service {
	return Service{Path: l.Path, Key: l.Key, Subagent: l.Subagent, Liveness: l.Liveness}
}
func (r Resolver) ByKey(key string) Located {
	home := r.home()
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
	live := Liveness{State: "none", Reason: "unwatched"}
	return Located{Path: path, Key: key, Subagent: k.Subagent != "", Liveness: live}
}
func (r Resolver) Open(req OpenRequest) Located {
	stale := func(reason string) Located { return Located{Liveness: Liveness{State: "stale", Reason: reason}} }
	if req.Parent != nil {
		home := r.home()
		k, e := transcript.ParseKey(req.Parent.Key)
		if e != nil || k.Agent != "claude" || req.Parent.ToolUseID == "" {
			return stale("parent")
		}
		meta, ok := claude.Agents(home, k.Session)[req.Parent.ToolUseID]
		if !ok {
			return Located{Liveness: Liveness{State: "none"}}
		}
		key := "claude/" + k.Session + "/" + meta.AgentID
		return r.ByKey(key)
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
	home := r.home()
	if strings.HasPrefix(l.Key, "codex/") {
		s.Root = filepath.Join(home, ".codex/sessions")
		s.Parser = codex.Parse
		s.PV = codex.Version
		s.repeated = codex.Repeated
	}
	if strings.HasPrefix(l.Key, "claude/") {
		s.Root = filepath.Join(home, ".claude/projects")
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
