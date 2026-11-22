package claude

import (
	"encoding/json"
	"fmt"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Session struct {
	PID       int             `json:"pid"`
	SessionID string          `json:"sessionId"`
	ProcStart json.RawMessage `json:"procStart"`
	Status    string          `json:"status"`
}

func PIDSession(home, proc string, pid int) (Session, error) {
	var s Session
	if pid <= 0 {
		return s, os.ErrNotExist
	}
	root := filepath.Join(home, ".claude")
	p, e := jsonl.Contained(root, filepath.Join(root, "sessions", strconv.Itoa(pid)+".json"))
	if e != nil {
		return s, e
	}
	b, e := os.ReadFile(p)
	if e != nil {
		return s, e
	}
	if e = json.Unmarshal(b, &s); e != nil {
		return s, os.ErrNotExist
	}
	if !t.ValidSession(s.SessionID) || (s.PID != 0 && s.PID != pid) {
		return Session{}, os.ErrNotExist
	}
	b, e = os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if e != nil {
		return Session{}, os.ErrNotExist
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return Session{}, os.ErrNotExist
	}
	fields := strings.Fields(string(b[i+1:]))
	if len(fields) < 20 {
		return Session{}, os.ErrNotExist
	}
	start := strings.Trim(string(s.ProcStart), `"`)
	if fields[19] != start {
		return Session{}, os.ErrNotExist
	}
	return s, nil
}
func Find(home, sid string) (string, error) {
	if !t.ValidSession(sid) {
		return "", fmt.Errorf("invalid session id")
	}
	root := filepath.Join(home, ".claude/projects")
	entries, e := os.ReadDir(root)
	if e != nil {
		return "", os.ErrNotExist
	}
	for _, d := range entries {
		p, e := jsonl.Contained(root, filepath.Join(root, d.Name(), sid+".jsonl"))
		if e == nil {
			info, e := os.Stat(p)
			if e == nil && info.Mode().IsRegular() {
				return p, nil
			}
		}
	}
	return "", os.ErrNotExist
}
