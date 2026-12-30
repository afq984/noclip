package claude

import (
	"fmt"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
)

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
