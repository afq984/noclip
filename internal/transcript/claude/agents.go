package claude

import (
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Meta struct {
	AgentID string `json:"agentId"`
	Type    string `json:"type,omitempty"`
	Desc    string `json:"desc,omitempty"`
	Parent  string `json:"parent,omitempty"` // the subagent that started it, if one did
	Path    string `json:"-"`
	call    string // the tool use that started it
}

// Agents are a session's subagents, by the tool use that started them.
func Agents(home, sid string) map[string]Meta {
	out := map[string]Meta{}
	main, e := Find(home, sid)
	if e != nil {
		return out
	}
	folder := filepath.Join(filepath.Dir(main), sid, "subagents")
	entries, _ := os.ReadDir(folder)
	for _, entry := range entries {
		aid, isAgent := strings.CutPrefix(entry.Name(), "agent-")
		aid, isMeta := strings.CutSuffix(aid, ".meta.json")
		if !isAgent || !isMeta || !t.ValidAgent(aid) {
			continue
		}
		if m, ok := readMeta(home, folder, aid); ok && m.call != "" {
			out[m.call] = m
		}
	}
	return out
}

// Agent is one subagent of a session.
func Agent(home, sid, aid string) (Meta, bool) {
	if !t.ValidSession(sid) || !t.ValidAgent(aid) {
		return Meta{}, false
	}
	main, e := Find(home, sid)
	if e != nil {
		return Meta{}, false
	}
	return readMeta(home, filepath.Join(filepath.Dir(main), sid, "subagents"), aid)
}

func readMeta(home, folder, aid string) (Meta, bool) {
	root := filepath.Join(home, ".claude/projects")
	path, e := jsonl.Contained(root, filepath.Join(folder, "agent-"+aid+".meta.json"))
	if e != nil {
		return Meta{}, false
	}
	f, e := jsonl.OpenRegular(path)
	if e != nil {
		return Meta{}, false
	}
	b, e := io.ReadAll(io.LimitReader(f, 1<<20+1))
	f.Close()
	if e != nil || len(b) > 1<<20 {
		return Meta{}, false
	}
	v, e := t.Decode(b)
	if e != nil {
		return Meta{}, false
	}
	log, e := jsonl.Contained(root, filepath.Join(folder, "agent-"+aid+".jsonl"))
	if e != nil {
		log = ""
	}
	return Meta{AgentID: aid, Type: v.Get("agentType").String(), Desc: v.Get("description").String(),
		Parent: v.Get("parentAgentId").String(), Path: log, call: v.Get("toolUseId").String()}, true
}

func FindAgent(home, sid, aid string) (string, error) {
	if !t.ValidSession(sid) || !t.ValidAgent(aid) {
		return "", os.ErrNotExist
	}
	main, e := Find(home, sid)
	if e != nil {
		return "", e
	}
	root := filepath.Join(home, ".claude/projects")
	return jsonl.Contained(root, filepath.Join(filepath.Dir(main), sid, "subagents", "agent-"+aid+".jsonl"))
}
