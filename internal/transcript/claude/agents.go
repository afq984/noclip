package claude

import (
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"strings"
)

type Meta struct {
	AgentID string `json:"agentId"`
	Type    string `json:"type,omitempty"`
	Desc    string `json:"desc,omitempty"`
	Path    string `json:"-"`
}

func Agents(home, sid string, redactor t.Redactor) map[string]Meta {
	out := map[string]Meta{}
	main, e := Find(home, sid)
	if e != nil {
		return out
	}
	root := filepath.Join(home, ".claude/projects")
	folder := filepath.Join(filepath.Dir(main), sid, "subagents")
	entries, _ := os.ReadDir(folder)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".meta.json") {
			continue
		}
		aid := strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".meta.json")
		if !t.ValidAgent(aid) {
			continue
		}
		path, e := jsonl.Contained(root, filepath.Join(folder, name))
		if e != nil {
			continue
		}
		info, e := os.Stat(path)
		if e != nil || info.Size() > 1<<20 {
			continue
		}
		b, e := os.ReadFile(path)
		if e != nil {
			continue
		}
		v, e := t.Decode(b)
		if e != nil {
			continue
		}
		t.Redact(v, redactor)
		call := v.Get("toolUseId").String()
		if call == "" {
			continue
		}
		log, e := jsonl.Contained(root, filepath.Join(folder, "agent-"+aid+".jsonl"))
		if e != nil {
			log = ""
		}
		out[call] = Meta{AgentID: aid, Type: v.Get("agentType").String(), Desc: v.Get("description").String(), Path: log}
	}
	return out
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
